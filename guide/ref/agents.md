---
audience: "everyone"
source_of_truth: "this table; the columns and the marked rows are checked against the code"
---

# Agent capabilities

English | [日本語](agents.ja.md)

Agent Fleet provides 13 session kinds. Eleven run agents. lcpp, muse and Pi use Managed execution (see footnote 9). `shell` and `ssm` are terminal sessions without an agent.

## Capabilities

✓ = supported, — = not supported or not applicable.

| Capability | claude | codex | opencode | copilot | cursor | grok | kiro | agy | lcpp | muse | pi | shell | ssm |
|---|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|:--:|
| Managed execution (no terminal) | — | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ | ✓ | ✓ | — | — |
| Terminal (CLI) execution | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | —⁹ | —⁹ | —⁹ | ✓ | ✓ |
| Live chat mirror | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | — |
| Read-only history while stopped | ✓ | ✓ | ✓ | ✓ | —³ | —²⁷ | ✓ | ✓ | ✓ | ✓¹² | ✓ | — | — |
| Model choice at launch | ✓ | ✓ | ✓ | ✓¹ | ✓²² | ✓ | ✓²² | ✓ | ✓¹⁹ | ✓¹⁴ | ✓ | — | — |
| Reasoning effort | ✓ | ✓ | ✓ | ✓ | —² | — | —⁵ | —² | — | ✓ | — | — | — |
| Plan mode | ✓ | ✓ | ✓ | ✓²¹ | ✓ | ✓ | — | — | ✓ | — | — | — | — |
| Context usage gauge | ✓ | ✓ | ✓ | — | — | — | ✓ | — | ✓ | ✓ | ✓ | — | — |
| Image paste | ✓ | ✓ | ✓⁶ | — | — | — | — | ✓ | — | ✓ | ✓²⁸ | — | — |
| Copy the conversation into a new session | ✓ | ✓ | ✓ | ✓ | — | — | — | — | ✓ | ✓ | — | — | — |
| Fork from a past message | ✓ | ✓²⁰ | ✓²⁰ | ✓ | — | — | — | — | ✓ | ✓ | — | — | — |
| Choosing to skip permission prompts | ✓ | — | — | ✓ | ✓ | — | ✓ | ✓ | ✓ | —¹³ | — | — | — |
| Skill / command picker | ✓ | ✓ | ✓ | —⁴ | ✓ | ✓ | —⁴ | —⁴ | —⁴ | ✓⁴ | ✓ | — | — |
| Skills served by MCP servers | ✓²⁶ | —²⁶ | —²⁶ | —²⁶ | —²⁶ | —²⁶ | —²⁶ | —²⁶ | —²⁶ | —²⁶ | — | — | — |
| Handoff to another session | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | — | — |
| Start in a git worktree | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — |
| Scheduled (unattended) runs | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ | ✓ | — | ✓ | — | — | — |
| Chat bridge (Discord / Slack) | ✓ | ✓ | ✓ | ✓ | ✓ | — | ✓ | ✓ | — | ✓ | — | — | — |
| Usable as the assistant chat | ✓ | ✓ | ✓ | — | ✓⁷ | — | — | ✓ | — | ✓¹¹ | — | — | — |
| Usage / remaining-quota chip | ✓ | ✓ | — | ✓ | — | — | — | ✓ | — | ✓¹⁵ | — | — | — |
| Receives your agent instructions | ✓ | ✓ | ✓ | ✓ | —⁸ | ✓ | ✓ | ✓ | ✓¹⁰ | ✓¹⁶ | ✓ | — | — |
| Receives integration (MCP) servers | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓¹⁸ | ✓¹⁷ | — | — | — |
| Shares Agent Fleet memory (af memory tools) | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | — | — | — |
| The agent's own memory is version-managed | ✓ | ✓ | — | — | — | — | — | — | — | — | — | — | — |
| RTK (token savings) | ✓²³ | ✓²³ | ✓²³ | ✓²³ | — | ✓²³ | — | ✓²³ | — | — | — | — | — |
| Starts child sessions and messages other sessions | ✓²⁴ | ✓²⁴ | ✓²⁴ | ✓²⁴ | ✓²⁴ | ✓²⁴ | ✓²⁴ | ✓²⁴ | ✓²⁴ | ✓²⁴ | — | — | — |
| Bound to an image studio | ✓²⁵ | ✓²⁵ | ✓²⁵ | ✓²⁵ | ✓²⁵ | ✓²⁵ | ✓²⁵ | ✓²⁵ | ✓²⁵ | — | — | — | — |

¹ The copilot model list depends on the plan. Free offers only “Auto (Copilot picks)”.

² cursor and agy encode reasoning effort in the model name and have no separate control.

³ Managed cursor sessions keep no local conversation log, so a stopped session has no history to display. The live mirror works while the session runs, with simplified tool output. Terminal (CLI) cursor sessions persist readable history. kiro persists readable history under Managed execution as well.

⁴ The picker lists the skills and commands that the CLI can discover and launch. This mechanism is unverified for copilot, kiro, agy, and lcpp. lcpp runs without a CLI. Skills from a repository's `SKILL.md` tree written for another convention reach these kinds through instruction injection.

The muse picker receives a list from the running session over its protocol. It includes bundled Muse Code skills, plugin skills, user skills under `~/.config/muse/skills`, and the working directory's `.agents/skills/`. A selection is sent as a skill invocation for execution. The list is available only while the session is running. Before launch and while stopped, the injection path remains available.

⁵ kiro accepts a reasoning effort flag and has no per-model picker.

⁶ Image paste in opencode depends on the model used with the provider key.

⁷ The cursor assistant is read-only.

⁸ Cursor stores User Rules in the Cursor account. With no local per-user instruction file, cursor is the only agent in the table that cannot receive agent instructions. Settings displays the reason.

⁹ lcpp (the Agent Fleet llama.cpp harness) and muse (Meta's Muse Code) are Managed only. lcpp runs in the Agent process and has no vendor CLI for a pane. Muse Code has a CLI, and Agent Fleet uses its session protocol to access more information than a terminal pane provides. Pi uses Managed execution. Its Gemini API, OpenAI API, and ChatGPT Subscription routes are available when the tenant policy and member settings allow them. Approve each Pi tool call in the Console, including file edits and shell commands. MCP servers, including Agent Fleet's own, are not available in Pi sessions ([Connect Pi](../user/agents/pi.md)). If the execution method is omitted, these kinds default to Managed.

¹⁰ The lcpp harness applies the fleet, user, and working-directory instruction layers to the system prompt for each turn. The lcpp entry under **Settings** → **Agent instructions** controls the user layer. It applies at the next turn, including in running sessions.

## Sign-in methods

Open the agent's card under **Settings** → **Connections** → **Model credentials**.

| Kind | Sign-in method |
|---|---|
| claude | Approve OAuth in the browser and paste back the displayed code. After connecting, the card displays the account email and plan. |
| codex | Use a ChatGPT subscription or an OpenAI API key. For a subscription, enable device-code authentication in ChatGPT security settings first, then sign in with a device code. |
| opencode | See [opencode authentication and billing](#opencode-authentication-and-billing). |
| copilot | Connecting GitHub as a Git provider connects Copilot. Disconnecting GitHub disconnects Copilot. The account requires a Copilot subscription, including the Free plan. |
| cursor | Open the authorization link and approve it in the browser using a Cursor account. No code is required. API keys are unsupported. |
| grok | Approve the Grok Build sign-in in your browser with your Cursor account. Grok Build keeps its own login. See [Connect Grok Build](../user/agents/grok.md). |
| kiro | Open the link with the confirmation code and approve the device flow with Builder ID, Google, GitHub, or another supported account. API keys are unsupported. If the workspace image excludes the CLI, use **Install Kiro** under **Settings** → **Agents** to install it on demand. |
| agy | Sign in from its card under **Model credentials**. |
| lcpp | See [lcpp connection settings](#lcpp-connection-settings). |
| muse | See [Muse Code installation and authentication](#muse-code-installation-and-authentication). |
| pi | Open **Settings → Connections → Model credentials**. For **Gemini API** or **OpenAI API**, save the provider key and choose **Gemini 4 Hydrogen** or **GPT-6 Luna**, respectively. For **ChatGPT Subscription**, sign in on the **Pi · ChatGPT** card and choose a model from the signed-in account's list. |
| shell | No sign-in is required. |
| ssm | Uses the workspace's AWS SSM connection. |

### opencode authentication and billing

**Use opencode** is off by default. While it is off, stored keys and sign-ins are ignored. **opencode.ai billing** offers **None (my own keys)**, **Free models only**, **Go (subscription)**, and **Zen (metered)**. This setting controls opencode.ai only. Models from separately connected providers stay available with any option.

Provider API keys are stored as environment variables. Presets fill in the variable names, and multiple keys can be registered.

### lcpp connection settings

The deployment's engine requires no sign-in. Turning off **Use llama.cpp** under **Settings** → **Agents** removes it from the launch menus and prevents launch from any entry point.

To use a llama-server on your own network, enter its URL and optional API key under **Your own connection** in **Model credentials** and select **Check connection**.

### Muse Code installation and authentication

Select **Install Muse Code** once under **Settings** → **Agents**. It installs about 299 MB into the home directory. Then select **Sign in with your Meta account** or **Use an API key** under **Model credentials**.

Meta account sign-in uses the subscription route and requires browser approval, with no code to paste. API keys are billed by usage. Saving a key removes a stored account sign-in.

## Mirror states

| Kind | States |
|---|---|
| claude | Working / Question / Plan ready / Awaiting permission / Ready |
| codex | Working / Question / Plan ready / Ready |
| opencode | Working / Question / Ready |
| copilot | Working / Awaiting permission / Ready |
| cursor | Working / Awaiting permission / Plan ready / Ready |
| grok | Working / Awaiting permission / Ready |
| kiro | Working / Question / Ready |
| agy | Working / Question / Awaiting permission / Ready |
| lcpp | Working / Ready |
| muse | Working / Question / Ready |

### Approval cards and reported states

In Terminal (CLI) execution, cursor pauses for command approval when **Tool permissions** requires it or when the session started in Plan mode. It pauses for a build decision only after a Plan mode launch. The mirror displays the state without a card. Respond in the terminal. Text submission from any source is blocked during the pause because the CLI menu would treat Enter as “run” or “build”.

In a Terminal (CLI) grok session, a Grok Build permission rule can pause a turn. The mirror shows **Awaiting permission**. Respond to the approval menu in the terminal. Message sending is blocked until you respond.

kiro reports pending tool approvals as **Question**. lcpp displays tool approval and question cards in the mirror while the state remains **Working**. muse does not request tool approvals and therefore does not report **Awaiting permission** (see footnote 13).

### Usage limits and background work

- When a usage limit stops a turn, claude, Managed codex, Terminal (CLI) agy, and muse display **Waiting for limit reset** with the time and resume automatically when the limit resets.
- agy schedules a resume only if automatic resume is enabled and the banner provides a reset time. A subsequent successful turn cancels that resume.
- An agy turn refused by its quota is reported as failed, with the refusal and its reset countdown as the reason, when the installed agy version records the refusal in its conversation. An auto-run waits for the reset. It closes as failed if, for five minutes, no resume is booked and the terminal does not show the limit.
- claude and codex move the resume earlier if the limit resets before the scheduled time. Completing a turn manually cancels the reservation. Stopping the session leaves the reservation in place.
- A Claude Code turn that ends normally at a usage limit also shows **Waiting for limit reset**. Agent Fleet schedules a resume if automatic resume is enabled and the account reset time is known.
- When work from a completed turn continues in the background, claude, Managed codex, agy, and muse show **Ready · running in background**.

### Resuming stopped sessions

All session kinds with a conversation support resume. claude, codex, opencode, copilot, cursor, grok, kiro, agy, lcpp, and muse cannot resume if the original working folder was removed. shell falls back to the home directory. `shell` and `ssm` have no conversation, state model, or notifications. See [stopping and resuming sessions](../user/sessions/stop-resume.md#folder-missing-cant-resume-and-the-row-will-not-open).

## Turn interruption and message queues

See [stopping a turn with queued messages](../user/sessions/queue.md#stop-a-turn-when-something-is-queued) for the general procedure.

### Managed

- **A message sent while a turn runs.** codex and muse do not queue it: the agent takes it into
  the running turn at once, so there is usually no need to stop. If you stop anyway, the message
  ends with that turn, and the next turn still sees it in the conversation. The same holds for
  **Send now** on the waiting list. Every other kind accepts the message and handles it after the
  running turn.
- **A stop that arrives while a message is being handed over.** On codex and muse it still stops
  the message the moment the agent starts it (lcpp runs inside the Agent and stops it the same
  way). On copilot, cursor, kiro and opencode that stop is best effort: the message can take a
  first step before it stops.
- **Cancelling a question** stops the turn on codex only. The other kinds answer the question as
  declined and leave the queue alone.
- **A codex question can outlast its turn.** Newer models ask without holding the turn: they sleep,
  work on, or end the turn while the question waits. The session shows **Question** until you
  answer, and the answer wakes the sleeping turn or starts the next one. Sending a message instead
  withdraws the question, and so does **Stop**. Older models hold the turn until you answer or
  cancel, and take no message meanwhile.

### Terminal (CLI)

**Stop** sends the CLI interrupt key. Most CLIs receive Esc. opencode receives Esc twice, and cursor, grok, and copilot receive Ctrl+C during an active turn. For these three agents, **Stop** reports that no turn is running when the session is idle.

A codex question can outlast its turn here too. The session shows **Question** while the turn runs on and after it ends, the question is in the conversation, and the next message you send is the answer. **Stop** during the turn withdraws the question. Messages you hold in the chat's queue and messages from another session wait until you have answered. Scheduled runs and messages sent over MCP are refused until then, because the CLI would take them as your answer.

The following results were measured once per CLI with a prompt entered during a turn. Behavior may change with CLI updates.

| CLI | Stop while a prompt is queued | The pane is closed while a prompt is queued |
|---|---|---|
| claude | The turn stops and the queued prompt runs next. | The queued prompt is lost. |
| codex | The turn stops and the queued prompt runs next. | The queued prompt still runs: codex's background process continues after the pane closes. |
| opencode | Stop sends two Esc about half a second apart (one Esc only arms the interrupt). The turn stops and the queued prompt runs next. | The queued prompt still runs: opencode's background server continues after the pane closes. |
| cursor | Stop sends Ctrl+C: the turn stops and the prompt is left unsent in the CLI's panel (a plain Esc would cancel the queued prompt and let the turn run on). | Not restored or run when the CLI resumes. |
| grok | Ctrl+C stops the turn. The CLI restores the draft in its input field. | Not measured. |
| kiro | The turn stops and the queued prompt runs next. | Not restored or run when the CLI resumes. |
| copilot | Stop sends Ctrl+C: the turn stops and the queued prompt is dropped (a plain Esc does not interrupt). | Not restored or run when the CLI resumes. |
| agy | Not measured (Stop still sends one Esc; the reply says the key is unmeasured). | Not measured. |

### Cross-session messages to Terminal (CLI)

Messages from other sessions follow the same rules. Reports to the sender vary by CLI.

- A message to a claude session in the middle of a turn is reported as queued, not delivered:
  claude keeps it in memory only, so ending the pane before the turn ends (stopping, archiving or
  recreating the session) loses it.
- A message to a claude session whose CLI was launched less than three minutes ago (for example one
  the send just resumed) is reported as queued, waiting on `starting`: text typed while claude
  boots can be lost, so the message is held and delivered once the pane has sat idle at its prompt
  for about 45 seconds.
- A message to a cursor session whose CLI refuses it at submit (for example a model the plan
  cannot use) is reported the same way, with the CLI's error text: the message stays in the input
  box and nothing runs it, so the sender is told not to resend.
- A message to a cursor session whose input box still holds unsent text (a prompt the CLI refused
  earlier, or a draft) is refused, because cursor would run the two as one prompt. The sender is
  told to have that text sent or cleared in the pane first.

## Session moves between agents

A move ([Hand off to another session or agent](../user/sessions/handoff.md#move-to-another-agent))
has two sides, and a kind can be on one without the other.

| Kind | As the source | As the target |
|---|:--:|:--:|
| claude | ✓ | ✓ |
| codex | ✓ | ✓ |
| opencode | ✓ | ✓ |
| copilot | ✓ | ✓ |
| cursor | ✓ (not a stopped Managed session) | — |
| grok | ✓ (resume stopped Managed sessions first) | — (unverified) |
| kiro | ✓ | ✓ |
| agy | ✓ | ✓ |
| lcpp | ✓ | — (cannot read the handover file) |
| muse | ✓ | ✓ |
| shell / ssm | — | — |

- **A stopped Managed cursor session cannot be moved.** Its conversation lived only in the
  running agent, so nothing is left to write the handover file from.
- **Resume a stopped Managed grok session before moving it.** Resuming loads its conversation, which the handover uses.
- **cursor is not offered as a target.** Reading the handover file through its Managed
  driver is not available.
- **lcpp is not offered as a target** because its file tools refuse paths outside the working
  folder, and the handover file lives outside it.
- **You can move to the same kind** when the target column shows support. The new session starts
  with the top of the handover file and reads the rest as needed. Where the kind can fork, forking carries more (native history,
  thinking, tool state); kiro and agy cannot fork, so a move is their way to restart a long
  conversation.
- A same-kind target shares the source's quota, so the usage-limit banner does not offer it.
  shell and ssm have no conversation to hand over.

## Agent-specific memory

**Let sessions use Agent Fleet memory** affects the agent-specific memory features as shown below. See [memory settings](../user/memory/settings.md).

| Kind | While the switch is on | Carried into Agent Fleet memory | Written back when it goes off |
|---|---|---|---|
| claude | New sessions, and the assistant chat, run with Claude Code's auto-memory off. | ✓ (imported in the background) | ✓ |
| codex | codex's `features.memories` is switched off, and your value is restored when the switch goes off. | — | — |
| muse | New hosts start with Muse Code's own memory off. | Once, with **Import from muse** | — |
| other kinds | No change. | — | — |

## Claude model routes

Claude supports explicit model routes in Terminal (CLI) execution. Sessions with no explicit route use their usual authentication settings.

| Route | Authentication and billing |
|---|---|
| `anthropic-api` | Uses the key saved under **Settings** → **Connections** → **Model credentials** → **Anthropic API key** and bills by usage. |
| `anthropic-subscription` | Uses the claude.ai sign-in in the workspace. |
| Amazon Bedrock | Uses an AWS profile with **Model route** enabled and records Amazon Bedrock usage as metered. |

### API key authentication

The CLI asks `Detected a custom API key in your environment · use this API key?` once per key. Before launching an `anthropic-api` session, Agent Fleet records the last 20 characters of the key in `.claude.json`, using the same format as the CLI when the user accepts. The session starts without waiting for confirmation or falling back to the claude.ai sign-in.

The CLI can still read the claude.ai sign-in and displays the banner `Both claude.ai and ANTHROPIC_API_KEY set`. The session disables claude.ai connectors, uses the API key, and displays **API Usage Billing** in the header.

To protect the route from settings edits during execution, Agent Fleet sets values that can override the route to empty at the highest writable precedence, the CLI launch flags. This covers endpoints, authentication tokens, cloud provider switches, `apiKeyHelper`, and credentials for the other route.

Agent Fleet stops the session when it detects settings it cannot pin. These include a managed settings file and a file that sets `ANTHROPIC_API_KEY` for an `anthropic-api` session. The CLI documentation places managed settings above launch flags. This precedence was not measured. The key stays off the command line.

### Amazon Bedrock

This route is available when at least one profile under **Settings** → **AWS profiles/SSM** has **Model route** enabled. The operator does not need to enable a separate setting. See [Amazon Bedrock route](bedrock-route.md).

1. Select **Amazon Bedrock** under **Model route** and choose a profile. If you leave the region blank, the profile supplies it.
2. Enter the required **Bedrock model ID** using the Bedrock format for a model ID or system inference profile ID, such as `anthropic.…` or `us.anthropic.…`. Names such as `opus` or `claude-…`, and ARNs, are invalid.

Claude sets that ID using `--model` and its `ANTHROPIC_*_MODEL` variables. Subagents use the same ID and fallback to another model is disabled. The CLI header displays **Amazon Bedrock**.

The workspace route gateway signs each call and records its usage once as metered Amazon Bedrock usage. The session receives a bearer token usable only from its own processes and valid only for the life of the session. AWS credentials stay out of the session.

A call fails immediately without retries if the profile is unmarked, edited, or deleted, confirmation is pending, or SSO sign-in is required. The reason appears under `AWS authentication failed` or `API Error: 503`.

Launch is denied if a settings file sets `AWS_BEARER_TOKEN_BEDROCK`, `CLAUDE_CODE_SKIP_BEDROCK_AUTH`, `awsAuthRefresh`, or `awsCredentialExport`. The same restriction applies to settings files that configure other CLI provider switches, endpoints, or credentials.

The session is bound to the profile at creation. Changes to the profile's account, role, sign-in, or region prevent the existing session from starting again. Start a new session to use the changed profile.

### Credit balance and spend limits

When the API key's account runs out of credit, the turn fails with `Credit balance is too low`. The session does not enter the **Spend limit** state, so adding credits allows you to send again. A claude.ai organization spend limit still keeps the session stopped.

### Continue on the API route after a usage limit

**Continue on the API route** appears when a session explicitly started on `anthropic-subscription` is **Waiting for limit reset** and a saved API key can start it. Sessions created without an explicit route and sessions in the **Spend limit** state are ineligible. Waiting or switching routes cannot clear a spend limit.

The confirmation explains per-token billing. The first response may be slower and cost more if the prompt cache is unavailable on the new route. The dialog also links to the alternative claude.ai usage-credit setting, which applies to all sessions on that sign-in. Agent Fleet leaves this setting unchanged. With usage credits, usage beyond the window is billed at API rates.

On confirmation, Agent Fleet cancels the scheduled automatic resume, stops the old process, saves the new route, and restarts the session. It submits one “carry on” message as ordinary user input. Later turns are recorded as metered `anthropic-api` usage. Earlier turns retain their original route.

| Condition | Behavior |
|---|---|
| A step in the switch fails | Agent Fleet rolls back to the subscription route and reschedules the resume. The banner reports that the switch did not complete and shows the Agent's details. It does not confirm rollback success. Input stays disabled until rollback settles. |
| The switch response is lost after a timeout or disconnect | The banner reports an unknown outcome. Reload to check the current route. |
| The continuation message is handed off | The banner reports that entry of the message could not be confirmed. If the handoff response is lost, check whether the message is already queued before resending. Switching workspaces first skips the send. |
| The scheduled resume could not be canceled immediately | The banner reports the failure. Agent Fleet retries cancellation and ignores an automatic resume that fires before cancellation succeeds. |

The switch is one-way. To use the original route again, start a new session or move the session.

## opencode Amazon Bedrock route

As with Claude, this route uses a profile in **Settings** → **AWS profiles/SSM** with **Model route** enabled. No separate operator setting is required. The workspace route gateway must be running. The opencode off setting under **Model credentials** governs opencode.ai and stored keys. The Amazon Bedrock route remains available.

### Launch and model selection

The route supports Terminal (CLI) and Managed execution. Regular Managed sessions share an opencode server and have no per-session model route. This route uses a dedicated server, either in its terminal pane or alongside the Managed session. The server starts and stops with the session and uses a few hundred MB of memory while running.

1. Select **Amazon Bedrock** under **Model route**, choose a profile, and optionally select a region.
2. Select an **amazon-bedrock/…** model. The picker lists only Amazon Bedrock models on this route and excludes the ordinary opencode default. A model is required to start the session. These models are unavailable in the picker when the route is not selected.

Only Amazon Bedrock models are available within the session. The selected session model also generates the title.

### Authentication, errors, and usage

The route gateway signs each model call. The session receives a bearer token usable only from its own processes and valid only for the life of the session. AWS credentials stay out of the session.

A call fails immediately with a reason and no retry if the profile is unmarked, edited, or deleted, confirmation is pending, or SSO sign-in is required.

If a user configuration or the working directory's `opencode.json[c]` or `.opencode/opencode.json[c]` sets `enabled_providers`, it overrides the provider configured for the route. That setting prevents launch and stops an active session.

The gateway records usage once per call as metered Amazon Bedrock usage. The opencode cost display is unused for these calls.

## Agent selection

Choose an agent based on the accounts or authentication methods you already use and the capabilities you need.

| Agent | Account or use case |
|---|---|
| claude | Anthropic account |
| codex | ChatGPT or OpenAI API |
| opencode | Switching between API keys from multiple providers |
| copilot | GitHub Copilot subscription |
| cursor | Cursor plan |
| grok | Grok Build sign-in with a Cursor account |
| kiro | AWS Builder ID or Kiro plan |
| muse | Meta account or Meta Model API key |
| lcpp | Deployment engine or network llama-server, without a vendor sign-in or subscription limit |

The coding agents support viewing conversations, replying from the mirror, and handing off to another session. See the capability table for image paste and Managed execution support. The context gauge is available on claude, codex, opencode, kiro, lcpp, muse, and Pi. Codex and opencode normally run without a dedicated process for each Managed session, reducing overhead when multiple sessions run at once.

## lcpp hardware measurements

`lcpp` runs on a self-hosted llama.cpp engine instance. These results are from 16 hardware runs.

### Startup and context

- The first turn waits for the engine to provision and start an instance if it is stopped. This took roughly 3.5 to 7 minutes. Most measured starts took 4 to 5 minutes, and one timed out at 302 seconds. Later turns respond quickly while the instance stays running.
- Use a context window of at least 8,000 tokens. At 3,500 tokens, Gemma and Qwen3-Coder compacted repeatedly and the harness deliberately stopped to prevent an infinite loop. Both completed at 8,000 tokens, and compaction did not occur at 24,000 tokens.
- Changing models on the same engine did not cause another cold start. Only the initial instance provisioning incurred that startup cost.

### Model families and turn counts

At the same context window, model families can differ in cost by several times. In a benchmark with five fixes to a small project and one recall question, all four models completed successfully in the following numbers of turns.

| Model | Turns |
|---|---|
| Qwen3.8 | 29–30 |
| Gemma-4 | 63 (8,000 tokens) |
| GPT-OSS | 95 |
| Qwen3-Coder | 164 (8,000 tokens) |

Qwen3, GPT-OSS, and Gemma were verified across four checkpoints. Select a verified family from the catalog. The engine build lacks a Llama-specific tool call parser, so calls from `llama-3.1-8b-instruct-q4_k_m` fail to parse.

`lcpp` is available only in Managed execution. See footnote 9.

## Muse Code capabilities

Muse Code provides its own scheduling, cross-session messaging, and conversation list. The Console has the following visibility and control limits.

### Muse Code schedules

Muse Code schedules run a prompt automatically while the session is running. Repeating schedules expire after seven days. When a schedule fires, the mirror displays a `scheduledFire` event.

Ask the session that owns a schedule to list or delete it. These schedules are absent from the Console schedule list and Agent Fleet cannot cancel them. Muse Code has no separate setting for disabling scheduling. Its available control removes all MCP tools, including those supplied by Agent Fleet. The **Scheduled (unattended) runs** capability above refers to Agent Fleet's own schedules.

### Cross-session messages and names

Muse Code stores its own cross-session messaging data and session name registry in the user's home directory. Messages sent through Muse Code do not appear in the mirror, conversation, or notifications. Registry names are separate from Console session names. Use Agent Fleet cross-session messaging when messages need to appear in the mirror.

### Muse Code conversation list

Muse Code sessions in a workspace share a per-user store. In testing, one session could list a conversation from an unrelated Muse Code session. Agent Fleet only surfaces conversations it started. A session can access other Muse Code conversations through Muse Code commands and the `read-session` skill.

## Notes

- Rovo Dev was evaluated as an additional agent and remains unimplemented.
- See `docs/build/` for driver-specific debugging information.

> [!WARNING]
> Agents can run commands, edit files, and push changes. Scheduled runs are unattended, and modes that skip permission prompts do not request approval for each action. `shell` and `ssm` execute the input verbatim. Maintain backups, use least-privilege credentials, and use approval controls.

¹¹ The launch menu and assistant agent picker require Muse Code installation and sign-in before they list muse. Muse Code is proprietary and excluded from the workspace image. Install it on demand from its card under **Settings** → **Agents**, which adds about 299 MB to the home directory. An unauthenticated session accepts input and fails each turn.

The muse assistant uses one headless run per turn and retains the conversation across turns. Agent Fleet disables shell, file-writing, and web tools in these runs. In two tests with a prompt to write a file, the assistant made no tool calls and wrote no file.

¹² Agent Fleet captures the muse conversation while the session runs so it can display history after the session stops. Muse Code's own session file is an internal runtime log and is unused for the displayed history.

¹³ The dash for muse in **Choosing to skip permission prompts** indicates that tools run without an approval gate. muse has no skip-approval control. The container security profile prevents Muse Code from creating its sandbox. The flag used to disable the sandbox also removes filesystem and local network restrictions. Policy allows calls before approval is considered. In testing, muse wrote a file outside its working directory without confirmation. A muse session has the same container access as `shell`, and the warning above applies.

¹⁴ When **Contributor mode** is enabled, Meta may use conversations, including cross-session messages, for product improvement. Agent Fleet sets the mode explicitly on each muse process that handles conversations. It is off by default. Enable it under **Settings** → **Agents** → **Muse Code** → **Behaviour**.

Existing sessions retain the mode set at creation across stops, starts, Agent restarts, forks, and recreations. Changes apply to new sessions and the next assistant chat or AI assist turn. Only the Console can enable this setting.

Muse Code 1.3 offered a `-contributor` version of each model and defaulted to that version. If the host still lists these variants, a session launched on **Default** runs on the newest model without the contributor clause. The variants remain available for explicit selection. Configure the default model and reasoning effort (`none` through `ultra`) in the same **Behaviour** settings.

When the recommended assistant model is selected under **Settings** → **AI**, the assistant uses the newest model without the contributor clause. If Agent Fleet cannot read the model list, it rejects the turn without falling back to Muse Code's default.

¹⁵ The muse chip displays the last subscription usage reading received from a running session. Muse Code reports usage over its session protocol after a turn finishes. Agent Fleet cannot fetch it directly. Before the first reading, “—” means that usage has not been observed.

The provider determines the first usage window's length, measured at five hours. Its label is **current window**. Agent Fleet persists the last reading and restores it after restart only for the account that recorded it. A window past its reset time displays “—” for stale data.

¹⁶ Muse Code stores individual rules in `~/.config/muse/AGENTS.md`. Agent Fleet writes workspace policy and user instructions in two marked blocks and preserves other user content. Workspace topic files are delivered as skills under `~/.config/muse/skills/`.

The session runs with the working directory trusted and reads the repository's own `AGENTS.md`. If both `AGENTS.md` and `CLAUDE.md` exist, Muse Code uses `AGENTS.md` and reports skipping the other file.

¹⁷ Agent Fleet passes integration servers to Muse Code when the session starts without writing them into a configuration file. lcpp is the other kind with no configuration file (see footnote 18). Each muse session can have a different server set. A change only affects sessions launched afterward. Running sessions keep the set they received at startup.

Servers start on the first turn, so a newly opened session initially shows no connections. All servers are optional. A server startup failure disables that integration and the session continues.

¹⁸ lcpp runs without a vendor CLI. Agent Fleet reads the enabled servers and connects to them at the start of every turn. Changes take effect on the next turn of existing sessions without a restart. An unreachable server's tools are unavailable for that turn. The turn continues, and Agent Fleet records the failure once in the conversation.

Integration tools require approval before execution. Agent Fleet runs the tools itself and cannot determine whether a tool is read-only from the MCP protocol.

¹⁹ lcpp lists models from the configured llama.cpp server and requires an explicit choice at launch. The same task can incur different costs for different models. In one measurement it took 29 turns on one family and 164 on another, and both completed correctly. Switching models reuses the instance. See [lcpp hardware measurements](#lcpp-hardware-measurements).

²⁰ Forking requires Managed execution for codex and opencode because their CLI launch commands cannot pass a fork point. lcpp and muse always run Managed. An opencode 2 Terminal (CLI) session can also fork when attached to a shared server, which accepts the fork point. A Terminal session on a private server cannot fork.

²¹ Set copilot Plan mode at launch or switch it in the Managed settings.

²² cursor fetches the models available to the signed-in account. New sessions launched on **Default** use Auto, including on the Free plan, regardless of the CLI's previous model or settings. Select a specific model explicitly if needed. A resumed Terminal session retains the model recorded in the conversation. kiro offers named models, including Auto, Claude Sonnet, and Haiku, on its Free plan.

²³ RTK rewrites shell commands to reduce tokens in command output. Configure it by kind under **Settings** → **Agents**. It requires `rtk` in the workspace image.

A hook or plugin rewrites each shell command before execution in claude, opencode, and copilot. For copilot, changes apply to sessions started afterward. codex, agy, and grok use best-effort instructions requesting `rtk` because they lack command rewriting. cursor, kiro, lcpp, and muse have no RTK setting. The table is checked against the RTK artifacts provided by each driver.

²⁴ Starting child sessions and sending messages between sessions are opt-in under **Settings** → **Sessions**. Both use Agent Fleet's MCP server. Their availability follows **Receives integration (MCP) servers** and is checked against the same code field.

All ten kinds in this row can be children or message targets. A stopped target resumes first. `shell` and `ssm` do not support either feature because received text would be run as a command.

²⁵ Image studio bindings are supported when the execution method can identify the session. The table is checked against the code.

- codex and grok support both methods. claude and agy run in Terminal (CLI) only, and lcpp runs Managed only. Each can bind under its supported execution method.
- Managed opencode shares a server across sessions in a folder and cannot attribute writes to individual sessions. Managed copilot, cursor, and kiro cannot pass the session name. These four kinds bind in Terminal (CLI) only.
- muse cannot pass the session name under Managed execution and has no Terminal (CLI) option. It cannot be bound to a studio.

The studio uses a worktree by default. Only Terminal (CLI) sessions and lcpp allow disabling it in the Console.

²⁶ This capability covers listing and loading skills from a connected MCP server, as measured in `docs/log/139`.

claude can fetch the required feature flags because Agent Fleet launches it without `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` and `DISABLE_TELEMETRY`. Deployments that keep those variables set and claude sessions on the Bedrock route cannot load these skills. See [keeping Claude's telemetry gate variables set](../operate/secure/controls.md#keep-claudes-telemetry-gate-variables-set).

opencode can load these skills with `experimental.mcp_skills: true`, which Agent Fleet leaves disabled. Testing found that codex, cursor, kiro, and muse do not load them. The dash for copilot, agy, and grok means unverified. lcpp has no CLI.

²⁷ The mirror shows Grok Build history while a Terminal (CLI) session is stopped. Resume a Managed session to load its history into the mirror.

²⁸ Pi is given each attached file's path. It asks for your approval each time it opens one with its read tool, and an image read that way reaches a model that accepts images on all three Pi routes ([Attach files and images](../user/agents/pi.md#attach-files-and-images)).
