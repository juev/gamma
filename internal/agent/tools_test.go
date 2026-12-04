package agent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

type testProvider func(context.Context, Request, func(Event) error) error

func (p testProvider) Stream(ctx context.Context, req Request, emit func(Event) error) error {
	return p(ctx, req, emit)
}

func TestToolPermissionBeforeExecution(t *testing.T) {
	tests := []struct {
		name      string
		mode      Mode
		scope     map[string]bool
		rule      Permission
		answer    string
		offer     bool
		approvals int
		wantRun   bool
		wantError string
	}{
		{name: "default Plan overrides allow", rule: Allow, wantError: "unavailable in plan"},
		{name: "Plan does not ask", mode: Plan, rule: Ask, answer: "yes", wantError: "unavailable in plan"},
		{name: "scope overrides allow", mode: Build, scope: map[string]bool{}, rule: Allow, wantError: "outside the permission scope"},
		{name: "deny", mode: Build, rule: Deny, wantError: "permission denied"},
		{name: "invalid rule", mode: Build, rule: "other", wantError: "invalid tool permission"},
		{name: "allow", mode: Build, rule: Allow, offer: true, wantRun: true},
		{name: "approved", mode: Build, rule: Ask, answer: "yes", offer: true, approvals: 1, wantRun: true},
		{name: "declined", mode: Build, rule: Ask, answer: "no", offer: true, approvals: 1, wantError: "approval declined"},
		{name: "no channel", mode: Build, rule: Ask, offer: true, wantError: "no approval channel"},
		{name: "client error", mode: Build, rule: Ask, answer: "error", offer: true, approvals: 1, wantError: "approval unavailable"},
		{name: "cancelled", mode: Build, rule: Ask, answer: "cancel", offer: true, approvals: 1, wantError: "context canceled"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			opts := Options{
				Mode: tc.mode, Workdir: t.TempDir(), Scope: tc.scope,
				Permissions: map[string]Permission{"edit": tc.rule},
			}
			call := ToolCall{ID: "one", Name: "edit", Args: map[string]json.RawMessage{"target": json.RawMessage(`"one.txt"`)}}
			wantAction := Action{Tool: "edit", Workdir: opts.Workdir, Arguments: `{"target":"one.txt"}`}
			var approvals, executions int
			if tc.answer != "" {
				opts.Approve = func(_ context.Context, action Action) (bool, error) {
					approvals++
					if action != wantAction {
						t.Fatalf("approval action = %+v, want %+v", action, wantAction)
					}
					switch tc.answer {
					case "cancel":
						cancel()
						return true, nil
					case "error":
						return true, errors.New("client disconnected")
					default:
						return tc.answer == "yes", nil
					}
				}
			}
			catalog := []tool{{
				spec: ToolSpec{Name: "edit"}, buildOnly: true, permission: Ask,
				run: func(_ context.Context, dir string, received ToolCall) (string, error) {
					executions++
					if dir != opts.Workdir || string(received.Args["target"]) != `"one.txt"` {
						t.Fatalf("executed dir %q, args %s", dir, received.Args)
					}
					return "done", nil
				},
			}}
			steps := 0
			provider := testProvider(func(_ context.Context, req Request, emit func(Event) error) error {
				steps++
				if len(req.Tools) > 1 || (len(req.Tools) == 1) != tc.offer || tc.offer && req.Tools[0].Name != "edit" {
					t.Fatalf("advertised tools = %+v, should offer edit: %t", req.Tools, tc.offer)
				}
				if steps == 1 {
					err := emit(Event{Type: "tool_call_start", Call: &call})
					// The provider cannot change the call after handing it to the core.
					call.Args["target"][1] = 'x'
					return err
				}
				if len(req.History) != 2 || req.History[1].Result == nil {
					t.Fatalf("missing result in provider history: %+v", req.History)
				}
				return nil
			})
			var types []string
			var result ToolResult
			err := run(ctx, opts, catalog, Request{}, provider, func(e Event) error {
				types = append(types, e.Type)
				switch e.Type {
				case "permission_decision":
					if e.Permission.ID != call.ID || e.Permission.Tool != call.Name || e.Permission.Allowed != tc.wantRun ||
						!strings.Contains(e.Permission.Reason, tc.wantError) {
						t.Fatalf("permission decision = %+v", e.Permission)
					}
				case "tool_call_start":
					// A client observing the start cannot change the approved arguments either.
					e.Call.Args["target"][1] = 'y'
				case "tool_call_result":
					result = *e.Result
				}
				return nil
			})
			wantTypes := []string{"permission_decision", "tool_call_result"}
			wantSteps := 2
			if tc.wantRun {
				wantTypes = []string{"permission_decision", "tool_call_start", "tool_call_result"}
			}
			if tc.answer == "cancel" {
				wantSteps = 1
			}
			if (tc.answer != "cancel" && err != nil) || (tc.answer == "cancel" && !errors.Is(err, context.Canceled)) {
				t.Fatalf("run returned %v", err)
			}
			if executions > 1 || (executions == 1) != tc.wantRun || approvals != tc.approvals || steps != wantSteps ||
				result.ID != call.ID || (result.Output == "done") != tc.wantRun || !strings.Contains(result.Error, tc.wantError) ||
				!slices.Equal(types, wantTypes) {
				t.Fatalf("executions %d, approvals %d, steps %d, events %v, result %+v", executions, approvals, steps, types, result)
			}
		})
	}
}

func TestApprovalDoesNotCarryOverToChangedArguments(t *testing.T) {
	var actions []string
	var executed []string
	catalog := []tool{{
		spec: ToolSpec{Name: "edit"}, permission: Ask,
		run: func(_ context.Context, _ string, call ToolCall) (string, error) {
			executed = append(executed, string(call.Args["target"]))
			return "done", nil
		},
	}}
	opts := Options{Approve: func(_ context.Context, action Action) (bool, error) {
		actions = append(actions, action.Arguments)
		return len(actions) == 1, nil
	}}
	provider := testProvider(func(_ context.Context, req Request, emit func(Event) error) error {
		if len(req.History) > 0 {
			return nil
		}
		for _, target := range []string{`"one.txt"`, `"two.txt"`} {
			call := ToolCall{ID: target, Name: "edit", Args: map[string]json.RawMessage{"target": json.RawMessage(target)}}
			if err := emit(Event{Type: "tool_call_start", Call: &call}); err != nil {
				return err
			}
		}
		return nil
	})
	if err := run(t.Context(), opts, catalog, Request{}, provider, func(Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(actions, []string{`{"target":"one.txt"}`, `{"target":"two.txt"}`}) ||
		!slices.Equal(executed, []string{`"one.txt"`}) {
		t.Fatalf("approval actions %v, executed %v", actions, executed)
	}
}
