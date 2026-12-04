package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/juev/gamma/internal/agent"
	"github.com/juev/gamma/internal/anthropic"
	"github.com/juev/gamma/internal/openai"
)

func main() {
	args := os.Args[1:]
	var err error
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		interrupts := make(chan os.Signal, 1)
		signal.Notify(interrupts, os.Interrupt)
		err = runInteractive(context.Background(), args, os.Stdin, os.Stdout, os.Stderr, interrupts, selectProvider, selectWeb)
		signal.Stop(interrupts)
	} else {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		err = run(ctx, args, os.Stdout, os.Stderr, nil)
		stop()
	}
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "gamma: turn canceled")
		os.Exit(130)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "gamma:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, provider agent.Provider) error {
	if len(args) > 0 && args[0] == "auth" {
		if len(args) != 2 || args[1] != "openrouter" {
			return errors.New("usage: gamma auth openrouter")
		}
		return signInOpenRouter(ctx, stdout)
	}
	if len(args) > 0 && args[0] == "session" {
		return runSession(args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "run" {
		return errors.New("usage: gamma run [options] <prompt>, gamma session <history|fork>, or gamma auth openrouter")
	}
	flags := flag.NewFlagSet("gamma run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	jsonOutput := flags.Bool("json", false, "stream newline-delimited JSON events")
	repo := flags.String("repo", ".", "Git working directory")
	projectFiles := flags.Bool("project-files", false, "send project guidance and explicitly selected project files to the model")
	providerName := flags.String("provider", "echo", "built-in provider or named connection")
	model := flags.String("model", "", "model for the selected provider")
	webBackend := flags.String("web-backend", "default", "web backend: default or deepseek")
	hostedWeb := flags.Bool("hosted-web-search", false, "allow hosted search on supported OpenAI models when both web permissions allow")
	mode := flags.String("mode", string(agent.Plan), "mode for a new session: plan or build")
	permissions := make(permissions)
	flags.Func("permission", "override a tool policy: TOOL=allow, TOOL=ask, or TOOL=deny", permissions.set)
	save := flags.Bool("save", false, "save this turn to a new session")
	resume := flags.String("resume", "", "continue a saved session by ID")
	branchID := flags.String("branch", "", "select a saved branch when resuming")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 1 || strings.TrimSpace(flags.Arg(0)) == "" {
		return errors.New("run requires one non-empty prompt")
	}
	if *repo == "" {
		return errors.New("repo must not be empty")
	}
	var incompatible string
	flags.Visit(func(f *flag.Flag) {
		if *resume == "" && f.Name == "resume" {
			incompatible = "--resume requires a session ID"
		} else if *resume != "" && (f.Name == "save" && *save || f.Name == "repo" || f.Name == "provider" || f.Name == "model" || f.Name == "mode") {
			incompatible = fmt.Sprintf("--resume cannot be combined with --%s", f.Name)
		}
	})
	if incompatible != "" {
		return errors.New(incompatible)
	}
	if *branchID != "" && *resume == "" {
		return errors.New("--branch requires --resume")
	}
	if agent.Mode(*mode) != agent.Plan && agent.Mode(*mode) != agent.Build {
		return fmt.Errorf("unknown mode %q", *mode)
	}
	web, err := selectWeb(*webBackend)
	if err != nil {
		return err
	}

	req := agent.Request{Prompt: flags.Arg(0)}
	current := savedTurn{Prompt: req.Prompt, Provider: *providerName, Model: *model, Mode: agent.Mode(*mode)}
	workdir := *repo
	var branch savedBranch
	if *resume != "" {
		var err error
		branch, err = openSavedBranch(*resume, *branchID)
		if err != nil {
			return err
		}
		defer branch.writer.Close()
		current = branch.last
		workdir = branch.meta.Workdir
		for _, warning := range branch.unknown {
			fmt.Fprintln(stderr, "gamma:", warning)
		}
	}
	if *projectFiles {
		req, err = projectPrompt(workdir, req.Prompt)
		if err != nil {
			return err
		}
	}
	current.Prompt = req.Prompt
	if provider == nil {
		var err error
		provider, _, err = connectSelection(&current, *resume != "", selectProvider, stderr)
		if err != nil {
			return err
		}
	}
	encoder := json.NewEncoder(stdout)
	emit := func(event agent.Event) error {
		if *jsonOutput {
			return encoder.Encode(event)
		}
		if event.Type == "text" {
			_, err := io.WriteString(stdout, event.Text)
			return err
		}
		if event.Permission != nil && !event.Permission.Allowed {
			_, err := fmt.Fprintf(stderr, "gamma: %s: %s\n", terminalText(event.Permission.Tool), terminalText(event.Permission.Reason))
			return err
		}
		if event.HostedWeb != nil {
			return printHostedWeb(stdout, event.HostedWeb)
		}
		return nil
	}
	if *save {
		var err error
		branch, err = createSavedBranch(workdir)
		if err != nil {
			return err
		}
		defer branch.writer.Close()
	}
	opts := agent.Options{Workdir: workdir, Mode: current.Mode, Web: web, Permissions: permissions, HostedWebSearch: *hostedWeb}
	if branch.writer != nil {
		opts.Workdir = branch.meta.Workdir
		if err := branch.prepareContext(ctx, &req, current, selectProvider, stderr); err != nil {
			return err
		}
		return branch.run(ctx, current, opts, req, provider, emit, stderr, *save)
	}
	req.ContextWindow = current.window
	return agent.Run(ctx, opts, req, provider, emit)
}

func selectWeb(name string) (agent.WebOptions, error) {
	switch name {
	case "default":
		return agent.WebOptions{}, nil
	case "deepseek":
		key := strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
		if key == "" {
			return agent.WebOptions{}, errors.New("--web-backend deepseek requires DEEPSEEK_API_KEY")
		}
		return agent.WebOptions{DeepSeekKey: key}, nil
	default:
		return agent.WebOptions{}, fmt.Errorf("unknown web backend %q", name)
	}
}

func selectProvider(name, model string) (agent.Provider, error) {
	switch name {
	case "echo":
		return echoProvider{}, nil
	case "git-demo":
		return gitDemoProvider{}, nil
	case "anthropic":
		if strings.TrimSpace(model) == "" {
			return nil, errors.New("anthropic requires --model")
		}
		key := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
		if key == "" {
			return nil, errors.New("anthropic requires ANTHROPIC_API_KEY")
		}
		return anthropic.New(model, key), nil
	case "openai", "deepseek":
		if strings.TrimSpace(model) == "" {
			return nil, fmt.Errorf("%s requires --model", name)
		}
		endpoint, keyEnv := openai.Endpoint, "OPENAI_API_KEY"
		if name == "deepseek" {
			endpoint, keyEnv = "https://api.deepseek.com/responses", "DEEPSEEK_API_KEY"
		}
		key := strings.TrimSpace(os.Getenv(keyEnv))
		if key == "" {
			return nil, fmt.Errorf("%s requires %s", name, keyEnv)
		}
		return openai.New(endpoint, model, key), nil
	default:
		return nil, fmt.Errorf("unknown provider %q", name)
	}
}

type echoProvider struct{}

func (echoProvider) Stream(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
	if err := emit(agent.Event{Type: "text", Text: req.Prompt}); err != nil {
		return err
	}
	return emit(agent.Event{Type: "text", Text: "\n"})
}

type gitDemoProvider struct{}

func (gitDemoProvider) Stream(_ context.Context, req agent.Request, emit func(agent.Event) error) error {
	if len(req.History) == 0 {
		if err := emit(agent.Event{Type: "text", Text: req.Prompt + "\n"}); err != nil {
			return err
		}
		return emit(agent.Event{Type: "tool_call_start", Call: &agent.ToolCall{ID: "status-1", Name: "git_status"}})
	}
	result := req.History[len(req.History)-1].Result
	if result.Error != "" {
		return errors.New(result.Error)
	}
	if result.Output == "" {
		return emit(agent.Event{Type: "text", Text: "Working tree is clean.\n"})
	}
	return emit(agent.Event{Type: "text", Text: "Working tree changes:\n" + result.Output})
}
