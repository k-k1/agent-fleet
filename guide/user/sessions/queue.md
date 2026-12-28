---
audience: "Anyone who queues follow-up prompts during a turn or wants to interrupt a running turn"
source_of_truth: "The input box and Stop control in the Console's chat view of a session (the mirror)"
---

# Hold what you send, stop a turn

English | [日本語](queue.ja.md)

While a turn is running, you can hold follow-up instructions in a waiting list and send them sequentially once the turn ends. Pressing **"Stop"** in the chat input area interrupts only the running turn. To stop the session itself and resume later, choose **"Stop (resumable later)"** in the session row's ⋯ menu ([Stop and resume a session](stop-resume.md)).

The waiting list and the queue are separate mechanisms:

| Aspect | Waiting list | Queue |
|---|---|---|
| Storage | In your browser (unsent) | In the Agent (already sent) |
| Contents | Only follow-ups you held | Your messages and messages from other sessions |
| Location | "Waiting to send (N)" above the input box | Bubbles with actions in the conversation |

If you send normally during a turn instead of holding the prompt in the waiting list, it goes to the Agent right away and—depending on the agent kind—either folds into the running turn or enters the queue.

## Hold follow-ups in the waiting list

1. While a turn is running, type an instruction in the input box.
2. Open the **▾** menu on the right side of the Send button and choose **"Add to waiting list"** (or press **Alt+Enter**). The **▾** button appears only while a turn runs.
3. The prompt appears in **"Waiting to send (N)"** above the input box. Nothing is sent to the agent or conversation yet.

![Waiting to send (2) above the input box. Two instructions are listed, each row with move up, move down, edit, send now and delete buttons. The Send button and its ▾ sit to the right of the input box](../../assets/conv-queue-en-light.webp)

When the current turn finishes, the first waiting item is sent; once the agent starts and completes that turn, the next item goes out, one at a time. Two items are never sent simultaneously.

| Action | Behavior |
|---|---|
| **"Move up"** / **"Move down"** | Reorders items in the waiting list. |
| **"Edit"** | Press Enter to save, Shift+Enter for a newline, or Esc to cancel (Enter during IME composition does not save). Auto-send pauses while editing. |
| **"Delete"** | Removes the item from the list. |
| **"Send now"** | Sends the item immediately regardless of session state, behaving like a normal send during a turn. |

- Held instructions keep any attached files (indicated by `+N`).
- While a session is stopped, nothing is sent and items remain in the list.

### When the waiting list pauses

After any of the actions below, auto-send pauses so held follow-ups do not run unexpectedly. The header shows **"Auto-send is paused because you stopped the turn."**; press **"Resume"** to continue sending.

- You pressed **"Stop"** in the chat input area.
- You rejected a plan or sent it via **"Review in another session"** or **"Review again in …"**.
- You cancelled a question with `Esc` in a Terminal session.
- The agent refused a send (the item remains in place).

### When the waiting list is cleared

The waiting list is session-local temporary browser state and is never persisted on the server.

- Switching panes or sessions on the same page preserves it.
- Reloading the browser page clears it.
- Auto-send operates only while that session's chat view is open.

To keep prompts across browsers or devices, use the [Memo queue](../chat/memos.md).

## Stop a turn when something is queued

How **Stop** handles queued messages depends on the execution method.

### Managed sessions

Stopping works in two stages:

| Action | What stops | What remains |
|---|---|---|
| First **"Stop"** | Running turn only | Queued messages, which then run one message per turn in order. |
| Second **"Stop"** | Running turn and all remaining queued messages | Nothing (messages from other sessions are discarded as well). |
| **"Stop and discard the queue"** in the menu beside Stop | Both, in one action | Nothing. |

- **Use the first stop to apply a correction immediately.** Queue `"no, do X instead"`, stop the turn, and your correction runs next.
- **No timer expires the second stop.** Until the queue empties and the final queued turn settles, clicking Stop again—even a minute later—counts as the second stop.
- **Sending a new message resets the count.** The next Stop becomes a first stop again.
- Double-clicking Stop counts as two stops.
- **"Stop and discard the queue"** is available whenever the session is running or has queued messages (including while a question or approval card is open), highlighted with a count whenever queued items are visible in chat.

Some agent kinds fold mid-turn messages directly into the running turn instead of queuing them, making a stop unnecessary. See the [Agents reference](../../ref/agents.md#turn-interruption-and-message-queues).

### Take one message out of the queue without stopping

Queued message bubbles offer **"Back to input"** and **"Remove"** until handoff to the agent begins. Once handoff starts, those actions disappear.

In a Managed Codex session, choose **"Deliver to current turn"** on a queued child report to send that report into the running turn. The other messages keep their place in the queue. The action is unavailable while a question or approval is pending. Codex can acknowledge receipt before it processes the report. If delivery cannot be confirmed, the report stays visible so you can check the conversation. An unconfirmed report is never sent again automatically.

If Codex refuses the report, it normally returns to the queue. When it cannot be returned, the report stays on hold, marked **"Declined by Codex"**. Choose **"Requeue report"** to put it back for normal delivery.

### Put back what was discarded

Discarding the queue raises a notification reporting how many messages were dropped.

- **"Put back"** returns your own discarded messages to the input box one at a time without sending them.
- Messages from other sessions, the operator, or schedules are listed for visibility only.
- A message sent immediately before pressing Stop that had not yet reached the agent is recovered the same way.
- The Agent remembers the last five discards per session; they are cleared when the session stops, archives, switches execution method, or when the Agent restarts.

Input already received by the agent cannot be recalled by stopping. Whether a mid-handoff stop halts immediately or lets the message take one initial step depends on the agent kind.

### When delivery cannot be confirmed

If a send shows **"Delivery unconfirmed"**, check the conversation for the prompt before pressing **"Send again"**. In a Managed Muse session, a recovered prompt may appear in a discard notice with a similar warning. Check the conversation before using **"Put back"** to prepare a resend.

In a Managed session, if the input was removed from the queue or discarded in the meantime (in another tab, for example), **"Send again"** does not send it. The text and its files return to the input box. If the box already holds something, clear it and press **"Send again"** once more.

### Terminal (CLI) sessions

Terminal sessions follow the CLI's native behavior.

- **"Stop"** sends the CLI's turn-interrupt key, leaving exact handling to the CLI.
- Pressing **"Stop"** again while an interrupt is already in flight is ignored.
- Because the queue lives inside the CLI, **"Stop and discard the queue"** and discard recovery notices are not available.
- On claude, stopping before a reply starts returns the interrupted prompt to the chat input box (if the input box already holds text, that text stays and a hint explains `↑` recalls the prompt). If the prompt cannot be extracted, the next send is refused until cleared in the terminal.

For per-CLI interrupt keys and mid-turn prompt behavior, see the [Agents reference](../../ref/agents.md#turn-interruption-and-message-queues).

### Actions that count as a stop

- **Rejecting a plan**, **"Review in another session"**, and **"Review again in …"** send the same stop signal and follow the same rules.
- **Cancelling a question** follows these rules only on kinds where cancelling halts the turn; other kinds simply answer the question as declined without touching the queue.

## Troubleshooting

### Held follow-ups are not sent

One of the following applies:

- The list header displays "Auto-send is paused because you stopped the turn.": press **"Resume"**.
- A row is currently being edited: save or cancel the edit to resume sending.
- The session is stopped: resume the session to send held items.
- That session's chat view is not open: waiting items send only while its chat is open.

### A queued message started after pressing Stop

On Managed sessions, the first Stop interrupts only the running turn. Press **"Stop"** a second time or choose **"Stop and discard the queue"** to clear the rest.

## Related

- [Reply to a session](reply.md): using the input box and action cards
- [Agents reference](../../ref/agents.md#turn-interruption-and-message-queues): per-kind stopping and mid-turn message handling
