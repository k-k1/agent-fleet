---
audience: "anyone who wants to run Muse Code in sessions"
source_of_truth: "the Muse Code card in the Console's Settings > Model credentials, and its behavior in Settings > Agents"
---

# Connect Muse Code

English | [日本語](muse.ja.md)

Install Meta's Muse Code and sign in to use it in Managed sessions. Muse Code does not request approval before running tools.

## Install

Muse Code is not included in the workspace image. Install it once in **⚙Settings → Agents** before signing in through **⚙Settings → Model credentials**.

![The Muse Code card before its install: the "Install Muse Code" button, which says it downloads about 299 MB into your home](../../assets/agents-muse-en-light.webp)

1. Press "**Install Muse Code**" on the **Muse Code** card in **⚙Settings → Agents**.
2. The download uses about 299 MB in your home directory and takes a few minutes. The card continues to show progress if you navigate away.
3. When it is done, sign in on the **Muse Code** card in **⚙Settings → Model credentials**.

Before installation, the Muse Code card in Model credentials shows the installation status and links to the Agents page. The sign-in button appears after installation.

## Connect

Billing depends on the connection method.

| Button | Billing | Procedure |
|---|---|---|
| "**Sign in with your Meta account**" | Within your plan | Open the displayed link in a browser, verify the code and approve. There is no code to paste back. |
| "**Use an API key**" | Per use | Save a Meta API key (one that starts with `LLM`). |

- Saving an API key removes the stored account sign-in and moves you to per-use billing. If you signed in with an account, "**Disconnect**" first.
- The card shows whether the current connection is within your plan or billed per use.

After connecting, Muse Code appears in the launch menu.

## Update

When a newer pinned version is available, the **Muse Code** card in **⚙Settings → Agents** shows "**A newer version is available**" and "**Update Muse Code**".

- The installed version remains active until you press "**Update Muse Code**".
- Running Muse Code sessions use the previous version until they restart.

## Behavior

Besides the model and the reasoning effort, "**Behavior**" on the **Muse Code** card in **⚙Settings → Agents** has the following.

| Setting | Behavior |
|---|---|
| Contributor mode | While on, conversations (messages between sessions included) may be used to improve Meta's products. Off by default. |

- Each session keeps the mode it was created with, across stop / resume and Agent restarts.
- A change applies to sessions created afterwards, and to the assistant and AI assistance from their next use.

## Security

**A muse session never asks to approve a tool.** A sandbox cannot be built inside the workspace, so every tool call is allowed.
Treat it like a shell session with unrestricted access to workspace operations.

## Notes

- **It runs as Managed only.** It cannot start in Terminal (CLI).
- The **`/`** button beside the input box lists the running session's own skills; pick one and it runs ([Call a skill or a command](../sessions/skills.md)).
- When a turn stops on a usage limit, it resumes by itself once the limit lifts.
- For features internal to Muse Code that Agent Fleet cannot observe, including schedules and messages between sessions, see the [Agents reference](../../ref/agents.md#muse-code-capabilities).

## Troubleshooting

### Metered billing appears with an active plan

Check whether the card says "**META_API_KEY is set in this workspace's environment.**"
That variable takes priority over the sign-in, so metered billing applies regardless of the card status. Remove it from the workspace environment variables to use your plan.

### A turn ends with an error

When muse ends a turn with an error, the conversation shows the error type and the Muse Code message at the end of the turn. Parent-session `fleet.session.idle` watches and the session state reason record the failure as `turn-failed`.

- An error that says you are not signed in offers **"Re-authenticate"**, which opens muse's card ([The agent stopped, saying its login has expired](../troubleshooting/agents.md#the-agent-stopped-saying-its-login-has-expired)).
- **The conversation no longer fits the model's context window**: compact the conversation or start a new session, then send again.
- **The model provider refused to replay the earlier reasoning**: start a new session or switch model, then send again.
- A turn stopped by a usage limit shows its error too, and still resumes by itself once the limit lifts.

### "Install failed" appears

Check your connection and press "**Install Muse Code**" again.

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
