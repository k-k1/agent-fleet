---
audience: "anyone who wants to run Claude Code in sessions"
source_of_truth: "the Claude Code card in the Console's Settings > Model credentials, and its behaviour in Settings > Agents"
---

# Connect Claude

English | [日本語](claude.ja.md)

Sign in with your Anthropic account and sessions can run Claude Code.
It runs in Terminal (CLI), and the session view mirrors the conversation.

## How it works

| What you do | What happens |
|---|---|
| Sign in over OAuth on the Claude Code card | claude appears among the kinds of a new session |
| Choose the behavior | claude sessions started afterwards use it |
| Re-authenticate when the sign-in expires | A stopped session can carry on where it stopped |

## Connect

Work on the **Claude Code** card in **⚙Settings → Model credentials**.

![The Claude Code card in Settings > Model credentials: connected, with the account's email, the plan, "Expires in 2 day(s)", and the Re-authenticate and Disconnect buttons](../../assets/agents-claude-en-light.webp)

1. Press "**Connect via OAuth**". The sign-in page opens in a new tab; if it does not, open it from "**the sign-in link ↗**"
2. Approve in your own browser
3. Paste the code you are shown into "**Paste the code**" and press "**Done**"

The card reads "**Connected**" with the account's email and plan (`…@example.com · pro`, say).
As the sign-in nears its expiry, the card shows "**Expires in N day(s)**". The CLI's own warning only appears at the last moment, so this is where you notice.

## Behavior

"**Behavior**" on the **Claude Code** card in **⚙Settings → Agents** has, besides [the items every agent shares](choose.md#choose-the-behavior), the following.

| Item | What it decides |
|---|---|
| Additional Claude models | Adds a full model ID such as `claude-opus-4-8` to the choices |
| Stream replies in the chat view | How a reply being written is shown: "**Typewriter**" (default), "**Line by line**" or "**Off**" |
| Auto-resume a cut-off turn | Whether a turn stopped by something that clears with time, such as a dropped connection, carries on by itself. On by default |
| Auto-resume after a usage limit resets | Choose **Resume with AF** (default), **Continue with Claude**, or **Off** for subscription sessions |
| Remote control | Whether the Claude app on your own device and the like can drive a running session ([below](#use-remote-control)) |
| Notifications | Whether a change of session state notifies you |
| Idle compaction | Whether Claude Code may compact a long conversation by itself while it sits idle. On by default |
| Auto-compact at about 400K | Whether Claude Code compacts a conversation on a 1M-context model at about 400,000 tokens. On by default |

- A tier name such as Opus, Sonnet or Haiku as the **default model** follows that tier's newest release. A full ID added under additional models stays pinned to that release
- Whether an **additional model** is usable is checked by Claude Code when the session starts. Removing one does not change sessions that already have it
- **Streaming** is display only. What reaches the screen is finished lines, so a long paragraph arrives at once
- **Idle compaction** applies to conversations of 200,000 tokens or more, about 54 minutes after the last action. The next turn costs less, but you come back to a summarised conversation
- **Auto-compact at about 400K** follows Claude Code's own default since v2.1.334. Turned off, it sets the user-level default for every model, and a session compacts only near 1,000,000 tokens; a window that `/autocompact` saved for one model still wins for that model. The context gauge of a Claude session estimates the window from the user settings and the environment: with it on, the gauge fills toward 400,000 and widens to 1,000,000 once a session goes past that. With auto-compact itself turned off, the gauge keeps the full window. Sessions started or resumed afterwards follow it
- **Resume with AF** books one continuation when the reset time is known. The workspace can stop while it waits and wake for delivery. Archiving the session cancels the booking, and restoring it does not book again; the next usage limit books anew. A resume that runs but cannot reach the session (it was stopped or being moved) is not booked again right away for the same stop (only after 12 hours): send the session something to carry on ([Usage limits](../../ref/limits.md))
  The message the session receives opens with `[agent-fleet:notice kind=limit-resume reply=none]`, which marks it as automatic. It carries no new instruction, only "continue where you stopped"
- **Continue with Claude** uses Claude Code's own wait. Keep the session and workspace running until it continues. Claude may leave longer waits for you to handle
- **Off** leaves continuation to you. Claude Code applies the selected mode on its next launch

### Use Remote control

Remote control is off in a new workspace. Turn it on, and sessions started or resumed afterwards can use it.

- Claude sessions start without `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` and `DISABLE_TELEMETRY`, because Remote control and MCP skills need Claude Code's feature-flag fetching. Claude Code's usage telemetry is on too (latency, reliability and usage patterns go to Anthropic), release notes, PR/MR status and feature availability are fetched, and `/feedback` works
- Error reporting and auto-update stay off through their own variables
- A deployment can keep both variables set ([Keep Claude's telemetry gate variables set](../../operate/secure/controls.md#keep-claudes-telemetry-gate-variables-set)). Then Remote control does not start whatever the toggle says, and the toggle shows a note saying so. Ask your administrator

Turning it on is not enough in these cases.

| Situation | What to do |
|---|---|
| `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` is in the `env` of a Claude `settings.json` (user, project, local or managed) | Delete that line: it blocks Remote control on its own. The toggle does not edit settings files |
| `DISABLE_TELEMETRY` is in such an `env` | On Claude Code 2.1.283 or later it blocks Remote control only where your organisation requires Trusted Devices. Delete the line if it does |
| A project or local settings file overrides `remoteControlAtStartup` | Fix that settings file |
| Your organisation requires Trusted Devices | The device has to be registered and signed in again before it connects. Ask your administrator ([Claude Code requirements](https://code.claude.com/docs/en/remote-control#requirements)) |

## Good to know

- **It can run on an API key too.** Choose the route when you start it in Terminal (CLI), and it runs on the Anthropic API key saved under Model credentials (Anthropic), billed per use.
  The details are in the [Agents reference](../../ref/agents.md#claude-the-api-key-route)
- **Your own skills, hooks and subagents work as well.** See [Bring your Claude Code setup](bring-claude-setup.md)
- Usage chips and RTK are in [Check prices and usage](usage.md)

## When it goes wrong

### The session shows a sign-in screen such as "Select login method"

The connection is usually still there. Resuming the session, or "**Recreate (current conversation goes to the archive)**" from the ⋯ menu, fixes it most of the time.
Running `/login` in the terminal works too. The details are in [Fix an agent's login or a missing model](../troubleshooting/agents.md#a-claude-session-shows-a-login-screen-such-as-select-login-method).

### "Login expired — sign in again" appears, and sending starts nothing

The workspace's Claude sign-in has expired. Sign in again with "**Re-authenticate**" on the card, and the session carries on without being stopped.
The details are in [Fix an agent's login or a missing model](../troubleshooting/agents.md#login-expired-sign-in-again-and-sending-starts-nothing).

### Remote control does not connect

Check the three cases in [the table above](#use-remote-control). Only a session started or resumed after you changed the toggle picks the change up.

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
- [Bring your Claude Code setup](bring-claude-setup.md)
