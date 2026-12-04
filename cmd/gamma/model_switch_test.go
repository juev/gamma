package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestResumeKeepsNamedEndpointWhenBuiltinClaimsItsName(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("X-Api-Key") != "" {
			t.Error("saved custom endpoint used built-in authentication or path")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chatChunk(w, `{"content":"custom response"}`, "stop")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	base := server.URL + "/v1"
	writeConnections(t, filepath.Join(config, "gamma", "connections.json"), map[string]any{
		"anthropic": map[string]string{"base_url": base, "model": "custom-model"},
	})
	branch, err := createSavedBranch(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer branch.writer.Close()
	// Gamma's Chat Completions releases allowed this name before Anthropic was built in.
	turn := savedTurn{Provider: "anthropic", Model: "custom-model", Mode: "plan", Recipient: fmt.Sprintf("chat:%x", sha256.Sum256([]byte(base+"/chat/completions")))}
	if _, err := branch.writer.Append("session_selection", turn); err != nil {
		t.Fatal(err)
	}
	if err := branch.writer.Close(); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"run", "--resume", branch.meta.ID, "Inspect"}, &out, io.Discard, nil); err != nil || out.String() != "custom response" {
		t.Fatalf("saved custom connection was not restored: %v", err)
	}
}

func TestInteractiveModelSwitchRequiresConsentBeforeNewRecipient(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	type request struct {
		Model    string
		Messages []struct{ Role, Content string }
		Tools    []struct{ Function struct{ Name string } }
	}
	fixture := func() (*httptest.Server, chan request) {
		seen := make(chan request, 8)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
				t.Error("bad fixture request")
				http.Error(w, "bad request", 400)
				return
			}
			select {
			case seen <- req:
			default:
				t.Error("too many requests")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			chatChunk(w, `{"content":"fixture answer"}`, "stop")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		t.Cleanup(server.Close)
		return server, seen
	}
	local, localSeen := fixture()
	cloud, cloudSeen := fixture()
	writeConnections(t, filepath.Join(config, "gamma", "connections.json"), map[string]any{
		"local": map[string]string{"base_url": local.URL, "model": "first-model"},
		"cloud": map[string]string{"base_url": cloud.URL, "model": "cloud-default"},
	})
	var out, diagnostics bytes.Buffer
	launch := func(args []string, input ...string) {
		t.Helper()
		out.Reset()
		diagnostics.Reset()
		if err := runInteractive(t.Context(), args, strings.NewReader(strings.Join(input, "\n")+"\n"), &out, &diagnostics, nil, selectProvider, selectWeb); err != nil {
			t.Fatal(err)
		}
	}
	launch([]string{"--provider", "local", "--repo", t.TempDir(), "--permission", "shell=deny"},
		"Initial prompt", "/build", "/model other-model", "Same endpoint", "/model cloud selected-model", "no", "After refusal", "/model cloud selected-model")
	if len(localSeen) != 3 || len(cloudSeen) != 0 {
		t.Fatalf("unexpected requests, including after declined or missing consent: local=%d cloud=%d", len(localSeen), len(cloudSeen))
	}
	for i, model := range []string{"first-model", "other-model", "other-model"} {
		got := <-localSeen
		if got.Model != model || got.Messages[len(got.Messages)-1].Content != []string{"Initial prompt", "Same endpoint", "After refusal"}[i] ||
			slices.ContainsFunc(got.Tools, func(tool struct{ Function struct{ Name string } }) bool { return tool.Function.Name == "shell" }) {
			t.Fatalf("turn %d: lost model, prompt, or shell denial", i)
		}
	}
	if strings.Count(out.String(), "Type yes") != 2 || !strings.Contains(out.String(), cloud.URL) || !strings.Contains(out.String(), "code and tool output") {
		t.Fatalf("wrong consent prompts: %s", &out)
	}
	id := strings.TrimSpace(strings.TrimPrefix(diagnostics.String(), "gamma: session "))
	launch([]string{"--resume", id, "--permission", "shell=deny"}, "/model cloud selected-model", "yes", "After consent", "/quit")
	if len(cloudSeen) != 1 || len(localSeen) != 0 || !strings.Contains(out.String(), "build> ") {
		t.Fatalf("wrong recipient or mode on approval: local=%d cloud=%d", len(localSeen), len(cloudSeen))
	}
	approved := <-cloudSeen
	if approved.Model != "selected-model" || approved.Messages[0].Content != "Initial prompt" ||
		approved.Messages[len(approved.Messages)-1].Content != "After consent" {
		t.Fatal("approved request did not carry branch history and selected model")
	}
	launch([]string{"--resume", id}, "/model local back-model", "/model cloud new-cloud-model", "With prior consent", "/quit")
	if strings.Contains(out.String(), "Type yes") || len(cloudSeen) != 1 || (<-cloudSeen).Model != "new-cloud-model" {
		t.Fatal("a previously approved recipient required consent again or was not used")
	}
	if err := run(t.Context(), []string{"run", "--resume", id, "Headless continuation"}, io.Discard, io.Discard, nil); err != nil ||
		len(cloudSeen) != 1 || (<-cloudSeen).Model != "new-cloud-model" {
		t.Fatalf("headless resume did not load the saved selection: %v", err)
	}
}
