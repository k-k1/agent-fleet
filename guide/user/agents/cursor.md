---
audience: "anyone who wants to run the Cursor CLI in sessions"
source_of_truth: "the Cursor card in the Console's Settings > Model credentials, and its behavior in Settings > Agents"
---

# Connect Cursor

English | [日本語](cursor.ja.md)

Sign in with a Cursor account to run the Cursor CLI (cursor) in sessions. Complete authorization in the browser. There is no code to paste.

## Connect

![The Cursor card before signing in: the "Sign in to Cursor" button and the note that a Cursor account is needed](../../assets/agents-cursor-en-light.webp)

1. Press "**Sign in to Cursor**" on the **Cursor** card in **⚙Settings → Model credentials**.
2. Approve the authorization in the browser tab that opens.

Once you approve, the card automatically shows "**Connected**". You need a Cursor account. An API key cannot connect it.

After connecting, Cursor is available when you start a session. If authentication expires, repeat the connection steps.

## Behavior

The items under "**Behavior**" on the **Cursor** card in **⚙Settings → Agents** are [the common agent settings](choose.md#choose-the-behavior). It has no RTK setting. These settings apply to new sessions.

## Notes

- Select a model available to the account when starting a session. The model is fixed for that session.
- Check the remaining quota on the Cursor dashboard. There is no usage chip on the workspace toolbar.
- Cursor stores User Rules in the account, with no workspace-level location for them. Agent instructions do not apply.
- Cursor runs read-only when used as the assistant.
- **Terminal (CLI) sessions record their tokens per turn.** They appear in ⚙Settings → Agent usage as "partial" ([Check prices and usage](usage.md#token-usage-breakdown)).
- To record them, Agent Fleet adds a `stop` entry to `~/.cursor/hooks.json`. Agent Fleet preserves other entries in the file.
- A stopped Managed session cannot show its conversation history. Start it in Terminal (CLI) if you need to access conversation history after stopping.

Specify the tool when requesting AWS or Google Cloud operations. Cursor does not receive instructions for `af-aws-exec` and `af-gcloud-exec` by default. See [Use AWS SSO](../integrations/aws-sso.md) and [Use Google Cloud](../integrations/gcloud.md).

## Troubleshooting

### The card says "Not available in this container image"

The workspace image does not include cursor. Ask your administrator.

### "Failed to start Cursor sign-in" appears

Press "**Sign in to Cursor**" again. If it keeps happening, check that the workspace has external network access.

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
