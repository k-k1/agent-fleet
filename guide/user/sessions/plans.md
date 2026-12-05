---
audience: "Anyone who wants to comment on an agent's plan or have another agent review it"
source_of_truth: "The plan card in the Console's chat view of a session (the mirror)"
---

# Comment on a plan, have it reviewed

English | [日本語](plans.ja.md)

Select specific passages of an agent's plan, attach inline comments, and send them back for revision. You can also delegate plan review to another agent session instead of reading it yourself.

## Overview

| User action | Agent action |
|---|---|
| Select text in the plan, write comments, and send them. | Revises and resubmits the plan taking the comments into account. |
| Press **"Review in another session"** and choose a reviewing agent. | Reads the plan and sends its verdict and findings to the planning session. |
| Send the revision back to the same reviewer (manually or automatically). | Planner revises the plan and the reviewer checks it again. |

A plan awaiting approval displays as a card in the chat view:

![A plan card awaiting approval. Under the title "Stop zero-total orders at the cart" and its summary are the buttons "Open in another pane", "Approve and run", "Reject (keep going)" and "Review in another session"](../../assets/conv-plan-en-light.webp)

## Comment on a plan

To request changes to specific sections of a long plan, you do not need to quote and retype text into the prompt box.

1. Press **"Open in another pane"** on the plan card. The plan opens in a pane marked **"Review"**.
2. Select any passage you want changed and write a comment.
3. Return to the plan card in the chat view and press **"Send comments (N)"**.

On a plan awaiting approval, the button reads **"Send feedback and keep planning (N)"**. Because comments can arrive only after the approval dialog closes, sending feedback and rejecting the plan happen as one action, prompting the agent to propose a revised plan.

## Have another session review it

Pressing **"Review in another session"** on a plan awaiting approval opens the standard launch dialog prefilled with a review prompt.

- Choose any agent and model in the dialog to have a different model review the plan.
- **The plan is rejected immediately.** Findings arrive as an inter-session message, which a session waiting on plan approval cannot receive.
- The planning session remains in Plan mode, reads the findings, and proposes a revised plan.
- By default, the reviewer launches in the **same working copy** so it can inspect uncommitted changes (you can switch to a new worktree in the dialog).
- The reviewer stops when finished, while its conversation stays available as a session if you need to inspect its reasoning later.

### Send the revision back to the same reviewer

On a revised claude plan card, **"Review again in ‹reviewer›"** appears as long as the reviewer session launched from that card still exists.

- Instead of starting a new session, this sends the revised plan as a message to the existing reviewer so it retains context from earlier rounds.
- If the reviewer is stopped, it resumes first; if mid-turn, it receives the message once the current turn ends.
- As on the first review, sending rejects the plan. If delivery fails afterward, the error toast offers **"Send again"**.
- The link between plan and reviewer is stored on the planning session, so the button appears across any browser or device.

### Have it review again automatically

On a claude plan card, **"Review automatically, up to"** `N` rounds sits beside **"Review again in …"**. It is off by default; `N` ranges from `1` to `10` (default: `3`).

When enabled, the revised plan is sent back to the same reviewer automatically whenever both conditions hold:

- The planning session revised the plan.
- The reviewer's previous reply reported `changes-requested` in its **Verdict** section.

| Item | Behavior |
|---|---|
| Execution location | Runs on the Agent; continues even if the tab closes, and the round count persists across Agent restarts. |
| Approval | **Never auto-approves.** The final revision remains on a regular approval card for your decision. |
| Parsed section | Reads only the **Verdict** section of the reviewer's reply, ignoring findings text. |
| Active status | Card displays `auto-review 2/3`. |
| Stopped status | Card displays `auto-review stopped at 2/3: ‹reason›`. |
| Counter reset | Resets to 0 when you switch to a different reviewer for that plan, or toggle auto-review off and back on. |

Auto-review stops under any of the following conditions:

- The reviewer returns verdict `approve`.
- `N` rounds have been sent automatically.
- The **Verdict** section could not be parsed as exactly `approve` or `changes-requested`.
- The message could not be delivered to the reviewer, or the plan could not be rejected.
- The planning session is no longer in Plan mode (for example, after stopping and resuming).
- The approval dialog was not active on screen.
- The Agent restarted mid-round (nothing is resent).
- You manually answered the plan or changed the setting in the meantime.

The initial review must always be started manually.

### Have a plan left by a stopped session reviewed

When a stopped session retains a **"Plan awaiting approval at stop"** card, **"Review in another session"** works there too, with these differences from a live card:

- Nothing is rejected and the session does not resume immediately.
- The card clears once the reviewer session is created (cancelling the launch dialog keeps the card).
- Receiving the reviewer's findings resumes the planning session.
- With **"Review again in …"**, the card clears once the plan has been sent.

## Troubleshooting

### "Review again in …" does not appear

One of the following applies:

- The plan is not from claude.
- The reviewer session launched from that plan card has been removed.
- The Agent is an older version that cannot store the link (the button appears only in the browser that launched the reviewer, other browsers show only "Review in another session", and automatic re-review is unavailable).

### "Send comments" cannot be pressed

The session is stopped. Resume it before sending comments.

## Related

- [Reply to a session](reply.md): approving plans and handling cards left by stopped sessions
- [Hold what you send, stop a turn](queue.md): how stops triggered by rejecting or reviewing behave
