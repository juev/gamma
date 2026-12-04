# Extensions and TUI

Status: v1 target contract.
Source: agreed decisions on MCP, executable plugins, hooks, and TUI extensions.

| Task | Contract |
|---|---|
| Add an external tool or data source | [MCP](https://modelcontextprotocol.io/docs/learn/architecture), via local process or remote server |
| Add a model using an already supported API | [Connection configuration](providers.md) |
| Add a provider API or sign-in method | Executable plugin |
| React to an event or intercept an operation | [Built-in hooks](hooks.md), via command or plugin subscription |
| Add instructions, a skill, or a command template | Files |
| Extend the TUI and its actions | Executable plugin |

ACP connects an editor to Gamma. MCP connects external capabilities to the agent. Executable plugins extend Gamma itself.

## Loading and reloading

- **E1.** A plugin is a separate executable. Gamma communicates with it over versioned JSON-RPC on `stdio`. Plugins can use another language. Installing a prebuilt plugin requires no compiler, Python, Node, or Gamma rebuild.
- **E2.** Project configuration can declare an executable plugin or hook, but only the user can authorize its launch. Approved code runs with the user's rights. A separate process helps recover from a plugin crash; it does not sandbox the plugin. A project-defined local MCP process also requires trust before it can run.

  A project declares local programs in `.gamma/extensions.json`, for example `{"extensions":[{"name":"example","kind":"plugin","program":"bin/example","args":[]}]}`. Supported kinds are `plugin`, `hook`, and `mcp`. Programs are project-relative executable files. `/extensions` and `/reload` list declarations without starting anything. In Build, `/run-extension NAME` is a foreground launch check: Gamma shows the source, program, arguments and executable digest and requires explicit confirmation for every run. It runs a private snapshot of that executable with a minimal environment and no protocol input; it does not register capabilities, trigger hooks or connect MCP. The snapshot covers the executable, not interpreters, dependencies or other files that it may read.
- **E3.** `/reload` installs or updates a plugin in the open client. Gamma checks protocol compatibility and declared capabilities before switching. In-flight calls finish on the old version, and new calls use the new version. If activation fails, the working connection stays active and Gamma shows the reason. No rebuild or TUI restart is needed.
- **E4.** A plugin's calls to Gamma tools follow the same mode and permission checks as other calls. A plugin cannot register an exception to that policy.

## TUI integration

- **E5.** Plugins can add panels, dialogs, status items, slash commands, actions, and key bindings. They describe the interface and receive user actions over RPC. Gamma owns rendering and input routing. The plugin contract does not depend on the TUI library or its internal objects.
- **E6.** Stopping or replacing a plugin removes its subscriptions and owned UI elements. Commands that do not need a TUI can run through other clients. Panels and key bindings are TUI features.

## File-based extensions

- **E7.** With `--project-files`, Gamma reads `AGENTS.md` from the selected working directory before replaying earlier turns. There is no parent, home or nested instruction search. On resume the journal's working directory remains the discovery root. Missing `AGENTS.md` is allowed and reopening reads current files.
- **E8.** `/skill NAME [INPUT]` reads `.gamma/skills/NAME/SKILL.md`; `/command NAME [INPUT]` reads `.gamma/commands/NAME.md`. The explicit command selects the namespace when names match. Interactive built-ins take precedence; expanded text is not reinterpreted as a slash command. Only templates containing `{{args}}` accept input. Each file and expanded prompt is limited to 16 KiB. Discovery and expansion neither execute code nor modify mode, scope or permissions.

## Acceptance

- **E1–E4.** Connect an MCP tool and then a binary provider in an open TUI. Project-defined programs do not start without consent. An incompatible update leaves a working plugin in place; a compatible update applies to the next call.
- **E5–E6.** A plugin shows the active branch in the status bar, opens the branch tree on a key press, and receives the selected branch. Unloading the plugin removes its UI and key binding while leaving the session available.
