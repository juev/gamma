package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestHostedWebSearchIsExplicitAndChecksBundledPermissions(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "synthetic-openai-key")
	for _, tc := range []struct {
		name, model, permission string
		optIn, hosted, deepseek bool
	}{
		{"off by default", "gpt-6.2-astra", "", false, false, false},
		{"unsupported model", "fixture-model", "", true, false, false},
		{"other Responses connection", "gpt-6.2-astra", "", true, false, true},
		{"ask before opening page", "gpt-6.2-astra", "web_fetch=ask", true, false, false},
		{"deny opening page", "gpt-6.2-astra", "web_fetch=deny", true, false, false},
		{"ask before searching", "gpt-6.2-astra", "web_search=ask", true, false, false},
		{"deny searching", "gpt-6.2-astra", "web_search=deny", true, false, false},
		{"allowed", "gpt-6.2-astra", "", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider, endpoint := "openai", "https://api.openai.com/v1/responses"
			if tc.deepseek {
				t.Setenv("DEEPSEEK_API_KEY", "synthetic-deepseek-key")
				provider, endpoint = "deepseek", "https://api.deepseek.com/responses"
			}
			useProviderFixture(t, endpoint, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Tools []struct{ Type, Name string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error("invalid request")
					http.Error(w, "bad request", 400)
					return
				}
				hosted := false
				for _, tool := range req.Tools {
					if tool.Type == "web_search" {
						hosted = true
					}
				}
				if hosted != tc.hosted {
					t.Errorf("hosted search advertised: got %v, want %v", hosted, tc.hosted)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				out := `{"type":"message","content":[{"type":"output_text","text":"Answer"}]}`
				if tc.hosted {
					out = `{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","queries":["synthetic"]}},` +
						`{"type":"web_search_call","id":"ws_2","status":"completed","action":{"type":"open_page","url":"https://example.com/research"}},` +
						`{"type":"web_search_call","id":"ws_3","status":"completed","action":{"type":"find_in_page"}},` +
						`{"type":"message","content":[{"type":"output_text","text":"Answer","annotations":[{"type":"url_citation","url":"https://example.com/citation"}]}]}`
				}
				sse(w, "response.output_text.delta", `{"type":"response.output_text.delta","delta":"Answer"}`)
				sse(w, "response.completed", `{"type":"response.completed","response":{"status":"completed","output":[`+out+`]}}`)
			}))
			args := []string{"run", "--json", "--provider", provider, "--model", tc.model}
			if tc.optIn {
				args = append(args, "--hosted-web-search")
			}
			if tc.permission != "" {
				args = append(args, "--permission", tc.permission)
			}
			var out bytes.Buffer
			if err := run(t.Context(), append(args, "Inspect"), &out, io.Discard, nil); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), `"type":"hosted_web_search"`) != tc.hosted || strings.Contains(out.String(), `"type":"tool_call_start"`) {
				t.Fatalf("wrong hosted events: %s", &out)
			}
			if tc.hosted {
				for _, value := range []string{`"open_page"`, `"find_in_page"`, "https://example.com/research", "https://example.com/citation"} {
					if !strings.Contains(out.String(), value) {
						t.Errorf("missing hosted activity/source %q", value)
					}
				}
				t.Setenv("XDG_STATE_HOME", t.TempDir())
				out.Reset()
				var diag bytes.Buffer
				if err := runInteractive(t.Context(), args[2:], strings.NewReader("Inspect\n/quit\n"), &out, &diag, nil, selectProvider, selectWeb); err != nil ||
					!strings.Contains(out.String(), "[OpenAI hosted web: open_page]") || !strings.Contains(out.String(), "https://example.com/citation") {
					t.Fatalf("interactive hosted events not displayed: %v; %s", err, &diag)
				}
				id := strings.TrimSpace(strings.TrimPrefix(diag.String(), "gamma: session "))
				out.Reset()
				if err := runSession([]string{"history", id}, &out, io.Discard); err != nil || !strings.Contains(out.String(), `"kind":"hosted_web_search"`) {
					t.Fatalf("missing hosted activity in saved history: %v", err)
				}
			}
		})
	}
}
