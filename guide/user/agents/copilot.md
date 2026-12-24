---
audience: "anyone who wants to run the GitHub Copilot CLI in sessions"
source_of_truth: "the GitHub Copilot card in the Console's Settings > Model credentials, and its behavior in Settings > Agents"
---

# Connect GitHub Copilot

English | [日本語](copilot.ja.md)

Connect GitHub to run the GitHub Copilot CLI (copilot) in sessions. Copilot requires no separate sign-in.

## Connect

![The GitHub Copilot card once GitHub is connected: it reads "Connected" and has no sign-in button of its own](../../assets/agents-copilot-en-light.webp)

1. Connect GitHub in **⚙Settings → Git hosting** ([Use the GitHub CLI](../integrations/github-cli.md)).
2. Check that the **GitHub Copilot** card in **⚙Settings → Model credentials** reads "**Connected**".

Until GitHub is connected, the card shows "**Connect GitHub first.**" and "**Open Git hosting**".

The GitHub account needs a **Copilot subscription** (the Free plan included). Without one, the first instruction fails with an error.

After connecting, GitHub Copilot is available when you start a session. Disconnecting GitHub also disconnects Copilot.

## Do not use `/login`

Do not run `/login` or `copilot login` in a Workspace. A Workspace has no system keychain, so the CLI asks to save the token in a plain-text file under `~/.copilot/`. If it asks, decline.

The CLI's own screen may still suggest it, for example `Please use /login to sign in to use Copilot` or `Use /login to re-authenticate.`. Instead, check the GitHub connection and the account's Copilot plan, then stop and resume the session.

## Behavior

The items under "**Behavior**" on the **GitHub Copilot** card in **⚙Settings → Agents** are [the common agent settings](choose.md#choose-the-behavior). These settings apply to new sessions.

- **RTK** rewrites all shell commands to run through rtk ([Check prices and usage](usage.md#save-tokens-with-rtk)).

## Notes

- The Free plan offers only Auto, which lets Copilot select the model. Paid plans list the models available to the account.
- The Free plan has a small monthly allowance. Check usage in GitHub settings or in the usage chip on the workspace toolbar ([Check prices and usage](usage.md)).

## Troubleshooting

### The first instruction fails with an error

Check that the GitHub account has a Copilot subscription.

### The card says "Not available in this container image"

The workspace image does not include copilot. Ask your administrator.

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
- [Use the GitHub CLI](../integrations/github-cli.md)
