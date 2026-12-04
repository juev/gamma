package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"

	"github.com/juev/gamma/internal/agent"
)

type providerFactory func(name, model string) (agent.Provider, error)
type webFactory func(name string) (agent.WebOptions, error)

func runInteractive(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer,
	interrupts <-chan os.Signal, connect providerFactory, connectWeb webFactory) error {
	flags := flag.NewFlagSet("gamma", flag.ContinueOnError)
	flags.SetOutput(stderr)
	repo := flags.String("repo", ".", "project working directory")
	projectFiles := flags.Bool("project-files", false, "send project guidance and explicitly selected project files to the model")
	name := flags.String("provider", "echo", "built-in provider or named connection")
	model := flags.String("model", "", "model for the selected provider")
	webBackend := flags.String("web-backend", "default", "web backend: default or deepseek")
	hostedWeb := flags.Bool("hosted-web-search", false, "allow hosted search on supported OpenAI models when both web permissions allow")
	permissions := make(permissions)
	flags.Func("permission", "override a tool policy: TOOL=allow, TOOL=ask, or TOOL=deny", permissions.set)
	resume := flags.String("resume", "", "continue a saved session by ID")
	branchID := flags.String("branch", "", "select a saved branch when resuming")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || *repo == "" {
		return errors.New("usage: gamma [options]; use gamma run for a command-line prompt")
	}
	var invalid string
	flags.Visit(func(f *flag.Flag) {
		switch {
		case *resume == "" && f.Name == "resume":
			invalid = "--resume requires a session ID"
		case *resume != "" && (f.Name == "repo" || f.Name == "provider" || f.Name == "model"):
			invalid = fmt.Sprintf("--resume cannot be combined with --%s", f.Name)
		}
	})
	if invalid != "" {
		return errors.New(invalid)
	}
	if *branchID != "" && *resume == "" {
		return errors.New("--branch requires --resume")
	}
	web, err := connectWeb(*webBackend)
	if err != nil {
		return err
	}
	current := savedTurn{Provider: *name, Model: *model, Mode: agent.Plan}
	var branch savedBranch
	if *resume != "" {
		branch, err = openSavedBranch(*resume, *branchID)
		if err != nil {
			return err
		}
		defer branch.writer.Close()
		current = branch.last
	}
	provider, _, err := connectSelection(&current, *resume != "", connect, stderr)
	if err != nil {
		return err
	}
	if branch.writer == nil {
		branch, err = createSavedBranch(*repo)
		if err != nil {
			return err
		}
		defer branch.writer.Close()
		if _, err := branch.writer.Append("session_selection", current); err != nil {
			return err
		}
		branch.recipients[current.recipientKey()] = true
	}
	fmt.Fprintln(stderr, "gamma: session", branch.meta.ID)
	for _, warning := range branch.unknown {
		fmt.Fprintln(stderr, "gamma:", terminalText(warning))
	}
	for _, message := range branch.previous {
		if _, err := fmt.Fprintf(out, "%s: %s\n", message.Role, terminalText(message.Content)); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintln(out, "Use /build or /plan to change mode, /model to switch models, /compact to summarize older turns, or /quit to exit. Ctrl+C cancels a turn."); err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	lines := readInteractiveLines(ctx, in)
	for {
		if _, err := fmt.Fprintf(out, "%s> ", current.Mode); err != nil {
			return err
		}
		var line inputLine
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-interrupts:
			if _, err := fmt.Fprintln(out); err != nil {
				return err
			}
			continue
		case value, ok := <-lines:
			if !ok {
				return nil
			}
			line = value
		}
		if line.err != nil {
			return line.err
		}
		prompt := strings.TrimSpace(line.text)
		switch prompt {
		case "":
			continue
		case "/quit":
			return nil
		case "/extensions", "/reload":
			if err := listProjectExtensions(branch.meta.Workdir, out); err != nil {
				fmt.Fprintln(stderr, "gamma:", terminalText(err.Error()))
			}
			continue
		case "/compact":
			compactCtx, stop := interruptContext(ctx, interrupts)
			changed, err := branch.compact(compactCtx, current, "", nil, connect, stderr)
			stop()
			if err != nil {
				fmt.Fprintln(stderr, "gamma:", terminalText(err.Error()))
				continue
			}
			status := "No older turns to compact."
			if changed {
				status = "Context compacted. Full history is still saved."
			}
			if _, err := fmt.Fprintln(out, status); err != nil {
				return err
			}
			continue
		case "/build", "/plan":
			mode := agent.Mode(prompt[1:])
			if current.Mode != mode {
				if _, err := branch.writer.Append("mode_change", mode); err != nil {
					return err
				}
				current.Mode = mode
			}
			continue
		}
		fields := strings.Fields(prompt)
		if fields[0] == "/run-extension" {
			if len(fields) != 2 {
				fmt.Fprintln(stderr, "gamma: usage: /run-extension NAME")
				continue
			}
			if current.Mode != agent.Build {
				fmt.Fprintln(stderr, "gamma: use /build before running a project extension")
				continue
			}
			runCtx, stop := interruptContext(ctx, interrupts)
			err := runProjectExtension(runCtx, branch.meta.Workdir, fields[1], func(ctx context.Context, action agent.Action) (bool, error) {
				return interactiveApproval(ctx, action, lines, out)
			})
			stop()
			if err != nil {
				fmt.Fprintln(stderr, "gamma:", terminalText(err.Error()))
			} else if _, err := fmt.Fprintln(out, "Project extension finished."); err != nil {
				return err
			}
			continue
		}
		if fields[0] == "/model" {
			candidate := current
			candidate.Prompt = ""
			switch len(fields) {
			case 2:
				candidate.Model = fields[1]
			case 3:
				candidate.Provider, candidate.Model = fields[1], fields[2]
				candidate.Recipient = ""
			default:
				fmt.Fprintln(stderr, "gamma: usage: /model [CONNECTION] MODEL")
				continue
			}
			next, destination, err := connectSelection(&candidate, len(fields) == 2, connect, stderr)
			if err != nil {
				fmt.Fprintln(stderr, "gamma:", terminalText(err.Error()))
				continue
			}
			if destination != "" && !branch.recipients[candidate.recipientKey()] {
				ok, err := confirmRecipient(ctx, out, lines, interrupts, destination)
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
			}
			if _, err := branch.writer.Append("session_selection", candidate); err != nil {
				return err
			}
			current, provider = candidate, next
			branch.recipients[candidate.recipientKey()] = true
			continue
		}
		if provider == nil {
			provider, _, err = connectSelection(&current, true, connect, stderr)
			if err != nil {
				return err
			}
		}
		req := agent.Request{Prompt: prompt}
		if *projectFiles {
			req, err = projectPrompt(branch.meta.Workdir, prompt)
			if err != nil {
				fmt.Fprintln(stderr, "gamma:", terminalText(err.Error()))
				continue
			}
		}
		current.Prompt = req.Prompt
		opts := agent.Options{
			Workdir: branch.meta.Workdir, Mode: current.Mode, Web: web, Permissions: permissions,
			HostedWebSearch: *hostedWeb,
			Approve: func(ctx context.Context, action agent.Action) (bool, error) {
				return interactiveApproval(ctx, action, lines, out)
			},
		}
		err = runInteractiveTurn(ctx, interrupts, &branch, current, opts, req, provider, connect, out, stderr)
		provider = nil
		if err != nil {
			fmt.Fprintln(stderr, "gamma:", terminalText(err.Error()))
		}
		if _, err := fmt.Fprintln(out); err != nil {
			return err
		}
		if err := branch.reload(); err != nil {
			return err
		}
	}
}

func confirmRecipient(ctx context.Context, out io.Writer, lines <-chan inputLine, interrupts <-chan os.Signal, destination string) (bool, error) {
	if _, err := fmt.Fprintf(out, "\nSend branch history to %q? It may include code and tool output. Type yes to approve, or press Enter to decline: ", destination); err != nil {
		return false, err
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-interrupts:
		return false, nil
	case line, ok := <-lines:
		if !ok || line.err != nil || !strings.EqualFold(strings.TrimSpace(line.text), "yes") {
			return false, line.err
		}
		select {
		case <-interrupts:
			return false, nil
		default:
			return ctx.Err() == nil, ctx.Err()
		}
	}
}

type inputLine struct {
	text string
	err  error
}

func readInteractiveLines(ctx context.Context, in io.Reader) <-chan inputLine {
	lines := make(chan inputLine)
	go func() {
		defer close(lines)
		scanner := bufio.NewScanner(in)
		for scanner.Scan() {
			select {
			case lines <- inputLine{text: scanner.Text()}:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case lines <- inputLine{err: err}:
			case <-ctx.Done():
			}
		}
	}()
	return lines
}

func interruptContext(ctx context.Context, interrupts <-chan os.Signal) (context.Context, func()) {
	turnCtx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-interrupts:
			cancel()
		case <-turnCtx.Done():
		}
	}()
	return turnCtx, func() {
		cancel()
		<-stopped
	}
}

func runInteractiveTurn(ctx context.Context, interrupts <-chan os.Signal, branch *savedBranch, current savedTurn,
	opts agent.Options, req agent.Request, provider agent.Provider, connect providerFactory, out, stderr io.Writer) error {
	turnCtx, stop := interruptContext(ctx, interrupts)
	defer stop()
	if err := branch.prepareContext(turnCtx, &req, current, connect, stderr); err != nil {
		return err
	}
	return branch.run(turnCtx, current, opts, req, provider, func(event agent.Event) error {
		switch event.Type {
		case "text":
			_, err := io.WriteString(out, terminalText(event.Text))
			return err
		case "tool_call_start":
			_, err := fmt.Fprintf(out, "\n[%s]\n", terminalText(event.Call.Name))
			return err
		case "hosted_web_search":
			return printHostedWeb(out, event.HostedWeb)
		case "permission_decision":
			if !event.Permission.Allowed {
				_, err := fmt.Fprintf(out, "\n[%s: %s]\n", terminalText(event.Permission.Tool), terminalText(event.Permission.Reason))
				return err
			}
		}
		return nil
	}, stderr, false)
}

func printHostedWeb(out io.Writer, activity *agent.HostedWebActivity) error {
	if _, err := fmt.Fprintf(out, "\n[OpenAI hosted web: %s]\n", terminalText(activity.Action)); err != nil {
		return err
	}
	for _, source := range activity.Sources {
		if _, err := fmt.Fprintln(out, terminalText(source)); err != nil {
			return err
		}
	}
	return nil
}

func terminalText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text)
}
