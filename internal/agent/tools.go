package agent

import (
	"bytes"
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
	Tool        string
	Workdir     string
	Arguments   string // JSON object
	Destination string
	Preview     string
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
	Scope           map[string]bool
	Permissions     map[string]Permission
	Web             WebOptions
	HostedWebSearch bool
	// Approve must honor context cancellation. A nil callback cannot approve.
	Approve func(context.Context, Action) (bool, error)
}

type tool struct {
	spec        ToolSpec
	buildOnly   bool
	permission  Permission
	destination func(ToolCall) (string, error)
	run         func(context.Context, string, ToolCall) (string, error)
	prepare     func(context.Context, string, ToolCall) (preparedTool, error)
}

type preparedTool struct {
	action Action
	run    func(context.Context) (string, error)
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
	readOnlyTool("read_file", "Read numbered lines from a project-relative path. Null start_line and end_line select the first 200 lines.",
		`{"type":"object","properties":{"path":{"type":"string"},"start_line":{"type":["integer","null"]},"end_line":{"type":["integer","null"]}},"required":["path","start_line","end_line"],"additionalProperties":false}`, readFile),
	readOnlyTool("find_files", "Find regular files whose names contain a literal query. Null limit uses 30 results.",
		searchSchema, findFiles),
	readOnlyTool("search_text", "Find lines containing a literal query in project text files. Null limit uses 30 results.",
		searchSchema, searchText),
	readOnlyTool("git_diff", "Show working-tree changes, or staged changes when staged is true. Null path selects all files.",
		`{"type":"object","properties":{"path":{"type":["string","null"]},"staged":{"type":["boolean","null"]}},"required":["path","staged"],"additionalProperties":false}`, gitDiff),
	readOnlyTool("git_log", "List commits starting at a revision (null means HEAD). Null path selects all files; null limit uses 30 results.",
		`{"type":"object","properties":{"path":{"type":["string","null"]},"revision":{"type":["string","null"]},"limit":{"type":["integer","null"]}},"required":["path","revision","limit"],"additionalProperties":false}`, gitLog),
	readOnlyTool("git_show", "Show a commit and its patch. Null path selects all files.",
		`{"type":"object","properties":{"path":{"type":["string","null"]},"revision":{"type":"string"}},"required":["path","revision"],"additionalProperties":false}`, gitShow),
	readOnlyTool("git_blame", "Identify commits for lines in a committed file. Null revision means HEAD; null line bounds select the first 200 lines.",
		`{"type":"object","properties":{"path":{"type":"string"},"revision":{"type":["string","null"]},"start_line":{"type":["integer","null"]},"end_line":{"type":["integer","null"]}},"required":["path","revision","start_line","end_line"],"additionalProperties":false}`, gitBlame),
	{
		spec: ToolSpec{
			Name: "edit", Description: "Replace one exact, unique text span in an existing project file. Preview the diff before approval.",
			Parameters: `{"type":"object","properties":{"path":{"type":"string"},"old_text":{"type":"string"},"new_text":{"type":"string"}},"required":["path","old_text","new_text"],"additionalProperties":false}`,
		},
		buildOnly: true, permission: Ask, prepare: prepareEdit,
	},
	{
		spec: ToolSpec{
			Name: "shell", Description: "Run a command in the project working directory with /bin/sh.",
			Parameters: `{"type":"object","properties":{"command":{"type":"string"}},"required":["command"],"additionalProperties":false}`,
		},
		buildOnly: true, permission: Ask, prepare: prepareShell,
	},
}

const searchSchema = `{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":["integer","null"]}},"required":["query","limit"],"additionalProperties":false}`

func readOnlyTool[A any](name, description, schema string, run func(context.Context, string, A) (string, error)) tool {
	return tool{
		spec:       ToolSpec{Name: name, Description: description, Parameters: schema},
		permission: Allow,
		run: func(ctx context.Context, repo string, call ToolCall) (string, error) {
			args, err := decodeArgs[A](call)
			if err != nil {
				return "", fmt.Errorf("%s: invalid arguments: %w", name, err)
			}
			return run(ctx, repo, args)
		},
	}
}

func decodeArgs[A any](call ToolCall) (A, error) {
	var args A
	raw, err := json.Marshal(call.Args)
	if err != nil {
		return args, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&args)
	return args, err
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

func (o Options) decide(ctx context.Context, t tool, call ToolCall) (PermissionDecision, preparedTool) {
	decision := PermissionDecision{ID: call.ID, Tool: call.Name}
	if t.run == nil && t.prepare == nil {
		decision.Reason = "unknown tool: " + call.Name
		return decision, preparedTool{}
	}
	if decision.Reason = o.available(t); decision.Reason != "" {
		return decision, preparedTool{}
	}
	decision.Rule = o.permission(t)
	switch decision.Rule {
	case Allow:
	case Ask:
		if o.Approve == nil {
			decision.Reason = "approval required, but no approval channel is available"
		}
	case Deny:
		decision.Reason = "permission denied"
	default:
		decision.Reason = "invalid tool permission"
	}
	if decision.Reason != "" {
		return decision, preparedTool{}
	}
	var prepared preparedTool
	if t.prepare != nil {
		var err error
		prepared, err = t.prepare(ctx, o.Workdir, call)
		if err != nil {
			decision.Reason = err.Error()
			return decision, preparedTool{}
		}
	}
	if decision.Rule == Ask {
		decision.Reason = o.ask(ctx, t, call, prepared.action)
	}
	decision.Allowed = decision.Reason == ""
	return decision, prepared
}

func (o Options) ask(ctx context.Context, t tool, call ToolCall, action Action) string {
	if err := ctx.Err(); err != nil {
		return err.Error()
	}
	args := "{}"
	if len(call.Args) != 0 {
		raw, err := json.Marshal(call.Args)
		if err != nil {
			return "invalid tool arguments"
		}
		args = string(raw)
	}
	action.Tool, action.Arguments = call.Name, args
	if action.Workdir == "" {
		action.Workdir = o.Workdir
	}
	if t.destination != nil {
		dest, err := t.destination(call)
		if err != nil {
			return err.Error()
		}
		action.Destination = dest
	}
	approved, err := o.Approve(ctx, action)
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
