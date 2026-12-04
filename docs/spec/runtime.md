# Runtime and Clients

Status: the interactive TUI and headless CLI share the agent loop and support cancellation. ACP and subagents remain target behavior.
Source: agreed decisions on the local harness, clients, and subagents.

## Entry points and agent loop

- **RT1.** One binary provides an interactive TUI (`gamma`), non-interactive execution (`gamma run`), and an entry point for editors (`gamma acp`). Headless clients can receive machine-readable events. [ACP](https://agentclientprotocol.com/overview/introduction) connects editors; it does not define Gamma's history format or plugin contract.
- **RT2.** All entry points share one core. It accepts a message, assembles context, sends a model request, streams to the client, and handles tool calls. The model can continue after the core adds a tool result to its context. One user turn can contain several model steps.
- **RT3.** The client can cancel a turn. The core propagates cancellation to the provider and active tools, stops work it controls, and records the known outcome. Cancellation does not undo completed actions. Unknown outcomes follow the [recovery rules](sessions.md).
- **RT4.** Gamma has no daemon. On closing the main session, Gamma stops work on it and stops managed subagents. An external action already in progress may have produced side effects. Gamma does not promise to undo them or terminate processes it does not control.

## Subagents

- **RT5.** The main agent can launch several subagents in parallel. Delegation is one level deep. Launching a subagent follows the [usual permission policy](tools.md).
- **RT6.** A subagent cannot exceed its parent's permissions. A parent in Plan can only launch a subagent in Plan. A parent in Build can use either mode. A parent can stop its subagents.
- **RT7.** Each subagent uses its own branch. The parent gets a result and a link to the branch; intermediate dialogue stays out of the parent's context. Subagents use the parent's connection by default. Sending context to another recipient follows the [connection switching rules](providers.md).

## Acceptance

- **RT1–RT3.** Run the same turn through TUI, headless, and ACP. The answer streams, tool calls follow the same policy, and cancellation prevents further steps.
- **RT4.** Closing the client stops further task steps. Reopen the saved branch later.
- **RT5–RT7.** A parent in Plan launches two researchers. They write results to separate branches. Attempts to use `shell` or delegate again are rejected. Cancelling one leaves the other running; closing the parent session stops the remaining work.
