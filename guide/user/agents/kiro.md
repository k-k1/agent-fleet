---
audience: "anyone who wants to run Kiro in sessions"
source_of_truth: "the Kiro card in the Console's Settings > Model credentials, and its behavior in Settings > Agents"
---

# Connect Kiro

English | [日本語](kiro.ja.md)

Sign in with a Builder ID, Google, GitHub or a similar account to run Kiro (formerly the Amazon Q Developer CLI) in sessions. A Builder ID provides free access.

## Install

The Kiro CLI is approximately 855 MB. Most deployments omit it from the workspace image.

![The Kiro card before its install: the "Install Kiro" button, which says it downloads about 855 MB into your home](../../assets/agents-kiro-en-light.webp)

1. Press "**Install Kiro**" on the **Kiro** card in **⚙Settings → Agents**.
2. The CLI downloads to your home directory. The download takes a few minutes, and the card continues to show progress if you navigate away.
3. After installation, sign in on the **Kiro** card in **⚙Settings → Model credentials**.

Before installation, the Kiro card in Model credentials shows the installation status and links to the Agents page. The sign-in button appears after installation.

If the workspace image includes Kiro, the installation step does not appear.

## Connect

1. Press "**Sign in to Kiro**" on the **Kiro** card in **⚙Settings → Model credentials**. An authorization link and a code appear.
2. Open the link in the browser, check the code and approve (Builder ID, Google, GitHub and so on).

The card shows the account's email and "**Connected**". An API key cannot connect it.

After connecting, Kiro is available when you start a session.

## Update

When a newer pinned version is available, the **Kiro** card in **⚙Settings → Agents** shows "**A newer version is available**" and "**Update Kiro**".

- The installed version remains active until you press "**Update Kiro**".
- Running sessions continue during the update. The new version applies the next time a session starts.
- Terminal (CLI) sessions update to the pinned version at launch.
- While a Terminal (CLI) launch is updating, a message you send is refused and not typed; send it again once Kiro's input box appears. A first instruction given when the session was started is sent after the update, or reported as not sent if the update takes longer than 20 minutes.

## Behavior

The items under "**Behavior**" on the **Kiro** card in **⚙Settings → Agents** are [the common agent settings](choose.md#choose-the-behavior). It has no RTK setting.

## Notes

- Kiro supports Managed (default) and Terminal (CLI).
- The model list is fetched from the account at session start. The Free plan supports Auto and named models such as Claude Sonnet and Haiku.
- There is no reasoning-effort picker.
- A tool waiting for approval shows as "**Question**", not as "Awaiting permission".

## Troubleshooting

### "Install failed" appears

Check the network connection and press "**Install Kiro**" again. The home directory needs about 855 MB of free space ([See your machine and its usage](../workspace/machine.md)).

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
