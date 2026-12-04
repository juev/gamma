package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juev/gamma/internal/agent"
)

func TestRunGitStatusContinuesTurnWithoutWritingIndex(t *testing.T) {
	repo := newGitFixture(t)
	other := t.TempDir()
	git(t, other, "init", "-q", "--template=")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	helper := filepath.Join(repo, ".git", "fsmonitor")
	write(t, helper, "#!/bin/sh\n: > .git/fsmonitor-ran\nexit 1\n")
	if err := os.Chmod(helper, 0o700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "config", "core.fsmonitor", helper)
	index := filepath.Join(repo, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	// Give Git a reason to refresh cached stat data even though this file is clean.
	now := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(repo, "clean.txt"), now, now); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	provider := providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
		if req.Prompt != "inspect" {
			return fmt.Errorf("unexpected prompt: %q", req.Prompt)
		}
		if len(req.History) == 0 {
			if err := emit(agent.Event{Type: "text", Text: "Checking\n"}); err != nil {
				return err
			}
			return emit(agent.Event{Type: "tool_call_start", Call: &agent.ToolCall{ID: "status-1", Name: "git_status"}})
		}
		if h := req.History; len(h) != 3 || h[0].Text != "Checking\n" || h[1].Call == nil || h[1].Call.ID != "status-1" || h[2].Result == nil || *h[2].Result != (agent.ToolResult{ID: "status-1", Output: " M changed.txt\n"}) {
			return fmt.Errorf("unexpected provider history: %+v", h)
		}
		return emit(agent.Event{Type: "text", Text: "Found changed.txt\n"})
	})
	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"run", "--json", "--repo", repo, "inspect"}, &stdout, io.Discard, provider); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&stdout)
	for _, want := range []agent.Event{
		{Type: "text", Text: "Checking\n"},
		{Type: "permission_decision", Permission: &agent.PermissionDecision{ID: "status-1", Tool: "git_status", Rule: agent.Allow, Allowed: true}},
		{Type: "tool_call_start"},
		{Type: "tool_call_result"},
		{Type: "text", Text: "Found changed.txt\n"},
	} {
		var event agent.Event
		if err := decoder.Decode(&event); err != nil || event.Type != want.Type || event.Text != want.Text {
			t.Fatalf("want %+v, got %+v, err = %v", want, event, err)
		}
		if want.Permission != nil && (event.Permission == nil || *event.Permission != *want.Permission) {
			t.Fatalf("permission decision = %+v, want %+v", event.Permission, want.Permission)
		}
		if want.Type == "tool_call_start" && (event.Call == nil || event.Call.ID != "status-1" || event.Call.Name != "git_status" || event.Result != nil) {
			t.Fatalf("tool start = %+v", event)
		}
		if want.Type == "tool_call_result" && (event.Result == nil || *event.Result != (agent.ToolResult{ID: "status-1", Output: " M changed.txt\n"}) || event.Call != nil) {
			t.Fatalf("tool result = %+v", event.Result)
		}
	}
	var extra agent.Event
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("want EOF, got %+v, err = %v", extra, err)
	}
	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !info.ModTime().Equal(updated.ModTime()) {
		t.Fatal("git_status updated the index")
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "fsmonitor-ran")); !os.IsNotExist(err) {
		t.Fatalf("fsmonitor was not bypassed: stat err = %v", err)
	}
}

func TestRunToolRefusalsReachProvider(t *testing.T) {
	repo := newGitFixture(t)
	git(t, repo, "config", "include.path", "filters.conf")
	write(t, filepath.Join(repo, ".git", "filters.conf"), "[filter \"example\"]\n	clean = cat\n")
	for _, tc := range []struct {
		name, repo, want string
		call             agent.ToolCall
	}{
		{"unknown tool", repo, "unknown tool: unregistered", agent.ToolCall{ID: "1", Name: "unregistered"}},
		{"unexpected arguments", repo, "git_status takes no arguments", agent.ToolCall{ID: "1", Name: "git_status", Args: map[string]json.RawMessage{"flags": json.RawMessage(`["--ignored"]`)}}},
		{"clean filter", repo, "refuses repositories with Git clean or process filters", agent.ToolCall{ID: "1", Name: "git_status"}},
		{"not a repository", t.TempDir(), "not a git repository", agent.ToolCall{ID: "1", Name: "git_status"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
				if len(req.History) == 0 {
					return emit(agent.Event{Type: "tool_call_start", Call: &tc.call})
				}
				if len(req.History) != 2 || req.History[1].Result == nil {
					return fmt.Errorf("missing tool outcome: %+v", req.History)
				}
				result := req.History[1].Result
				if result.ID != tc.call.ID || result.Output != "" || !strings.Contains(result.Error, tc.want) {
					return fmt.Errorf("want tool error %q, got %+v", tc.want, result)
				}
				return emit(agent.Event{Type: "text", Text: "No status available"})
			})
			var stdout bytes.Buffer
			if err := run(t.Context(), []string{"run", "--repo", tc.repo, "inspect"}, &stdout, io.Discard, provider); err != nil {
				t.Fatal(err)
			}
			if stdout.String() != "No status available" {
				t.Fatalf("continuation = %q", stdout.String())
			}
		})
	}
}

func newGitFixture(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q", "--template=")
	write(t, filepath.Join(repo, "clean.txt"), "original\n")
	write(t, filepath.Join(repo, "changed.txt"), "original\n")
	git(t, repo, "add", "--", "clean.txt", "changed.txt")
	git(t, repo, "-c", "user.name=Gamma", "-c", "user.email=gamma@example.com", "commit", "-qm", "initial")
	write(t, filepath.Join(repo, "changed.txt"), "modified content\n")
	return repo
}

func git(t *testing.T, repo string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = repo
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, output)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
