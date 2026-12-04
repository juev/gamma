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
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type providerFixtureTransport struct {
	endpoint string
	local    *url.URL
	next     http.RoundTripper
}

func (f providerFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != f.endpoint {
		return nil, fmt.Errorf("unexpected provider destination")
	}
	local := *f.local
	local.Path = req.URL.Path
	copy := req.Clone(req.Context())
	copy.URL, copy.Host = &local, local.Host
	return f.next.RoundTrip(copy)
}

func useMessagesFixture(t *testing.T, h http.Handler) {
	t.Helper()
	useProviderFixture(t, "https://api.anthropic.com/v1/messages", h)
}

func useProviderFixture(t *testing.T, endpoint string, h http.Handler) {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	original := http.DefaultTransport
	http.DefaultTransport = providerFixtureTransport{endpoint, u, original}
	t.Cleanup(func() { http.DefaultTransport = original })
}

const messagesKey = "synthetic-claude-key"

func TestAnthropicRefusalsAndCancellation(t *testing.T) {
	for _, mode := range []string{"missing key", "http error", "stream error", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("OPENAI_API_KEY", "synthetic-unrelated-key")
			t.Setenv("ANTHROPIC_API_KEY", messagesKey)
			if mode == "missing key" {
				t.Setenv("ANTHROPIC_API_KEY", "")
			}
			var calls atomic.Int32
			started, ended := make(chan struct{}), make(chan struct{})
			useMessagesFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 || r.Header.Get("X-Api-Key") != messagesKey {
					t.Error("unexpected request or credential")
					return
				}
				switch mode {
				case "http error":
					http.Error(w, messagesKey, 401)
				case "stream error":
					w.Header().Set("Content-Type", "text/event-stream")
					sse(w, "error", `{"type":"error","error":{"message":"`+messagesKey+`"}}`)
				case "cancel":
					w.Header().Set("Content-Type", "text/event-stream")
					sse(w, "message_start", `{"type":"message_start","message":{"role":"assistant","content":[]}}`)
					w.(http.Flusher).Flush()
					close(started)
					<-r.Context().Done()
					close(ended)
				}
			}))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var out, diag bytes.Buffer
			result := make(chan error, 1)
			go func() {
				result <- run(ctx, []string{"run", "--json", "--provider", "anthropic", "--model", "claude-fixture", "Inspect"}, &out, &diag, nil)
			}()
			if mode == "cancel" {
				select {
				case <-started:
					cancel()
				case <-ctx.Done():
					t.Fatal("request did not start")
				}
				select {
				case <-ended:
				case <-time.After(5 * time.Second):
					t.Fatal("request was not cancelled")
				}
			}
			var err error
			select {
			case err = <-result:
			case <-time.After(5 * time.Second):
				t.Fatal("turn did not exit")
			}
			want := map[string]string{"missing key": "requires ANTHROPIC_API_KEY", "http error": "HTTP 401", "stream error": "stream error", "cancel": "context canceled"}[mode]
			var expectedCalls int32 = 1
			if mode == "missing key" {
				expectedCalls = 0
			}
			if err == nil || !strings.Contains(err.Error(), want) || (mode == "cancel" && err != context.Canceled) ||
				calls.Load() != expectedCalls || strings.Contains(fmt.Sprint(err, &out, &diag), messagesKey) || out.Len() != 0 {
				t.Fatalf("expected sanitized %q; requests=%d", want, calls.Load())
			}
		})
	}
}

func TestAnthropicMessagesContinuesFromRealGitResult(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", messagesKey)
	t.Setenv("OPENAI_API_KEY", "synthetic-unrelated-key")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newGitFixture(t)
	var calls atomic.Int32
	textSeen := make(chan struct{})
	useMessagesFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != messagesKey ||
			r.Header.Get("Anthropic-Version") != "2023-06-01" || r.Header.Get("Authorization") != "" {
			t.Error("incorrect Anthropic endpoint, authentication or API version")
			http.Error(w, "bad request", 400)
			return
		}
		var req struct {
			Model     string
			Stream    bool
			MaxTokens int `json:"max_tokens"`
			Messages  []struct {
				Role    string
				Content []map[string]json.RawMessage
			}
			Tools []struct {
				Name   string
				Schema map[string]json.RawMessage `json:"input_schema"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "claude-fixture" || !req.Stream || req.MaxTokens <= 0 || len(req.Tools) == 0 {
			t.Error("invalid Messages request")
			http.Error(w, "bad request", 400)
			return
		}
		for _, tool := range req.Tools {
			if tool.Name == "" || string(tool.Schema["type"]) != `"object"` {
				t.Error("expected native tool schemas")
			}
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		sse(w, "message_start", `{"type":"message_start","message":{"role":"assistant","content":[]}}`)
		sse(w, "content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
		switch calls.Add(1) {
		case 1:
			if len(req.Messages) != 1 || req.Messages[0].Role != "user" {
				t.Error("missing initial prompt")
			}
			sse(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Checking..."}}`)
			w.(http.Flusher).Flush()
			select {
			case <-textSeen:
			case <-r.Context().Done():
				return
			}
			sse(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
			sse(w, "content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_a","name":"git_status","input":{}}}`)
			sse(w, "content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{"}}`)
			sse(w, "content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"}"}}`)
			sse(w, "content_block_stop", `{"type":"content_block_stop","index":1}`)
			sse(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`)
		case 2:
			if len(req.Messages) != 3 || req.Messages[1].Role != "assistant" || len(req.Messages[1].Content) != 2 ||
				string(req.Messages[1].Content[1]["id"]) != `"toolu_a"` || req.Messages[2].Role != "user" || len(req.Messages[2].Content) != 1 {
				t.Error("missing assistant tool use or user tool result")
			} else {
				result := req.Messages[2].Content[0]
				if string(result["type"]) != `"tool_result"` || string(result["tool_use_id"]) != `"toolu_a"` ||
					string(result["content"]) != `" M changed.txt\n"` {
					t.Error("unexpected Git result in continuation")
				}
			}
			sse(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Found changed.txt"}}`)
			sse(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
			sse(w, "message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`)
		default:
			t.Error("unexpected third request")
		}
		sse(w, "message_stop", `{"type":"message_stop"}`)
	}))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	var diag bytes.Buffer
	go func() {
		_ = writer.CloseWithError(run(ctx, []string{"run", "--save", "--repo", repo, "--provider", "anthropic", "--model", "claude-fixture", "Inspect"}, writer, &diag, nil))
	}()
	first := make([]byte, len("Checking..."))
	if _, err := io.ReadFull(reader, first); err != nil || string(first) != "Checking..." {
		t.Fatalf("initial streaming failed: %v", err)
	}
	close(textSeen)
	if rest, err := io.ReadAll(reader); err != nil || string(rest) != "Found changed.txt" || calls.Load() != 2 {
		t.Fatalf("continuation failed: output=%q err=%v requests=%d", rest, err, calls.Load())
	}
	id := strings.TrimSpace(strings.TrimPrefix(diag.String(), "gamma: session "))
	var history bytes.Buffer
	if err := runSession([]string{"history", id}, &history, io.Discard); err != nil || strings.Contains(history.String(), messagesKey) {
		t.Fatalf("journal read failed or leaked the credential: %v", err)
	}
}
