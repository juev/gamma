package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/juev/gamma/internal/agent"
)

func TestM3PlanToBuild(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "")
	repo := newGitFixture(t)
	write(t, filepath.Join(repo, "clean.txt"), "reference marker\n")
	write(t, filepath.Join(repo, "answer.txt"), "draft\n")
	git(t, repo, "add", "--", "clean.txt")
	git(t, repo, "-c", "user.name=Gamma", "-c", "user.email=gamma@example.com", "commit", "-qm", "Add the reference marker")
	const page = "https://docs.example.test/reference"
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "" || r.Method != http.MethodGet {
			t.Errorf("web request requires no credentials: %s %s", r.Method, r.URL)
		}
		switch r.URL.Path {
		case "/search/":
			if r.URL.Query().Get("s") != "reference marker documentation" {
				t.Errorf("unexpected query %q", r.URL.RawQuery)
			}
			io.WriteString(w, `[{"url":"`+page+`","title":[{"value":"Reference"}]}]`)
		case "/reference":
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<main><h1>Reference</h1><p>The marker means accepted.</p></main>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	destination, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	selectFixtureWeb := func(name string) (agent.WebOptions, error) {
		if name != "default" {
			t.Fatalf("unexpected web selection %q", name)
		}
		return agent.WebOptions{Transport: fixtureWebTransport{destination}}, nil
	}
	const plan = "Plan: replace the draft with accepted."
	investigate := investigationProvider(t, page, plan)
	edit := actionProvider("edit", map[string]json.RawMessage{
		"path": json.RawMessage(`"answer.txt"`), "old_text": json.RawMessage(`"draft"`), "new_text": json.RawMessage(`"accepted"`),
	})
	connect := func(name, model string) (agent.Provider, error) {
		return providerFunc(func(ctx context.Context, req agent.Request, emit func(agent.Event) error) error {
			if req.Prompt == "Investigate the example" {
				return investigate.Stream(ctx, req, emit)
			}
			if !hasMessage(req.Previous, "assistant", plan) {
				t.Fatal("Build lost the agreed plan")
			}
			if !strings.HasPrefix(req.Prompt, "Apply the plan") {
				t.Fatalf("unexpected prompt %q", req.Prompt)
			}
			if req.Prompt == "Apply the plan again" && len(req.History) == 0 {
				if got, err := os.ReadFile(filepath.Join(repo, "answer.txt")); err != nil || string(got) != "draft\n" {
					t.Fatalf("declined edit changed the file: %q, %v", got, err)
				}
			}
			return edit.Stream(ctx, req, emit)
		}), nil
	}
	var transcript, diagnostics bytes.Buffer
	if err := runInteractive(t.Context(), []string{"--repo", repo}, strings.NewReader(
		"Investigate the example\n/build\nApply the plan\n\nApply the plan again\nyes\n/quit\n"),
		&transcript, &diagnostics, nil, connect, selectFixtureWeb); err != nil {
		t.Fatal(err)
	}
	output := transcript.String()
	for _, line := range []string{
		"plan>", "[search_text]", "[git_blame]", "[git_show]", "[web_search]", "[web_fetch]", plan,
		"shell is unavailable in plan mode", "build>", "approval declined", "-draft\n+accepted",
	} {
		if !strings.Contains(output, line) {
			t.Fatalf("missing %q in terminal transcript:\n%s", line, output)
		}
	}
	if requests.Load() != 2 {
		t.Fatalf("wanted search then fetch, got %d web requests", requests.Load())
	}
	if _, err := os.Stat(filepath.Join(repo, "plan-ran")); !os.IsNotExist(err) {
		t.Fatalf("Plan executed a command: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(repo, "answer.txt")); err != nil || string(got) != "accepted\n" {
		t.Fatalf("approved result = %q, err = %v", got, err)
	}

	id := announcedSession(t, diagnostics.String())
	transcript.Reset()
	diagnostics.Reset()
	if err := runInteractive(t.Context(), []string{"--resume", id}, strings.NewReader("/quit\n"),
		&transcript, &diagnostics, nil, connect, selectFixtureWeb); err != nil {
		t.Fatal(err)
	}
	if announcedSession(t, diagnostics.String()) != id || !strings.Contains(transcript.String(), plan) ||
		!strings.Contains(transcript.String(), "build>") {
		t.Fatalf("saved branch did not restore plan and Build mode:\n%s", &transcript)
	}
}

type fixtureWebTransport struct{ target *url.URL }

func (t fixtureWebTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "api.mwmbl.org" && req.URL.Host != "docs.example.test" {
		return nil, fmt.Errorf("unexpected web destination %s", req.URL.Host)
	}
	copy := req.Clone(req.Context())
	copy.URL.Scheme, copy.URL.Host = t.target.Scheme, t.target.Host
	return http.DefaultTransport.RoundTrip(copy)
}

func investigationProvider(t *testing.T, page, plan string) agent.Provider {
	t.Helper()
	tests := []struct{ name, args, expected string }{
		{"search_text", `{"query":"reference marker"}`, `"clean.txt":1:reference marker`},
		{"git_blame", `{"path":"clean.txt","start_line":1,"end_line":1}`, "summary Add the reference marker"},
		{"git_show", "", "+reference marker"},
		{"web_search", `{"query":"reference marker documentation"}`, page},
		{"web_fetch", "", "The marker means accepted."},
		{"shell", `{"command":"touch plan-ran"}`, "unavailable in plan mode"},
	}
	return providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
		n := len(req.History) / 2
		lastOutput := ""
		if n > 0 {
			last := req.History[len(req.History)-1].Result
			expected := tests[n-1]
			if last == nil {
				t.Fatalf("%s produced no result", expected.name)
			}
			lastOutput = last.Output
			if expected.name == "shell" {
				lastOutput = last.Error
			} else if last.Error != "" {
				t.Fatalf("%s failed: %s", expected.name, last.Error)
			}
			if !strings.Contains(lastOutput, expected.expected) {
				t.Fatalf("%s result missing %q:\n%s", expected.name, expected.expected, lastOutput)
			}
		}
		if n == len(tests) {
			return emit(agent.Event{Type: "text", Text: plan + "\n"})
		}
		step := tests[n]
		switch step.name {
		case "git_show":
			step.args = `{"revision":` + strconv.Quote(strings.Fields(lastOutput)[0]) + `}`
		case "web_fetch":
			var hit struct{ URL string }
			if err := json.Unmarshal([]byte(lastOutput), &hit); err != nil {
				t.Fatal(err)
			}
			step.args = `{"url":` + strconv.Quote(hit.URL) + `}`
		}
		var args map[string]json.RawMessage
		if err := json.Unmarshal([]byte(step.args), &args); err != nil {
			t.Fatal(err)
		}
		return emit(agent.Event{Type: "tool_call_start", Call: &agent.ToolCall{ID: strconv.Itoa(n), Name: step.name, Args: args}})
	})
}

func hasMessage(messages []agent.Message, role, content string) bool {
	for _, msg := range messages {
		if msg.Role == role && strings.TrimSpace(msg.Content) == content {
			return true
		}
	}
	return false
}
