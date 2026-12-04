# Sessions and Context

Status: local journals, interactive save and resume, headless sessions, history forks, and branch compaction.
Source: agreed decisions on storage, concurrent writes, and context compaction.

## Storage and branches

- **S1.** Store sessions under `$XDG_STATE_HOME/gamma/sessions/`, defaulting to `~/.local/state/gamma/sessions/` on both macOS and Linux. The store is outside the repository and accessible only to the user. Mount it as a persistent volume to keep sessions when a container is replaced.
- **S2.** A session is a directory containing `session.json` and one `branches/<branch-id>.jsonl` journal per branch. `session.json` holds shared information such as the initial working directory. Appending a turn does not update a shared index or database. Journals record messages, tool calls and results, model and mode changes, and other events needed for recovery.
- **S3.** A child branch references a parent branch and a specific completed event. It shares earlier history without copying it. Later parent entries do not change the child. A user can branch from an already saved turn while work continues on the source branch.
- **S3a.** In the CLI, `gamma session history` lists history as JSONL with the original branch and entry ID of each record. `gamma session fork` defaults to the latest completed turn or subsequent compaction checkpoint written to the source branch, without including unfinished turns. With `--at`, the entry ID refers to a complete record in the selected source journal. `gamma run --resume <session-id> --branch <branch-id>` resumes that branch; without `--branch`, it resumes the initial branch.
- **S4.** One process writes a branch at a time under an OS file lock. Other processes can read complete entries, write other branches, or create a branch. Branching history does not copy files. Use separate working directories, such as explicitly created Git worktrees, for independent edits.

## Recovery and compaction

- **S5.** An incomplete final line after a crash does not make earlier events unreadable. The core records the start of a tool call before executing it. If recovery finds a start without a result, Gamma reports an unknown outcome and does not retry automatically.
- **S6.** Resuming restores history, the selected model, and mode. Files may have changed in the meantime, so saved content is not treated as the current repository state.
- **S6a.** Interactive sessions save history automatically. Headless `gamma run` saves only with `--save` or when resuming an existing session. `--save` reports the ID on stderr, and `--resume <id>` uses the saved provider, model, and working directory. Credentials are resolved on each launch and do not go into the journal.
- **S7.** Gamma compacts saved context before a new turn on a model with a known or configured window, including after switching to a smaller window. Users can run `/compact`. Full history stays on disk; an appended checkpoint identifies the last covered turn by branch and entry ID. The latest completed turn and any later incomplete turn remain intact; paired calls and results are carried as historical data, not replayed tool actions. Local byte budgets reserve room for request framing and output and are not exact model token counts. A request that exceeds the budget after including new tool results fails without replaying those tools.
- **S8.** By default the current connection's model creates the summary. Gamma does not send history to another recipient for compaction without consent. On failure it preserves the source events and surfaces the error without silently dropping context.

## Acceptance

- **S1–S6.** Two processes continue a shared plan in separate branches. One crashes after recording the start of an action. The other keeps working. Both histories are readable, and the interrupted action is visible without being repeated. A second writer is rejected on an occupied branch.
- **S7–S8.** Resume a long branch on a model with a smaller context window. Source events and the sibling branch remain intact; the request contains a summary and complete call-result pairs. A summarization error leaves history unchanged.
