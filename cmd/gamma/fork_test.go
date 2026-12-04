package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/juev/gamma/internal/agent"
	"github.com/juev/gamma/internal/session"
)

func TestForkFromExplicitEntryAndInspectHistory(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var output, diagnostics bytes.Buffer
	if err := run(t.Context(), []string{"run", "--save", "first"}, io.Discard, &diagnostics, nil); err != nil {
		t.Fatal(err)
	}
	id := announcedSession(t, diagnostics.String())
	if err := run(t.Context(), []string{"run", "--resume", id, "second"}, io.Discard, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"session", "fork", "--at", "3", id}, &output, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	fork := strings.TrimSpace(output.String())
	output.Reset()
	if err := run(t.Context(), []string{"session", "history", "--branch", fork, id}, &output, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	for _, want := range []string{"turn_start", "text", "turn_end"} {
		var entry session.HistoryEntry
		if err := decoder.Decode(&entry); err != nil || entry.Kind != want || entry.BranchID == "" || entry.BranchID == fork {
			t.Fatalf("entry = %+v, %v; want inherited %s", entry, err, want)
		}
	}
	if decoder.More() {
		t.Fatal("fork included history past the selected entry")
	}
}

func TestForkContinuesWhileAnotherBranchHasAnInterruptedTool(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo, bin := newGitFixture(t), t.TempDir()
	var diagnostics bytes.Buffer
	if err := run(t.Context(), []string{"run", "--save", "--repo", repo, "--provider", "git-demo", "shared turn"}, io.Discard, &diagnostics, nil); err != nil {
		t.Fatal(err)
	}
	id := announcedSession(t, diagnostics.String())

	holdPath := filepath.Join(repo, "hold")
	if err := syscall.Mkfifo(holdPath, 0600); err != nil {
		t.Fatal(err)
	}
	hold, err := os.OpenFile(holdPath, os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	gitPath := filepath.Join(bin, "git")
	write(t, gitPath, "#!/bin/sh\nif [ \"$1\" = config ]; then exit 1; fi\nprintf 'ran\\n' >> tool-runs\nread -r release < hold\n")
	if err := os.Chmod(gitPath, 0700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	child := func(args ...string) *exec.Cmd {
		command := append([]string{"-test.run=^TestSessionCLIInChild$", "--", "run"}, args...)
		cmd := exec.CommandContext(ctx, os.Args[0], command...)
		cmd.Env = append(os.Environ(), sessionProcess+"=run", "GORACE=atexit_sleep_ms=0")
		return cmd
	}
	parent := child("--resume", id, "--json", "parent only")
	parent.Env = append(parent.Env, "PATH="+bin)
	parent.Stderr = os.Stderr
	parentOutput, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if parent.ProcessState == nil {
			_ = parent.Process.Kill()
			_ = parent.Wait()
		}
	}()
	stream := json.NewDecoder(parentOutput)
	for {
		var event agent.Event
		if err := stream.Decode(&event); err != nil {
			t.Fatalf("wait for active tool: %v", err)
		}
		if event.Type == "tool_call_start" {
			break
		}
	}
	marker := filepath.Join(repo, "tool-runs")
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatal("Git did not start")
		case <-ticker.C:
		}
	}
	if err := run(ctx, []string{"run", "--resume", id, "already locked"}, io.Discard, io.Discard, nil); !errors.Is(err, session.ErrBranchBusy) {
		t.Fatalf("second writer on the parent returned %v", err)
	}
	var forkOutput bytes.Buffer
	if err := run(ctx, []string{"session", "fork", id}, &forkOutput, io.Discard, nil); err != nil {
		t.Fatalf("fork while parent is active: %v", err)
	}
	fork := strings.TrimSpace(forkOutput.String())
	if output, err := child("--resume", id, "--branch", fork, "child while parent is active").CombinedOutput(); err != nil ||
		!strings.Contains(string(output), "Working tree changes:") {
		t.Fatalf("independent branch did not complete: %v\n%s", err, output)
	}
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if _, err := hold.WriteString("release\n"); err != nil {
		t.Fatal(err)
	}
	if err := parent.Wait(); err == nil {
		t.Fatal("expected interrupted parent")
	}

	provider := providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
		var prior strings.Builder
		for _, message := range req.Previous {
			prior.WriteString(message.Content)
		}
		wantParent := req.Prompt == "reopen parent"
		if !strings.Contains(prior.String(), "shared turn") || strings.Contains(prior.String(), "parent only") != wantParent ||
			strings.Contains(prior.String(), "child while parent is active") == wantParent {
			t.Fatalf("wrong history for %q: %v", req.Prompt, req.Previous)
		}
		return emit(agent.Event{Type: "text", Text: "continued"})
	})
	t.Setenv("PATH", bin)
	diagnostics.Reset()
	if err := run(ctx, []string{"run", "--resume", id, "reopen parent"}, io.Discard, &diagnostics, provider); err != nil ||
		!strings.Contains(diagnostics.String(), "outcome unknown for git_status (status-1); not replayed") {
		t.Fatalf("interrupted parent did not recover: %v, %q", err, &diagnostics)
	}
	diagnostics.Reset()
	if err := run(ctx, []string{"run", "--resume", id, "--branch", fork, "reopen child"}, io.Discard, &diagnostics, provider); err != nil || diagnostics.Len() != 0 {
		t.Fatalf("unaffected child did not continue: %v, %q", err, &diagnostics)
	}
	runs, err := os.ReadFile(marker)
	if err != nil || string(runs) != "ran\n" {
		t.Fatalf("interrupted Git invocation was repeated: %q, %v", runs, err)
	}
}
