package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/juev/gamma/internal/agent"
	"github.com/juev/gamma/internal/chat"
)

const routerOrigin = "https://openrouter.ai"
const routerCredential = "openrouter"

func signInOpenRouter(ctx context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return errors.New("OpenRouter: could not start loopback sign-in listener")
	}
	defer listener.Close()
	verifier := base64.RawURLEncoding.EncodeToString(randBytes())
	challenge := sha256.Sum256([]byte(verifier))
	state := rand.Text()
	callback := "http://" + listener.Addr().String() + "/callback"
	codes := make(chan string, 1)
	done := make(chan struct{})
	defer close(done)
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet || r.Host != listener.Addr().String() || r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		code := q.Get("code")
		if err != nil || len(q["state"]) != 1 || len(q["code"]) != 1 ||
			subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 || !validRouterSecret(code) {
			http.Error(w, "Invalid authorization callback", http.StatusBadRequest)
			return
		}
		select {
		case <-done:
		case codes <- code:
			_, _ = io.WriteString(w, "Authorization received. Return to Gamma for the result.\n")
			return
		default:
		}
		http.Error(w, "Authorization already received", http.StatusConflict)
	})
	serverError := make(chan error, 1)
	go func() { serverError <- server.Serve(listener) }()
	defer server.Close()
	params := url.Values{
		"callback_url": {callback}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"}, "state": {state}, "key_label": {"Gamma"},
	}
	if _, err := fmt.Fprintf(out, "Open this link in a browser on this machine. Press Ctrl+C to cancel.\n%s/auth?%s\n", routerOrigin, params.Encode()); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-serverError:
		return errors.New("OpenRouter: sign-in listener stopped")
	case code := <-codes:
		key, err := exchangeRouterCode(ctx, code, verifier)
		if err != nil {
			return err
		}
		if err := saveRouterKey(key); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(out, "OpenRouter sign-in saved.")
	return err
}

func randBytes() []byte {
	var b [32]byte
	_, _ = rand.Read(b[:]) // Go 1.25 panics if the system RNG fails.
	return b[:]
}

func exchangeRouterCode(ctx context.Context, code, verifier string) (string, error) {
	data, err := json.Marshal(map[string]string{"code": code, "code_verifier": verifier, "code_challenge_method": "S256"})
	if err != nil {
		return "", errors.New("OpenRouter: could not encode sign-in exchange")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, routerOrigin+"/api/v1/auth/keys", bytes.NewReader(data))
	if err != nil {
		return "", errors.New("OpenRouter: could not build sign-in exchange")
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("OpenRouter: sign-in exchange failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("OpenRouter: sign-in exchange returned HTTP %d", resp.StatusCode)
	}
	const limit = 32 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var result struct{ Key string }
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil || !validRouterSecret(result.Key) {
		return "", errors.New("OpenRouter: invalid sign-in exchange reply")
	}
	return result.Key, ctx.Err()
}

func validRouterSecret(s string) bool {
	return s != "" && len(s) <= 4096 && strings.IndexFunc(s, func(r rune) bool { return r < '!' || r > '~' }) == -1
}

func privateOwner(info os.FileInfo, mode os.FileMode) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm() == mode
}

func routerCredentialDir(create bool) (*os.Root, error) {
	config, err := userConfigDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(config, "gamma", "credentials")
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, errors.New("OpenRouter: could not create credential directory")
		}
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("OpenRouter: run gamma auth openrouter first")
	}
	invalid := errors.New("OpenRouter: credential directory must be owned by you with mode 0700")
	if err != nil || !info.IsDir() || !privateOwner(info, 0700) {
		return nil, invalid
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, invalid
	}
	actual, err := root.Stat(".")
	if err != nil || !os.SameFile(info, actual) || !privateOwner(actual, 0700) {
		_ = root.Close()
		return nil, invalid
	}
	return root, nil
}

func saveRouterKey(key string) error {
	root, err := routerCredentialDir(true)
	if err != nil {
		return err
	}
	defer root.Close()
	name := ".openrouter-" + rand.Text()
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	failure := errors.New("OpenRouter: could not save credential")
	if err != nil {
		return failure
	}
	defer func() { _ = root.Remove(name) }()
	_, writeErr := io.WriteString(f, key)
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil || root.Rename(name, routerCredential) != nil {
		return failure
	}
	return nil
}

func loadRouterKey() (string, error) {
	root, err := routerCredentialDir(false)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Lstat(routerCredential)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("OpenRouter: run gamma auth openrouter first")
	}
	invalid := errors.New("OpenRouter: credential must be a private owner-only regular file")
	if err != nil || !info.Mode().IsRegular() || !privateOwner(info, 0600) {
		return "", invalid
	}
	f, err := root.OpenFile(routerCredential, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", invalid
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) || !privateOwner(actual, 0600) || actual.Sys().(*syscall.Stat_t).Nlink != 1 {
		return "", invalid
	}
	data, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || !validRouterSecret(string(data)) {
		return "", errors.New("OpenRouter: invalid saved credential; sign in again")
	}
	return string(data), nil
}

func connectOpenRouter(current *savedTurn, existing bool) (agent.Provider, string, error) {
	if strings.TrimSpace(current.Model) == "" {
		return nil, "", errors.New("openrouter requires --model")
	}
	key, err := loadRouterKey()
	if err != nil {
		return nil, "", err
	}
	// OpenRouter returns a key, not a stable account identity. Never reuse consent after replacement.
	recipient := fmt.Sprintf("openrouter:%x", sha256.Sum256([]byte(key)))
	if existing && current.Recipient != recipient {
		return nil, "", errors.New("saved OpenRouter recipient changed; select the connection again with /model from another connection, or start a new session")
	}
	current.Recipient = recipient
	return chat.New(routerOrigin+"/api/v1/chat/completions", current.Model, key, false), routerOrigin, nil
}
