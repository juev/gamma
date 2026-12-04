package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const routerFixtureKey = "synthetic-router-key"

// The URL printed by the real command is the browser fixture's only input.
type routerBrowser func(string)

func (f routerBrowser) Write(b []byte) (int, error) {
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "https://openrouter.ai/auth?") {
			f(line)
		}
	}
	return len(b), nil
}

func TestOpenRouterSignInRejectsWrongStateAndPreservesKey(t *testing.T) {
	for _, status := range []int{0, http.StatusForbidden, http.StatusOK, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			if err := saveRouterKey(routerFixtureKey); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var requests atomic.Int32
			useProviderFixture(t, "https://openrouter.ai/api/v1/auth/keys", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				if status == 0 {
					t.Error("a rejected callback triggered an exchange")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "https://openrouter.ai/api/v1/auth/keys")
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":"synthetic-internal-secret"}`)
			}))
			client := &http.Client{Transport: &http.Transport{}}
			defer client.CloseIdleConnections()
			browser := routerBrowser(func(link string) {
				u, err := url.Parse(link)
				if err != nil {
					t.Error("invalid sign-in link")
					return
				}
				callback := u.Query().Get("callback_url")
				check := func(state string, want int) {
					q := url.Values{"state": {state}, "code": {"synthetic-authorization-code"}}
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, callback+"?"+q.Encode(), nil)
					if err != nil {
						t.Error("invalid callback URL")
						return
					}
					resp, err := client.Do(req)
					if err != nil {
						t.Error("callback did not respond")
						return
					}
					_ = resp.Body.Close()
					if resp.StatusCode != want {
						t.Errorf("callback status %d, want %d", resp.StatusCode, want)
					}
				}
				check("wrong-state", http.StatusBadRequest)
				if status == 0 {
					cancel()
				} else {
					check(u.Query().Get("state"), http.StatusOK)
				}
			})
			err := run(ctx, []string{"auth", "openrouter"}, browser, io.Discard, nil)
			want, count := fmt.Sprintf("HTTP %d", status), int32(1)
			if status == 0 {
				want, count = "context canceled", 0
			} else if status == http.StatusOK {
				want = "invalid sign-in exchange reply"
			}
			if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "synthetic-internal-secret") || requests.Load() != count {
				t.Fatalf("expected %q and %d exchanges; got %d exchanges", want, count, requests.Load())
			}
			if key, err := loadRouterKey(); err != nil || key != routerFixtureKey {
				t.Fatal("previous credential changed after unsuccessful exchange")
			}
		})
	}
}

func TestOpenRouterRefusesInsecureCredentialFiles(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("OPENROUTER_API_KEY", "synthetic-unrelated-key")
	path := filepath.Join(config, "gamma", "credentials", "openrouter")
	if err := saveRouterKey(routerFixtureKey); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRouterKey(); err == nil || !strings.Contains(err.Error(), "private owner-only") {
		t.Fatal("read a credential with public file permissions")
	}
	target := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(target, []byte(routerFixtureKey), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRouterKey(); err == nil || !strings.Contains(err.Error(), "private owner-only") {
		t.Fatal("followed a credential symlink")
	}
}

func TestOpenRouterSignInAndSavedTurn(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("OPENROUTER_API_KEY", "synthetic-unrelated-key")
	const code = "synthetic-authorization-code"
	var advertised string
	t.Run("exchange", func(t *testing.T) {
		useProviderFixture(t, "https://openrouter.ai/api/v1/auth/keys", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var data map[string]string
			if r.Method != http.MethodPost || r.Header.Get("Authorization") != "" || json.NewDecoder(r.Body).Decode(&data) != nil {
				t.Error("unexpected exchange request")
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			challenge := sha256.Sum256([]byte(data["code_verifier"]))
			if data["code"] != code || data["code_challenge_method"] != "S256" || len(data["code_verifier"]) < 43 ||
				base64.RawURLEncoding.EncodeToString(challenge[:]) != advertised {
				t.Error("code exchange did not match the browser's PKCE challenge")
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"key": routerFixtureKey})
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		browser := routerBrowser(func(link string) {
			u, err := url.Parse(link)
			if err != nil {
				t.Error("invalid authorization URL")
				return
			}
			params := u.Query()
			advertised = params.Get("code_challenge")
			if params.Get("state") == "" || advertised == "" || params.Get("code_challenge_method") != "S256" || params.Has("code_verifier") {
				t.Error("invalid authorization URL parameters")
				return
			}
			callback, err := url.Parse(params.Get("callback_url"))
			if err != nil || callback.Scheme != "http" || callback.Hostname() != "127.0.0.1" {
				t.Error("invalid loopback callback")
				return
			}
			callback.RawQuery = url.Values{"code": {code}, "state": {params.Get("state")}}.Encode()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, callback.String(), nil)
			if err != nil {
				t.Error(err)
				return
			}
			resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
			if err != nil {
				t.Error("callback request failed")
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusOK || bytes.Contains(body, []byte(code)) {
				t.Error("callback did not accept the code safely")
			}
		})
		if err := run(ctx, []string{"auth", "openrouter"}, browser, io.Discard, nil); err != nil {
			t.Fatalf("OpenRouter sign-in failed: %v", err)
		}
	})
	t.Run("stored connection", func(t *testing.T) {
		repo := newGitFixture(t)
		var requests atomic.Int32
		useProviderFixture(t, "https://openrouter.ai/api/v1/chat/completions", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+routerFixtureKey {
				t.Error("did not use the saved key for OpenRouter")
			}
			var input struct {
				Model    string
				Messages []struct{ Role, Content string }
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.Model != "fixture/model" || len(input.Messages) == 0 {
				t.Error("invalid Chat Completions request")
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			switch requests.Add(1) {
			case 1:
				chatChunk(w, `{"content":"Checking…"}`, "")
				chatChunk(w, `{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"git_status","arguments":"{}"}}]}`, "tool_calls")
			case 2:
				last := input.Messages[len(input.Messages)-1]
				if last.Role != "tool" || last.Content != " M changed.txt\n" {
					t.Error("missing Git result")
				}
				chatChunk(w, `{"content":"Found changed.txt"}`, "stop")
			case 3:
				if !strings.Contains(input.Messages[0].Content, "Inspect") {
					t.Error("missing restored prompt")
				}
				chatChunk(w, `{"content":"Resumed"}`, "stop")
			case 4:
				http.Error(w, routerFixtureKey, http.StatusUnauthorized)
				return
			default:
				t.Error("retried or fell back")
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		var out, diag bytes.Buffer
		if err := run(t.Context(), []string{"run", "--save", "--provider", "openrouter", "--model", "fixture/model", "--repo", repo, "Inspect"}, &out, &diag, nil); err != nil || out.String() != "Checking…Found changed.txt" {
			t.Fatalf("new turn failed: %v", err)
		}
		id := strings.TrimSpace(strings.TrimPrefix(diag.String(), "gamma: session "))
		resume := []string{"run", "--resume", id, "Continue"}
		out.Reset()
		if err := run(t.Context(), resume, &out, io.Discard, nil); err != nil || out.String() != "Resumed" {
			t.Fatalf("resume failed: %v", err)
		}
		out.Reset()
		if err := run(t.Context(), resume, &out, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "HTTP 401") || strings.Contains(err.Error(), routerFixtureKey) || out.Len() != 0 || requests.Load() != 4 {
			t.Fatal("revoked key did not fail safely")
		}
		if err := runSession([]string{"history", id}, &out, io.Discard); err != nil || bytes.Contains(out.Bytes(), []byte(routerFixtureKey)) || bytes.Contains(out.Bytes(), []byte(code)) {
			t.Fatal("journal unavailable or leaked credentials")
		}
		path := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "gamma", "credentials", "openrouter")
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("credential file is absent or not private")
		}
		if err := os.WriteFile(path, []byte("replacement-synthetic-key"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := run(t.Context(), resume, io.Discard, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "recipient changed") || requests.Load() != 4 {
			t.Fatal("replacement credential received existing history")
		}
	})
}
