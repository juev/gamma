package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

type shellQuery struct {
	Command string `json:"command"`
}

func prepareShell(_ context.Context, workdir string, call ToolCall) (preparedTool, error) {
	args, err := decodeArgs[shellQuery](call)
	if err != nil {
		return preparedTool{}, err
	}
	if strings.TrimSpace(args.Command) == "" || len(args.Command) > 32768 || strings.ContainsRune(args.Command, 0) {
		return preparedTool{}, errors.New("shell requires a non-empty command of at most 32768 bytes")
	}
	dir, err := filepath.Abs(workdir)
	if err != nil {
		return preparedTool{}, err
	}
	return preparedTool{
		action: Action{Workdir: dir, Preview: "/bin/sh -c " + strconv.Quote(args.Command)},
		run:    func(ctx context.Context) (string, error) { return runShell(ctx, dir, args.Command) },
	}, nil
}

func runShell(ctx context.Context, dir, command string) (string, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "OPENAI_API_KEY=") || strings.HasPrefix(entry, "DEEPSEEK_API_KEY=") ||
			strings.HasPrefix(entry, "ANTHROPIC_API_KEY=") || strings.HasPrefix(entry, "GAMMA_KEY_")
	})
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		} else {
			return err
		}
	}
	cmd.WaitDelay = time.Second
	var output cappedOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("shell: %w\n%s", err, output.String())
	}
	return output.String(), nil
}

func visibleLine(line string) string {
	var out strings.Builder
	for _, r := range line {
		switch {
		case r == '\\':
			out.WriteString(`\\`)
		case r == '\t':
			out.WriteString(`\t`)
		case !unicode.IsPrint(r):
			quoted := strconv.QuoteRuneToASCII(r)
			out.WriteString(quoted[1 : len(quoted)-1])
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}
