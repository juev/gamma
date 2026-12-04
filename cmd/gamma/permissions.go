package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/juev/gamma/internal/agent"
)

type permissions map[string]agent.Permission

func (p permissions) set(value string) error {
	name, decision, ok := strings.Cut(value, "=")
	if !ok || name == "" {
		return errors.New("permission must be TOOL=allow, TOOL=ask, or TOOL=deny")
	}
	rule := agent.Permission(decision)
	switch rule {
	case agent.Allow, agent.Ask, agent.Deny:
		p[name] = rule
		return nil
	default:
		return fmt.Errorf("invalid permission %q", decision)
	}
}

func interactiveApproval(ctx context.Context, action agent.Action, lines <-chan inputLine, out io.Writer) (bool, error) {
	if _, err := fmt.Fprintf(out, "\nApprove %s\n", strconv.Quote(action.Tool)); err != nil {
		return false, err
	}
	if action.Destination != "" {
		if _, err := fmt.Fprintf(out, "Target: %s\n", strconv.Quote(action.Destination)); err != nil {
			return false, err
		}
	}
	if action.Preview != "" {
		if _, err := fmt.Fprintf(out, "Working directory: %s\n%s\n", strconv.Quote(action.Workdir), action.Preview); err != nil {
			return false, err
		}
	} else if _, err := fmt.Fprintf(out, "Arguments: %s\n", strconv.Quote(action.Arguments)); err != nil {
		return false, err
	}
	if _, err := fmt.Fprint(out, "Type yes to approve, or press Enter to decline: "); err != nil {
		return false, err
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case line, ok := <-lines:
		if !ok {
			return false, nil
		}
		return line.err == nil && strings.EqualFold(strings.TrimSpace(line.text), "yes"), line.err
	}
}
