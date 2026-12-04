package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/juev/gamma/internal/agent"
	"github.com/juev/gamma/internal/session"
)

type savedTurn struct {
	Prompt   string `json:"prompt"`
	Provider string `json:"provider"`
	Model    string `json:"model,omitempty"`
	Mode     string `json:"mode"`
}

type savedBranch struct {
	meta     session.Session
	writer   *session.Writer
	last     savedTurn
	previous []agent.Message
	unknown  []string
}

func createSavedBranch(workdir string) (savedBranch, error) {
	store, err := session.NewStore()
	if err != nil {
		return savedBranch{}, err
	}
	meta, err := store.Create(workdir)
	if err != nil {
		return savedBranch{}, err
	}
	writer, err := store.OpenWriter(meta.ID, meta.InitialBranchID)
	return savedBranch{meta: meta, writer: writer}, err
}

func openSavedBranch(id string) (savedBranch, error) {
	store, err := session.NewStore()
	if err != nil {
		return savedBranch{}, err
	}
	meta, err := store.Load(id)
	if err != nil {
		return savedBranch{}, err
	}
	writer, err := store.OpenWriter(meta.ID, meta.InitialBranchID)
	if err != nil {
		return savedBranch{}, err
	}
	branch := savedBranch{meta: meta, writer: writer}
	entries, err := store.Read(meta.ID, meta.InitialBranchID)
	if err == nil {
		err = branch.restore(entries)
	}
	if err != nil {
		_ = writer.Close()
		return savedBranch{}, err
	}
	return branch, nil
}

func (s *savedBranch) restore(entries []session.Entry) error {
	pending := make(map[string]string)
	finish := func() {
		for id, name := range pending {
			s.unknown = append(s.unknown, fmt.Sprintf("outcome unknown for %s (%s); not replayed", name, id))
		}
		clear(pending)
	}
	for _, entry := range entries {
		switch entry.Kind {
		case "turn_start":
			finish()
			var turn savedTurn
			if err := json.Unmarshal(entry.Data, &turn); err != nil {
				return fmt.Errorf("decode saved turn: %w", err)
			}
			s.last = turn
			s.previous = append(s.previous, agent.Message{Role: "user", Content: turn.Prompt})
		case "text":
			var text string
			if err := json.Unmarshal(entry.Data, &text); err != nil {
				return fmt.Errorf("decode saved text: %w", err)
			}
			s.previous = append(s.previous, agent.Message{Role: "assistant", Content: text})
		case "tool_call_start":
			var call agent.ToolCall
			if err := json.Unmarshal(entry.Data, &call); err != nil {
				return fmt.Errorf("decode saved tool call: %w", err)
			}
			pending[call.ID] = call.Name
		case "tool_call_result":
			var result agent.ToolResult
			if err := json.Unmarshal(entry.Data, &result); err != nil {
				return fmt.Errorf("decode saved tool result: %w", err)
			}
			name, ok := pending[result.ID]
			if !ok {
				return fmt.Errorf("saved tool result %q has no matching call", result.ID)
			}
			delete(pending, result.ID)
			outcome := result.Output
			if result.Error != "" {
				outcome = "Error: " + result.Error
			}
			s.previous = append(s.previous, agent.Message{Role: "assistant", Content: fmt.Sprintf("Tool %s returned:\n%s", name, outcome)})
		case "turn_end":
			finish()
		default:
			return fmt.Errorf("unsupported journal entry %q", entry.Kind)
		}
	}
	finish()
	slices.Sort(s.unknown)
	if s.last.Provider == "" {
		return errors.New("session has no saved turn")
	}
	return nil
}

func (s savedBranch) run(ctx context.Context, turn savedTurn, req agent.Request, provider agent.Provider, emit func(agent.Event) error, stderr io.Writer, announce bool) error {
	if _, err := s.writer.Append("turn_start", turn); err != nil {
		return err
	}
	if announce {
		fmt.Fprintln(stderr, "gamma: session", s.meta.ID)
	}
	var text strings.Builder
	flushText := func() error {
		if text.Len() == 0 {
			return nil
		}
		_, err := s.writer.Append("text", text.String())
		text.Reset()
		return err
	}
	err := agent.Run(ctx, s.meta.Workdir, req, provider, func(event agent.Event) error {
		switch event.Type {
		case "text":
			text.WriteString(event.Text)
		case "tool_call_start":
			if err := flushText(); err != nil {
				return err
			}
			if _, err := s.writer.Append(event.Type, event.Call); err != nil {
				return err
			}
		case "tool_call_result":
			if _, err := s.writer.Append(event.Type, event.Result); err != nil {
				return err
			}
		}
		return emit(event)
	})
	if err != nil {
		// Incomplete model text was streamed, but is not part of saved context.
		return err
	}
	if err := flushText(); err != nil {
		return err
	}
	_, err = s.writer.Append("turn_end", nil)
	return err
}
