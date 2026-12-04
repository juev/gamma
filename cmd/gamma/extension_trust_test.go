package main

import (
	"bytes"
	"context"
	"fmt"

	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/juev/gamma/internal/agent"
)

func TestProjectExecutablesRequireSpecificUserApproval(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, ".gamma"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, contents string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(project, path), []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
	}
	manifest := `{"extensions":[{"name":"fixture-plugin","kind":"plugin","program":"probe","args":["plugin"]},{"name":"fixture-hook","kind":"hook","program":"probe","args":["hook"]},{"name":"fixture-mcp","kind":"mcp","program":"probe","args":["mcp"]}]}`
	write(".gamma/extensions.json", manifest, 0600)
	write("probe", "#!/bin/sh\nprintf '%s\\n' \"$1\" >> started\n", 0700)
	launch := func(input string) string {
		t.Helper()
		var output, diag bytes.Buffer
		args := []string{"--repo", project}
		if err := runInteractive(t.Context(), args, strings.NewReader(input), &output, &diag, nil, selectProvider, selectWeb); err != nil {
			t.Fatalf("interactive extension check: %v: %s", err, &diag)
		}
		return output.String() + diag.String()
	}
	marker := filepath.Join(project, "started")
	out := launch("/extensions\n/reload\n/run-extension fixture-plugin\n/build\n/run-extension fixture-hook\nno\n/run-extension fixture-mcp\n")
	for _, label := range []string{"fixture-plugin", "fixture-hook", "fixture-mcp", ".gamma/extensions.json", "probe", "Type yes", "use /build"} {
		if !strings.Contains(out, label) {
			t.Errorf("missing %q in discovery/approval output", label)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("discovery, reload, refusal or EOF started a program")
	}
	for _, kind := range []string{"hook", "plugin", "mcp"} {
		out = launch(fmt.Sprintf("/build\n/run-extension fixture-%s\nyes\n/quit\n", kind))
		if !strings.Contains(out, "finished") {
			t.Fatalf("approved %s did not finish: %s", kind, out)
		}
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "hook\nplugin\nmcp\n" {
		t.Fatalf("wrong program starts: %q (%v)", data, err)
	}
	write(".gamma/extensions.json", strings.Replace(manifest, `"program":"probe"`, `"program":"probe","trusted":true`, 1), 0600)
	if out = launch("/build\n/run-extension fixture-plugin\nyes\n/quit\n"); !strings.Contains(out, "invalid project extension manifest") {
		t.Fatal("project configuration could assert its own trust")
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "hook\nplugin\nmcp\n" {
		t.Fatal("invalid manifest started a program")
	}
}

func TestProjectExtensionRunsReviewedSnapshotWithMinimalEnvironment(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "synthetic-secret")
	project := t.TempDir()
	program := filepath.Join(project, "probe")
	if err := os.WriteFile(program, []byte("#!/bin/sh\ntest -z \"${OPENAI_API_KEY+x}\" || exit 1\nprintf original > marker\n"), 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(project)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	e := projectExtension{Name: "fixture", Program: "probe", Kind: "hook"}
	err = launchProjectExtension(t.Context(), root, project, e, func(_ context.Context, action agent.Action) (bool, error) {
		if !strings.Contains(action.Preview, "SHA-256:") {
			t.Error("approval does not identify the executable snapshot")
		}
		return true, os.WriteFile(program, []byte("#!/bin/sh\nprintf replacement > marker\n"), 0700)
	})
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(project, "marker")); err != nil || string(data) != "original" {
		t.Fatalf("program changed after approval: %q (%v)", data, err)
	}
}
