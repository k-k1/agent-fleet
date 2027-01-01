---
audience: "anyone choosing and connecting the agent their sessions run"
source_of_truth: "the Console's Settings > Agents: Connection status, each agent's page and each shared provider's page"
---

# Choose an agent

English | [日本語](choose.ja.md)

Agent Fleet supports eleven coding agents, including Claude, Codex and OpenCode. Connect one or more agents for your accounts and requirements, then select one when starting a session.

## Prerequisites

Connections and settings use the agent CLIs inside the workspace. If the workspace is stopped, start it first.

## Available agents

Select an agent that supports your existing subscription or account.

| Required subscription or account | Agent | Page |
|---|---|---|
| An Anthropic (Claude) account | claude | [Connect Claude](claude.md) |
| A ChatGPT subscription, an OpenAI API key | codex | [Connect Codex](codex.md) |
| API keys for several LLM providers, opencode.ai | opencode | [Connect OpenCode](opencode.md) |
| A GitHub Copilot subscription (Free included) | copilot | [Connect GitHub Copilot](copilot.md) |
| A Cursor account | cursor | [Connect Cursor](cursor.md) |
| A Cursor account | grok | [Connect Grok Build](grok.md) |
| An AWS Builder ID, a Kiro plan | kiro | [Connect Kiro](kiro.md) |
| A Google account | agy | [Connect Antigravity](agy.md) |
| A Meta account, a Meta API key | muse | [Connect Muse Code](muse.md) |
| A Gemini API key, an OpenAI API key, a ChatGPT subscription | pi | [Connect Pi](pi.md) |
| None (uses the deployment's llama.cpp engine) | lcpp | [Use lcpp](lcpp.md) |

Compare support for context gauges, pasted images and Managed execution.
See the feature matrix in the [Agents reference](../../ref/agents.md).
The difference between Managed and Terminal (CLI) is in [Start a session](../sessions/start.md#choose-the-execution-method).

Two additional session types run without a coding agent.

- **shell** is a shell in the workspace.
- **ssm** is a terminal logged in to EC2 over AWS SSM ([Log in to EC2 with SSM](../integrations/aws-ssm.md)).

Both are terminal only, with no conversation, states or notifications.

## Connect

Open **⚙Settings → Agents**. Open the agent you want from the list and connect under "**Sign-in**". The steps differ per agent, so follow each page in the table above.
API keys that several agents can use (Anthropic, OpenAI, Gemini) each have a page under "**Shared keys and providers**" in the same list, which names the agents that can use the key ("**Agents that can use it**"). You cannot limit a key to some of them. Amazon Bedrock (the AWS profiles designated as model routes) and the deployment's engine have a page there too, with nothing to enter.
The agents appear only while the workspace is running.

"**Connection status**", the first page, shows every agent your organization's policy allows.

![Connection status: a notice that a login has expired with a button to sign in again, a diagram with lines from the agents to the model providers they can use, and a table of the agents with their state, what they can use now and what is left](../../assets/agents-status-en-light.webp)

- A login that has expired is listed at the top, with a button that opens the agent's page.
- The diagram joins each agent to the model providers it can use. It starts with "**Only shared**", the providers that several agents can use. "**All**" adds the ones only one agent uses. A dashed line is a login or key that one agent keeps for itself. A faint one cannot be used now.
- The table has the same as text, with each agent's state. "**Left**" is what remains of the subscription, for the limit closest to running out, and when it was read. It shows "—" when the agent reports no limit or its sign-in is not in use.
- Select a name to open its page.

Once connected:

- A connected card reads "**Connected**". claude and codex also show the account's email and plan.
- A change to a connection takes effect at once.
- A sign-in with an expiry shows "**Expires in N day(s)**" once fewer than three days are left.
- "**Some stored credentials cannot be used under your organisation's policy.**" means a sign-in or key is saved for an agent your organization does not allow. "**Remove them**" deletes just those, after a confirmation.
- "**Some agents or credentials are hidden by your own settings.**" means you hid them yourself. "**Reset my settings**" shows them again.

### Sign in again

The connected cards of claude, codex, Antigravity, Cursor, Grok Build, Kiro and Muse Code have "**Re-authenticate**" next to "**Disconnect**".

1. Press "**Re-authenticate**".
2. Confirm to reopen the sign-in page.
3. Follow the sign-in procedure for the agent.

Running sessions continue. The current sign-in remains active until the new sign-in succeeds. If the new sign-in fails or you press "**Back**" or "**Cancel**", the current sign-in remains active.

## Choose the behavior

On an agent's page in **⚙Settings → Agents**, "**Behavior**" sets the initial values for new sessions. The last-used settings for a repository take precedence.

The page also has the following controls and information.

- "**Use this agent**": off hides the agent from every launch and refuses a launch that names it. Its page stays in the list as "**Off**", so you can switch it on again (llama.cpp has its own "**Use llama.cpp**" instead). A Workspace that has not been updated yet leaves the agent out of the list: use "**Reset my settings**" on Connection status, which switches every agent on again.
- "**Default route**" applies to sessions started without an explicit route when the organization restricts routes. Only allowed routes are offered.
- "**Model providers it can use**": the routes the agent can run on, how each is paid for, and whether it is ready.

A Bedrock default stores the designated AWS profile. A llama.cpp default stores the custom endpoint. If the default route is unavailable at launch, the launch fails without switching routes.

!["Behavior" on the GitHub Copilot page: Default route, Default model, Default effort, Models to exclude (+ Add a model), Start mode, Tool permissions and RTK (token savings)](../../assets/agents-behavior-en-light.webp)

| Setting | Behavior |
|---|---|
| Default model | Sets the initial model for a new session. |
| Default effort | Sets the initial reasoning effort for agents that support it. |
| Start mode | Selects "Normal" or "Plan". |
| Tool permissions | When on, the agent asks for approval before each tool run. The default is off. |
| Models to exclude | Excludes models from selection at launch ([next section](#exclude-models)). |
| Show thinking expanded | When on, the session view initially expands "thinking". This setting affects only display. |
| RTK (token savings) | When on, RTK token savings are enabled ([Check prices and usage](usage.md#save-tokens-with-rtk)). |

Available settings vary by agent. See the agent's guide for its supported and agent-specific settings. The card indicates when each change takes effect. Most changes apply to new sessions.

### Exclude models

Pick a model from "+ Add a model" under "**Models to exclude**", and it disappears from:

- the model lists of the launch dialog and the settings
- the list an assistant picks from (MCP `list_models`)

Explicit launches using the model are also rejected, including launches from a schedule or the assistant. The model is removed immediately from "Default model" and any repository's last-used selection.
Use this setting to prevent accidental selection at launch, for example if your plan charges extra for a model.

- It excludes only the model you pick. Excluding `gpt-5.4` leaves `gpt-5.4-mini`.
- A claude tier name (`fable` and so on) is an alias, so excluding it also excludes the full model names that contain it.
- It cannot stop a switch inside the CLI, such as typing `/model` in the terminal. It is not a billing guard.

## Security

Agents run commands, edit files and push on your behalf.
Scheduled runs do it unattended, and with "Tool permissions" off they do it without asking each time. Some operations are irreversible.

- Keep backups and use credentials with narrow permissions.
- For work you want to check step by step, turn "**Tool permissions**" on. The agent then waits for approval before edits or commands. In Claude Terminal (CLI), review and answer in the terminal. Unattended scheduled runs can be left waiting for approval.
- A Pi session always asks before each tool call, and has no setting to change that.
- A muse session never asks to approve a tool. Treat it like a shell session with the ability to execute any workspace operation.
- shell and ssm sessions run what you send exactly as sent.

When you run many sessions at once, see also [View sessions as cards](../fleet/overview.md).

## Troubleshooting

### "Settings run inside the workspace" appears

The workspace is stopped. Start it with the button below the cards.

### "This workspace's image doesn't support the agent-settings API (rtk)" appears

The workspace image is too old to handle RTK and the other settings. [Recreate the workspace](../workspace/recreate.md) on a newer image to enable them.

### The model I want is not offered

Check that it is not under that agent's "**Models to exclude**". Other causes are in
[Fix an agent's login or a missing model](../troubleshooting/agents.md#the-model-you-want-is-not-offered-or-launching-with-it-is-refused).

### The agent stopped because its sign-in expired

Press "**Re-authenticate**" on the error and that agent's page opens in **⚙Settings → Agents**. Sign in again and the session can carry on where it stopped.
The details are in [Fix an agent's login or a missing model](../troubleshooting/agents.md#the-agent-stopped-saying-its-login-has-expired).

## Related

- [Agents reference](../../ref/agents.md): what each kind can do, how it signs in, the states it shows
- [Check prices and usage](usage.md)
- [Configure agent instructions](instructions.md)
