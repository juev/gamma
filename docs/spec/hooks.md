# Built-in Hooks

Status: v1 target contract. This mapping does not define the RPC schema.
Source: the agreed requirement to cover public OpenCode V2 and Pi events and interception points.

Hooks are part of Gamma's core. Users can configure a command that receives an event on `stdin` and returns a structured answer on `stdout` where the operation allows it. Plugins use the same event catalog. The mapping below uses [OpenCode V2 server hooks](https://opencode.ai/docs/build/plugins/server/#hooks), the [public `V2Event` schema](https://opencode.ai/docs/openapi.json), and [Pi events at `aa1aa1f`](https://github.com/earendil-works/pi/blob/aa1aa1fbeb8f0f316690edccfc2964f83f3815ee/packages/coding-agent/docs/extensions.md#events). It preserves when a handler runs and what it can affect. Gamma need not adopt either SDK's names or formats.

## Handler contract

- **H1.** An interceptor runs before an operation continues. Its allowed response depends on the hook: for example, it may add request context, block a tool call, or replace the result shown to the model. A notification reports what already happened and cannot change it. Hooks cannot override mode restrictions or an explicit `deny`.
- **H2.** A command runs directly with configured arguments. For frequent updates such as streaming output, a subscription can keep a single process open and send events over `stdio`. Commands and plugins receive the same event types. Project-defined executable handlers require user trust.
- **H3.** Events carry the data needed by the hook and IDs for the session, branch, turn, and call where applicable. Full history and credentials are not passed by default. A `gamma` invocation from a hook does not run hooks again by default.
- **H4.** `before_model_request` runs for each model request, including requests made after tool results. Extra context applies to that request and is not recorded as a user message. `after_turn` reports one outcome for a completed user turn: success, cancellation, or error. Delivery after a process crash is not guaranteed.
- **H5.** When a hook changes tool arguments, the core applies mode and permission checks to the final action. An `ask` prompt shows that action. A handler failure does not grant permission. Replacing the result shown to the model does not alter the actual outcome recorded in the journal.

## Interception map

Gamma labels in these tables are provisional. A conditional hook exists only if its transport or feature exists. Mapping it does not add that feature to v1. The tables identify events without an agreed v1 counterpart.

| Gamma hook and frequency | Data and allowed intervention | OpenCode V2 | Pi |
|---|---|---|---|
| Accept input, once per message | Input, attachments, delivery mode; can transform or handle the input on admission | `session.prompt` | `input`, `before_agent_start` |
| Before opening, switching, or branching history, once per action | Current branch, destination, and fork point; can stop the transition. Completion is a separate notification | `session.fork` after the fork | `session_before_switch`, `session_before_fork`, `session_before_tree`, `session_tree` |
| Prepare context and request, once per model call | Messages, system context, available tools, and options; edits do not rewrite stored history or expand permissions | `session.context`, `session.generate`, `session.title`, `session.model.request` | `context`, `context_with_system`, `before_provider_request` |
| Resolve the model, before sending a request | Connection, model, and request purpose; changing the recipient requires the normal confirmation | `session.experimental.model.resolve` | `model_select`, `thinking_level_select` as selection events |
| Compact context, before each attempt | History range, options, and summary context; can change context, cancel, or supply a summary | `session.compaction` | `session_before_compact` |
| Transport request or response, per attempt or transport message | Metadata, payload, or stream within the adapter contract; no credential disclosure. WebSocket is conditional | `session.http.request`, `session.http.response`, `session.experimental.ws.handshake`, `session.experimental.ws.send`, `session.experimental.ws.receive` | `before_provider_headers`, `before_provider_request`, `after_provider_response`, `provider_stream_event` |
| Decide whether to retry, per retryable failure | Reason, attempt count, and proposed delay; can stop retry or adjust the delay within policy | `session.retry` | — |
| Decide whether to use cache warming, when supported | Request parameters and selected strategy; can modify the decision within adapter capabilities | — | `cache_warming_decision` |
| Before a tool call and after its result, per call | Tool, arguments, result or error; can revise or block a call before execution and change the result shown to the model afterward | `tool.execute.before`, `tool.execute.after` | `tool_call`, `tool_result` |
| Evaluate permissions, per final action | Action, resources, and preliminary decision; can restrict the action further but cannot override mode or `deny` | `permission.evaluate` | `tool_call` for blocking a call |
| Launch shell, per allowed call; user-entered shell is conditional | Command, working directory, and non-secret environment; changing arguments triggers a new policy check | `shell.create.before` | `user_bash` |
| Check trust and discover resources, on open or reload | Configuration source and resource descriptions; a hook cannot replace user consent to execute code | — | `project_trust`, `resources_discover` |
| Finish a model step or settle the agent loop | Outcome, state, and stop reason; further actions must pass through the core | — | `turn_end`, `agent_before_settle`, `agent_settled` |
| Send a system push notification | No separate counterpart. A command hook can subscribe to the turn outcome | `experimental.push.send` | — |

OpenCode's `session.title` and `session.generate` apply to distinct kinds of model requests. Gamma uses its general preparation hook for auxiliary model requests when they occur. OpenCode's static transforms update registries; the Gamma counterparts are configuration and plugin capability registration.

## Notification map

An OpenCode prefix before a list applies to each entry in that list. Start, update, completion, and failure remain distinct so subscribers can select the events they need.

| Gamma area | OpenCode V2 public events | Pi events |
|---|---|---|
| Session and branch lifecycle | `session.`: `created`, `forked`, `moved`, `renamed`, `metadata.updated`, `permissions`, `viewed`, `archived`, `unarchived`, `deleted` | `session_start`, `session_info_changed`, `session_tree`, `session_shutdown` |
| Agent, model, connection, and usage | `session.`: `agent.selected`, `model.selected`, `usage.updated`; `provider.updated`, `model.updated`, `agent.updated`, `credential.updated`, `credential.switched`, `models-dev.refreshed`, `integration.updated` | `model_select`, `thinking_level_select` |
| Input and turn state | `session.inbox.`: `delivered`, `enqueued`, `cancelled`, `delivery.changed`; `session.execution.`: `started`, `succeeded`, `failed`, `interrupted`; `session.status`, `session.idle` | `ui_prompt_start`, `ui_prompt_end`, `agent_start`, `agent_end`, `agent_settled` |
| Model steps, messages, and streaming | `session.step.`: `started`, `first-token`, `streamed`, `ended`, `failed`; `session.text.` and `session.reasoning.`: `started`, `delta`, `ended`; `session.retry.scheduled` | `turn_start`, `turn_end`, `message_start`, `message_update`, `message_end`, `provider_stream_event`, `after_provider_response` |
| Tools and permissions | `session.tool.input.`: `started`, `delta`, `ended`; `session.tool.`: `called`, `progress`, `success`, `failed`; `permission.asked`, `permission.replied` | `tool_execution_start`, `tool_execution_update`, `tool_execution_end`, `tool_result` |
| Shell and terminal | `session.shell.started`, `session.shell.ended`; `shell.`: `created`, `exited`, `deleted`; `pty.`: `created`, `updated`, `exited`, `deleted`; `persistent-pty.`: `added`, `removed`, `updated` | `user_bash` |
| Compaction and context sources | `session.compaction.`: `started`, `delta`, `ended`, `failed`; `session.instructions.updated`, `session.synthetic`, `session.skill.activated` | `session_compact`, `session_compact_failed`, `resources_discover` |
| Project, extensions, and MCP | `filesystem.changed`, `project.updated`, `worktree.updated`, `worktree.resolved`, `vcs.branch.updated`, `config.updated`, `plugin.updated`, `reference.updated`, `command.updated`, `skill.updated`, `websearch.updated`, `mcp.status.changed`, `mcp.resources.changed`, `experimental.mcp.event` | `mcp_servers_change` |
| Questions and client actions | `form.`: `created`, `replied`, `cancelled`; `tui.`: `prompt.append`, `command.execute`, `toast.show`, `session.select` | `ui_prompt_start`, `ui_prompt_end` |
| Local workspace shutdown | `location.shutdown` | `session_shutdown` |
| No separate counterpart in the agreed v1 scope | `session.revert.`: `staged`, `cleared`, `committed`; `experimental.job.updated`, `experimental.push.updated`, `artifact.updated`; `installation.updated`, `installation.update-available`; `experimental.space.`: `resync`, `updated`, `deleted`; `server.connected`, `V2Event.rpc` | — |

Some notifications depend on their source. For example, Gamma can report a Git worktree change without creating worktrees itself. For persisted turns, model steps, and tools, this map identifies observable points. The RPC design still needs to specify delivery frequency, handler order, timeouts, and payload schemas.

## Acceptance

- **H1–H4.** A turn with one tool call produces at least two request preparation events and one turn outcome. A nested `gamma` call does not recurse. Streaming updates reach a subscription without a fresh process for every update.
- **H5.** An interceptor changes the arguments of a proposed tool call. The client shows the changed action. Declining or having no approval channel blocks it. An interceptor cannot expose `shell` in Plan.
- For each supported row, verify when it fires, the data it carries, and what the handler can change. If a capability gains a new event, update the map with its contract.
