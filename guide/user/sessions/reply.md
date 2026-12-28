---
audience: "Anyone interacting with a running agent in the chat view"
source_of_truth: "The Console's chat view of a session (the mirror)"
---

# Reply to a session

English | [日本語](reply.ja.md)

From a session's chat view (mirror), you can read agent responses, answer questions and approval requests, and send follow-up prompts. It also works on mobile devices for tracking progress and sending quick replies.

## Read the chat view

Every session kind that supports conversations can be driven from the chat view, where agent replies are rendered turn by turn as Markdown (see the "Live chat mirror" row in the [Agents reference](../../ref/agents.md)).

| Execution method | How to open chat view |
|---|---|
| Terminal (CLI) | Switch using **Chat ⇄ Terminal** at the top of the pane. |
| Managed | Always uses the chat view directly. |

- Click the heading of a **Work-in-progress** or **thinking** block to expand or collapse it.
- When a long block is expanded, **"Collapse"** also appears at its bottom so you can fold it without scrolling back up.
- Long prompts also fold. Use **"Read more"** on the prompt to read the full message.

## Answer a card

When the agent pauses waiting for input, an action card appears in the chat. Available cards and actions vary by agent and state:

| Card | Available actions |
|---|---|
| Question pending | Select an option or type a custom response, then press **"Submit answer"**. |
| Plan awaiting approval | Choose **"Approve and run"** or **"Reject (keep going)"**. |
| Awaiting permission | For Claude Terminal (CLI), choose **"Open the terminal"**, review the live request, and answer there. In a Managed session, use the approval card. |

![A pending question card. Under the header "Surface" and the question "Where should the zero-total error appear?" are three choices with descriptions, a free-text box, "Cancel — back to chat" and "Submit answer"](../../assets/conv-question-en-light.webp)

- **Selecting a choice does not submit it.** You can compare option previews and change your selection before submitting.
- **Selections and draft text are preserved.** Switching to another tab or terminal view keeps the card state until you submit or cancel.
- Question cards may display **"Translate"** ([Read an answer in your own language](translate.md)).
- For plan comments and external reviews, see [Comment on a plan, have it reviewed](plans.md).
- **Question and plan cards are disabled while the terminal shows a screen of its own**, such as a resume, update or first-run setup screen. Open the terminal and answer that screen first; a half-made answer on the card is kept.

## Send a prompt

Submitting from the bottom input box sends instructions just as if typed into the terminal. Pasting images is also supported.

- Use the **mode toggle** to switch between Plan and Build modes.
- While a turn runs, press **"Stop"** to interrupt it.
- Sent prompts appear immediately as sent and enter the conversation stream once the agent begins processing them.
- To queue follow-ups while a turn is running, see [Hold what you send, stop a turn](queue.md).

A stopped session is read-only history; press **"Resume and continue"** to reply.

## Answer the cards a stopped session left

If a session stops while a question, plan, or permission card is pending (whether stopped manually, collapsed after waiting, or stopped with the workspace), the card stays in the chat and raises a notification.

| Heading | Available actions |
|---|---|
| **Question left unanswered at stop** | Pick or type an answer as on a live card, then press **"Answer and resume"**. |
| **Plan awaiting approval at stop** | Optionally enter text in "Notes or changes", then choose **"Approve and run"** or **"Do not approve"**. **"Review in another session"** is also available. |
| **Permission requested at stop** | Only **"Resume and continue"** is offered. |

- **Answering resumes the session.** Because the original interactive prompt closed on stop, your response is delivered as a regular message.
- **"Approve and run" asks for confirmation first** because the session resumes and executes the plan immediately without undo.
- **"Do not approve"** resumes the session and asks it to revise the plan, including any notes you entered.
- The original tool call behind a **permission** card is no longer pending; the agent is informed of what it asked and retries if still needed.
- **"Discard"** removes the card without resuming the session. Unanswered cards expire after 14 days.

If you resume the session separately without answering, the card remains and states that the item was left open at stop. Because the session is already running, responding delivers only the input without restarting, and button labels change to **"Submit answer"** (question), **"Continue"** (permission), and **"Approve and run"** (plan).

## Reuse something you sent earlier

With the input box empty, press **↑↓** to cycle through prompts you sent in this conversation (on mobile, use the **∧∨** buttons beside the input box).

To search further back, press **Ctrl+R** to open bash-style incremental history search above the input box, listing matching past prompts newest first.

| Key | Behavior |
|---|---|
| **Ctrl+R** / **Ctrl+S** (or **↑↓**) | Move backward or forward through matches; `"3/12"` on the right shows your position. |
| **Enter** (or **Tab**) | Insert the match into the input box without sending, so you can edit it first. |
| **Esc** (or **Ctrl+G**) | Cancel search and restore what you were typing before. |

- When no further match exists, "No match" appears and the last matched prompt stays in the input box.
- On phones without a `Ctrl` key, open history search from the magnifier button to the left of the input box.
- Search covers only your own inputs in the current conversation (including `/commands`), not other sessions.

## Use reply suggestions

Chips above the input box offer common short replies (`OK`, `go ahead`, `commit`, etc.) and context-aware follow-ups.

- Click a chip to insert it into the input box, or **hold `Ctrl`, `⌘`, or `Alt` while clicking** to send immediately.
- Suggestions learn from short messages you send.
- Right-click (or long-press on touch screens) for **"Always show (pin)"** or **"Stop suggesting this"** (sending the same text manually later re-enables it).

Keyboard navigation is supported: when the input box is empty, press **Tab** to focus chips, **←→** to select, **Enter** to insert, **Ctrl (⌘)+Enter** to send, and **Esc** to return to the input box (if Enter-to-send is enabled, `Enter` and `Ctrl+Enter` swap roles).

To reach the permission mode toggle or the send button from the keyboard while chips are shown, start from the **empty** input box: press **Tab** to enter the chips and keep pressing it. After the last chip, focus moves to the first of those buttons that can be pressed (back to the input box if none can). Without chips, **Tab** from the empty input box goes straight on past it, reaching those buttons only if one can be pressed.

While you are typing, a **Tab** with nothing to complete does nothing, so the cursor stays in the input box.

Pressing the **✨ button** ("Suggest replies with AI (from the recent conversation)") asks an AI to generate extra suggestions based on recent messages.

- Nothing is sent until you select a chip.
- Tokens are consumed only when you press the button.
- If the conversation is too short or no AI is available, a message says so.

Toggle chips in **⚙ Settings → "Keyboard"** and the **✨** button via **"Reply suggestions (session)"** in **⚙ Settings → "AI assistance"**.

## Highlight a line in the conversation

Selecting text in the conversation reveals **"Highlight"**, letting you mark passages in yellow, green, blue, or pink so key details remain easy to locate in long conversations.

- **Highlights persist with the conversation.** Anyone the session is shared with sees the same highlighted passages.
- The **"Highlights"** strip below the conversation header lists all highlights and how many users added them.
- **"Remove highlight"** deletes only your own highlights.
- Colors have no built-in meaning; coordinate conventions with your team.
- On phones and tablets, the color bar appears at the bottom of the screen so the browser's Copy / Share popover does not cover it.

## Troubleshooting

### Cannot send from the input box

The session is stopped. Press **"Resume and continue"** to resume it first.

### Agent does not proceed after selecting a question option

Selecting a choice does not submit it; press **"Submit answer"**.

## Related

- [Hold what you send, stop a turn](queue.md): queuing follow-ups and stopping a turn
- [Comment on a plan, have it reviewed](plans.md): plan comments and external reviews
- [Call a skill or a command](skills.md): inserting skills from the input box
- [Branch from a past message](branch-message.md): restarting from an earlier message
- [Agents reference](../../ref/agents.md): per-kind capabilities
