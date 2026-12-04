package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/juev/gamma/internal/agent"
)

type providerFunc func(context.Context, agent.Request, func(agent.Event) error) error

func (f providerFunc) Stream(ctx context.Context, req agent.Request, emit func(agent.Event) error) error {
	return f(ctx, req, emit)
}

func TestRunStreamsBeforeProviderFinishes(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	seen := make(chan struct{})
	provider := providerFunc(func(ctx context.Context, req agent.Request, emit func(agent.Event) error) error {
		if req.Prompt != "hello Gamma" {
			return errors.New("provider got the wrong prompt")
		}
		if err := emit(agent.Event{Type: "text", Text: "first"}); err != nil {
			return err
		}
		select {
		case <-seen:
			return emit(agent.Event{Type: "text", Text: " second\n"})
		case <-ctx.Done():
			return errors.New("text was not shown before the provider finished")
		}
	})
	var diagnostics bytes.Buffer
	go func() {
		err := run(ctx, []string{"run", "hello Gamma"}, writer, &diagnostics, provider)
		_ = writer.CloseWithError(err)
	}()
	first := make([]byte, len("first"))
	if _, err := io.ReadFull(reader, first); err != nil || string(first) != "first" {
		t.Fatalf("first streamed chunk = %q, err = %v", first, err)
	}
	// A receive by the provider must happen only after we've read the first chunk.
	close(seen)
	rest, err := io.ReadAll(reader)
	if err != nil || string(rest) != " second\n" {
		t.Fatalf("remaining output = %q, err = %v", rest, err)
	}
}

func TestRunJSONOutput(t *testing.T) {
	var stdout, stderr bytes.Buffer
	provider := providerFunc(func(_ context.Context, _ agent.Request, emit func(agent.Event) error) error {
		return emit(agent.Event{Type: "text", Text: "hello"})
	})
	if err := run(t.Context(), []string{"run", "--json", "hello"}, &stdout, &stderr, provider); err != nil {
		t.Fatal(err)
	}
	if got := stdout.String(); got != "{\"type\":\"text\",\"text\":\"hello\"}\n" {
		t.Fatalf("JSON output = %q", got)
	}
}

func TestRunRequiresPrompt(t *testing.T) {
	if err := run(t.Context(), []string{"run", " "}, io.Discard, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "prompt") {
		t.Fatalf("expected a missing prompt error, got %v", err)
	}
}
