---
audience: "anyone who wants another member of the same tenant to continue a session"
source_of_truth: "The Console's session ⋯ menu \"Hand off to a member…\" and the recipient's screens"
---

# Hand a session to a member

English | [日本語](hand-over.ja.md)

Hand off a session to another member of the same tenant so they can continue the work in their own workspace. For repository-based sessions, the recipient launches directly from the branch you pushed.

> [!NOTE]
> The session **⋯** menu contains three distinct options:
>
> | Option | Behavior |
> |---|---|
> | "**Share…**" | Grants read-only access to the conversation without starting a new session ([Share a conversation](share.md)). |
> | "**Move to another agent…**" | Continues the work in a new session in **your own** workspace and stops the original ([Hand off to another session or agent](../sessions/handoff.md#move-to-another-agent)). |
> | "**Hand off to a member…**" | This workflow: starts a new session in **the recipient's** workspace. |

## Prerequisites

- **Session shared with recipient**: You can hand off only to members who already have share access to the session ("View only" is sufficient). If the session is not shared with anyone yet, the dialog offers "**Share this session**".
- **Running workspace and existing directory**: The menu item appears only for sessions with a conversation whose working folder still exists while the workspace is running (including Terminal (CLI) agent sessions; shell and SSM terminal sessions cannot be handed off).
- **Branch checked out**: Detached `HEAD` cannot be handed off; check out a branch first.

## Send a handoff

1. Open the "**Hand off to a member**" dialog from either entry point:
   - "**Hand off to a member…**" in the session's **⋯** menu (pictured in [Stop and resume a session](../sessions/stop-resume.md)). The handoff text starts empty.
   - "**Hand off to a member**" on a handoff proposal card in the conversation, which pre-fills the card's proposal. The card appears only when the session's agent proposes a handoff, on its own or when you ask it to in chat; no menu item creates one.
2. Select the recipient under "**Hand off to**", and enter "**Name for the new session**" and "**Handoff text**".
3. Click "**Send handoff**".

![The "Hand off to a member" dialog: hanako@example.com in Hand off to, a note that there are unpushed commits with "Push, then send" ticked, then the name for the new session and the handoff text](../../assets/team-handover-en-light.webp)

The recipient receives the session name, handoff text, and the repository, branch, and commit metadata from your working directory. Local files on your disk are not transferred.

- Each session can have at most one pending handoff offer at a time.
- Editing a proposal card after sending does not update the already-sent offer.

### Unpushed commits and uncommitted changes

Because the recipient cannot access your local disk, offers with unpushed commits or an unpushed branch cannot be sent directly. The dialog prompts you based on the Git state:

| Git state | How to send |
|---|---|
| Unpushed commits or unpushed branch | Tick "**Push, then send**". Only the listed commits are pushed to the matching branch name on `origin`, and the state is rechecked before sending (no force push, tags, or submodules). |
| Uncommitted changes | Uncommitted edits are never pushed. You can send only after ticking "**Send anyway; I understand uncommitted changes are not handed over**". |
| Detached HEAD | Cannot be sent. Check out a branch and retry. |

If `git push` fails, nothing is sent and Git's error output is shown in the dialog.

### Sessions running in a space

A [space](../sessions/spaces.md) is a standalone directory rather than a Git repository, so files in the space and session attachments stay in your home directory. Only the handoff text is delivered.

- The dialog warns you and disables "**Send handoff**" until you tick "**Send anyway; I understand the space's files are not handed over**".
- That confirmation applies only to the current warning; if the dialog state changes to another warning while open, the checkbox resets. Include all necessary context in the handoff text.
- A space that also holds a Git repository goes through standard repository checks: unpushed commits block sending until "**Push, then send**" is checked. The recipient still receives it as a space handoff, so document any repository or branch details in the handoff text.

## Track offer status

The sender's card shows the current handoff status:

| Status text | Meaning |
|---|---|
| "Handed off to … — waiting" | Waiting for the recipient's response. |
| "… is starting a session from this handoff" | The recipient initiated launch; withdrawal and expiration are paused. |
| "… took this over" | A session successfully started in the recipient's workspace. |
| "… declined" | The recipient declined the offer. |
| "Handoff withdrawn" | You withdrew the offer. |
| "Handoff expired" | No response after 7 days; the sender receives a notification. |

### Withdraw or resend

There is no separate withdraw button. While an offer is waiting, click "**Start new session**" on the card; after confirming ("**Withdraw and start**"), the pending offer is withdrawn and your launch dialog opens, preventing duplicate work. To revise and resend the handoff text, withdraw using this flow and send a new offer.

## Accept a received handoff

The recipient sees incoming handoffs in three places:

- At the top of "**Received**" in the inbox ("**Handoffs from members**"), counted in the inbox badge until accepted or declined ([Ask a teammate through the inbox](inbox.md))
- Notifications
- A banner above the shared conversation ("**Review and take it over**")

To accept the handoff:

1. For a repository handoff, select a "**Working copy**" and click "**Take it over**" (clone the repository first if it is not yet in your workspace). For a space handoff, review the handoff text and the notice that files stay with the sender, then click "**Take it over**".
2. Review the pre-populated launch dialog—with the handoff text pre-filled as the new session's first instruction—and start the session.
   - Space handoffs open the new-space launch dialog and create a fresh space under `~/spaces`.
   - Before opening, the Console checks whether your workspace can launch in a space; if the workspace is stopped or unresponsive, nothing launches and you are prompted to start it and retry.

The new session runs in the recipient's workspace under their account, and its usage cost is theirs. Click "**Decline**" to refuse an offer.

## Troubleshooting

### "Hand off to a member…" is not in the menu

Either your workspace is stopped or the session's working directory no longer exists. Start the workspace and reopen the menu. Shell and SSM terminal sessions cannot be handed off.

### The recipient does not appear under "Hand off to"

The session has not been shared with that member yet. Use "**Share this session**" first.

### Accepting says no session was started

The offer is claimed only when the recipient clicks launch, not when opening the dialog. If the sender already withdrew it or another tab is already launching it, nothing starts and the reason is displayed. Opening a notification for a stale offer shows the same message.

### Unclear whether a session started after pressing launch

Once launch is committed, the offer remains reserved for the recipient even if the response times out.

1. Click launch again to check whether the session actually started.
2. If status remains unknown 10 minutes after commit, "**Not in my workspace — give it back**" appears so you can return the offer to the sender.

Returning the offer does not cancel the earlier launch attempt. If the session appears later, the same task would run twice, so inform the sender. Launches aborted before commit release their lock automatically after 10 minutes.

## Related

- [Share a conversation](share.md): share the session before handing it off
- [Ask a teammate through the inbox](inbox.md): view received handoffs in the inbox
- [Hand off to another session or agent](../sessions/handoff.md): continue work in your own workspace
