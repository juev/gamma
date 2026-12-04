package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/juev/gamma/internal/agent"
)

func TestPlanTracesAProjectLineWithoutRunningGitHelpers(t *testing.T) {
	repo := newGitFixture(t)
	write(t, filepath.Join(repo, "clean.txt"), "first line\ntrace this line\n")
	write(t, filepath.Join(repo, ".gitattributes"), "*.txt diff=fixture\n")
	git(t, repo, "add", "--", "clean.txt", ".gitattributes")
	git(t, repo, "-c", "user.name=Gamma", "-c", "user.email=gamma@example.com", "commit", "-qm", "Explain the fixture")
	write(t, filepath.Join(repo, "changed.txt"), "staged change\n")
	git(t, repo, "add", "--", "changed.txt")
	write(t, filepath.Join(repo, "changed.txt"), "worktree change\n")
	helper := filepath.Join(repo, ".git", "helper")
	write(t, helper, "#!/bin/sh\n: > .git/helper-ran\n")
	if err := os.Chmod(helper, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "config", "diff.fixture.textconv", helper)
	git(t, repo, "config", "diff.external", helper)
	git(t, repo, "config", "core.fsmonitor", helper)
	git(t, repo, "config", "core.pager", helper)
	index := filepath.Join(repo, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	var commit string
	steps := []struct {
		name, args, expected string
	}{
		{"find_files", `{"query":"clean.txt"}`, `"clean.txt"`},
		{"search_text", `{"query":"trace this line"}`, `"clean.txt":2:trace this line`},
		{"read_file", `{"path":"clean.txt","start_line":2,"end_line":2}`, `2:trace this line`},
		{"git_blame", `{"path":"clean.txt","start_line":2,"end_line":2}`, "summary Explain the fixture"},
		{"git_show", "", "+trace this line"},
		{"git_log", `{"path":"clean.txt","limit":1}`, "Explain the fixture"},
		{"git_diff", `{"path":"changed.txt"}`, "+worktree change"},
		{"git_diff", `{"path":"changed.txt","staged":true}`, "+staged change"},
	}
	step := 0
	provider := providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
		if step > 0 {
			last := req.History[len(req.History)-1].Result
			want := steps[step-1]
			if last == nil || last.Error != "" || !strings.Contains(last.Output, want.expected) {
				t.Fatalf("%s: expected %q, got %+v", want.name, want.expected, last)
			}
			if want.name == "git_blame" {
				commit = strings.Fields(last.Output)[0]
			}
			if want.name == "git_show" && !strings.Contains(last.Output, "commit "+commit) {
				t.Fatalf("show did not inspect blamed commit %q: %s", commit, last.Output)
			}
		}
		if step == len(steps) {
			return nil
		}
		next := steps[step]
		if next.name == "git_show" {
			next.args = `{"revision":"` + commit + `"}`
		}
		step++
		var args map[string]json.RawMessage
		if err := json.Unmarshal([]byte(next.args), &args); err != nil {
			t.Fatal(err)
		}
		return emit(agent.Event{Type: "tool_call_start", Call: &agent.ToolCall{ID: strconv.Itoa(step), Name: next.name, Args: args}})
	})
	if err := run(t.Context(), []string{"run", "--repo", repo, "Trace line"}, io.Discard, io.Discard, provider); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := os.Stat(index)
	if err != nil || string(before) != string(after) || !stamp.ModTime().Equal(updated.ModTime()) {
		t.Fatalf("inspection changed the index: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "helper-ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a Git helper ran: %v", err)
	}
}

func TestPlanRejectsInvalidInputs(t *testing.T) {
	repo := newGitFixture(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")
	write(t, outside, "outside the workspace")
	if err := os.Symlink(outside, filepath.Join(repo, "outside.txt")); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ tool, args, refusal string }{
		{"read_file", `{"path":"outside.txt"}`, "outside"},
		{"read_file", `{"path":"../outside.txt"}`, "relative"},
		{"read_file", `{"path":"clean.txt","start_line":-1}`, "invalid start_line"},
		{"find_files", `{"query":"txt","limit":101}`, "limit"},
		{"git_log", `{"flags":["-p"]}`, "unknown field"},
		{"git_show", `{"revision":"--help"}`, "invalid commit revision"},
		{"git_blame", `{"path":"clean.txt","start_line":8,"end_line":1}`, "line range"},
		{"shell", `{}`, "unavailable in plan mode"},
		{"edit", `{}`, "unavailable in plan mode"},
	}
	for _, tc := range tests {
		t.Run(tc.tool+tc.refusal, func(t *testing.T) {
			var args map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.args), &args); err != nil {
				t.Fatal(err)
			}
			provider := providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
				if len(req.History) == 0 {
					return emit(agent.Event{Type: "tool_call_start", Call: &agent.ToolCall{ID: "one", Name: tc.tool, Args: args}})
				}
				got := req.History[len(req.History)-1].Result
				if got == nil || !strings.Contains(got.Error, tc.refusal) || got.Output != "" {
					t.Fatalf("want refusal containing %q, got %+v", tc.refusal, got)
				}
				return nil
			})
			if err := run(t.Context(), []string{"run", "--repo", repo, "Inspect"}, io.Discard, io.Discard, provider); err != nil {
				t.Fatal(err)
			}
		})
	}
}
