package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/juev/gamma/internal/agent"
	"github.com/juev/gamma/internal/session"
)

type savedTurn struct {
	Prompt    string     `json:"prompt"`
	Provider  string     `json:"provider"`
	Model     string     `json:"model,omitempty"`
	Mode      agent.Mode `json:"mode"`
	Recipient string     `json:"recipient,omitempty"`
	window    int
}

func (t savedTurn) recipientKey() string {
	if t.Recipient != "" {
		return t.Recipient
	}
	return "builtin:" + t.Provider
}

type savedBranch struct {
	meta       session.Session
	store      session.Store
	id         string
	writer     *session.Writer
	last       savedTurn
	recipients map[string]bool
	previous   []agent.Message
	cuts       []contextCut
	exchanges  map[int]agent.Message
	summary    compaction
	unknown    []string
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
	return savedBranch{meta: meta, store: store, id: meta.InitialBranchID, writer: writer, recipients: make(map[string]bool)}, err
}

func openSavedBranch(id, branchID string) (savedBranch, error) {
	store, err := session.NewStore()
	if err != nil {
		return savedBranch{}, err
	}
	meta, err := store.Load(id)
	if err != nil {
		return savedBranch{}, err
	}
	if branchID == "" {
		branchID = meta.InitialBranchID
	}
	writer, err := store.OpenWriter(meta.ID, branchID)
	if err != nil {
		return savedBranch{}, err
	}
	branch := savedBranch{meta: meta, store: store, id: branchID, writer: writer}
	if err := branch.reload(); err != nil {
		_ = writer.Close()
		return savedBranch{}, err
	}
	return branch, nil
}

func (s *savedBranch) reload() error {
	entries, err := s.store.History(s.meta.ID, s.id)
	if err != nil {
		return err
	}
	s.last, s.previous, s.unknown = savedTurn{}, nil, nil
	s.cuts, s.exchanges, s.summary = nil, make(map[int]agent.Message), compaction{}
	s.recipients = make(map[string]bool)
	return s.restore(entries)
}

func (s *savedBranch) restore(entries []session.HistoryEntry) error {
	pending := make(map[string]agent.ToolCall)
	refused := make(map[string]string)
	finish := func() {
		for id, call := range pending {
			s.unknown = append(s.unknown, fmt.Sprintf("outcome unknown for %s (%s); not replayed", call.Name, id))
		}
		clear(pending)
		clear(refused)
	}
	for _, entry := range entries {
		switch entry.Kind {
		case "session_selection", "turn_start":
			finish()
			var turn savedTurn
			if err := json.Unmarshal(entry.Data, &turn); err != nil {
				return fmt.Errorf("decode saved turn: %w", err)
			}
			s.last = turn
			s.recipients[turn.recipientKey()] = true
			if entry.Kind == "turn_start" {
				s.previous = append(s.previous, agent.Message{Role: "user", Content: turn.Prompt})
			}
		case "mode_change":
			var mode agent.Mode
			if err := json.Unmarshal(entry.Data, &mode); err != nil {
				return fmt.Errorf("decode saved mode: %w", err)
			}
			if mode != agent.Plan && mode != agent.Build {
				return fmt.Errorf("invalid saved mode %q", mode)
			}
			s.last.Mode = mode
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
			pending[call.ID] = call
		case "permission_decision":
			var decision agent.PermissionDecision
			if err := json.Unmarshal(entry.Data, &decision); err != nil {
				return fmt.Errorf("decode saved permission decision: %w", err)
			}
			if !decision.Allowed {
				refused[decision.ID] = decision.Tool
			}
		case "tool_call_result":
			var result agent.ToolResult
			if err := json.Unmarshal(entry.Data, &result); err != nil {
				return fmt.Errorf("decode saved tool result: %w", err)
			}
			call, matched := pending[result.ID]
			name, ok := call.Name, matched
			if !ok {
				name, ok = refused[result.ID]
			}
			if !ok {
				return fmt.Errorf("saved tool result %q has no matching call", result.ID)
			}
			delete(pending, result.ID)
			delete(refused, result.ID)
			outcome := result.Output
			if result.Error != "" {
				outcome = "Error: " + result.Error
			}
			if matched {
				pair, err := json.Marshal(struct {
					Call   agent.ToolCall   `json:"call"`
					Result agent.ToolResult `json:"result"`
				}{call, result})
				if err != nil {
					return fmt.Errorf("encode saved tool exchange: %w", err)
				}
				s.exchanges[len(s.previous)] = agent.Message{Role: "assistant", Content: "Earlier tool call and result (not a new invocation):\n" + string(pair)}
			}
			s.previous = append(s.previous, agent.Message{Role: "assistant", Content: fmt.Sprintf("Tool %s returned:\n%s", name, outcome)})
		case "turn_end":
			finish()
			s.cuts = append(s.cuts, contextCut{contextPoint{entry.BranchID, entry.ID}, len(s.previous)})
		case compactionKind:
			if err := s.restoreCompaction(entry.Data); err != nil {
				return err
			}
		case "hosted_web_search":
			// Observational metadata, not additional model history.
		default:
			return fmt.Errorf("unsupported journal entry %q", entry.Kind)
		}
	}
	finish()
	slices.Sort(s.unknown)
	if s.last.Provider == "" {
		return errors.New("session has no saved turn")
	}
	if s.last.Mode == "" {
		s.last.Mode = agent.Plan
	}
	return nil
}

func (s savedBranch) run(ctx context.Context, turn savedTurn, opts agent.Options, req agent.Request, provider agent.Provider, emit func(agent.Event) error, stderr io.Writer, announce bool) error {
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
	err := agent.Run(ctx, opts, req, provider, func(event agent.Event) error {
		switch event.Type {
		case "text":
			text.WriteString(event.Text)
		case "permission_decision":
			if err := flushText(); err != nil {
				return err
			}
			if _, err := s.writer.Append(event.Type, event.Permission); err != nil {
				return err
			}
		case "tool_call_start":
			if _, err := s.writer.Append(event.Type, event.Call); err != nil {
				return err
			}
		case "tool_call_result":
			if _, err := s.writer.Append(event.Type, event.Result); err != nil {
				return err
			}
		case "hosted_web_search":
			if err := flushText(); err != nil {
				return err
			}
			if _, err := s.writer.Append(event.Type, event.HostedWeb); err != nil {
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

func runSession(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || (args[0] != "history" && args[0] != "fork") {
		return errors.New("usage: gamma session <history|fork> [options] <session-id>")
	}
	action := args[0]
	flags := flag.NewFlagSet("gamma session "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	branchID := flags.String("branch", "", "select the source branch (default: initial branch)")
	var at uint64
	if action == "fork" {
		flags.Uint64Var(&at, "at", 0, "source entry ID (default: latest completed turn)")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 1 || flags.Arg(0) == "" {
		return fmt.Errorf("session %s requires one session ID", action)
	}
	store, err := session.NewStore()
	if err != nil {
		return err
	}
	meta, err := store.Load(flags.Arg(0))
	if err != nil {
		return err
	}
	source := *branchID
	if source == "" {
		source = meta.InitialBranchID
	}
	if action == "fork" && at != 0 {
		return printFork(store, meta.ID, source, at, stdout)
	}
	history, err := store.History(meta.ID, source)
	if err != nil {
		return err
	}
	if action == "history" {
		encoder := json.NewEncoder(stdout)
		for _, entry := range history {
			if err := encoder.Encode(entry); err != nil {
				return err
			}
		}
		return nil
	}
	var point uint64
	active := false
	for _, entry := range history {
		switch entry.Kind {
		case "turn_start":
			active = true
		case "turn_end":
			active = false
			if entry.BranchID == source {
				point = entry.ID
			}
		case compactionKind:
			if !active && entry.BranchID == source {
				point = entry.ID
			}
		}
	}
	if point != 0 {
		return printFork(store, meta.ID, source, point, stdout)
	}
	return errors.New("session branch has no completed turn to fork")
}

func printFork(store session.Store, sessionID, branchID string, at uint64, stdout io.Writer) error {
	id, err := store.Fork(sessionID, branchID, at)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, id)
	return err
}
