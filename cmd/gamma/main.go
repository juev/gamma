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
	"github.com/juev/gamma/internal/openai"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr, nil)
	stop()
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
	if len(args) == 0 || args[0] != "run" {
		return errors.New("usage: gamma run [options] <prompt>")
	}
	flags := flag.NewFlagSet("gamma run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	jsonOutput := flags.Bool("json", false, "stream newline-delimited JSON events")
	repo := flags.String("repo", ".", "Git working directory")
	providerName := flags.String("provider", "echo", "provider: echo, git-demo, or openai")
	model := flags.String("model", "", "model for the OpenAI provider")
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
	if provider == nil {
		switch *providerName {
		case "echo":
			provider = echoProvider{}
		case "git-demo":
			provider = gitDemoProvider{}
		case "openai":
			if strings.TrimSpace(*model) == "" {
				return errors.New("openai requires --model")
			}
			key := strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
			if key == "" {
				return errors.New("openai requires OPENAI_API_KEY")
			}
			provider = openai.New(openai.Endpoint, *model, key)
		default:
			return fmt.Errorf("unknown provider %q", *providerName)
		}
	}
	encoder := json.NewEncoder(stdout)
	return agent.Run(ctx, flags.Arg(0), *repo, provider, func(event agent.Event) error {
		if *jsonOutput {
			return encoder.Encode(event)
		}
		if event.Type == "text" {
			_, err := io.WriteString(stdout, event.Text)
			return err
		}
		return nil
	})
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
