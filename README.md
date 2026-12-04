# Gamma

Gamma is a local, open-source coding agent harness for macOS and Linux, designed to run as one Go binary without a daemon.

Use Plan to read code, inspect Git history, and look up documentation. Switch to Build in the same session when you're ready to edit files or run commands. Gamma is designed to work with multiple model providers, including custom OpenAI-compatible endpoints, and to load MCP tools and binary plugins without rebuilding.

**Status:** The first headless slice runs with deterministic offline providers. There is no release or live model connection yet. See the [v1 specifications](docs/spec/README.md) for the rest of the planned behavior.

## Run from source

With Go 1.25 or later, build `gamma` and run a prompt:

```sh
go build -o gamma ./cmd/gamma
./gamma run 'Hello Gamma'
```

With `git` on `PATH`, try the offline Git demo from the current directory or select a working directory with `--repo`:

```sh
./gamma run --provider git-demo --repo /path/to/repository 'What changed?'
./gamma run --json --provider git-demo --repo /path/to/repository 'What changed?'
```

Plain output streams text; `--json` streams newline-delimited `text`, `tool_call_start`, and `tool_call_result` events. Neither provider needs network access or API keys. `git_status` takes no model-supplied arguments, does not refresh the index on disk, and ignores changes inside submodules. It skips user and system Git config and refuses repository clean/process filters rather than running them. This is not an OS sandbox: use an isolated environment for untrusted repositories whose files or configuration can change concurrently.

Run the offline tests with `go test ./...` (installed Git required).

## License

[MIT](LICENSE)
