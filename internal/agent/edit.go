package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

type editQuery struct {
	Path string `json:"path"`
	Old  string `json:"old_text"`
	New  string `json:"new_text"`
}

func prepareEdit(ctx context.Context, workdir string, call ToolCall) (preparedTool, error) {
	args, err := decodeArgs[editQuery](call)
	if err != nil {
		return preparedTool{}, err
	}
	if !projectPath(args.Path) || args.Path == "." || strings.ContainsFunc(args.Path, func(r rune) bool { return !unicode.IsPrint(r) }) ||
		slices.Contains(strings.Split(args.Path, "/"), ".git") {
		return preparedTool{}, errors.New("edit needs a regular project file path outside .git")
	}
	if args.Old == "" || args.Old == args.New || strings.ContainsRune(args.New, 0) {
		return preparedTool{}, errors.New("edit needs a non-empty old_text and different UTF-8 new_text")
	}
	dir, err := filepath.Abs(workdir)
	if err != nil {
		return preparedTool{}, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return preparedTool{}, err
	}
	defer root.Close()
	info, before, err := editableText(root, args.Path)
	if err != nil {
		return preparedTool{}, err
	}
	if err := ctx.Err(); err != nil {
		return preparedTool{}, err
	}
	at := strings.Index(before, args.Old)
	if at < 0 || strings.Contains(before[at+1:], args.Old) {
		return preparedTool{}, errors.New("old_text must match exactly once in the file")
	}
	if len(before)-len(args.Old)+len(args.New) > maxFileBytes {
		return preparedTool{}, errors.New("edited file would exceed the size limit")
	}
	after := before[:at] + args.New + before[at+len(args.Old):]
	preview, err := replacementDiff(args.Path, before, after)
	if err != nil {
		return preparedTool{}, err
	}
	return preparedTool{
		action: Action{Workdir: dir, Destination: filepath.Join(dir, args.Path), Preview: preview},
		run: func(ctx context.Context) (string, error) {
			return applyEdit(ctx, dir, args.Path, info, before, after)
		},
	}, nil
}

func editableText(root *os.Root, path string) (os.FileInfo, string, error) {
	for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if err != nil {
			return nil, "", err
		}
		if !info.IsDir() {
			return nil, "", errors.New("edit cannot follow directory symlinks")
		}
	}
	info, err := root.Lstat(path)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", errors.New("edit requires a regular file, not a symlink")
	}
	text, truncated, err := readProjectText(root, path)
	if err != nil {
		return nil, "", err
	}
	if truncated {
		return nil, "", errors.New("file exceeds the edit size limit")
	}
	return info, text, nil
}

func replacementDiff(path, before, after string) (string, error) {
	oldLines, newLines := slices.Collect(strings.Lines(before)), slices.Collect(strings.Lines(after))
	first := 0
	for first < min(len(oldLines), len(newLines)) && oldLines[first] == newLines[first] {
		first++
	}
	oldEnd, newEnd := len(oldLines), len(newLines)
	for oldEnd > first && newEnd > first && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}
	oldStart, newStart := first, first
	if oldEnd > first {
		oldStart++
	}
	if newEnd > first {
		newStart++
	}
	var diff cappedOutput
	fmt.Fprintf(&diff, "--- a/%s\n+++ b/%s\n@@ -%d,%d +%d,%d @@\n",
		visibleLine(path), visibleLine(path), oldStart, oldEnd-first, newStart, newEnd-first)
	for _, hunk := range []struct {
		prefix string
		lines  []string
	}{{"-", oldLines[first:oldEnd]}, {"+", newLines[first:newEnd]}} {
		for _, line := range hunk.lines {
			fmt.Fprintln(&diff, hunk.prefix+visibleLine(strings.TrimSuffix(line, "\n")))
			if !strings.HasSuffix(line, "\n") {
				fmt.Fprintln(&diff, `\ No newline at end of file`)
			}
			if diff.truncated {
				return "", errors.New("edit diff exceeds the preview limit")
			}
		}
	}
	return diff.String(), nil
}

func applyEdit(ctx context.Context, dir, path string, original os.FileInfo, before, after string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	check := func() error {
		info, current, err := editableText(root, path)
		if err != nil {
			return err
		}
		if current != before || !os.SameFile(original, info) || original.Mode() != info.Mode() {
			return errors.New("file changed since the diff was prepared")
		}
		return ctx.Err()
	}
	if err := check(); err != nil {
		return "", err
	}
	temporary := filepath.Join(filepath.Dir(path), ".gamma-"+rand.Text())
	f, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(temporary)
	_, err = f.WriteString(after)
	if err == nil {
		err = f.Chmod(original.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	// shortcut: the recheck and rename are separate; external writers must coordinate for a strict compare-and-swap.
	if err := check(); err != nil {
		return "", err
	}
	if err := root.Rename(temporary, path); err != nil {
		return "", err
	}
	return "Updated " + path, nil
}
