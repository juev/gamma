package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/juev/gamma/internal/agent"
	"github.com/juev/gamma/internal/openai"
	"github.com/juev/gamma/internal/session"
)

func TestHeadlessHistoryIsOptIn(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	if err := run(t.Context(), []string{"run", "not saved"}, io.Discard, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, "gamma")); !os.IsNotExist(err) {
		t.Fatalf("ordinary run created session state: %v", err)
	}
	for _, args := range [][]string{
		{"run", "--resume", "", "prompt"},
		{"run", "--resume", "SESSION", "--save", "prompt"},
		{"run", "--resume", "SESSION", "--repo", ".", "prompt"},
		{"run", "--resume", "SESSION", "--provider", "echo", "prompt"},
		{"run", "--resume", "SESSION", "--model", "other", "prompt"},
	} {
		if err := run(t.Context(), args, io.Discard, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "--resume") {
			t.Errorf("%v returned %v", args, err)
		}
	}
}

func TestResumeUsesCurrentWorkspaceAndSavedSelection(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newGitFixture(t)
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), []string{
		"run", "--save", "--json", "--provider", "git-demo", "--model", "saved-model", "--repo", repo, "What changed?",
	}, &stdout, &stderr, nil); err != nil {
		t.Fatal(err)
	}
	id := announcedSession(t, stderr.String())
	if strings.Contains(stdout.String(), id) || !strings.Contains(stdout.String(), "changed.txt") {
		t.Fatalf("unexpected saved turn output: %s", &stdout)
	}
	write(t, filepath.Join(repo, "changed.txt"), "original\n")
	write(t, filepath.Join(repo, "new.txt"), "new\n")
	stdout.Reset()
	stderr.Reset()
	provider := providerFunc(func(ctx context.Context, req agent.Request, emit func(agent.Event) error) error {
		if len(req.History) == 0 {
			want := []agent.Message{
				{Role: "user", Content: "What changed?"},
				{Role: "assistant", Content: "What changed?\n"},
				{Role: "assistant", Content: "Tool git_status returned:\n M changed.txt\n"},
				{Role: "assistant", Content: "Working tree changes:\n M changed.txt\n"},
			}
			if !reflect.DeepEqual(req.Previous, want) {
				t.Fatalf("restored context = %#v; want %#v", req.Previous, want)
			}
		}
		return (gitDemoProvider{}).Stream(ctx, req, emit)
	})
	if err := run(t.Context(), []string{"run", "--resume", id, "Check again"}, &stdout, &stderr, provider); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "?? new.txt") || strings.Contains(stdout.String(), " M changed.txt") || stderr.Len() != 0 {
		t.Fatalf("resume did not read the current worktree: stdout %q, stderr %q", &stdout, &stderr)
	}
	branch, err := openSavedBranch(id, "")
	if err != nil {
		t.Fatal(err)
	}
	defer branch.writer.Close()
	if branch.last != (savedTurn{Prompt: "Check again", Provider: "git-demo", Model: "saved-model", Mode: "plan"}) {
		t.Fatalf("resumed turn did not retain selection: %+v", branch.last)
	}
}

func TestResumeIncludesSavedMessagesInOpenAIRequest(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var stderr bytes.Buffer
	if err := run(t.Context(), []string{"run", "--save", "first turn"}, io.Discard, &stderr, nil); err != nil {
		t.Fatal(err)
	}
	id := announcedSession(t, stderr.String())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Input []agent.Message }
		want := []agent.Message{
			{Role: "user", Content: "first turn"},
			{Role: "assistant", Content: "first turn\n"},
			{Role: "user", Content: "follow-up"},
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !reflect.DeepEqual(request.Input, want) {
			t.Errorf("input %v, %v; want %v", request.Input, err, want)
			http.Error(w, "unexpected input", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		sse(w, "response.completed", `{"type":"response.completed","response":{"status":"completed","output":[]}}`)
	}))
	defer server.Close()
	if err := run(t.Context(), []string{"run", "--resume", id, "follow-up"}, io.Discard, io.Discard,
		openai.New(server.URL, "fixture-model", "")); err != nil {
		t.Fatal(err)
	}
}

func TestResumeDoesNotReportRefusedToolsAsInterrupted(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var stderr bytes.Buffer
	provider := providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
		if len(req.History) == 0 {
			return emit(agent.Event{Type: "tool_call_start", Call: &agent.ToolCall{ID: "refused", Name: "shell"}})
		}
		return nil
	})
	if err := run(t.Context(), []string{"run", "--save", "Inspect"}, io.Discard, &stderr, provider); err != nil {
		t.Fatal(err)
	}
	id := announcedSession(t, stderr.String())
	var history bytes.Buffer
	if err := run(t.Context(), []string{"session", "history", id}, &history, io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(history.String(), `"kind":"permission_decision"`) ||
		!strings.Contains(history.String(), `"kind":"tool_call_result"`) ||
		strings.Contains(history.String(), `"kind":"tool_call_start"`) {
		t.Fatalf("unexpected journal: %s", &history)
	}
	stderr.Reset()
	resume := providerFunc(func(_ context.Context, req agent.Request, _ func(agent.Event) error) error {
		want := []agent.Message{
			{Role: "user", Content: "Inspect"},
			{Role: "assistant", Content: "Tool shell returned:\nError: shell is unavailable in plan mode"},
		}
		if !reflect.DeepEqual(req.Previous, want) {
			t.Fatalf("restored context = %+v, want %+v", req.Previous, want)
		}
		return nil
	})
	if err := run(t.Context(), []string{"run", "--resume", id, "Continue"}, io.Discard, &stderr, resume); err != nil || stderr.Len() != 0 {
		t.Fatalf("resume: %v, stderr: %q", err, &stderr)
	}
}

const sessionProcess = "GAMMA_TEST_SESSION_PROCESS"

func TestResumeAfterProcessDiesDuringTool(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo, bin := t.TempDir(), t.TempDir()
	gitPath := filepath.Join(bin, "git")
	// The fake Git marks a real tool start and then abruptly kills the
	// isolated Gamma subprocess. It exits without leaving a child behind.
	write(t, gitPath, "#!/bin/sh\nif [ \"$1\" = config ]; then exit 1; fi\nprintf 'ran\\n' >> tool-runs\nkill -KILL \"$PPID\"\n")
	if err := os.Chmod(gitPath, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	execute := func(operation string, args ...string) ([]byte, error) {
		command := append([]string{"-test.run=^TestSessionCLIInChild$", "--", "run"}, args...)
		cmd := exec.CommandContext(ctx, os.Args[0], command...)
		cmd.Env = append(os.Environ(), "PATH="+bin, sessionProcess+"="+operation, "GORACE=atexit_sleep_ms=0")
		return cmd.CombinedOutput()
	}
	output, err := execute("save", "--save", "--provider", "git-demo", "--repo", repo, "Inspect")
	var processErr *exec.ExitError
	if !errors.As(err, &processErr) || processErr.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("expected killed process, got %v\n%s", err, output)
	}
	id := announcedSession(t, string(output))
	store, err := session.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	meta, err := store.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := store.Read(id, meta.InitialBranchID)
	if err != nil || len(entries) != 4 || entries[2].Kind != "permission_decision" || entries[3].Kind != "tool_call_start" {
		t.Fatalf("journal lost the interrupted call: %v, %v", entries, err)
	}
	output, err = execute("resume", "--resume", id, "Continue")
	if err != nil || !strings.Contains(string(output), "outcome unknown for git_status (status-1); not replayed") ||
		!strings.Contains(string(output), "continued with saved context") {
		t.Fatalf("resume failed: %v\n%s", err, output)
	}
	runs, err := os.ReadFile(filepath.Join(repo, "tool-runs"))
	if err != nil || string(runs) != "ran\n" {
		t.Fatalf("interrupted tool ran more than once or was never started: %q, %v", runs, err)
	}
}

func TestSessionCLIInChild(t *testing.T) {
	var provider agent.Provider
	switch os.Getenv(sessionProcess) {
	case "save", "run":
	case "resume":
		provider = providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
			want := []agent.Message{{Role: "user", Content: "Inspect"}, {Role: "assistant", Content: "Inspect\n"}}
			if req.Prompt != "Continue" || !reflect.DeepEqual(req.Previous, want) || len(req.History) != 0 {
				t.Fatalf("unexpected resumed context: %+v", req)
			}
			return emit(agent.Event{Type: "text", Text: "continued with saved context\n"})
		})
	default:
		return
	}
	if err := run(t.Context(), os.Args[3:], os.Stdout, os.Stderr, provider); err != nil {
		t.Fatal(err)
	}
}

func announcedSession(t *testing.T, diagnostics string) string {
	t.Helper()
	for line := range strings.SplitSeq(diagnostics, "\n") {
		if id, ok := strings.CutPrefix(line, "gamma: session "); ok && id != "" {
			return id
		}
	}
	t.Fatalf("missing saved session ID: %q", diagnostics)
	return ""
}
