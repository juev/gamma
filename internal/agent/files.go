package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"
)

const (
	maxFileBytes = 256 << 10
	maxOutput    = 64 << 10
	maxLineCount = 200
)

type lineRange struct {
	Start *int `json:"start_line"`
	End   *int `json:"end_line"`
}

func (r lineRange) bounds() (int, int, error) {
	start := 1
	if r.Start != nil {
		start = *r.Start
	}
	if start < 1 || start > 10000000 {
		return 0, 0, errors.New("invalid start_line")
	}
	end := start + maxLineCount - 1
	if r.End != nil {
		end = *r.End
	}
	if end < start || end-start >= maxLineCount {
		return 0, 0, fmt.Errorf("line range must contain 1 to %d lines", maxLineCount)
	}
	return start, end, nil
}

func projectPath(name string) bool {
	return name != "" && len(name) < 4096 && filepath.IsLocal(name) &&
		filepath.ToSlash(filepath.Clean(name)) == name && !strings.ContainsRune(name, 0)
}

func resultLimit(limit *int) (int, error) {
	if limit == nil {
		return 30, nil
	}
	if *limit < 1 || *limit > 100 {
		return 0, errors.New("limit must be between 1 and 100")
	}
	return *limit, nil
}

type fileQuery struct {
	Path string `json:"path"`
	lineRange
}

func readFile(ctx context.Context, dir string, args fileQuery) (string, error) {
	if !projectPath(args.Path) {
		return "", errors.New("path must be relative to the project")
	}
	start, end, err := args.bounds()
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	text, truncated, err := readProjectText(root, args.Path)
	if err != nil {
		return "", err
	}
	var out cappedOutput
	line := 0
	for textLine := range strings.Lines(text) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		line++
		if line > end {
			truncated = true
			break
		}
		if line >= start {
			fmt.Fprintf(&out, "%d:%s\n", line, strings.TrimSuffix(textLine, "\n"))
		}
	}
	if start > line && (start != 1 || truncated) {
		return "", errors.New("start_line is beyond the available text")
	}
	out.truncated = out.truncated || truncated
	return out.String(), nil
}

var errNotText = errors.New("not a regular UTF-8 text file")

func readProjectText(root *os.Root, name string) (string, bool, error) {
	info, err := root.Stat(name)
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, errNotText
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, errNotText
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return "", false, err
	}
	truncated := len(data) > maxFileBytes
	if truncated {
		end := maxFileBytes
		for end > maxFileBytes-utf8.UTFMax && !utf8.RuneStart(data[end]) {
			end--
		}
		data = data[:end]
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", false, errNotText
	}
	return string(data), truncated, nil
}

type searchQuery struct {
	Query string `json:"query"`
	Limit *int   `json:"limit"`
}

func findFiles(ctx context.Context, dir string, args searchQuery) (string, error) {
	return searchFiles(ctx, dir, args, false)
}

func searchText(ctx context.Context, dir string, args searchQuery) (string, error) {
	return searchFiles(ctx, dir, args, true)
}

var errSearchLimit = errors.New("search limit reached")

func searchFiles(ctx context.Context, dir string, args searchQuery, content bool) (string, error) {
	if args.Query == "" || len(args.Query) > 1024 || strings.ContainsAny(args.Query, "\x00\n") {
		return "", errors.New("query must be a non-empty literal of at most 1024 bytes on one line")
	}
	limit, err := resultLimit(args.Limit)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	var out cappedOutput
	var scanned, visited, matches int
	var partialFiles bool
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		visited++
		if visited > 10000 || scanned >= 16<<20 || matches >= limit || out.truncated {
			return errSearchLimit
		}
		if entry.Name() == ".git" && entry.IsDir() {
			return fs.SkipDir
		}
		if entry.Name() == ".git" || !entry.Type().IsRegular() {
			return nil
		}
		if !content {
			if strings.Contains(entry.Name(), args.Query) {
				fmt.Fprintf(&out, "%q\n", path)
				matches++
			}
			return nil
		}
		text, partial, err := readProjectText(root, path)
		if errors.Is(err, errNotText) || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		scanned += len(text)
		line := 0
		for textLine := range strings.Lines(text) {
			line++
			if strings.Contains(textLine, args.Query) {
				if matches >= limit || out.truncated {
					return errSearchLimit
				}
				fmt.Fprintf(&out, "%q:%d:%s\n", path, line, strings.TrimSuffix(textLine, "\n"))
				matches++
			}
		}
		partialFiles = partialFiles || partial
		return nil
	})
	if err != nil && !errors.Is(err, errSearchLimit) {
		return "", err
	}
	out.truncated = out.truncated || err != nil || partialFiles
	return out.String(), nil
}

type cappedOutput struct {
	buf       bytes.Buffer
	truncated bool
}

func (o *cappedOutput) Write(p []byte) (int, error) {
	n := min(len(p), maxOutput-o.buf.Len())
	o.truncated = o.truncated || n < len(p)
	o.buf.Write(p[:n])
	return len(p), nil
}

func (o *cappedOutput) String() string {
	text := strings.ToValidUTF8(o.buf.String(), "\uFFFD")
	if o.truncated {
		return text + "\n[output truncated]\n"
	}
	return text
}
