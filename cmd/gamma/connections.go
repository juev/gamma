package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/juev/gamma/internal/agent"
	"github.com/juev/gamma/internal/chat"
)

type connection struct {
	BaseURL        string         `json:"base_url"`
	Model          string         `json:"model"`
	KeyEnv         string         `json:"key_env,omitempty"`
	TextOnly       bool           `json:"text_only,omitempty"`
	ContextWindows map[string]int `json:"context_windows,omitempty"`
}

var connectionName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
var connectionKeyEnv = regexp.MustCompile(`^GAMMA_KEY_[A-Z][A-Z0-9_]*$`)

func connectSelection(current *savedTurn, existing bool, builtin providerFactory, diagnostics io.Writer) (agent.Provider, string, error) {
	if current.Provider == "openrouter" && (!existing || !strings.HasPrefix(current.Recipient, "chat:")) {
		return connectOpenRouter(current, existing)
	}
	if !existing || current.Recipient == "" {
		switch current.Provider {
		case "echo", "git-demo", "openai", "deepseek", "anthropic":
			p, err := builtin(current.Provider, current.Model)
			current.window = builtinContextWindow(current.Provider, current.Model)
			return p, builtinDestination(current.Provider), err
		}
	}
	conf, err := loadConnection(current.Provider)
	if err != nil {
		return nil, "", err
	}
	endpoint, err := chatEndpoint(conf.BaseURL)
	if err != nil {
		return nil, "", err
	}
	recipient := fmt.Sprintf("chat:%x", sha256.Sum256([]byte(endpoint)))
	if existing && current.Recipient != recipient {
		return nil, "", errors.New("saved connection recipient changed; restore the original connection or start a new session")
	}
	model := current.Model
	if model == "" {
		model = conf.Model
	}
	if strings.TrimSpace(model) == "" {
		return nil, "", errors.New("connection requires a model")
	}
	var key string
	if conf.KeyEnv != "" {
		if !connectionKeyEnv.MatchString(conf.KeyEnv) {
			return nil, "", errors.New("connection key_env must name a GAMMA_KEY_ environment variable")
		}
		key = strings.TrimSpace(os.Getenv(conf.KeyEnv))
		if key == "" {
			return nil, "", fmt.Errorf("connection requires %s", conf.KeyEnv)
		}
	}
	if conf.TextOnly {
		if _, err := fmt.Fprintln(diagnostics, "gamma: selected connection supports text only; tool calling is disabled"); err != nil {
			return nil, "", err
		}
	}
	current.Model, current.Recipient, current.window = model, recipient, conf.ContextWindows[model]
	if current.window != 0 && current.window < 8192 {
		return nil, "", errors.New("model context window must be at least 8192 or omitted")
	}
	return chat.New(endpoint, model, key, conf.TextOnly), endpoint, nil
}

func builtinContextWindow(provider, model string) int {
	if provider == "deepseek" && (model == "deepseek-flash" || model == "deepseek-v4-pro") {
		return 1000000
	}
	if provider == "openai" && (model == "gpt-6.2-astra" || model == "gpt-5.4") {
		return 922000 // Use the documented Astra input limit as a ceiling for both.
	}
	return 0
}

func builtinDestination(name string) string {
	switch name {
	case "openai":
		return "https://api.openai.com"
	case "deepseek":
		return "https://api.deepseek.com"
	case "anthropic":
		return "https://api.anthropic.com"
	default:
		return ""
	}
}

func loadConnection(name string) (connection, error) {
	if !connectionName.MatchString(name) {
		return connection{}, errors.New("invalid connection name")
	}
	dir, err := userConfigDir()
	if err != nil {
		return connection{}, err
	}
	path := filepath.Join(dir, "gamma", "connections.json")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return connection{}, fmt.Errorf("unknown provider %q", name)
	}
	if err != nil || !info.Mode().IsRegular() {
		return connection{}, errors.New("connections.json must be a readable regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return connection{}, errors.New("could not open connections.json")
	}
	defer f.Close()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return connection{}, errors.New("could not read connections.json within 64 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var connections map[string]connection
	if decoder.Decode(&connections) != nil || decoder.Decode(new(any)) != io.EOF {
		return connection{}, errors.New("invalid connections.json")
	}
	conf, ok := connections[name]
	if !ok {
		return connection{}, fmt.Errorf("unknown provider %q", name)
	}
	return conf, nil
}

func userConfigDir() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		var err error
		dir, err = os.UserConfigDir()
		if err != nil {
			return "", errors.New("could not locate user configuration")
		}
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("user configuration directory must be absolute")
	}
	return dir, nil
}

func chatEndpoint(base string) (string, error) {
	u, err := url.Parse(base)
	if err == nil && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && !u.ForceQuery && !strings.Contains(base, "#") {
		host := u.Hostname()
		ip := net.ParseIP(host)
		if u.Scheme == "https" || (u.Scheme == "http" && ip != nil && ip.IsLoopback()) {
			return strings.TrimRight(u.String(), "/") + "/chat/completions", nil
		}
	}
	return "", errors.New("Chat Completions base_url requires HTTPS or an HTTP loopback IP, with no credentials, query, or fragment")
}
