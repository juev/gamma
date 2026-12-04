package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

type Request struct {
	Prompt          string
	Previous        []Message
	History         []Event
	Tools           []ToolSpec
	HostedWebSearch bool
	ContextWindow   int
}

const MaxOutputTokens = 2048

func (r Request) CheckContextSize(wireBytes int) error {
	// shortcut: use serialized bytes plus a fixed framing reserve, not provider-specific token accounting.
	if r.ContextWindow > 0 && wireBytes > r.ContextWindow-MaxOutputTokens-1024 {
		return errors.New("provider request exceeds the configured context budget")
	}
	return nil
}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type Event struct {
	Type       string              `json:"type"`
	Text       string              `json:"text,omitempty"`
	Call       *ToolCall           `json:"call,omitempty"`
	Result     *ToolResult         `json:"result,omitempty"`
	Permission *PermissionDecision `json:"permission,omitempty"`
	HostedWeb  *HostedWebActivity  `json:"hosted_web,omitempty"`
}

type HostedWebActivity struct {
	Action  string   `json:"action"`
	Sources []string `json:"sources,omitempty"`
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

func Run(ctx context.Context, opts Options, req Request, provider Provider, emit func(Event) error) error {
	tools := append(slices.Clone(builtins), newWebTools(opts.Web)...)
	return run(ctx, opts, tools, req, provider, emit)
}

func run(ctx context.Context, opts Options, tools []tool, req Request, provider Provider, emit func(Event) error) error {
	if opts.Mode == "" {
		opts.Mode = Plan
	}
	if opts.Mode != Plan && opts.Mode != Build {
		return fmt.Errorf("unknown mode %q", opts.Mode)
	}
	opts.Scope = maps.Clone(opts.Scope)
	opts.Permissions = maps.Clone(opts.Permissions)
	var specs []ToolSpec
	catalog := make(map[string]tool, len(tools))
	for _, t := range tools {
		catalog[t.spec.Name] = t
		if opts.available(t) != "" {
			continue
		}
		if rule := opts.permission(t); rule == Allow || rule == Ask {
			specs = append(specs, t.spec)
		}
	}
	for name := range opts.Permissions {
		if _, ok := catalog[name]; !ok {
			return fmt.Errorf("unknown permission tool %q", name)
		}
	}
	hosted := opts.HostedWebSearch
	for _, name := range []string{"web_search", "web_fetch"} {
		t, ok := catalog[name]
		hosted = hosted && ok && opts.available(t) == "" && opts.permission(t) == Allow
	}
	ids := make(map[string]bool)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var calls []ToolCall
		step := req
		step.Tools = slices.Clone(specs)
		step.HostedWebSearch = hosted
		err := provider.Stream(ctx, step, func(event Event) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			switch event.Type {
			case "text":
				event = Event{Type: "text", Text: event.Text}
				req.History = append(req.History, event)
				return emit(event)
			case "tool_call_start":
				call := event.Call
				if call == nil || call.ID == "" || ids[call.ID] {
					return errors.New("provider emitted a missing or duplicate tool call ID")
				}
				ids[call.ID] = true
				calls = append(calls, cloneCall(*call))
				snapshot := cloneCall(*call)
				req.History = append(req.History, Event{Type: event.Type, Call: &snapshot})
				return nil
			case "hosted_web_search":
				if !hosted || event.HostedWeb == nil {
					return errors.New("provider reported disabled hosted web search")
				}
				return emit(Event{Type: event.Type, HostedWeb: event.HostedWeb})
			default:
				return errors.New("provider emitted an unsupported event type")
			}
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
			result, err := execute(ctx, opts, catalog[call.Name], call, emit)
			if err != nil {
				return err
			}
			event := Event{Type: "tool_call_result", Result: &result}
			req.History = append(req.History, event)
			if err := emit(event); err != nil {
				return err
			}
		}
	}
}

func cloneCall(call ToolCall) ToolCall {
	if call.Args != nil {
		args := make(map[string]json.RawMessage, len(call.Args))
		for name, value := range call.Args {
			args[name] = slices.Clone(value)
		}
		call.Args = args
	}
	return call
}

func execute(ctx context.Context, opts Options, t tool, call ToolCall, emit func(Event) error) (ToolResult, error) {
	decision, prepared := opts.decide(ctx, t, call)
	allowed := decision.Allowed
	result := ToolResult{ID: call.ID, Error: decision.Reason}
	if err := emit(Event{Type: "permission_decision", Permission: &decision}); err != nil {
		return result, err
	}
	if !allowed {
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	start := cloneCall(call)
	if err := emit(Event{Type: "tool_call_start", Call: &start}); err != nil {
		return result, err
	}
	output, err := "", ctx.Err()
	if err == nil {
		if prepared.run != nil {
			output, err = prepared.run(ctx)
		} else {
			output, err = t.run(ctx, opts.Workdir, call)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		result.Error = err.Error()
	} else {
		result.Output = output
	}
	return result, nil
}
