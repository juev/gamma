package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
)

type webTransport func(*http.Request) (*http.Response, error)

func (fn webTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestWebSearchFindsAndFetchesDocumentationWithoutKey(t *testing.T) {
	const page = "https://docs.example.test/reference"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected authenticated or non-GET public request: %s %s", r.Method, r.URL)
		}
		switch r.URL.Path {
		case "/search/":
			if r.URL.Query().Get("s") != "language reference" {
				t.Errorf("unexpected search query %q", r.URL.RawQuery)
			}
			io.WriteString(w, `[{"url":"`+page+`","title":[{"value":"Language "},{"value":"Reference"}]}]`)
		case "/reference":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<h1>Language &amp; Syntax</h1><script>hidden</script><pre>if x {
  example()
}</pre>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := server.Client()
	client.Transport = webTransport(func(req *http.Request) (*http.Response, error) {
		copy := req.Clone(req.Context())
		copy.URL.Scheme, copy.URL.Host = target.Scheme, target.Host
		return http.DefaultTransport.RoundTrip(copy)
	})
	backend := webBackend{client: client, searchURL: server.URL + "/search/"}
	hits, err := backend.search(t.Context(), "", searchQuery{Query: "language reference"})
	if err != nil {
		t.Fatal(err)
	}
	var hit searchHit
	if err := json.Unmarshal([]byte(hits), &hit); err != nil || hit.URL != page || hit.Title != "Language Reference" {
		t.Fatalf("search result %q: %v", hits, err)
	}
	text, err := backend.fetch(t.Context(), "", fetchQuery{URL: hit.URL})
	if err != nil || !strings.Contains(text, "Language & Syntax") || !strings.Contains(text, "\n  example()") || strings.Contains(text, "hidden") {
		t.Fatalf("fetched %q: %v", text, err)
	}
}

func TestDeepSeekWebRequestsAreBoundToApprovalAndDoNotFallBack(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Errorf("unexpected DeepSeek fixture request: %s %s", r.Method, r.URL)
		}
		raw, err := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/search":
			if err != nil || string(raw) != `{"query":"language reference","count":10}` {
				t.Errorf("search body %q, err %v", raw, err)
			}
			io.WriteString(w, `{"results":[{"url":"https://docs.example.test","title":"Language Reference","snippet":"An excerpt"}]}`)
		case "/fetch":
			if err != nil || string(raw) != `{"url":"https://docs.example.test"}` {
				t.Errorf("fetch body %q, err %v", raw, err)
			}
			io.WriteString(w, `{"title":"Reference","content":"# Official documentation"}`)
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	backend := webBackend{client: server.Client(), searchURL: server.URL + "/search", fetchURL: server.URL + "/fetch", key: "fixture-key"}
	for _, name := range []string{"web_search", "web_fetch"} {
		for _, answer := range []string{"yes", "no", "no channel"} {
			t.Run(name+"/"+answer, func(t *testing.T) {
				before := requests.Load()
				endpoint, args, expected := backend.searchURL, `{"query":"language reference"}`, "An excerpt"
				if name == "web_fetch" {
					endpoint, args, expected = backend.fetchURL, `{"url":"https://docs.example.test"}`, "Official documentation"
				}
				opts := Options{Permissions: map[string]Permission{name: Ask}}
				if answer != "no channel" {
					opts.Approve = func(_ context.Context, action Action) (bool, error) {
						if requests.Load() != before || action.Arguments != args || action.Destination != endpoint {
							t.Fatalf("approval action %+v; requests before approval: %d", action, requests.Load()-before)
						}
						return answer == "yes", nil
					}
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(args), &fields); err != nil {
					t.Fatal(err)
				}
				provider := testProvider(func(_ context.Context, req Request, emit func(Event) error) error {
					if len(req.History) == 0 {
						return emit(Event{Type: "tool_call_start", Call: &ToolCall{ID: "one", Name: name, Args: fields}})
					}
					result := req.History[1].Result
					if answer == "yes" {
						if result.Error != "" || !strings.Contains(result.Output, expected) || requests.Load()-before != 1 {
							t.Fatalf("unexpected result %+v; requests: %d", result, requests.Load()-before)
						}
					} else if result.Error == "" || requests.Load() != before {
						t.Fatalf("request should not run: %+v; requests: %d", result, requests.Load()-before)
					}
					return nil
				})
				if err := run(t.Context(), opts, backend.tools(), Request{}, provider, func(Event) error { return nil }); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
	backend.searchURL = server.URL + "/unavailable"
	before := requests.Load()
	if got, err := backend.search(t.Context(), "", searchQuery{Query: "language reference"}); err == nil ||
		!strings.Contains(err.Error(), "503") || got != "" || requests.Load()-before != 1 {
		t.Fatalf("service error should end the lookup, got %q, %v, %d requests", got, err, requests.Load()-before)
	}
}

func TestWebFetchRefusesNonPublicAddresses(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", "169.254.169.254", "10.0.0.1", "100.64.0.1", "::1", "::ffff:192.168.1.1", "fc00::1"} {
		if publicIP(netip.MustParseAddr(addr)) {
			t.Errorf("allowed non-public IP %s", addr)
		}
	}
	for _, raw := range []string{"file:///etc/hosts", "http://127.0.0.1", "http://user:pass@example.com", "https://example.com:1234"} {
		if _, err := pageURL(raw); err == nil {
			t.Errorf("accepted URL %q", raw)
		}
	}
	if conn, err := dialPublicWeb(t.Context(), "tcp", "localhost:80"); err == nil {
		conn.Close()
		t.Fatal("dialed localhost")
	}
}

func TestLiveWebWithoutKey(t *testing.T) {
	if os.Getenv("GAMMA_LIVE_WEB") != "1" {
		t.Skip("set GAMMA_LIVE_WEB=1 to check current public search results")
	}
	backend := webBackend{client: publicWebClient, searchURL: mwmblSearchURL}
	hits, err := backend.search(t.Context(), "", searchQuery{Query: "Python Language Reference"})
	if err != nil {
		t.Fatal(err)
	}
	var official string
	for line := range strings.Lines(hits) {
		var hit searchHit
		if json.Unmarshal([]byte(line), &hit) == nil && strings.HasPrefix(hit.URL, "https://docs.python.org/") && strings.Contains(hit.URL, "/reference") {
			official = hit.URL
			break
		}
	}
	if official == "" {
		t.Fatalf("no official documentation in search results: %s", hits)
	}
	text, err := backend.fetch(t.Context(), "", fetchQuery{URL: official})
	if err != nil || !strings.Contains(text, "Language Reference") {
		t.Fatalf("could not read official documentation at %s: %v", official, err)
	}
	t.Logf("found and read %s", official)
}
