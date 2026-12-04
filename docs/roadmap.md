# Gamma v1 Roadmap

The [v1 specifications](spec/README.md) define Gamma's behavior. This roadmap gives the delivery order and the scenario that closes each milestone. GitHub Milestones and Issues track active work.

| Milestone | Depends on | Acceptance |
|---|---|---|
| [M1: First agent turn](https://github.com/juev/gamma/milestone/1) | — | Stream an answer through the Responses adapter, complete a `git_status` tool call, and verify cancellation. CI runs the scenario with a test provider and no secrets. The [live DeepSeek run](https://github.com/juev/gamma/issues/4) satisfied live acceptance; [the production adapter smoke check](https://github.com/juev/gamma/issues/7) is tracked in M4. |
| [M2: Sessions, branching, and recovery](https://github.com/juev/gamma/milestone/2) | M1 | Two processes continue the same history on separate branches. One crashes during a tool call and the other keeps working. Reopen both histories and report the interrupted call's unknown outcome without retrying it. |
| [M3: Plan to Build](https://github.com/juev/gamma/milestone/3) | M1, M2 | Investigate code, Git history, and web documentation in the TUI. Explicitly switch from Plan to Build and approve a proposed edit or command. Arbitrary `shell` is unavailable in Plan; in headless mode, an action marked `ask` does not run without an approval channel. |
| [M4: Providers and context](https://github.com/juev/gamma/milestone/4) | M1, M2, M3 | Exercise all five v1 connection types. Switch models within one branch and confirm before sending history to a new recipient. Verify manual and automatic compaction on a smaller context window while preserving full history. |
| [M5: Extensions without rebuilding](https://github.com/juev/gamma/milestone/5) | M1–M4 | Connect an MCP server, run a command hook, and load a binary provider and a TUI extension. Reload a compatible plugin in the open client; a failed reload leaves the working version active. Check hook coverage against the [event map](spec/hooks.md). |
| [M6: ACP, subagents, and v1 acceptance](https://github.com/juev/gamma/milestone/6) | M1–M5 | Use the same sessions and permissions from ACP and the TUI. Run two subagents in separate branches and verify cancellation. Pass the v1 end-to-end scenarios on macOS and Linux, including an external container with a read-only project mount. |

Model steps, tool start and outcome, and permission decisions enter the core as the relevant operations are implemented. M5 exposes those points to extension authors.

## Working through a milestone

1. Break down only the active milestone. Each issue names a verifiable result, its dependencies, and the relevant specification.
2. Land work through small PRs into `main`. Link closing PRs to their issues and update the specification in the same PR when the contract changes.
3. Before closing the milestone, run its acceptance scenario from a clean checkout. Record the checked commit and results in its final issue.
4. Plan the next milestone against the current `main`.
