# Tools and Permissions

Status: interactive and headless clients share Plan inspection, Build actions, and permission checks. ACP, delegation, extension calls, and container acceptance remain target behavior.
Source: agreed decisions on Plan/Build, approvals, and container execution.

## Plan and Build

- **T1.** In Plan the agent reads files, searches by name or content, inspects Git history, searches and reads web pages, and asks questions. The plan stays in the conversation. Project edits, arbitrary `shell`, and third-party tools are unavailable by default. The user confirms a switch to Build without leaving the session.
- **T2.** Git tools are `git_status`, `git_diff`, `git_log`, `git_show`, and `git_blame`. The core builds arguments for the specific operation and invokes the installed `git` directly. The model supplies structured inputs such as a revision, path, line range, or result limit. Inspection must not update the index or run a pager, external diff, textconv, or other executable helpers. Arbitrary subcommands, flags, and invalid inputs are rejected.
- **T2a.** `read_file` reads numbered lines from a project-relative text file. `find_files` and `search_text` match literal text in names and contents, respectively. Searches skip `.git` and do not follow symlinks. Reads reject links that escape the working directory. Results are bounded and indicate truncation. Git path filters are literal; `git_blame` reads a committed file (HEAD by default), while `git_diff` reads unstaged changes by default or staged changes on request.
- **T3.** `web_search` finds pages when the URL is unknown. `web_fetch` reads a page with size and time limits. It does not expose a general HTTP client with request bodies or user credentials. Page content is data for analysis.
- **T3a.** Default search uses Mwmbl without credentials. Default fetch uses direct GET without credentials or redirects, and connects only to public addresses. Users can select the standalone DeepSeek APIs with their DeepSeek key. Only the query or URL and operation parameters go to the selected service. For `ask`, the client sees the arguments and destination before any request. Errors do not change the selected service.
- **T3b.** A model-operated search tool is distinct from a standalone web request. Gamma must leave a hosted tool disabled when any action it can perform requires approval or is denied. Opening a page during hosted search does not imply support for `web_fetch(url)`.
- **T4.** Build exposes editing and `shell` for builds, tests, and project scripts. Running a test to check a hypothesis also requires switching to Build.
- **T4a.** Build's `edit` replaces one exact, unique text span in a regular project file. It previews the diff and refuses to overwrite a file that has changed since the preview. `shell` runs the displayed command with `/bin/sh` in the displayed working directory. Both default to `ask`. A new headless session can select Build explicitly with `--mode build`; it cannot answer approval requests.

## Permission checks

- **T5.** Before execution, the core checks whether the tool is available in the agent's mode and permission scope, then applies `allow`, `ask`, or `deny`. The same checks apply across TUI, headless, ACP, delegation, and extension calls routed through the core. There is no LLM classifier.
- **T6.** `allow` runs the action and `deny` blocks it. For `ask`, the client shows the final action, such as the command and working directory or the edit and target path. Approval is for the action shown. If the client cannot get an answer, the action does not run. Arguments changed by a hook do not inherit approval of the previous call.
- **T7.** Approval cannot expand the mode. Allowing `shell` in Build does not make it available in Plan. A subagent cannot exceed its parent's permission scope.
- **T7a.** New sessions start in Plan. The core records the permission decision separately from the tool outcome. A refused call has a result explaining the refusal but no execution start. Recovery only reports an unknown outcome for a recorded start without a result.

## Isolation boundary

- **T8.** In a normal launch, Gamma and `shell` run with the current user's rights and have network access. Gamma does not ship an OS sandbox. Plan restricts actions routed through the core; it cannot constrain code in already trusted plugins or hooks.
- **T9.** Users can run the entire harness in an external container with chosen mounts, environment, and network settings. Mount the project read-only if the OS must enforce that it cannot be changed. Gamma does not manage containers.

## Acceptance

- **T1–T4.** In Plan, find a commit through `git_blame` and `git_show`, read a documentation URL, and write a plan in the conversation. `shell` and edits are rejected. After an explicit switch to Build, the agent can propose a test.
- **T5–T7.** Exercise `allow`, `deny`, and `ask` for the same command across clients. Headless `ask` without an approval channel does not execute. Changes to tool arguments cannot reuse approval for the original action.
- `TestM3PlanToBuild` drives the interactive workflow using a temporary Git repository, a scripted model, and a loopback web fixture. `TestBuildCommandPermissionsAcrossClients` checks the same command in both clients. Run `GAMMA_LIVE_WEB=1 go test -run '^TestLiveWebWithoutKey$' -count=1 -v ./internal/agent` separately to verify that public search can still find and fetch official documentation without a key.
- **T8–T9.** Verify that a container launch preserves sessions on a persistent volume and that the environment rejects writes to a read-only project mount.
