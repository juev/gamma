# Providers and Authentication

Status: v1 target contract. Sign-in has not been tested with real accounts.
Source: agreed connection options and provider documentation.

## Connections

| Connection | Authentication | API |
|---|---|---|
| OpenAI API | OpenAI API key | Responses API |
| ChatGPT | [Sign in with ChatGPT for local open-source apps](https://developers.openai.com/siwc/token-sharing-open-source) | Responses API with plan access |
| Anthropic API | Anthropic API key | Messages API |
| OpenRouter | [OAuth PKCE](https://openrouter.ai/docs/guides/overview/auth/oauth); `gamma auth openrouter` uses a loopback callback and saves the returned key outside the journal | OpenRouter Chat Completions |
| Custom endpoint | `base_url`, model name, and an optional key for this connection | OpenAI Chat Completions |

Gamma also offers DeepSeek as a separate Responses-compatible connection, using `DEEPSEEK_API_KEY`. A live DeepSeek run verifies the shared Responses transport, not authentication or model behavior at `api.openai.com`.

ChatGPT plan access uses Gamma's own registration and the user's consent. It has [separate requirements](https://developers.openai.com/siwc/token-sharing-open-source/preview-limitations): HTTP requests use `stream: true`, `store: false`, and carry the needed history. Gamma tools are client-side and still go through the core's mode and permission checks. Direct Claude.ai login is outside the contract; [Anthropic directs third-party apps to API keys or supported cloud providers](https://code.claude.com/docs/en/legal-and-compliance). GitHub Copilot remains a candidate until it can be verified against Gamma's agent loop.

## Credentials and model switching

- **P1.** Authentication and model transport are separate. A connection can use a key or a renewable token. The core keeps credentials outside repositories and session history. It never automatically sends `OPENAI_API_KEY` to a custom endpoint. OAuth follows each provider's protocol without a central Gamma server.
- **P2.** The user explicitly chooses the model and connection. If the provider rejects a request or subscription limits run out, Gamma explains the failure. It does not silently fall back to a billable API key.
- **P3.** Users can switch model, provider, or endpoint between turns with `/model [CONNECTION] MODEL` in an interactive session. Mode and launch permissions are unchanged. Before first sending history to another provider or `base_url`, Gamma shows the destination and explains that context can include code and tool output. Declining prevents the request. Changing models on the same connection does not ask again. Both clients resume the saved selection.
- **P4.** Adapters pass streaming responses, tool calls, and errors to the core and propagate cancellation. A custom endpoint can stream text without supporting tool calls. Gamma reports missing tool support explicitly. Named Chat Completions connections are selected from user configuration; `text_only` disables tool advertisement and execution. Resuming refuses a changed destination under the saved connection name.

## Acceptance

- On each connection, select a model, stream text, make a `git_status` tool call, and continue answering after the result. Test cancelling an active request separately.
- For OAuth, restart Gamma and reuse the connection. Expired or revoked credentials trigger refresh or an explicit sign-in as required by the provider.
- Switch from a local endpoint to a cloud model and decline consent. No history is sent to the cloud provider. A custom endpoint without a key does not receive another connection's key.
