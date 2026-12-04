package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeConnections(t *testing.T, path string, config any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestNamedChatConnectionStreamsAndResumes(t *testing.T) {
	for _, key := range []string{"", "synthetic-chat-key"} {
		name := "unkeyed"
		if key != "" {
			name = "keyed"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("OPENAI_API_KEY", "synthetic-openai-key")
			t.Setenv("DEEPSEEK_API_KEY", "synthetic-deepseek-key")
			t.Setenv("GAMMA_KEY_LOCAL", key)
			config := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", config)
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			repo := newGitFixture(t)
			seen := make(chan struct{})
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wantAuth := ""
				if key != "" {
					wantAuth = "Bearer " + key
				}
				if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != wantAuth {
					t.Error("wrong method, path, or credential")
					http.Error(w, "not allowed", 401)
					return
				}
				var req struct {
					Model  string
					Stream bool
					Tools  []struct {
						Type     string `json:"type"`
						Function struct {
							Name       string                     `json:"name"`
							Parameters map[string]json.RawMessage `json:"parameters"`
						} `json:"function"`
					}
					Messages []struct {
						Role, Content string
						ToolCallID    string            `json:"tool_call_id"`
						ToolCalls     []json.RawMessage `json:"tool_calls"`
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "fixture-chat-model" || !req.Stream || len(req.Messages) == 0 {
					t.Error("invalid Chat Completions request")
					http.Error(w, "bad request", 400)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				switch calls.Add(1) {
				case 1:
					if len(req.Tools) == 0 || len(req.Messages) != 1 || req.Messages[0].Content != "What changed?" {
						t.Error("expected tool definitions and initial user prompt")
					}
					for _, tool := range req.Tools {
						if tool.Type != "function" || tool.Function.Name == "" || string(tool.Function.Parameters["type"]) != `"object"` {
							t.Error("invalid Chat Completions tool schema")
						}
					}
					chatChunk(w, `{"content":"Checking..."}`, "")
					w.(http.Flusher).Flush()
					select {
					case <-seen:
					case <-r.Context().Done():
						return
					}
					chatChunk(w, `{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"git_status","arguments":"{"}}]}`, "")
					chatChunk(w, `{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]}`, "")
					chatChunk(w, `{}`, "tool_calls")
				case 2:
					last := req.Messages[len(req.Messages)-1]
					if len(req.Messages) != 3 || req.Messages[1].Role != "assistant" || len(req.Messages[1].ToolCalls) != 1 ||
						last.Role != "tool" || last.ToolCallID != "call_1" || last.Content != " M changed.txt\n" {
						t.Error("continuation did not carry the assistant tool call and real Git result")
					}
					chatChunk(w, `{"content":"Found changed.txt"}`, "")
					chatChunk(w, `{}`, "stop")
				case 3:
					if req.Messages[len(req.Messages)-1].Content != "Follow up" || req.Messages[0].Content != "What changed?" {
						t.Error("resume did not carry the saved branch")
					}
					chatChunk(w, `{"content":"Resumed"}`, "stop")
				default:
					t.Error("unexpected request")
				}
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			path := filepath.Join(config, "gamma", "connections.json")
			entry := map[string]string{"base_url": server.URL + "/v1", "model": "fixture-chat-model"}
			if key != "" {
				entry["key_env"] = "GAMMA_KEY_LOCAL"
			}
			writeConnections(t, path, map[string]any{"local": entry})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			reader, writer := io.Pipe()
			defer reader.Close()
			var diag bytes.Buffer
			go func() {
				_ = writer.CloseWithError(run(ctx, []string{"run", "--save", "--repo", repo, "--provider", "local", "What changed?"}, writer, &diag, nil))
			}()
			first := make([]byte, len("Checking..."))
			if _, err := io.ReadFull(reader, first); err != nil || string(first) != "Checking..." {
				t.Fatalf("first chunk = %q, err = %v", first, err)
			}
			close(seen)
			if rest, err := io.ReadAll(reader); err != nil || string(rest) != "Found changed.txt" {
				t.Fatalf("continuation = %q, err = %v", rest, err)
			}
			id := strings.TrimSpace(strings.TrimPrefix(diag.String(), "gamma: session "))
			var out bytes.Buffer
			diag.Reset()
			if err := runInteractive(ctx, []string{"--resume", id}, strings.NewReader("Follow up\n/quit\n"), &out, &diag, nil, selectProvider, selectWeb); err != nil || !strings.Contains(out.String(), "Resumed") || calls.Load() != 3 {
				t.Fatalf("resume failed: err=%v output=%q diagnostics=%q requests=%d", err, &out, &diag, calls.Load())
			}
			var history bytes.Buffer
			if err := runSession([]string{"history", id}, &history, io.Discard); err != nil || !strings.Contains(history.String(), `"model":"fixture-chat-model"`) || strings.Contains(history.String(), "synthetic-") {
				t.Fatalf("saved history does not preserve the model or exposed a key: %v", err)
			}
			entry["base_url"] = server.URL + "/other"
			writeConnections(t, path, map[string]any{"local": entry})
			if err := run(ctx, []string{"run", "--resume", id, "Do not send"}, io.Discard, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "recipient changed") || calls.Load() != 3 {
				t.Fatalf("changed recipient sent history or wasn't reported: err=%v requests=%d", err, calls.Load())
			}
		})
	}
}

func TestNamedChatTextOnlyDoesNotAdvertiseTools(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req["tools"] != nil {
			t.Error("text-only connection advertised tools")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chatChunk(w, `{"content":"Just text"}`, "stop")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	writeConnections(t, filepath.Join(config, "gamma", "connections.json"), map[string]any{
		"local": map[string]any{"base_url": server.URL, "model": "fixture", "text_only": true},
	})
	var out, diag bytes.Buffer
	if err := run(t.Context(), []string{"run", "--provider", "local", "Say something"}, &out, &diag, nil); err != nil ||
		out.String() != "Just text" || !strings.Contains(diag.String(), "tool calling is disabled") {
		t.Fatalf("text-only turn: err=%v output=%q diagnostics=%q", err, &out, &diag)
	}
}

func TestNamedChatCancellationStopsStreamBeforeTool(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	started, ended := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) != 1 {
			t.Error("unexpected second request")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chatChunk(w, `{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"git_status","arguments":"{}"}}]}`, "tool_calls")
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
		close(ended)
	}))
	defer server.Close()
	writeConnections(t, filepath.Join(config, "gamma", "connections.json"), map[string]any{
		"local": map[string]any{"base_url": server.URL, "model": "fixture"},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result := make(chan error, 1)
	var out bytes.Buffer
	go func() {
		result <- run(ctx, []string{"run", "--json", "--provider", "local", "Inspect"}, &out, io.Discard, nil)
	}()
	select {
	case <-started:
		cancel()
	case <-ctx.Done():
		t.Fatal("request did not start")
	}
	select {
	case err := <-result:
		if err != context.Canceled || out.Len() != 0 || calls.Load() != 1 {
			t.Fatalf("cancelled turn: err=%v output=%q requests=%d", err, &out, calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled turn did not stop")
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled request did not disconnect")
	}
}

func TestNamedChatCredentialRefusalAndNoRedirect(t *testing.T) {
	const key = "synthetic-isolated-key"
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("OPENAI_API_KEY", "synthetic-openai-key")
	t.Setenv("GAMMA_KEY_TEST", "")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("unexpected request or authentication")
		}
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusTemporaryRedirect)
		fmt.Fprint(w, key)
	}))
	defer server.Close()
	writeConnections(t, filepath.Join(config, "gamma", "connections.json"), map[string]any{
		"local": map[string]any{"base_url": server.URL, "model": "fixture", "key_env": "GAMMA_KEY_TEST"},
	})
	args := []string{"run", "--provider", "local", "Inspect"}
	if err := run(t.Context(), args, io.Discard, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "requires GAMMA_KEY_TEST") || calls.Load() != 0 {
		t.Fatalf("expected missing key refusal before HTTP; err=%v requests=%d", err, calls.Load())
	}
	t.Setenv("GAMMA_KEY_TEST", key)
	var out, diag bytes.Buffer
	if err := run(t.Context(), args, &out, &diag, nil); err == nil || !strings.Contains(err.Error(), "HTTP 307") || calls.Load() != 1 || strings.Contains(fmt.Sprint(err, &out, &diag), key) {
		t.Fatalf("expected a single sanitized HTTP error; requests=%d", calls.Load())
	}
}

func chatChunk(w io.Writer, delta, finish string) {
	kind := "null"
	if finish != "" {
		kind = fmt.Sprintf("%q", finish)
	}
	fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%s}]}\n\n", delta, kind)
}
