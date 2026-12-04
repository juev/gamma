package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/juev/gamma/internal/agent"
)

const extensionManifest = ".gamma/extensions.json"

type projectExtension struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Program string   `json:"program"`
	Args    []string `json:"args"`
}

func projectExtensions(root *os.Root) ([]projectExtension, error) {
	text, err := readProjectFile(root, extensionManifest, true)
	if err != nil || text == "" {
		return nil, err
	}
	var config struct {
		Extensions []projectExtension `json:"extensions"`
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	invalid := errors.New("invalid project extension manifest")
	if decoder.Decode(&config) != nil || config.Extensions == nil || decoder.Decode(new(any)) != io.EOF || len(config.Extensions) > 64 {
		return nil, invalid
	}
	seen := make(map[string]bool, len(config.Extensions))
	for _, e := range config.Extensions {
		if !connectionName.MatchString(e.Name) || seen[e.Name] || !filepath.IsLocal(e.Program) ||
			filepath.Clean(e.Program) != e.Program || strings.ContainsRune(e.Program, 0) || len(e.Args) > 64 {
			return nil, invalid
		}
		switch e.Kind {
		case "plugin", "hook", "mcp":
		default:
			return nil, invalid
		}
		for _, arg := range e.Args {
			if strings.ContainsRune(arg, 0) {
				return nil, invalid
			}
		}
		seen[e.Name] = true
	}
	return config.Extensions, nil
}

func listProjectExtensions(workdir string, out io.Writer) error {
	root, err := os.OpenRoot(workdir)
	if err != nil {
		return errors.New("could not open project for extension discovery")
	}
	defer root.Close()
	extensions, err := projectExtensions(root)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Source: %q (no programs started)\n", filepath.Join(workdir, extensionManifest)); err != nil {
		return err
	}
	for _, e := range extensions {
		if _, err := fmt.Fprintf(out, "%s %s — %q\n", e.Kind, e.Name, e.Program); err != nil {
			return err
		}
	}
	return nil
}

func runProjectExtension(ctx context.Context, workdir, name string, approve func(context.Context, agent.Action) (bool, error)) error {
	root, err := os.OpenRoot(workdir)
	if err != nil {
		return errors.New("could not open project for extension discovery")
	}
	defer root.Close()
	extensions, err := projectExtensions(root)
	if err != nil {
		return err
	}
	for _, e := range extensions {
		if e.Name == name {
			return launchProjectExtension(ctx, root, workdir, e, approve)
		}
	}
	return errors.New("unknown project extension; use /extensions")
}

func launchProjectExtension(ctx context.Context, root *os.Root, workdir string, e projectExtension, approve func(context.Context, agent.Action) (bool, error)) error {
	if approve == nil {
		return errors.New("a user approval channel is required")
	}
	info, err := root.Lstat(e.Program)
	invalid := errors.New("project extension must be a regular executable inside the project (limit 64 MiB)")
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0100 == 0 || info.Size() > 64<<20 {
		return invalid
	}
	file, err := root.OpenFile(e.Program, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return invalid
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) || actual.Sys().(*syscall.Stat_t).Nlink != 1 {
		return invalid
	}
	dir, err := os.MkdirTemp("", "gamma-extension-")
	if err != nil {
		return errors.New("could not stage the project executable")
	}
	defer os.RemoveAll(dir)
	// Execute the snapshot shown to the user, not a second lookup in the project.
	path := filepath.Join(dir, "extension")
	copyFile, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return errors.New("could not stage the project executable")
	}
	digest := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(copyFile, digest), io.LimitReader(file, (64<<20)+1))
	closeErr := copyFile.Close()
	if copyErr != nil || closeErr != nil || n != actual.Size() || n == 0 || n > 64<<20 {
		return invalid
	}
	preview := fmt.Sprintf("Source: %q\nProgram: %q", filepath.Join(workdir, extensionManifest), filepath.Join(workdir, e.Program))
	for _, arg := range e.Args {
		preview += " " + strconv.Quote(arg)
	}
	preview += fmt.Sprintf("\nSHA-256: %x\nRuns with your OS permissions; not sandboxed.", digest.Sum(nil))
	ok, err := approve(ctx, agent.Action{Tool: e.Kind + " " + e.Name, Workdir: workdir, Preview: preview})
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("project extension not authorized")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, e.Args...)
	cmd.Dir = workdir
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		} else {
			return err
		}
	}
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fmt.Errorf("project extension exited with status %d", exit.ExitCode())
		}
		return errors.New("could not launch project extension")
	}
	return nil
}
