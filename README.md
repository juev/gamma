# Gamma

Gamma is a local, open-source coding agent harness for macOS and Linux, designed to run as one Go binary without a daemon.

Use Plan to read code, inspect Git history, and look up documentation. Switch to Build in the same session when you're ready to edit files or run commands. Gamma is designed to work with multiple model providers, including custom OpenAI-compatible endpoints, and to load MCP tools and binary plugins without rebuilding.

**Status:** The terminal UI and headless CLI support deterministic offline providers and the OpenAI Responses API. There is no release yet. See the [v1 specifications](docs/spec/README.md) for the planned behavior and the [roadmap](docs/roadmap.md) for delivery milestones.

## Run from source

With Go 1.25 or later, build `gamma` and run a prompt:

```sh
go build -o gamma ./cmd/gamma
./gamma run 'Hello Gamma'
```

Run `./gamma` to start an interactive session in Plan. Enter a prompt, then use `/build` or `/plan` to change modes in the same conversation. Press `Ctrl+C` to cancel the active turn or enter `/quit` to exit. Gamma automatically saves the conversation and prints its ID on stderr. Run `./gamma --resume SESSION_ID` to reopen it, including its mode.

In Build, Gamma shows the exact proposed command or file diff before running it. Type `yes` to approve one action. A new headless session can use `gamma run --mode build`. Headless runs have no approval channel, so an action marked `ask` is skipped. Use `--permission TOOL=allow`, `--permission TOOL=ask`, or `--permission TOOL=deny` to set a rule for either client for the current launch.

With `git` on `PATH`, try the offline Git demo from the current directory or select a working directory with `--repo`:

```sh
./gamma run --provider git-demo --repo /path/to/repository 'What changed?'
./gamma run --json --provider git-demo --repo /path/to/repository 'What changed?'
```

Plain output streams text. With `--json`, each tool request gets a `permission_decision`. A `tool_call_start` precedes an admitted invocation; `tool_call_result` reports its outcome or explains why the request was refused. The offline providers need neither network access nor API keys. `git_status` takes no model-supplied arguments, does not refresh the index on disk, and ignores changes inside submodules. It skips user and system Git config and refuses repository clean/process filters rather than running them. This is not an OS sandbox: use an isolated environment for untrusted repositories whose files or configuration can change concurrently.

To use OpenAI, supply `OPENAI_API_KEY` in the environment and select a Responses API model with function calling enabled:

```sh
./gamma run --provider openai --model YOUR_MODEL --repo /path/to/repository 'Call git_status and tell me which files changed.'
```

This sends the prompt and any tool result (including file names) to `api.openai.com`. Gamma requests `store: false`; this does not override OpenAI's abuse-monitoring retention settings. The offline providers never use the key. GitHub Actions does not need it.

To use the same Responses adapter with DeepSeek, supply `DEEPSEEK_API_KEY` instead:

```sh
./gamma run --provider deepseek --model deepseek-flash --repo /path/to/repository 'Call git_status and tell me which files changed.'
```

This sends the prompt and tool results to `api.deepseek.com`, without using `OPENAI_API_KEY`. Selecting DeepSeek for model turns does not change the standalone web backend.

For Anthropic, supply `ANTHROPIC_API_KEY` and use `--provider anthropic --model YOUR_MODEL`. This sends the prompt and tool results to `api.anthropic.com` using the streaming Messages API. Gamma supports text and client-side tools on this connection; it does not select another credential or model on errors.

For OpenRouter, authorize Gamma once in a browser on the same machine:

```sh
./gamma auth openrouter
./gamma run --provider openrouter --model PROVIDER/MODEL 'Call git_status and describe the changes.'
```

Open the URL printed by `auth` and review the account and spending terms before approving. The sign-in listener is bound only to loopback. Gamma saves the returned OpenRouter API key in an owner-only file (`0600`) under `gamma/credentials` in the user configuration directory (`$XDG_CONFIG_HOME` if set). Keep that directory outside the project. Sessions store a fingerprint, not the key. The new key is used on future launches; signing in again replaces the saved key locally but does not revoke the old key at OpenRouter. Sessions pinned to a different key will not send history on resume. A revoked key fails explicitly without switching accounts. This flow does not take `OPENROUTER_API_KEY` from the environment.

Press `Ctrl+C` to cancel an active turn. Gamma stops the active HTTP request or Git command and exits with status 130 without starting another model step.

In Plan, `web_search` sends its query to Mwmbl and `web_fetch` reads a public URL directly. Neither requires a key. With `--web-backend deepseek`, the standalone DeepSeek APIs receive the query or URL instead. This requires `DEEPSEEK_API_KEY`, and successful requests can incur charges. The selection applies to the current launch.

`--hosted-web-search` is a separate, potentially billable option for `--provider openai` with `gpt-6.2-astra` or `gpt-5.4`. The model can search, open pages, and search within pages on the provider. Gamma omits the hosted tool if either `web_search` or `web_fetch` is set to `ask` or `deny`. The terminal and JSON stream report provider activity and links separately from standalone tool calls. The option is off by default and does not change the standalone web backend.

### Named Chat Completions connections

Define connections in `gamma/connections.json` under `$XDG_CONFIG_HOME` (or the OS user configuration directory when unset). Gamma does not discover connections in project files. For example:

```json
{
  "local": {"base_url": "http://127.0.0.1:11434/v1", "model": "YOUR_MODEL"},
  "remote": {"base_url": "https://example.com/v1", "model": "YOUR_MODEL", "key_env": "GAMMA_KEY_REMOTE"}
}
```

Select the name with `gamma run --provider local '…'` or `gamma --provider local`. `--model` overrides the configured default when starting a new session. Only the process environment supplies the optional key; use a separate `GAMMA_KEY_` variable for each keyed connection. Gamma never substitutes a built-in provider's key. Set `"text_only": true` for a model that can stream but cannot call tools. Endpoints must stream the Chat Completions protocol including `[DONE]`; plain HTTP is limited to literal loopback IPs and redirects are not followed.

A saved branch records its selected model and a recipient fingerprint, not its key. A changed endpoint under the same name cannot receive an existing branch's history just by resuming it.

In the interactive client, use `/model MODEL` on the same connection or `/model CONNECTION MODEL` to choose a different connection. Before sending existing history to a new recipient, Gamma shows the destination and asks for `yes`. Declining or supplying no answer leaves the selection unchanged. The new selection is saved on the branch and used by both clients on resume.

Use `/compact` to summarize older turns on the current connection. Full history remains in `gamma session history`. Gamma also compacts before the next turn when its projected context exceeds the selected model's local budget, including after switching to a smaller model. For named connections, set `"context_windows": {"YOUR_MODEL": 32768}` in the connection entry to enable this per model. The budget uses serialized bytes plus framing and output reserves as a conservative estimate, not the provider's tokenizer. If a recent turn or a single source turn cannot fit, Gamma reports the limit rather than silently trimming it. Summary requests may be billable and never advertise tools.

### Project instructions, skills, and prompts

Use `--project-files` on either client to include the workspace's root `AGENTS.md` as ordinary model context. Review the project before opting in: the selected model provider receives this text. The flag applies only to the current launch; reopening without it does not load the files.

With that flag enabled, `/skill review inspect errors` reads `.gamma/skills/review/SKILL.md` and appends the user's input. `/command review inspect errors` reads `.gamma/commands/review.md` and substitutes the input literally for `{{args}}`. Pass the entire slash command as one quoted prompt to `gamma run`. Skills and templates are plain UTF-8 Markdown, never executed. Gamma does not follow final-file symlinks, load files outside the selected workspace, or change tool permissions based on file content. Guidance is refreshed for each turn and is not written directly to the journal; an explicitly expanded skill or command is saved as the turn's prompt if session saving is enabled.

### Project executable declarations

In the interactive client, `/extensions` or `/reload` lists plugin, hook and local MCP declarations from `.gamma/extensions.json` without starting them. For an explicit launch check, enter `/build`, then `/run-extension NAME`. Gamma shows the manifest source, executable, arguments and digest before asking for `yes`. Only the selected executable runs, with your OS permissions; this is not a sandbox or an MCP/plugin connection. See [the manifest format](docs/spec/extensions.md#loading-and-reloading).

### Save and resume a CLI session

`gamma run` saves no history unless you ask it to. Start a saved session with `--save` and use the ID printed on stderr to continue:

```sh
./gamma run --save 'First prompt'
./gamma run --resume SESSION_ID 'Follow-up prompt'
```

Resuming uses the saved provider, model, mode, and working directory. Supply the provider's credentials again if needed. If a stopped turn left a tool call without a result, Gamma reports it on stderr and does not replay the call. JSON output on stdout keeps the same event format.

### Branch session history

Inspect the session history, fork from the latest completed turn or subsequent compaction checkpoint, and continue the new branch:

```sh
./gamma session history SESSION_ID
BRANCH_ID=$(./gamma session fork SESSION_ID)
./gamma run --resume SESSION_ID --branch "$BRANCH_ID" 'Explore another approach'
```

`session history` emits JSONL with each entry's `branch_id` and `id`. Use `session fork --branch BRANCH_ID --at ENTRY_ID SESSION_ID` to fork from a specific record in that journal. A fork shares the saved history through that record and does not copy the working directory. Forking before a compaction checkpoint retains the original model context.

Run `go test ./...` with Git installed. Tests use only temporary repositories and a local HTTP fixture; CI runs them with loopback as the only network interface.

## License

[MIT](LICENSE)
