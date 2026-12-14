---
audience: "anyone who wants to run Codex in sessions"
source_of_truth: "the Codex card in the Console's Settings > Model credentials, and its behavior in Settings > Agents"
---

# Connect Codex

English | [日本語](codex.ja.md)

Connect with a ChatGPT subscription or an OpenAI API key and sessions can run Codex.
It runs in both Managed and Terminal (CLI).

## Connect

Choose how to connect on the **Codex** card in **⚙Settings → Model credentials**.

![The Codex card before connecting: "Connect with a ChatGPT subscription" (recommended) and "Connect with an API key", with the note about turning on device-code authentication](../../assets/agents-codex-en-light.webp)

| Button | Billing | Prerequisites |
|---|---|---|
| Connect with a ChatGPT subscription (recommended) | Uses the Plus or Pro allowance without an additional charge. | Device-code authentication turned on in ChatGPT |
| Connect with an API key | Uses metered OpenAI API billing. | An OpenAI API key (`sk-…`) |

### Connect with a ChatGPT subscription

1. First turn on "Enable device-code authentication for Codex" under ChatGPT's "**Settings > Security**".
2. Press "**Connect with a ChatGPT subscription**" on the card. A code and a link appear.
3. "**Copy the code**", then "**Open the link and paste**".
4. Approve in the browser, and the card turns "**Connected**".

A connected card shows the account's email and plan.

### Connect with an API key

Press "**Connect with an API key**", paste your OpenAI API key and connect.

After connecting, Codex is available when you start a session.

## Behavior

"**Behavior**" on the **Codex** card in **⚙Settings → Agents** includes the settings below alongside [the common agent settings](choose.md#choose-the-behavior).

| Setting | Behavior |
|---|---|
| Auto-resume after a usage limit resets | Sends one prompt to continue when the limit resets after a Managed Codex turn stops at a usage limit. On by default. |
| Model-switch nudge at usage limits | Shows a suggestion to switch to a lighter model when a usage limit approaches. On by default. |
| Remember Codex's own model and reasoning level | When off, starting a new Managed or Terminal (CLI) session clears these two saved values from Codex's main user configuration. On by default. |

- **Auto-resume** applies to Managed Codex sessions. Archiving the session cancels a booked resume, and restoring it does not book again.
- With the **nudge** on, following it may switch you to a lighter model. Turn it off if you do not want the model to change.
- With **remember** off, the change also affects Terminal launches that share the user configuration. Project settings still apply.
- Enabling **RTK** adds an instruction in `AGENTS.md` to use rtk. The agent decides whether to use rtk (best effort) ([Check prices and usage](usage.md#save-tokens-with-rtk)).

### Model and reasoning level shown at launch

When the launch model is left on Default, the dialog names below the model field the model and reasoning level the session will start with, if Codex's configuration sets them.

- A project's `.codex/config.toml` wins over your user configuration. The dialog reads the one that applies to where you are starting: the repository and working folder, for a new worktree the committed files of its base or branch as of the last fetch, or for a new space the config of a repository that contains it. It adds a note when a failed update at launch could change the answer.
- Your user configuration's saved values are shown only when **remember** is on. Selecting a reasoning level at launch overrides the configured level.
- The dialog says it can't tell when the project's configuration can't be resolved (for example, it is not valid, or the project is marked untrusted), or when your configuration still sets `profile`, which Codex no longer supports.
- If the model it names is under "**Models to exclude**", the dialog shows a warning. Leaving the model on Default still launches the session with the excluded model.
- The dialog also checks the model it names against Codex's own latest copy of its model list, and warns when the model is not in that list or is marked as retiring, as in the model picker. The warning appears a moment after the line. Codex treats a copy fetched in the last five minutes as current, so a change within that time may not show yet. If Codex has no copy that recent (for example, it can't reach the server), or your user configuration was saved after that copy was fetched, the dialog says nothing about it.

## Notes

- Managed Codex does not start a separate process per session, which reduces workspace overhead when many sessions run concurrently.
- The remaining allowance shows in the usage chip on the workspace toolbar ([Check prices and usage](usage.md)).

## Troubleshooting

### Connection does not finish after browser approval

Check that "Enable device-code authentication for Codex" is on under ChatGPT's "**Settings > Security**".
While it is off, approving never finishes the connection.

### Messages are rejected after authentication expires

If a turn fails because authentication expired, select "**Re-authenticate**" on the card before sending another message. After signing in again, you can continue the session from where it stopped.
The details are in [Fix an agent's login or a missing model](../troubleshooting/agents.md#login-expired-sign-in-again-and-sending-starts-nothing).

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
