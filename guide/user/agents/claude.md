---
audience: "anyone who wants to run Claude Code in sessions"
source_of_truth: "the Claude Code card in the Console's Settings > Model credentials, and its behavior in Settings > Agents"
---

# Connect Claude

English | [日本語](claude.ja.md)

Sign in with your Anthropic account and sessions can run Claude Code.
It runs in Terminal (CLI), and the session view mirrors the conversation.

## Connect

Open the **Claude Code** card in **⚙Settings → Model credentials**.

![The Claude Code card in Settings > Model credentials: connected, with the account's email, the plan, "Expires in 2 day(s)", and the Re-authenticate and Disconnect buttons](../../assets/agents-claude-en-light.webp)

1. Press "**Connect via OAuth**". The sign-in page opens in a new tab; if it does not, open it from "**the sign-in link ↗**".
2. Approve in your own browser.
3. Paste the code you are shown into "**Paste the code**" and press "**Done**".

The card reads "**Connected**" with the account's email and plan (`…@example.com · pro` for example).
As the sign-in nears its expiry, the card shows "**Expires in N day(s)**". The CLI warning appears only shortly before expiration.

After connecting, Claude Code is available when you start a session.

## Behavior

"**Behavior**" on the **Claude Code** card in **⚙Settings → Agents** has, besides [the common agent settings](choose.md#choose-the-behavior), the following. These settings apply to new sessions.

| Setting | Behavior |
|---|---|
| Additional Claude models | Adds full model IDs such as `claude-opus-4-8` to the selector. |
| Stream replies in the chat view | Selects "**Typewriter**" (default), "**Line by line**" or "**Off**" for reply display. |
| Auto-resume a cut-off turn | Automatically continues turns interrupted by a transient issue, such as a dropped connection. The default is on. |
| Auto-resume after a usage limit resets | Selects **Resume with AF** (default), **Continue with Claude** or **Off** for subscription sessions. |
| Remote control | Enables control of a running session from a compatible client such as the Claude app ([Use Remote control](#use-remote-control)). |
| Notifications | Sends a notification when the session state changes. |
| Idle compaction | Lets Claude Code automatically compact long idle conversations. The default is on. |
| Auto-compact at about 400K | Compacts conversations at about 400,000 tokens on models with a 1-million-token context window. The default is on. |

- Selecting a tier such as Opus, Sonnet or Haiku as the **default model** tracks the latest release in that tier. A full model ID pins a specific release.
- Claude Code checks whether an additional model is available at session startup. Removing an additional model has no effect on existing sessions.
- Streaming affects display only. The view receives completed lines, so a long paragraph can appear at once.

### Automatic conversation compaction

**Idle compaction** summarizes conversations of at least 200,000 tokens about 54 minutes after the last action. This reduces the cost of the next turn.

**Auto-compact at about 400K** follows the Claude Code default from v2.1.334. Turning it off changes the user-level default across models so that compaction occurs only near 1 million tokens. A per-model value saved with `/autocompact` takes precedence for that model. Changes apply to sessions started or resumed afterward.

The context gauge estimates the compaction point from user settings and environment variables. With this setting on, the gauge uses 400,000 tokens as its capacity and expands to 1 million if usage exceeds 400,000. If automatic compaction itself is off, the gauge uses the model's full context window.

### Resume after a usage limit

- **Resume with AF** schedules one continuation if the reset time is known. The workspace can stop while waiting and start again for delivery.
- **Continue with Claude** uses Claude Code's own wait mechanism. The session and workspace must stay running. Long waits may require manual action.
- **Off** requires a manual continuation. Claude Code applies the setting at its next launch.

Archiving a session cancels its scheduled AF continuation. Restoring the session does not restore the reservation. A later usage limit can schedule a new continuation. If AF cannot deliver a scheduled continuation because the session is stopped or moving, it waits 12 hours before scheduling another continuation for the same interruption. Send a message to the session to continue ([Usage limits](../../ref/limits.md)).

The automatic message begins with `[agent-fleet:notice kind=limit-resume reply=none]` and tells the session to continue where it stopped. It carries no new task instructions.

### Use Remote control

Remote control is off in a new workspace. Turn it on, and sessions started or resumed afterwards can use it.

- Remote control and MCP skills require Claude Code to fetch feature flags. Claude sessions start without `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` or `DISABLE_TELEMETRY`.
- Claude Code sends usage telemetry, including latency, reliability and usage patterns, to Anthropic. It also fetches release notes, PR/MR status and feature availability, and supports `/feedback`.
- Error reporting and auto-update stay off through their own variables.

If the deployment keeps both variables set, Remote control cannot start and the card shows a note next to the toggle. For details, ask your administrator or see [Keep Claude's telemetry gate variables set](../../operate/secure/controls.md#keep-claudes-telemetry-gate-variables-set).

If Remote control is enabled and still cannot connect, check the following settings.

| Condition | Resolution |
|---|---|
| `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` is in the `env` of a Claude `settings.json` (user, project, local or managed) | Remove the variable from the settings file. Its presence alone disables Remote control. The toggle does not modify settings files. |
| `DISABLE_TELEMETRY` is in such an `env` | On Claude Code 2.1.283 or later it blocks Remote control only where your organisation requires Trusted Devices. Delete the line if it does. |
| A project or local settings file overrides `remoteControlAtStartup` | Update the settings file that contains the override. |
| Your organisation requires Trusted Devices | The device has to be registered and signed in again before it connects. Ask your administrator ([Claude Code requirements](https://code.claude.com/docs/en/remote-control#requirements)). |

## Notes

- **It can run on an API key too.** Choose the route when you start it in Terminal (CLI), and it runs on the Anthropic API key saved under Model credentials (Anthropic), billed per use.
  The details are in the [Agents reference](../../ref/agents.md#claude-the-api-key-route).
- **Your own skills, hooks and subagents work as well.** See [Bring your Claude Code setup](bring-claude-setup.md).
- Usage chips and RTK are in [Check prices and usage](usage.md).

## Troubleshooting

### The session shows a sign-in screen such as "Select login method"

The saved sign-in is usually still valid. Resume the session or select "**Recreate (current conversation goes to the archive)**" from the ⋯ menu to resolve most cases.
You can also run `/login` in the terminal. The details are in [Fix an agent's login or a missing model](../troubleshooting/agents.md#a-claude-session-shows-a-login-screen-such-as-select-login-method).

### "Login expired — sign in again" appears, and sending starts nothing

The workspace's Claude sign-in has expired. Sign in again with "**Re-authenticate**" on the card, and the session carries on without being stopped.
The details are in [Fix an agent's login or a missing model](../troubleshooting/agents.md#login-expired-sign-in-again-and-sending-starts-nothing).

### Remote control does not connect

Check the [Remote control settings](#use-remote-control). A toggle change applies when you next start or resume a session.

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
- [Bring your Claude Code setup](bring-claude-setup.md)
