package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/juev/gamma/internal/agent"
)

func TestAutomaticCompactionAfterModelSwitch(t *testing.T) {
	for _, failSummary := range []bool{false, true} {
		t.Run(fmt.Sprint(failSummary), func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			config := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", config)
			const smallWindow = 12288
			older := "old-unique-marker " + strings.Repeat("x", 3700)
			recent := "recent-marker " + strings.Repeat("y", 3700)
			var seen = make(chan string, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				var input struct {
					Model    string
					Messages []agent.Message
					Tools    []json.RawMessage
				}
				if err != nil || json.Unmarshal(data, &input) != nil || len(input.Messages) == 0 {
					t.Error("invalid fixture request")
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				last := input.Messages[len(input.Messages)-1].Content
				answer := "fixture answer"
				if input.Model == "small" {
					if len(data)+3072 > smallWindow {
						t.Error("request exceeded the selected window")
					}
					if strings.HasPrefix(last, "Summarize") {
						seen <- "summary"
						if !hasMessage(input.Messages, "user", older) || hasMessage(input.Messages, "user", recent) || len(input.Tools) != 0 {
							t.Error("summary selected the wrong context or advertised tools")
						}
						if failSummary {
							http.Error(w, "summary unavailable", http.StatusServiceUnavailable)
							return
						}
						answer = "condensed older conversation"
					} else {
						seen <- "continuation"
						if !hasMessage(input.Messages, "user", recent) || hasMessage(input.Messages, "user", older) || !strings.Contains(input.Messages[0].Content, "condensed older") {
							t.Error("continuation did not use the summary and recent turn")
						}
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				chatChunk(w, fmt.Sprintf(`{"content":%q}`, answer), "stop")
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			writeConnections(t, filepath.Join(config, "gamma", "connections.json"), map[string]any{
				"local": map[string]any{"model": "large", "base_url": server.URL, "context_windows": map[string]int{"large": 65536, "small": smallWindow}},
			})
			var output, diag bytes.Buffer
			if err := runInteractive(t.Context(), []string{"--provider", "local"}, strings.NewReader(older+"\n"+recent+"\n/model small\nnext\n/quit\n"), &output, &diag, nil, selectProvider, selectWeb); err != nil {
				t.Fatal(err)
			}
			want := 2
			if failSummary {
				want = 1
			}
			if len(seen) != want || <-seen != "summary" || (!failSummary && <-seen != "continuation") {
				t.Fatalf("wrong sequence of model requests; remaining=%d, diagnostics=%q", len(seen), diag.String())
			}
			lines := strings.Split(diag.String(), "\n")
			id := strings.TrimPrefix(lines[0], "gamma: session ")
			var history bytes.Buffer
			if err := runSession([]string{"history", id}, &history, io.Discard); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(history.String(), older) || !strings.Contains(history.String(), recent) ||
				strings.Contains(history.String(), `"kind":"context_compaction"`) == failSummary || strings.Contains(history.String(), `"prompt":"next"`) == failSummary {
				t.Fatal("unexpected history after automatic compaction")
			}
		})
	}
}

func TestCompactionPreservesJournalAndFollowsFork(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newGitFixture(t)
	var seen []agent.Request
	connect := func(_, _ string) (agent.Provider, error) {
		return providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
			seen = append(seen, req)
			if req.Prompt == "recent question" && len(req.History) == 0 {
				return emit(agent.Event{Type: "tool_call_start", Call: &agent.ToolCall{ID: "status-fixture", Name: "git_status"}})
			}
			text := "answer to " + req.Prompt
			if strings.HasPrefix(req.Prompt, "Summarize") {
				if len(req.Tools) != 0 || !hasMessage(req.Previous, "user", "older question") || hasMessage(req.Previous, "user", "recent question") {
					t.Error("summary contains the wrong history or offered tools")
				}
				text = "short account of the older turn"
			}
			return emit(agent.Event{Type: "text", Text: text})
		}), nil
	}
	var output, diag bytes.Buffer
	if err := runInteractive(t.Context(), []string{"--repo", repo}, strings.NewReader("older question\nrecent question\n/quit\n"), &output, &diag, nil, connect, selectWeb); err != nil {
		t.Fatal(err)
	}
	id := strings.TrimSpace(strings.TrimPrefix(diag.String(), "gamma: session "))
	var sibling, siblingBefore, siblingAfter bytes.Buffer
	if err := runSession([]string{"fork", id}, &sibling, io.Discard); err != nil {
		t.Fatal(err)
	}
	siblingArgs := []string{"history", "--branch", strings.TrimSpace(sibling.String()), id}
	if err := runSession(siblingArgs, &siblingBefore, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runInteractive(t.Context(), []string{"--resume", id}, strings.NewReader("/compact\n/quit\n"), io.Discard, io.Discard, nil, connect, selectWeb); err != nil {
		t.Fatal(err)
	}
	if err := runSession(siblingArgs, &siblingAfter, io.Discard); err != nil || !bytes.Equal(siblingBefore.Bytes(), siblingAfter.Bytes()) {
		t.Fatalf("earlier sibling changed after compaction: %v", err)
	}
	var fork, history bytes.Buffer
	if err := runSession([]string{"fork", id}, &fork, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runSession([]string{"history", id}, &history, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(history.String(), "older question") || !strings.Contains(history.String(), `"kind":"context_compaction"`) {
		t.Fatal("source journal or compaction checkpoint is missing")
	}
	for _, branch := range []string{"", strings.TrimSpace(fork.String())} {
		args := []string{"--resume", id}
		if branch != "" {
			args = append(args, "--branch", branch)
		}
		if err := runInteractive(t.Context(), args, strings.NewReader("next question\n/quit\n"), io.Discard, io.Discard, nil, connect, selectWeb); err != nil {
			t.Fatal(err)
		}
		req := seen[len(seen)-1]
		if !hasMessage(req.Previous, "user", "recent question") || len(req.Previous) < 3 ||
			!strings.Contains(req.Previous[0].Content, "short account of the older turn") || hasMessage(req.Previous, "user", "older question") {
			t.Fatal("restored model context did not use the summary and retain the recent turn")
		}
		paired := false
		for _, m := range req.Previous {
			if strings.Contains(m.Content, `"call":{"id":"status-fixture","name":"git_status"`) &&
				strings.Contains(m.Content, `"result":{"id":"status-fixture","output":" M changed.txt\n"`) {
				paired = true
			}
		}
		if !paired {
			t.Fatal("the recent tool call and result did not survive together")
		}
	}
}
