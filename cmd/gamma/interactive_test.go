package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/juev/gamma/internal/agent"
)

func TestInteractiveSwitchesModeInTheSameBranch(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := newGitFixture(t)
	var out, stderr bytes.Buffer
	connections := 0
	connect := func(name, model string) (agent.Provider, error) {
		connections++
		return providerFunc(func(ctx context.Context, req agent.Request, emit func(agent.Event) error) error {
			if req.Prompt == "Review the plan" && (len(req.Previous) == 0 || req.Previous[0].Content != "Inspect") {
				t.Fatalf("Build lost the Plan dialogue: %+v", req.Previous)
			}
			return (gitDemoProvider{}).Stream(ctx, req, emit)
		}), nil
	}
	if err := runInteractive(t.Context(), []string{"--repo", repo}, strings.NewReader("Inspect\n/build\nReview the plan\n/quit\n"),
		&out, &stderr, nil, connect, selectWeb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "plan>") || !strings.Contains(out.String(), "build>") ||
		strings.Count(out.String(), "[git_status]") != 2 || connections != 2 {
		t.Fatalf("unexpected dialogue or extra execution: %q, connections %d", &out, connections)
	}
	id := announcedSession(t, stderr.String())
	out.Reset()
	stderr.Reset()
	if err := runInteractive(t.Context(), []string{"--resume", id}, strings.NewReader("/plan\n/quit\n"),
		&out, &stderr, nil, connect, selectWeb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "user: Inspect") || !strings.Contains(out.String(), "user: Review the plan") ||
		!strings.Contains(out.String(), "build> plan>") || announcedSession(t, stderr.String()) != id {
		t.Fatalf("mode or dialogue did not survive reopen: %q, %q", &out, &stderr)
	}
	saved, err := openSavedBranch(id, "")
	if err != nil {
		t.Fatal(err)
	}
	defer saved.writer.Close()
	if saved.last.Mode != agent.Plan || saved.previous[0].Content != "Inspect" {
		t.Fatalf("mode changed without a prompt was not saved: %+v", saved.last)
	}
}

func TestInteractiveResumesHeadlessSession(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var out, stderr bytes.Buffer
	if err := run(t.Context(), []string{"run", "--save", "Headless turn"}, io.Discard, &stderr, nil); err != nil {
		t.Fatal(err)
	}
	id := announcedSession(t, stderr.String())
	stderr.Reset()
	if err := runInteractive(t.Context(), []string{"--resume", id}, strings.NewReader("Follow up\n/quit\n"),
		&out, &stderr, nil, selectProvider, selectWeb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "user: Headless turn") || !strings.Contains(out.String(), "plan> Follow up") {
		t.Fatalf("saved CLI session did not resume: %q", &out)
	}
}

func TestInteractiveCancelsTurnAndAcceptsAnotherPrompt(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	interrupts := make(chan os.Signal, 1)
	var out, stderr bytes.Buffer
	connect := func(name, model string) (agent.Provider, error) {
		return providerFunc(func(ctx context.Context, req agent.Request, emit func(agent.Event) error) error {
			if req.Prompt == "Wait" {
				if err := emit(agent.Event{Type: "text", Text: "partial"}); err != nil {
					return err
				}
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}
			return (echoProvider{}).Stream(ctx, req, emit)
		}), nil
	}
	go func() {
		select {
		case <-started:
			interrupts <- os.Interrupt
		case <-ctx.Done():
		}
	}()
	if err := runInteractive(ctx, nil, strings.NewReader("Wait\nContinue\n/quit\n"), &out, &stderr, interrupts, connect, selectWeb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "plan> partial") || !strings.Contains(out.String(), "plan> Continue") ||
		!strings.Contains(stderr.String(), "context canceled") {
		t.Fatalf("cancel or continuation missing: %q, %q", &out, &stderr)
	}
}
