package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

type Mode string

const (
	Plan  Mode = "plan"
	Build Mode = "build"
)

type Permission string

const (
	Allow Permission = "allow"
	Ask   Permission = "ask"
	Deny  Permission = "deny"
)

type ToolSpec struct {
	Name        string
	Description string
	Parameters  string // JSON Schema
}

// Action describes one invocation. Approvers receive it by value.
type Action struct {
	Tool      string
	Workdir   string
	Arguments string // JSON object
}

type PermissionDecision struct {
	ID      string     `json:"id"`
	Tool    string     `json:"tool"`
	Rule    Permission `json:"rule,omitempty"`
	Allowed bool       `json:"allowed"`
	Reason  string     `json:"reason,omitempty"`
}

type Options struct {
	Workdir string
	Mode    Mode
	// Scope limits the available tool names. A nil scope does not restrict them.
	Scope       map[string]bool
	Permissions map[string]Permission
	// Approve must honor context cancellation. A nil callback cannot approve.
	Approve func(context.Context, Action) (bool, error)
}

type tool struct {
	spec       ToolSpec
	buildOnly  bool
	permission Permission
	run        func(context.Context, string, ToolCall) (string, error)
}

var builtins = []tool{
	{
		spec: ToolSpec{
			Name:        "git_status",
			Description: "Show the selected repository's working tree status, including changed file names.",
			Parameters:  `{"type":"object","properties":{},"required":[],"additionalProperties":false}`,
		},
		permission: Allow,
		run: func(ctx context.Context, repo string, call ToolCall) (string, error) {
			if len(call.Args) != 0 {
				return "", errors.New("git_status takes no arguments")
			}
			return gitStatus(ctx, repo)
		},
	},
}

func (o Options) available(t tool) string {
	if t.buildOnly && o.Mode != Build {
		return fmt.Sprintf("%s is unavailable in %s mode", t.spec.Name, o.Mode)
	}
	if o.Scope != nil && !o.Scope[t.spec.Name] {
		return fmt.Sprintf("%s is outside the permission scope", t.spec.Name)
	}
	return ""
}

func (o Options) permission(t tool) Permission {
	if rule, ok := o.Permissions[t.spec.Name]; ok {
		return rule
	}
	return t.permission
}

func (o Options) decide(ctx context.Context, t tool, call ToolCall) PermissionDecision {
	decision := PermissionDecision{ID: call.ID, Tool: call.Name}
	if t.run == nil {
		decision.Reason = "unknown tool: " + call.Name
		return decision
	}
	if decision.Reason = o.available(t); decision.Reason != "" {
		return decision
	}
	decision.Rule = o.permission(t)
	switch decision.Rule {
	case Allow:
		decision.Allowed = true
	case Ask:
		decision.Reason = o.ask(ctx, call)
		decision.Allowed = decision.Reason == ""
	case Deny:
		decision.Reason = "permission denied"
	default:
		decision.Reason = "invalid tool permission"
	}
	return decision
}

func (o Options) ask(ctx context.Context, call ToolCall) string {
	if o.Approve == nil {
		return "approval required, but no approval channel is available"
	}
	args := "{}"
	if len(call.Args) != 0 {
		raw, err := json.Marshal(call.Args)
		if err != nil {
			return "invalid tool arguments"
		}
		args = string(raw)
	}
	approved, err := o.Approve(ctx, Action{Tool: call.Name, Workdir: o.Workdir, Arguments: args})
	switch {
	case ctx.Err() != nil:
		return ctx.Err().Error()
	case err != nil:
		return "approval unavailable"
	case !approved:
		return "approval declined"
	default:
		return ""
	}
}
