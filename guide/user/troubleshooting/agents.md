---
audience: "anyone whose agent login expired, whose model is not offered, or whose assistant stopped"
source_of_truth: "the Console's Settings > Model credentials, Agents and Assistant, and the model choices in the launch dialog"
---

# Fix an agent's login or a missing model

English | [日本語](agents.ja.md)

Diagnose and resolve issues when an agent's authentication expires, a desired model is unavailable, or the assistant stops responding. Setup instructions for each agent start from [Choose an agent](../agents/choose.md).

## A claude session shows a login screen such as "Select login method"

In most cases, the connection itself is still valid; claude's interactive screen is simply repeating its first-run setup.

- **Resuming** the session or selecting **"Recreate (current conversation goes to the archive)"** from the ⋯ menu resolves the issue in most cases.
- Running `/login` directly in the terminal also works.

Verify the connection status on the Claude card under **⚙ Settings → Model credentials** ([Connect Claude](../agents/claude.md#connect)).

## The agent stopped, saying its login has expired

The conversation error includes a **"Re-authenticate"** button, which opens **⚙ Settings → Model credentials** scrolled to that agent's card. Sign in again there to continue the session from where it stopped.

- Once you re-authenticate, the error text updates to **"Re-authenticated. …"** and the button disappears.
- On Claude with **"Auto-resume a cut-off turn"** enabled, the session resumes automatically from the interruption point, and the resumed exchange carries an **"Auto-resume"** badge.
- The error banner remains red as a record of the failure that occurred.
- If the session does not resume automatically after a short wait, send "continue" in the conversation to resume from the same point.

## "Login expired — sign in again", and sending starts nothing

The workspace's Claude login has expired. Because credential files remain on disk, the terminal appears to be at a normal prompt, but sent messages do not start a turn. The Console therefore shows **"Login expired — sign in again"** instead of ready and blocks sends.

1. Select **"Re-authenticate"** on the Claude card under **⚙ Settings → Model credentials**.
2. Sign in again; the session can continue without being stopped.

See [Connect Claude](../agents/claude.md#connect) or [Connect Codex](../agents/codex.md#connect) for sign-in steps.

- Codex likewise blocks sends after a turn fails due to an expired login until you re-authenticate. The refusal toast and its **"Re-authenticate"** button open that agent's card.
- The launch dialog also warns about an expired login while still allowing launch. However, the first prompt is not delivered, and a toast with **"Re-authenticate"** notifies you once; sign in again and resend the prompt.

Within three days of expiration, the card displays **"Expires in N day(s)"**. Because the CLI's built-in warning appears only briefly in the final day, monitor this card to catch expirations early.

## The assistant chat says "Your Claude login has expired"

The assistant chat reports the same condition as **"Your Claude login has expired. Re-authenticate, then send again."**

- Select **"Re-authenticate"** to open the Claude card and sign in again.
- Select **"Retry"** to resend the failed message.

The original error remains accessible under **"Details"**. See [Ask an assistant](../chat/assistant.md#choose-between-a-chat-and-a-session) for assistant chat usage.

## Connecting codex goes nowhere after you approve

To connect using a ChatGPT subscription, first enable "Enable device code authentication for Codex" under **"Settings > Security"** in ChatGPT. While it is disabled, browser approval will not complete the connection ([Connect Codex](../agents/codex.md)).

## The model you want is not offered, or launching with it is refused

The model may be listed under **"Models to exclude"** on that agent's card. Excluded models are hidden from the launch dialog, the default model selector, and the assistant's model list, and launches requesting them by name (including scheduled runs and assistant-initiated launches) are refused. See [Choose an agent](../agents/choose.md#exclude-models) to remove exclusions.

To use a specific Claude release (a full identifier such as `claude-opus-4-8`), add it under **"Additional Claude models"** on the same screen.

## The launch dialog offers only "Default"

`codex`, `opencode`, `copilot`, `cursor`, `grok`, `kiro`, `agy`, `lcpp`, and `muse` fetch their available model list when the launch dialog opens. Seeing **"Loading models…"** briefly is normal; wait for it to finish and check the resulting message.

| Message | Action |
|---|---|
| **"Every model is excluded in settings …"** | Review **"Models to exclude"** on that agent's card. |
| **"The current billing choice leaves no model to pick …"** | Review **"opencode.ai billing"** on the opencode card ([Connect OpenCode](../agents/opencode.md)). |
| **"Only the default model is available (check this agent's connection and plan)."** | The agent returned an empty list. Verify the connection and plan on its card. On a GitHub Copilot Free plan, this is normal because only Auto (Copilot Fusion) is available. |
| **"Couldn't fetch the model list — the workspace may have only just started …"** | The list could not be retrieved. Right after workspace startup, the Agent may not be listening yet; wait half a minute and reopen the dialog. |

## A GitHub Copilot session ends every turn with "Model … is not available"

The selected model is not included in your Copilot plan. Your GitHub connection is working—`copilot` authenticates through it, and your plan governs which models are allowed. A Copilot Free plan permits only Auto (labeled **Copilot Fusion** in `copilot`). Although `/model` still lists other models, selecting any of them fails with this error.

Relaunch the session with the model set to **"Default"**. Choosing a specific model requires a paid Copilot plan on the GitHub account. When launch itself fails with this error, the message includes the same guidance to check plan eligibility and relaunch with **"Default"**.

Provider errors such as `Model … is not available` appear as error text in the conversation and are returned by `get_session_output`. The turn finishes as failed, so a parent session's `fleet.session.idle` watch and status reason record `turn-failed`.

## A GitHub Copilot session says "not signed in … the prompt was not submitted"

A Terminal (CLI) Copilot session has no working sign-in, or could not load its models. The terminal shows `Please use /login to sign in to use Copilot`, `Authentication token found but could not be validated.` or `Failed to load models`. No turn starts from a prompt typed into Copilot in this state, so Agent Fleet refuses the send.

After `Failed to load models`, the last prompt may be left in the terminal's input box. Stopping the session can lose it, so copy it first.

Check the GitHub connection ([Connect GitHub Copilot](../agents/copilot.md)) and the account's Copilot plan, then stop and resume the session: a running session does not recover when the connection does. Do not run `/login`, even where the terminal suggests it ([why](../agents/copilot.md#do-not-use-login)).

## A send says the CLI is still starting, or the prompt may still be in the input box

A Terminal (CLI) session refuses a send it cannot deliver instead of leaving it behind.

- **"The CLI is still starting, or has no model provider, so nothing was sent."** The CLI was not ready to take a prompt, for example while Copilot is still loading. Nothing was typed into the terminal, so send the message again in a moment.
- **"The CLI did not take the prompt, and it may still be in the terminal's input box."** Open the session's terminal and submit or clear the text there. Sending it again from the Console can run it twice.

## An opencode session stays "working" and nothing comes back

Check above the conversation for the banner **"The provider returned an error and the agent is retrying (attempt N): …"**. `opencode` is retrying a provider error; see [Connect OpenCode](../agents/opencode.md#the-provider-returned-an-error-and-the-agent-is-retrying-appears) for causes and fixes.

This banner appears in Managed sessions. Terminal (CLI) sessions display `opencode`'s own retry output directly in the terminal instead.

## Starting opencode says "This opencode version is not supported"

The `opencode` binary in the workspace is older than version 2, typically because it was manually installed or pinned. Agent Fleet supports only `opencode` 2 (`@opencode/cli`). Remove the older binary or pin a `2.x` release, then relaunch the session ([Connect OpenCode](../agents/opencode.md)).

## The assistant stopped carrying on by itself

It reached the unattended auto-reply limit. To prevent runaway loops, the assistant can take only a bounded number of consecutive turns without user input (10 by default, 50 maximum). **Send a new message to resume.**

- Adjust the limit via **"Unattended auto-reply limit"** under **⚙ Settings → Assistant** (cannot be set to unlimited).
- To stop normal completion reports from triggering automatic replies, enable **"Quiet completion reports"** on the same screen so only the report card and notification are delivered.

See [Hand work to the Fleet Operator](../fleet/operator.md#receive-reports) for how automatic replies work.

## The assistant chat says the context is over the limit and does not answer

The conversation has exceeded the context limit. Continue using one of the following options:

- Select **"Compact"** at the right end of the context bar to summarize and continue.
- Open a new chat and pass along only the key context.

Starting a turn above 90 % usage triggers automatic compaction beforehand; exceeding the limit before that point puts the chat into this state. Lowering **"Auto-compact threshold (tokens)"** under **⚙ Settings → Assistant** helps prevent this ([Ask an assistant](../chat/assistant.md#compact-a-long-conversation)).

## Related

- [Choose an agent](../agents/choose.md)
- [Connect Claude](../agents/claude.md)
- [Connect Codex](../agents/codex.md)
- [Connect OpenCode](../agents/opencode.md)
- [Ask an assistant](../chat/assistant.md)
