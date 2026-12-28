---
audience: "anyone who wants to run the Antigravity CLI in sessions"
source_of_truth: "the Antigravity card in the Console's Settings > Model credentials, and its behavior in Settings > Agents"
---

# Connect Antigravity

English | [日本語](agy.ja.md)

Sign in with a Google account to run the Antigravity CLI (agy) in sessions.
Its quota is shared with the Antigravity IDE and Jules on the same Google account.

## Connect

Open the **Antigravity** card in **⚙Settings → Model credentials**.

![The Antigravity card before connecting: the "Google OAuth" method and the "Connect via OAuth" button](../../assets/agents-agy-en-light.webp)

1. Press "**Connect via OAuth**". The Google sign-in page opens in a new tab. If the tab does not open, use "**the sign-in link ↗**".
2. Approve the authorization in your browser.
3. Paste the displayed code into "**Paste the code**" and press "**Done**".

If the account has one Antigravity plan, sign-in uses it. The card shows the account's email and plan. The "**GCP project (coming soon)**" authentication method cannot be chosen yet.

If the authorization code was rejected, check the error message in the Console. For an invalid or expired code, start the connection again and use the new code.

After connecting, select "**Launch Antigravity**" from the launch menu. If authentication expires, repeat the connection steps.

## Behavior

The options under "**Behavior**" on the **Antigravity** card in **⚙Settings → Agents** are [the common agent settings](choose.md#choose-the-behavior). These settings apply to new sessions.

- Enabling **RTK** adds an instruction in `AGENTS.md` to use rtk. The agent decides whether to use rtk (best effort) ([Check prices and usage](usage.md#save-tokens-with-rtk)).

## Execution method and models

- Antigravity runs in Terminal (CLI) only. Managed sessions are unavailable.
- The model list is fetched from the account when the session starts. Reasoning effort is part of the model name, so there is no separate selector.
- The usage chip on the workspace toolbar shows 5-hour and weekly usage ([Check prices and usage](usage.md)).
- Sessions can generate one image per call and pass up to three reference images per edit ([Have a session make images](../images/from-session.md)).

## Background execution

agy can end a turn while a background command is still running. The session shows "**Ready · running in background**" and is not treated as idle during this period.

When background work finishes, agy usually starts the next turn. If agy has not started it within one minute, Agent Fleet sends a single prompt to read the output and continue. The turn has a **Background work** badge. Agent Fleet skips the prompt while the session is waiting for a user response or a message is being delivered. Each session can receive up to three prompts per hour.

Parent sessions, `fleet.session.idle` watches and queue runs receive completion only after agy processes the result and the follow-up turn ends. Long-running commands, such as development servers, can defer this notification for up to two hours.

By default, background work keeps the workspace awake for up to two hours. For a longer build, use "**Keep awake**" ([Stop when done, or keep a session awake](../sessions/auto-stop.md#keep-a-session-awake)).

An unfinished turn loses its in-progress indicator after one hour without changes. The indicator remains visible while a command from that turn is still running.

## Errors and usage limits

When agy ends a turn with an error, the mirror shows the error and any auto-run records a failure.

When Agent Fleet recognizes a quota banner, including one with an `Error ID` line, the session shows "**Waiting for limit reset**". It resumes automatically after the reset if automatic resume is enabled and the banner provides a reset time. If the session stays idle on the quota banner, resume it manually after the reset.

Agent Fleet can record a detected usage-limit refusal as a failed turn even when the terminal has no quota banner. A queued run with a resume already booked continues waiting for it.

## Agent Fleet configuration for agy

- Agent Fleet writes the `agent-fleet` entry in `~/.gemini/config/hooks.json` on each start to report the conversation, work state and executed commands in the mirror. It preserves other entries.
- Agent Fleet marks the working directory as trusted at startup so agy can run without waiting for a trust prompt.
- Agent Fleet keeps telemetry disabled. Sign-in from the card leaves the data-collection box on agy's terms screen unchecked, and agy saves that choice to the Google account. If an earlier sign-in turned data collection on, connect again from the card to turn it off.
- Agent Fleet turns "Show Feedback Survey" off when the user has not configured it. It preserves user-configured values.

## Troubleshooting

### A session says "Antigravity CLI is showing its first-run setup"

agy is on its color scheme or terms-of-service screen, which takes no prompt. Open the terminal and answer it there. On the terms screen, the checkbox is consent for Google to collect your interaction data; leave it unchecked if you do not want that. To skip these screens in new sessions, connect again from the Antigravity card. A session that is already open keeps the screen until you answer it or start it again.

### The card says "Not available on this host", and agy is not among the launch choices

The card shows the reason in parentheses. Select another agent.

### Sign-in ends with "this Google account has more than one plan"

The card cannot ask which plan to use. If the card is already connected, disconnect it first. Then start a Shell session, run `agy`, sign in there and choose the plan. The card then shows the account as connected.

### Sign-in ends with "agy found no plan for this Google account"

Antigravity is not available to that Google account. Check the account's plan with Google or your organization, or sign in with another account.

### Image generation fails with "is not offered image generation"

The connected Antigravity account does not support image generation. Use another image generation route.

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
