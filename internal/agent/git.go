package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func executeTool(ctx context.Context, repo string, call *ToolCall) ToolResult {
	result := ToolResult{ID: call.ID}
	switch {
	case call.Name != "git_status":
		result.Error = "unknown tool: " + call.Name
	case len(call.Args) != 0:
		result.Error = "git_status takes no arguments"
	default:
		output, err := gitStatus(ctx, repo)
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		if err != nil {
			result.Error = err.Error()
		} else {
			result.Output = output
		}
	}
	return result
}

func gitStatus(ctx context.Context, repo string) (string, error) {
	git := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = repo
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "LC_ALL=C",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1",
		}
		return cmd
	}

	// Status can hash files while refreshing stat data, which can run clean filters.
	// shortcut: assumes stable repository config; use OS isolation for concurrent untrusted writers.
	keys, err := git("config", "--includes", "--name-only", "--get-regexp", `^filter\..*\.(clean|process)$`).Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1 || len(exit.Stderr) != 0) {
		return "", gitFailure(err)
	}
	if len(keys) > 0 {
		return "", errors.New("git_status refuses repositories with Git clean or process filters")
	}

	output, err := git("--no-optional-locks", "--no-pager", "-c", "core.fsmonitor=false",
		"status", "--porcelain=v1", "--untracked-files=normal", "--ignore-submodules=dirty", "--no-renames", "--").Output()
	if err != nil {
		return "", gitFailure(err)
	}
	return string(output), nil
}

func gitFailure(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return fmt.Errorf("git_status: %w: %s", err, strings.TrimSpace(string(exit.Stderr)))
	}
	return fmt.Errorf("git_status: %w", err)
}
