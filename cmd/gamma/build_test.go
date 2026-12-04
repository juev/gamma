package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/juev/gamma/internal/agent"
)

func actionProvider(name string, args map[string]json.RawMessage) agent.Provider {
	return providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
		if len(req.History) == 0 {
			return emit(agent.Event{Type: "tool_call_start", Call: &agent.ToolCall{ID: "one", Name: name, Args: args}})
		}
		return emit(agent.Event{Type: "text", Text: "Turn complete\n"})
	})
}

func TestBuildCommandPermissionsAcrossClients(t *testing.T) {
	const command = `printf approved > result.txt`
	provider := actionProvider("shell", map[string]json.RawMessage{"command": json.RawMessage(`"` + command + `"`)})
	connect := func(name, model string) (agent.Provider, error) { return provider, nil }
	tests := []struct {
		name        string
		mode        string
		rule        string
		interactive bool
		answer      string
		wantRun     bool
	}{
		{name: "headless plan overrides allow", mode: "plan", rule: "allow"},
		{name: "headless allow", mode: "build", rule: "allow", wantRun: true},
		{name: "headless deny", mode: "build", rule: "deny"},
		{name: "headless default ask", mode: "build"},
		{name: "TUI plan overrides allow", mode: "plan", rule: "allow", interactive: true},
		{name: "TUI allow", mode: "build", rule: "allow", interactive: true, wantRun: true},
		{name: "TUI deny", mode: "build", rule: "deny", interactive: true},
		{name: "TUI ask approved", mode: "build", interactive: true, answer: "yes\n", wantRun: true},
		{name: "TUI ask declined", mode: "build", interactive: true, answer: "\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			dir := t.TempDir()
			args := []string{"--repo", dir}
			if tc.rule != "" {
				args = append(args, "--permission", "shell="+tc.rule)
			}
			var out, diagnostics bytes.Buffer
			if tc.interactive {
				input := "Run it\n" + tc.answer + "/quit\n"
				if tc.mode == "build" {
					input = "/build\n" + input
				}
				if err := runInteractive(t.Context(), args, strings.NewReader(input), &out, &diagnostics, nil, connect, selectWeb); err != nil {
					t.Fatal(err)
				}
				previewed := strings.Contains(out.String(), "/bin/sh -c \""+command+"\"")
				if previewed != (tc.answer != "") || previewed && !strings.Contains(out.String(), "Working directory: ") {
					t.Fatalf("unexpected approval UI: %q", &out)
				}
			} else {
				args = append([]string{"run", "--mode", tc.mode}, args...)
				if err := run(t.Context(), append(args, "Run it"), &out, &diagnostics, provider); err != nil {
					t.Fatal(err)
				}
				if !tc.wantRun && !strings.Contains(diagnostics.String(), "gamma: shell: ") {
					t.Fatalf("tool refusal not visible in headless mode: %q", &diagnostics)
				}
			}
			marker, err := os.ReadFile(filepath.Join(dir, "result.txt"))
			if tc.wantRun && (err != nil || string(marker) != "approved") || !tc.wantRun && !os.IsNotExist(err) {
				t.Fatalf("command marker %q, err %v, want execution: %v", marker, err, tc.wantRun)
			}
		})
	}
}

type observingWriter struct {
	io.Writer
	observe func(string)
}

func (w observingWriter) Write(p []byte) (int, error) {
	w.observe(string(p))
	return w.Writer.Write(p)
}

func TestInteractiveEditShowsExactDiffAndRejectsAnOutdatedApproval(t *testing.T) {
	provider := actionProvider("edit", map[string]json.RawMessage{
		"path": json.RawMessage(`"answer.txt"`), "old_text": json.RawMessage(`"two"`), "new_text": json.RawMessage(`"three"`),
	})
	connect := func(name, model string) (agent.Provider, error) { return provider, nil }
	tests := []struct {
		name, decision, expected string
		changeWhileWaiting       bool
	}{
		{name: "declined", expected: "one\ntwo\n"},
		{name: "approved", decision: "yes", expected: "one\nthree\n"},
		{name: "stale", decision: "yes", expected: "new contents\n", changeWhileWaiting: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			dir := t.TempDir()
			path := filepath.Join(dir, "answer.txt")
			write(t, path, "one\ntwo\n")
			var out, diagnostics bytes.Buffer
			input := strings.NewReader("/build\nReplace the value\n" + tc.decision + "\n/quit\n")
			writer := observingWriter{Writer: &out, observe: func(p string) {
				if tc.changeWhileWaiting && strings.Contains(p, "Type yes to approve") {
					write(t, path, "new contents\n")
				}
			}}
			if err := runInteractive(t.Context(), []string{"--repo", dir}, input, writer, &diagnostics, nil, connect, selectWeb); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "--- a/answer.txt\n+++ b/answer.txt\n@@ -2,1 +2,1 @@\n-two\n+three\n") {
				t.Fatalf("missing exact preview: %q", &out)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != tc.expected {
				t.Fatalf("file %q, err %v; want %q", got, err, tc.expected)
			}
			history, err := openSavedBranch(announcedSession(t, diagnostics.String()), "")
			if err != nil {
				t.Fatal(err)
			}
			defer history.writer.Close()
			if tc.changeWhileWaiting && !strings.Contains(history.previous[len(history.previous)-2].Content, "file changed") {
				t.Fatalf("stale edit error missing from history: %+v", history.previous)
			}
		})
	}
}
