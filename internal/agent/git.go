package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func gitCommand(ctx context.Context, repo string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = repo
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1",
	}
	return cmd
}

func refuseGitFilters(ctx context.Context, repo, name string) error {
	// Working-tree inspection can hash files, invoking clean or process filters.
	// shortcut: assumes stable repository config; use OS isolation for concurrent untrusted writers.
	keys, err := gitCommand(ctx, repo, "config", "--includes", "--name-only", "--get-regexp", `^filter\..*\.(clean|process)$`).Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1 || len(exit.Stderr) != 0) {
		return gitFailure(name, err, nil)
	}
	if len(keys) > 0 {
		return fmt.Errorf("%s refuses repositories with Git clean or process filters", name)
	}
	return nil
}

func gitStatus(ctx context.Context, repo string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := refuseGitFilters(ctx, repo, "git_status"); err != nil {
		return "", err
	}
	return inspectGit(ctx, repo, "git_status", "status", "--porcelain=v1",
		"--untracked-files=normal", "--ignore-submodules=dirty", "--no-renames", "--")
}

func inspectGit(ctx context.Context, repo, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	flags := []string{"--no-optional-locks", "--no-pager", "--literal-pathspecs", "-c", "core.fsmonitor=false",
		"-c", "color.ui=false", "-c", "submodule.recurse=false"}
	cmd := gitCommand(ctx, repo, append(flags, args...)...)
	var output, diagnostics cappedOutput
	cmd.Stdout, cmd.Stderr = &output, &diagnostics
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", gitFailure(name, err, diagnostics.buf.Bytes())
	}
	return output.String(), nil
}

func gitFailure(name string, err error, stderr []byte) error {
	var exit *exec.ExitError
	if stderr == nil && errors.As(err, &exit) {
		stderr = exit.Stderr
	}
	if len(stderr) > 0 {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(stderr)))
	}
	return fmt.Errorf("%s: %w", name, err)
}

var (
	revisionName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./~^-]{0,255}$`)
	commitID     = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)
)

func resolveCommit(ctx context.Context, repo, name, revision string) (string, error) {
	if revision == "" {
		revision = "HEAD"
	}
	if !revisionName.MatchString(revision) {
		return "", errors.New("invalid commit revision")
	}
	output, err := inspectGit(ctx, repo, name, "rev-parse", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return "", err
	}
	hash := strings.TrimSpace(output)
	if !commitID.MatchString(hash) {
		return "", errors.New("git returned an invalid commit ID")
	}
	return hash, nil
}

func gitPaths(path string) ([]string, error) {
	if path == "" {
		return []string{"--"}, nil
	}
	if !projectPath(path) {
		return nil, errors.New("path must be relative to the project")
	}
	return []string{"--", path}, nil
}

type diffQuery struct {
	Path   string `json:"path"`
	Staged bool   `json:"staged"`
}

func gitDiff(ctx context.Context, repo string, query diffQuery) (string, error) {
	paths, err := gitPaths(query.Path)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	args := []string{"diff", "--patch", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=all"}
	if query.Staged {
		args = append(args, "--cached")
	} else if err := refuseGitFilters(ctx, repo, "git_diff"); err != nil {
		return "", err
	}
	return inspectGit(ctx, repo, "git_diff", append(args, paths...)...)
}

type commitQuery struct {
	Path     string `json:"path"`
	Revision string `json:"revision"`
}

type logQuery struct {
	commitQuery
	Limit *int `json:"limit"`
}

func gitLog(ctx context.Context, repo string, query logQuery) (string, error) {
	paths, err := gitPaths(query.Path)
	if err != nil {
		return "", err
	}
	limit, err := resultLimit(query.Limit)
	if err != nil {
		return "", err
	}
	revision, err := resolveCommit(ctx, repo, "git_log", query.Revision)
	if err != nil {
		return "", err
	}
	args := []string{"log", "--no-show-signature", "--no-notes", "--no-decorate", "--no-ext-diff", "--no-textconv",
		"--format=%H %s", "--max-count=" + strconv.Itoa(limit), revision}
	return inspectGit(ctx, repo, "git_log", append(args, paths...)...)
}

func gitShow(ctx context.Context, repo string, query commitQuery) (string, error) {
	if query.Revision == "" {
		return "", errors.New("revision is required")
	}
	paths, err := gitPaths(query.Path)
	if err != nil {
		return "", err
	}
	revision, err := resolveCommit(ctx, repo, "git_show", query.Revision)
	if err != nil {
		return "", err
	}
	args := []string{"show", "--format=fuller", "--patch", "--no-show-signature", "--no-notes", "--no-decorate",
		"--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=all", revision}
	return inspectGit(ctx, repo, "git_show", append(args, paths...)...)
}

type blameQuery struct {
	commitQuery
	lineRange
}

func gitBlame(ctx context.Context, repo string, query blameQuery) (string, error) {
	if !projectPath(query.Path) || query.Path == "." {
		return "", errors.New("a project-relative file path is required")
	}
	start, end, err := query.bounds()
	if err != nil {
		return "", err
	}
	revision, err := resolveCommit(ctx, repo, "git_blame", query.Revision)
	if err != nil {
		return "", err
	}
	lines := fmt.Sprintf("%d,%d", start, end)
	return inspectGit(ctx, repo, "git_blame", "blame", "--porcelain", "--no-textconv",
		"-L", lines, revision, "--", query.Path)
}
