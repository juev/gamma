package agent

import (
	"context"
	"encoding/json"
	"errors"
)

type Request struct {
	Prompt   string
	Previous []Message
	History  []Event
}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Event struct {
	Type   string      `json:"type"`
	Text   string      `json:"text,omitempty"`
	Call   *ToolCall   `json:"call,omitempty"`
	Result *ToolResult `json:"result,omitempty"`
}

type ToolCall struct {
	ID   string                     `json:"id"`
	Name string                     `json:"name"`
	Args map[string]json.RawMessage `json:"args,omitempty"`
}

type ToolResult struct {
	ID     string `json:"id"`
	Output string `json:"output"`
	Error  string `json:"error,omitempty"`
}

// Provider emits events synchronously and returns any error from emit.
type Provider interface {
	Stream(context.Context, Request, func(Event) error) error
}

func Run(ctx context.Context, repo string, req Request, provider Provider, emit func(Event) error) error {
	ids := make(map[string]bool)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var calls []*ToolCall
		err := provider.Stream(ctx, req, func(event Event) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			switch event.Type {
			case "text":
			case "tool_call_start":
				call := event.Call
				if call == nil || call.ID == "" || ids[call.ID] {
					return errors.New("provider emitted a missing or duplicate tool call ID")
				}
				ids[call.ID] = true
				calls = append(calls, call)
			default:
				return errors.New("provider emitted an unsupported event type")
			}
			req.History = append(req.History, event)
			return emit(event)
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || len(calls) == 0 {
			return err
		}
		for _, call := range calls {
			if err := ctx.Err(); err != nil {
				return err
			}
			result := executeTool(ctx, repo, call)
			event := Event{Type: "tool_call_result", Result: &result}
			req.History = append(req.History, event)
			if err := emit(event); err != nil {
				return err
			}
		}
	}
}
