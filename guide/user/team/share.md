---
audience: "anyone who wants to share a session conversation with members of the same tenant or read a shared conversation"
source_of_truth: "The Console's session ⋯ menu \"Share…\" and the \"Shared sessions\" view"
---

# Share a conversation

English | [日本語](share.ja.md)

Share a session's conversation with members of the same tenant for reviews or status visibility. Sharing exposes only the conversation view (and optional prompt proposals); recipients never gain access to your workspace.

Shared session entries display a "**Shared**" badge so you can always see what is shared.

## Configure sharing

1. Open the "**Share**" dialog from one of these locations:
   - "**Share…**" in a session entry's **⋯** menu (pictured in [Stop and resume a session](../sessions/stop-resume.md))
   - "**Share…**" in a repository entry's **⋯** menu
   - ⚙ ("**Shares**") in the "**Shared sessions**" view → "**New share…**" (⚙ appears once at least one item is shared by or with you; use the **⋯** menus above before that)
2. Choose the "**Share target**".
3. Search for the "**Recipient**" by email address and select them.
4. Select the "**Permission**" level and click "**Share**".

![The Share dialog: a warning that the full conversation is shared, the share target "Session: Checkout input validation", the recipient hanako@example.com, and "Can propose" chosen with "owner approval required"](../../assets/team-share-en-light.webp)

| Share target | Scope |
|---|---|
| Session | Only the selected session. |
| Repository | The base repository and all Git worktree sessions under it (recommended if you use one worktree per session). |
| WT | Only sessions in the selected worktree. |

| Permission | Allowed recipient actions |
|---|---|
| View only | Read the conversation. |
| Can propose | Read the conversation and propose messages (nothing reaches the agent until you approve). |

> [!WARNING]
> Sharing exposes the entire conversation, including prompts, agent replies, and tool output. Secrets in a conversation are not detected automatically. Because recipients can copy or save anything displayed, **unsharing does not recall copies already saved**. Review the conversation before sharing.

Highlights added to the conversation are also shared. Recipients with "**Can propose**" can add highlights, which appear immediately without approval (and are never sent to the agent). The sign-in ID of whoever drew a highlight is shown to you and all other recipients.

## Read a conversation shared with you

The "**Shared sessions**" view lists shared items grouped by owner and repository. Click an entry to open the conversation read-only. It opens independently of your workspace, so you do not need the repository cloned locally.

- Scroll behavior matches a regular session mirror: it opens at the latest message on first visit, restores your last scroll position when returning mid-conversation, and jumps back to the bottom when reloading the browser.
- The list refreshes automatically; click "**Refresh**" to update immediately.
- While the owner's workspace is stopped, conversation history cannot load and a notice is displayed; ask the owner to start their workspace.
- When the agent pauses on a question, its options are visible, though only the owner can submit an answer.
- Handoff proposal cards in the conversation are visible, though only the owner can edit, discard, or launch them.

### Propose input to the owner

With "**Can propose**" permission, you can use "**Propose to owner**" from the input box. Before submission, a notice confirms: "Nothing is sent to the agent until the owner reviews and approves it."

- Proposals support text messages and replies only; files cannot be attached.
- Shell and SSM terminal sessions do not accept proposals.
- To suggest an answer to an agent's question, submit it as a proposal for the owner to approve.
- Pending proposals expire after 24 hours.

## Approve proposals

On the owner's side, "**N pending approval(s)**" appears in the "**Shared sessions**" view. Open it to inspect the target session, action, message text, and proposer, then click "**Approve and send**" or "**Reject**".

## Unshare

In "**Shares**", click "**Unshare**" on the share entry to remove access immediately.

- Archived sessions disappear from recipients' lists, while the share configuration itself remains so restoring the session makes it visible again.
- Shell and SSM terminal sessions have no conversation history and cannot be shared.

## Troubleshooting

### "The owner's workspace is stopped" prevents reading

Shared conversations are streamed from the owner's workspace. Ask the owner to start their workspace.

### The recipient does not appear in search results

Sharing is limited to members of the same tenant. Verify with your administrator that the person belongs to the tenant.

### Shared item does not appear in the recipient's list

Ask the recipient to click "**Refresh**". Archived sessions are excluded from the list.

## Related

- [Hand a session to a member](hand-over.md): hand off active work to a teammate you share with
- [Ask a teammate through the inbox](inbox.md): share a session by attaching it to an inbox item
- [Read a session's state](../sessions/status.md): reference for entry indicators and badges
