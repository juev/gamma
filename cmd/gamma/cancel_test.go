package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/juev/gamma/internal/agent"
	"github.com/juev/gamma/internal/openai"
)

func TestRunSIGINTStopsActiveGit(t *testing.T) {
	if os.Getenv("GAMMA_SIGINT_TEST") == "1" {
		os.Args = append([]string{"gamma"}, os.Args[3:]...)
		main()
		return
	}
	dir := t.TempDir()
	// The stand-in blocks only for status; the config query returns no matches.
	gitPath := filepath.Join(dir, "git")
	write(t, gitPath, "#!/bin/sh\nif [ \"$1\" = config ]; then exit 1; fi\nprintf '%s\\n' \"$$\" > pid\nread -r release < hold\n")
	if err := os.Chmod(gitPath, 0700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "hold")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	hold, err := os.OpenFile(fifo, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRunSIGINTStopsActiveGit$", "--", "run", "--json", "--provider", "git-demo", "--repo", dir, "Inspect")
	cmd.Env = []string{"PATH=" + dir, "GAMMA_SIGINT_TEST=1", "GORACE=atexit_sleep_ms=0"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	var pid int
	for pid <= 0 {
		select {
		case <-ticker.C:
			raw, _ := os.ReadFile(filepath.Join(dir, "pid"))
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		case err := <-done:
			t.Fatalf("gamma exited before Git started: %v (%s)", err, &stderr)
		case <-ctx.Done():
			t.Fatal("Git status did not start")
		}
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("Git was not active: %v", err)
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 130 || !strings.Contains(stderr.String(), "turn canceled") {
			t.Errorf("want exit 130 and cancellation diagnostic, got %v (%q)", err, &stderr)
		}
		if !strings.Contains(stdout.String(), `"error":"context canceled"`) || strings.Contains(stdout.String(), "Working tree") {
			t.Errorf("unexpected output: %s", &stdout)
		}
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Errorf("Git was not reaped: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("gamma did not exit after SIGINT")
	}
}

func TestRunCancelsActiveOpenAIRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	disconnected := make(chan struct{})
	requests := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		w.Header().Set("Content-Type", "text/event-stream")
		sse(w, "response.output_text.delta", `{"type":"response.output_text.delta","delta":"ready"}`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(disconnected)
	}))
	defer server.Close()
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		err := run(ctx, []string{"run", "Inspect"}, writer, io.Discard, openai.New(server.URL, "fixture-model", ""))
		_ = writer.CloseWithError(err)
		done <- err
	}()
	first := make([]byte, len("ready"))
	if _, err := io.ReadFull(reader, first); err != nil || string(first) != "ready" {
		t.Fatalf("did not reach active stream: %q, %v", first, err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not stop")
	}
	select {
	case <-disconnected:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not disconnect")
	}
	if len(requests) != 1 {
		t.Fatalf("requests = %d", len(requests))
	}
}

func TestRunReportsCancellationWhenProviderEndsWithoutError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	provider := providerFunc(func(_ context.Context, _ agent.Request, _ func(agent.Event) error) error { cancel(); return nil })
	if err := run(ctx, []string{"run", "Inspect"}, io.Discard, io.Discard, provider); !errors.Is(err, context.Canceled) {
		t.Fatalf("want cancellation, got %v", err)
	}
}
