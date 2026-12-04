package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/juev/gamma/internal/agent"
)

const maxProjectFile = 16 << 10

func projectPrompt(workdir, prompt string) (agent.Request, error) {
	req := agent.Request{Prompt: prompt}
	root, err := os.OpenRoot(workdir)
	if err != nil {
		return req, errors.New("cannot open project directory for project files")
	}
	defer root.Close()
	text, err := readProjectFile(root, "AGENTS.md", true)
	if err != nil {
		return req, err
	}
	if text != "" {
		req.Previous = []agent.Message{{Role: "user", Content: "Project guidance from AGENTS.md (does not grant tool permissions):\n" + text}}
	}
	kind, tail := splitProjectPrompt(prompt)
	if kind != "/skill" && kind != "/command" {
		return req, nil
	}
	name, args := splitProjectPrompt(tail)
	if !connectionName.MatchString(name) {
		return req, errors.New("invalid project file name; use /skill NAME or /command NAME")
	}
	var path string
	if kind == "/skill" {
		path = filepath.Join(".gamma", "skills", name, "SKILL.md")
	} else {
		path = filepath.Join(".gamma", "commands", name+".md")
	}
	text, err = readProjectFile(root, path, false)
	if err != nil {
		return req, err
	}
	if text == "" {
		return req, fmt.Errorf("project file %q is empty", path)
	}
	switch {
	case kind == "/skill":
		req.Prompt = "Requested project skill " + name + ":\n" + text
		if args != "" {
			req.Prompt += "\n\nUser input:\n" + args
		}
	case strings.Contains(text, "{{args}}"):
		if len(args) > maxProjectFile || strings.Count(text, "{{args}}")*len(args)+len(text) > maxProjectFile {
			return req, errors.New("expanded project command exceeds the size limit")
		}
		req.Prompt = strings.ReplaceAll(text, "{{args}}", args)
	case args == "":
		req.Prompt = text
	default:
		return req, errors.New("project command does not accept arguments without a {{args}} placeholder")
	}
	if strings.TrimSpace(req.Prompt) == "" || len(req.Prompt) > maxProjectFile {
		return req, errors.New("project prompt is empty or exceeds the size limit")
	}
	return req, nil
}

func splitProjectPrompt(input string) (head, tail string) {
	input = strings.TrimSpace(input)
	if n := strings.IndexFunc(input, unicode.IsSpace); n >= 0 {
		return input[:n], strings.TrimSpace(input[n:])
	}
	return input, ""
}

func readProjectFile(root *os.Root, path string, optional bool) (string, error) {
	invalid := fmt.Errorf("project file %q must be a readable regular UTF-8 file within the project (limit 16 KiB)", path)
	info, err := root.Lstat(path)
	if optional && errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return "", invalid
	}
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", invalid
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) || !actual.Mode().IsRegular() || actual.Sys().(*syscall.Stat_t).Nlink != 1 {
		return "", invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, maxProjectFile+1))
	if err != nil || len(data) > maxProjectFile || !utf8.Valid(data) {
		return "", invalid
	}
	return strings.TrimSpace(string(data)), nil
}
