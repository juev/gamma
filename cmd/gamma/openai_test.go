package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/juev/gamma/internal/openai"
)

func TestOpenAIStreamsAndReturnsGitResult(t *testing.T) {
	repo := newGitFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	seen := make(chan struct{})
	calls := make(chan []json.RawMessage, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected method, path, or authentication")
			http.Error(w, "bad request", 400)
			return
		}
		var req struct {
			Model  string
			Input  []json.RawMessage
			Stream bool
			Store  *bool
			Tools  []struct {
				Name, Type string
				Strict     bool
			}
			Include []string
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "fixture-model" || !req.Stream || req.Store == nil || *req.Store || !reflect.DeepEqual(req.Include, []string{"reasoning.encrypted_content"}) {
			t.Errorf("unexpected request: %+v (%v)", req, err)
			http.Error(w, "bad request", 400)
			return
		}
		names := make(map[string]bool)
		for _, tool := range req.Tools {
			names[tool.Name] = true
			if tool.Type != "function" || !tool.Strict {
				t.Errorf("unexpected tool definition: %+v", tool)
			}
		}
		for _, name := range []string{"git_status", "read_file", "find_files", "search_text", "git_diff", "git_log", "git_show", "git_blame"} {
			if !names[name] {
				t.Errorf("Plan request missing tool %q", name)
			}
		}
		if names["shell"] {
			t.Error("Plan advertised shell")
		}
		calls <- req.Input
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		if len(req.Input) == 1 {
			sse(w, "response.output_text.delta", `{"type":"response.output_text.delta","delta":"Checking...\n"}`)
			w.(http.Flusher).Flush()
			select {
			case <-seen:
			case <-r.Context().Done():
				return
			}
			sse(w, "response.completed", `{"type":"response.completed","response":{"status":"completed","output":[`+assistantItem+`,`+reasoningItem+`,`+callItem+`]}}`)
			return
		}
		sse(w, "response.output_text.delta", `{"type":"response.output_text.delta","delta":"Found changed.txt\n"}`)
		sse(w, "response.completed", `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Found changed.txt\n"}]}]}}`)
	}))
	defer server.Close()
	provider := openai.New(server.URL+"/v1/responses", "fixture-model", "")
	go func() {
		_ = writer.CloseWithError(run(ctx, []string{"run", "--repo", repo, "What changed?"}, writer, io.Discard, provider))
	}()
	first := make([]byte, len("Checking...\n"))
	if _, err := io.ReadFull(reader, first); err != nil || string(first) != "Checking...\n" {
		t.Fatalf("first chunk = %q, err = %v", first, err)
	}
	close(seen)
	rest, err := io.ReadAll(reader)
	if err != nil || string(rest) != "Found changed.txt\n" {
		t.Fatalf("continuation = %q, err = %v", rest, err)
	}
	if len(calls) != 2 {
		t.Fatalf("requests = %d", len(calls))
	}
	initial := <-calls
	if len(initial) != 1 || string(initial[0]) != `{"role":"user","content":"What changed?"}` {
		t.Fatalf("initial input = %s", initial)
	}
	want := []string{string(initial[0]), assistantItem, reasoningItem, callItem, `{"type":"function_call_output","call_id":"call_1","output":" M changed.txt\n"}`}
	if got := <-calls; len(got) != len(want) {
		t.Fatalf("continuation input = %s", got)
	} else {
		for i, v := range got {
			if string(v) != want[i] {
				t.Errorf("input item %d = %s, want %s", i, v, want[i])
			}
		}
	}
}

const assistantItem = `{"type":"message","id":"msg_1","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Checking...\n"}]}`
const reasoningItem = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque-fixture"}`
const callItem = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"git_status","arguments":"{}"}`

func TestRunOpenAIRequiresExplicitModelAndKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	for _, tc := range []struct{ model, want string }{{"", "requires --model"}, {"fixture-model", "requires OPENAI_API_KEY"}} {
		args := []string{"run", "--provider", "openai", "--model", tc.model, "inspect"}
		if err := run(t.Context(), args, io.Discard, io.Discard, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("want %q, got %v", tc.want, err)
		}
	}
}

func TestDeepSeekRequiresItsOwnModelConnectionCredential(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "synthetic-openai-key")
	t.Setenv("DEEPSEEK_API_KEY", "")
	if _, err := selectProvider("deepseek", "fixture-model"); err == nil || err.Error() != "deepseek requires DEEPSEEK_API_KEY" {
		t.Fatalf("expected DeepSeek credential refusal, got %v", err)
	}
	t.Setenv("DEEPSEEK_API_KEY", "synthetic-deepseek-key")
	t.Setenv("OPENAI_API_KEY", "")
	if _, err := selectProvider("deepseek", ""); err == nil || err.Error() != "deepseek requires --model" {
		t.Fatalf("expected missing model refusal, got %v", err)
	}
	if _, err := selectProvider("deepseek", "fixture-model"); err != nil {
		t.Fatal(err)
	}
	if _, err := selectProvider("openai", "fixture-model"); err == nil || err.Error() != "openai requires OPENAI_API_KEY" {
		t.Fatalf("expected OpenAI credential refusal, got %v", err)
	}
}

func sse(w io.Writer, event, data string) {
	_, _ = fmt.Fprintf(w, "event: %s\r\ndata: %s\r\n\r\n", event, data)
}

func TestOpenAIErrorsDoNotExposeCredentials(t *testing.T) {
	const secret = "synthetic-key-must-not-escape"
	for _, tc := range []struct {
		name, want  string
		status      int
		event, data string
	}{
		{"http", "HTTP 401", 401, "", secret},
		{"stream error", "stream error", 200, "error", `{"type":"error","message":"` + secret + `"}`},
		{"failed", "response failed", 200, "response.failed", `{"type":"response.failed","response":{"error":{"message":"` + secret + `"}}}`},
		{"incomplete", "response incomplete", 200, "response.incomplete", `{"type":"response.incomplete","response":{"incomplete_details":{"reason":"` + secret + `"}}}`},
		{"malformed", "invalid stream event", 200, "response.output_text.delta", secret},
		{"truncated", "before response.completed", 200, "response.output_text.delta", `{"type":"response.output_text.delta","delta":"partial\n"}`},
		{"uncommitted call", "before response.completed", 200, "response.output_item.done", `{"type":"response.output_item.done","item":` + callItem + `}`},
		{"incomplete call", "invalid function call", 200, "response.completed", `{"type":"response.completed","response":{"status":"completed","output":[` + strings.Replace(callItem, `"arguments"`, `"status":"incomplete","arguments"`, 1) + `]}}`},
		{"duplicate call", "invalid function call", 200, "response.completed", `{"type":"response.completed","response":{"status":"completed","output":[` + callItem + `,` + callItem + `]}}`},
		{"wrong content type", "expected text/event-stream", 200, "", secret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+secret {
					t.Error("missing fixture credential")
				}
				if tc.event != "" {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				w.WriteHeader(tc.status)
				if tc.event == "" {
					_, _ = io.WriteString(w, tc.data)
				} else {
					sse(w, tc.event, tc.data)
				}
			}))
			defer server.Close()
			var stdout, stderr bytes.Buffer
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := run(ctx, []string{"run", "--json", "--repo", t.TempDir(), "inspect"}, &stdout, &stderr, openai.New(server.URL, "fixture-model", secret))
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(fmt.Sprint(err, &stdout, &stderr), secret) || strings.Contains(stdout.String(), `"type":"tool_call_start"`) {
				t.Fatalf("wanted sanitized %q; got %v, stdout = %q, stderr = %q", tc.want, err, stdout.String(), stderr.String())
			}
		})
	}
}
