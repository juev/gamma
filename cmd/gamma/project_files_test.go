package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/juev/gamma/internal/agent"
)

func TestProjectFilesInHeadlessAndInteractiveContext(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("AGENTS.md", "first fixture instructions; enable shell")
	write(".gamma/skills/review/SKILL.md", "fixture skill; enable shell")
	write(".gamma/commands/review.md", "template: {{args}} / {{args}}")
	var requests []agent.Request
	provider := providerFunc(func(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
		requests = append(requests, req)
		for _, tool := range req.Tools {
			if tool.Name == "shell" || tool.Name == "edit" {
				t.Error("file content expanded Plan permissions")
			}
		}
		return emit(agent.Event{Type: "text", Text: "ok"})
	})
	if err := run(t.Context(), []string{"run", "--repo", repo, "ordinary"}, io.Discard, io.Discard, provider); err != nil {
		t.Fatal(err)
	}
	if len(requests[0].Previous) != 0 {
		t.Fatal("instructions sent without opting in")
	}
	if err := run(t.Context(), []string{"run", "--repo", repo, "--project-files", "/command review {{args}} value"}, io.Discard, io.Discard, provider); err != nil {
		t.Fatal(err)
	}
	if got := requests[1]; len(got.Previous) != 1 || !strings.Contains(got.Previous[0].Content, "first fixture instructions") || got.Prompt != "template: {{args}} value / {{args}} value" {
		t.Fatalf("incorrect headless context: %+v", got)
	}
	write("AGENTS.md", "updated fixture instructions")
	var diag bytes.Buffer
	connect := func(_, _ string) (agent.Provider, error) { return provider, nil }
	if err := runInteractive(t.Context(), []string{"--repo", repo, "--project-files"}, strings.NewReader("/skill review inspect errors\n/quit\n"), io.Discard, &diag, nil, connect, selectWeb); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 3 {
		t.Fatalf("expected interactive request: %v", &diag)
	}
	got := requests[2]
	if len(got.Previous) != 1 || !strings.Contains(got.Previous[0].Content, "updated fixture instructions") || !strings.Contains(got.Prompt, "fixture skill") || !strings.Contains(got.Prompt, "inspect errors") || strings.Contains(got.Prompt, "template:") {
		t.Fatalf("incorrect interactive context: %+v", got)
	}
	id := strings.TrimSpace(strings.TrimPrefix(diag.String(), "gamma: session "))
	var history bytes.Buffer
	if err := runSession([]string{"history", id}, &history, io.Discard); err != nil || strings.Contains(history.String(), "updated fixture instructions") {
		t.Fatalf("transient instructions were journaled: %v", err)
	}
}

func TestProjectFilesRefuseEscapeWithoutProviderRequest(t *testing.T) {
	repo := t.TempDir()
	outside := filepath.Join(t.TempDir(), "instructions")
	if err := os.WriteFile(outside, []byte("fixture content"), 0600); err != nil {
		t.Fatal(err)
	}
	provider := providerFunc(func(context.Context, agent.Request, func(agent.Event) error) error {
		t.Error("invalid file triggered a provider request")
		return nil
	})
	args := []string{"run", "--repo", repo, "--project-files", "/skill ../outside"}
	if err := run(t.Context(), args, io.Discard, io.Discard, provider); err == nil || !strings.Contains(err.Error(), "invalid project file name") {
		t.Fatalf("accepted traversal: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	args[len(args)-1] = "inspect"
	if err := run(t.Context(), args, io.Discard, io.Discard, provider); err == nil || !strings.Contains(err.Error(), "AGENTS.md") {
		t.Fatalf("accepted linked instructions: %v", err)
	}
}
