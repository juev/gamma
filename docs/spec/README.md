# Gamma v1

Status: target specification. See the [project README](../../README.md) for the implemented subset.
Source: agreed Gamma design decisions.

Gamma is a local, open-source coding agent harness. Users choose a model, investigate a repository in Plan, agree on changes, and continue in Build. Gamma manages context, sessions, tool calls, and permissions independently of the model.

Gamma uses a Go core and defines its own extension contract. Pi and OpenCode guide its behavior; their plugin formats are outside the contract. Gamma runs on macOS and Linux without requiring Python, Node, or a daemon. Requests to cloud models go directly to the chosen provider.

## Contracts

| Document | Scope |
|---|---|
| [Runtime and clients](runtime.md) | Agent turns, CLI, TUI, ACP, cancellation, and delegation |
| [Sessions and context](sessions.md) | On-disk history, branching, resuming, and compaction |
| [Tools and permissions](tools.md) | Plan/Build, Git, web, approvals, and external isolation |
| [Providers](providers.md) | API keys, OAuth, custom endpoints, and model switching |
| [Extensions](extensions.md) | MCP, executable plugins, reloads, and TUI integration |
| [Hooks](hooks.md) | Built-in handlers and a map of public OpenCode V2 and Pi events |

## End-to-end acceptance

1. Open a repository in Plan. The agent reads code, finds a related commit through Git, and checks web documentation. An attempted edit or arbitrary `shell` call is rejected.
2. Branch history from the agreed plan, switch the branch to Build, and select another model. If the context has a new recipient, Gamma asks before sending it.
3. The model proposes an edit or command subject to approval. The user sees the exact action, approves it, and gets the result in the session.
4. Close the client and later reopen the branch. History and mode are restored. An action with an unknown outcome is not repeated.
5. Connect an MCP server and, independently, load a binary plugin in the open TUI. Both extensions are available without rebuilding Gamma. A failed plugin update leaves the working version active.
