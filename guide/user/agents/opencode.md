---
audience: "anyone who wants to run OpenCode in sessions"
source_of_truth: "the OpenCode card in the Console's Settings > Model credentials, and its behavior in Settings > Agents"
---

# Connect OpenCode

English | [日本語](opencode.ja.md)

OpenCode is an agent that switches between models from many LLM providers, such as Anthropic, OpenAI and OpenRouter.
Register provider API keys or connect an opencode.ai subscription to use it in sessions.

## Enable OpenCode

The **OpenCode** card in **⚙Settings → Model credentials** includes the following settings.

| Setting | Behavior |
|---|---|
| Use opencode | Enables or disables OpenCode. When off, OpenCode cannot start, including when API keys are saved or an account is signed in. |
| opencode.ai billing | Configures how opencode.ai is used. The option appears when "Use opencode" is on. |

A new workspace starts with "**Use opencode**" off. The workspace connects to opencode.ai only after you enable the setting.

## Configure opencode.ai billing

"**opencode.ai billing**" controls which opencode.ai models are available. Models from registered providers and the deployment's self-hosted engines stay in the launch dialog in every mode.

![The OpenCode card: "Use opencode" is on, and "Go (subscription)" is chosen among the four opencode.ai billing routes](../../assets/agents-opencode-en-light.webp)

| Option | Available opencode.ai models | Prerequisites |
|---|---|---|
| "**None (my own keys)**" | No opencode.ai models are shown. Agent Fleet does not pass `OPENCODE_API_KEY` even if a key is saved. | Your own provider's API key, or the deployment's own engine |
| "**Free models only**" | Free models are available without authentication, subject to availability and free-tier limits. | Nothing |
| "**Go (subscription)**" | Subscription models (`opencode-go/…`) are shown. | An opencode.ai API key (account sign-in optional) |
| "**Zen (metered)**" | Metered models (`opencode/…`) are shown. With a Go subscription, both sets are shown. | Either an account sign-in or an API key |

If the selected mode has no models, the launch dialog falls back to Zen and the card reports the fallback. This can occur when Go is selected without a Go subscription.
If you want to be billed on the route you chose, check your authentication or subscription.

## Register API keys

Configure each API key on its provider's card in **⚙Settings → Model credentials**. OpenCode can use stored provider keys permitted by organization policy. Claude Code's API-key route uses the Anthropic key.

| Card (group) | Environment variable |
|---|---|
| OpenCode (opencode.ai), the key Go and Zen share | `OPENCODE_API_KEY` |
| Anthropic API key (Anthropic) | `ANTHROPIC_API_KEY` |
| OpenAI API key (OpenAI) | `OPENAI_API_KEY` |
| Gemini API key (Google) | `GEMINI_API_KEY` |
| Other provider keys (Other providers): OpenRouter | `OPENROUTER_API_KEY` |
| Other provider keys (Other providers): Sakana AI (Fugu / Fugu Ultra) | `SAKANA_API_KEY` |
| Other provider keys (Other providers): Custom… | User-specified name (for example, `GROQ_API_KEY`) |

1. On the card, paste the key (on "Other provider keys", pick the provider first).
2. Press "**Connect**".

- There is no limit on registered keys. At launch, select a model from a connected provider.
- Each card says which agents can use its key ("**Usable by**").
- On "**None (my own keys)**" or "**Free models only**" the opencode.ai key is not passed. The OpenCode card keeps the saved key and marks it "**not injected on this route**".
- An opencode.ai key is issued from the billing settings once you sign in to opencode.ai. Go and Zen use the same key.
- OpenCode uses a changed key after it restarts: restart it on the OpenCode card.

### Sign in with an opencode.ai account

Instead of an API key, or alongside one, you can sign in with an opencode.ai account.

1. Press "**Sign in to opencode**" and an authorization link opens.
2. Approve in the browser. There is nothing to paste back into the Console.

Once signed in, the models your organization can use join the launch list.
Running Managed sessions see them from their next turn; Terminal (CLI) sessions after a restart.

### Link to Go usage

Paste the URL of your Go usage page (or its `wrk_…` ID), and "**Open Go usage ↗**" on the card opens it.
The usage figures cannot be imported because opencode.ai has no API for them, but when you hit a limit the card shows "**Last limit: …**".

## Apply configuration changes

Changes to API keys or billing settings take effect after `opencode serve` restarts.
After a change that needs it, the card shows "**N settings changed.** … do not apply until it restarts" and "**Restart opencode serve to apply**".

A restart briefly waits for active OpenCode turns to finish and interrupts any still running when the wait ends. Restart after active work completes.

When the running `opencode serve` offers no model on the selected route, the card does not show it as connected and says "**opencode serve is running, but it offers no model on this route**".
This happens, for example, with a custom provider whose models are not set in opencode's configuration.
Set the models (for a custom provider, under `provider.<id>.models`), then press "**Restart opencode serve**".

## Behavior

The items under "**Behavior**" on the **OpenCode** card in **⚙Settings → Agents** are [the common agent settings](choose.md#choose-the-behavior).
RTK rewrites commands every time ([Check prices and usage](usage.md#save-tokens-with-rtk)).

## Behavior in sessions

### Instruction files

- **OpenCode reads only `AGENTS.md`.** In a repository that has only `CLAUDE.md`, opencode gets nothing. Put what opencode must follow in the repository's `AGENTS.md`.
- **Your agent instructions do reach it.** They are written into a marked block of opencode's global `AGENTS.md`. The block is rewritten on every save, so do not edit it by hand ([Configure agent instructions](instructions.md)).

### Terminal (CLI) servers

- **Terminal (CLI) sessions share one opencode server.** No server is started per session, so adding sessions costs little memory. Conversation, environment and state stay separate per session. When the shared server is unavailable, the session starts on a server of its own automatically.

### Question prompts

- When OpenCode asks a question, the session view shows a question card. Select an option or enter your own response. Select "**Cancel — back to chat**" to close the form and let the agent continue.
- A Terminal (CLI) session on its own server shows no question card in the Console; answer its questions in the terminal.
- A pending form is lost if the opencode server restarts before you answer.

### Other features

- **The to-do list appears only when you enable `experimental.todo` in your own opencode configuration.** Its absence does not mean the connection dropped.
- Conversations made with opencode 1 are taken in, under the same session ID, the first time opencode 2 starts. You can resume them where they left off.
- The route that runs it on Amazon Bedrock is in the [Agents reference](../../ref/agents.md#opencode-amazon-bedrock-route).

## Troubleshooting

### "The provider returned an error and the agent is retrying" appears

opencode is retrying an error such as a rate limit or an overload. The banner clears when a response starts or the turn ends. You can wait or stop the turn.
The banner appears only in Managed sessions.

### "The provider returned an error that retrying cannot fix, so the turn was stopped" appears

In a Managed session, the provider returned an error that retrying cannot fix. Use the displayed provider message to choose a resolution.

| Message | Resolution |
|---|---|
| Regions or privacy, such as "requires Global regions" | Change your provider account's settings. For opencode Go, it is the Privacy setting of your opencode.ai workspace. |
| Quota or billing balance | Add credit to the account. |
| A wrong API key | Replace the key on the card. |

### A change has no effect

Check whether the card shows "**Restart opencode serve to apply**".

### It stays "working" and nothing comes back

See [Fix an agent's login or a missing model](../troubleshooting/agents.md#an-opencode-session-stays-working-and-nothing-comes-back).

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
