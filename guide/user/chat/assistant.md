---
audience: "users who want to ask an AI questions without using a repository"
source_of_truth: "the Console's Assistants view in the left pane, and the Settings > Assistant screen"
---

# Ask an assistant

English | [日本語](assistant.ja.md)

Use the "**Assistants**" view in the left pane to chat with an AI without attaching a repository. Assistant chats are suited for quick questions, translating or summarizing text, and checking how Agent Fleet works.

## Choose between a chat and a session

| Use | Good for |
|---|---|
| Chat (assistant) | Quick questions, translations, summaries, and text editing that finish in a single conversation. |
| Session | Reading and writing files, modifying code, and batch processing large files. |

An assistant chat has no working directory and does not create or edit files. For tasks that produce files, such as saving a translation to a new file, start a session instead ([Start a session](../sessions/start.md)).

An opencode or codex chat has a limited set of tools:

- **opencode**: a chat can read the files you hand it and its knowledge directories, search and read the web, and call the MCP servers attached to the assistant. Your own global MCP servers, plugins and global `AGENTS.md` are not loaded into a chat. To use a server there, attach it to the assistant ([Make your own assistant](purpose-assistants.md#make-your-own-assistant)).
- **codex**: apps, plugins, subagents and image generation are off in a chat.

## See what waits for you

Click "**Assistant**" at the top of the "**Assistants**" view. The pane has two tabs.

| Tab | What it shows |
|---|---|
| **Conversation** | What the Assistant wrote: a summary each day and messages during the day. The newest 200 messages stay, and each entry says when its state has changed since. |
| **To do** | Everything that waits, by kind: sessions that need an answer or whose last turn failed, pull requests, working copies with uncommitted or unpushed work, sign-ins that ended, work items, schedules, and message queues. The tab's number is what waits. Two or more working copies are one line, "**N working copies not cleaned up**", counted as one. A work item that is only open, with no session of yours ever started for it, is not counted and is folded into "**N items not started**" at the end. Open either line to see the rows, with "**Later**" and "**Not needed**". |

What could not be checked is listed under "**Not fully known**". The reload button collects the present state again.

### What the Assistant writes, and when

| Message | When |
|---|---|
| Daily summary | At about 08:00 in your time zone, or the hour you choose, while the workspace runs, or else when you first open the pane after that. Before that hour you see the previous summary, if there is one. It names up to three things and how many more there are, counted as "**To do**" counts them, with at most one working copy. It names items nobody has started only when nothing else waits, or one it first saw in that state after the previous summary. |
| Message during the day | When something happens: failed checks or a conflict, a pull request that is ready to merge, a sign-in that ended, a failed turn, or a session that has waited for you for 15 minutes. At most five a day, and none from 22:00 to 08:00, unless you change that. |
| "**New summary**" | When you press it. |

- A model writes these texts through Claude Code, with at most one model call for each message and none when nothing waits. The states and the buttons come from Agent Fleet.
- Nothing is sent to a model, and nothing is written by itself, before the Assistant's first message, which names the destination, was on your screen. When the destination changes, you are told again first.
- What a model is given is taken from "**To do**" (titles, branches, states) and from the beginnings of your sessions' questions, plans that wait for approval and recent last answers, whichever agent the session uses. Text that looks like a secret is left out.
- When Claude Code is not signed in or not allowed, or a call fails, the message has fixed wording.

### Act on it

- "**Start**" is offered on a pull request with failed checks, a conflict or requested changes when exactly one working copy has its branch checked out, no session there is busy, and the launch settings can be determined. It starts a session with exactly the first prompt and the settings that are shown. "**Edit**" opens the launch dialog instead.
- A single-choice question of a running Managed session has its options as buttons when all of it can be shown. A press is your answer to the session. Answer other questions, and those of Terminal (CLI) sessions, in the session.
- Other buttons open the session, pull request, schedule or setting concerned.
- Nothing is started, answered or changed until you press a button.
- To ask something, type at the bottom of **Conversation** and press "**Ask**". A chat with the Agent Fleet Assistant opens with your text as a draft; send it there.

### Hide what you do not need now

| Button | Hides it |
|---|---|
| "**Later**" | Until the next day in your time zone. |
| "**Not needed**" | Until its state changes, such as when the checks fail again after a fix. |

What you hid is left out of new messages, of "**To do**" and of what a model is given from then on. It stands behind the link "**1 hidden**" (with the number) at the end of "**To do**", where "**Show again**" brings it back. A message that is already in the conversation stays readable.

### Turn on an MCP server

The Assistant can read MCP servers, such as a calendar, a mailbox or a ticket system, for its summaries. You turn a server on and say what you want from it; the Assistant chooses what to read. A tenant administrator has to [allow sources](../../admin/assistant-sources.md) first, and the server needs the "**Assistant**" target in Settings → "**MCP servers**", signed in if it asks.

1. Open Settings → "**Assistant**", "**MCP sources**".
2. Read who the server's tool descriptions, your text and what is read are sent to, then set the server's switch to "**On**". It is then read without asking each time.
3. Under "**What do you want from it?**", write what you are after in your own words, and press "**Save**". You can leave it empty.
4. Wait while it chooses, usually about a minute. What it chose appears under "**What is read**".
5. It is read when the next daily summary is made. Press "**Read now**" to have a new summary made at once. A server with nothing chosen yet is chosen first, and the button shows that it is working until the summary is written or the reason is shown.

When nothing is chosen, the server says why: the model found nothing (write what you want and press "**Choose again**"), no tool says that it only reads, or the Assistant could not use its tools. It also says how many reading tools or choices it could not use. A tool with a very long definition is given to the model in a shortened form; its arguments are checked against the whole definition.

| What you see | What it means and does |
|---|---|
| A line under "**What is read**" | One read, described by the model, with when it last ran. "**Details**" shows the tool and the arguments as they are kept: date placeholders are filled in at each read, and long text is cut. |
| "**Stop**" | That tool is not read or chosen again until you press "**Read again**". |
| "**Tools that do not say whether they only read**" | These are left out. Turn one on only if you know that it changes nothing: Agent Fleet cannot check that. When the tool changes, you are asked again. |
| "**Off**" | Your consent is withdrawn and the reads chosen for the server stop. A source saved with the earlier form is not one of them until a choice was made for the server: delete it to stop it at once. |
| "**Agree and turn on again**" | The server's definition or the model it is sent to has changed, so the chosen reads stop until you agree again. |

- The model is asked to choose lists and searches only, and it never sees what a read returned. Agent Fleet refuses tools that declare they write, but it cannot tell from a definition whether a read opens a single item. Use a sign-in that reaches no more than you want read.
- At most three reads are chosen for a server, and one summary makes at most ten of the chosen reads. Sources saved with the earlier form are counted apart.
- A server that runs in your workspace, or is sent a key in a header, is read only when a new summary is asked for, never for the daily summary.
- Sources saved with the earlier form, where you entered the tool and its arguments, are listed under "**Saved with the earlier form**". They are read until a choice is made for their server, and you can delete them.

### What your MCP sources returned

With MCP sources, the daily summary and "**New summary**" also show what they returned, in the conversation and under "**From your sources**" in "**To do**".

- A source that was not read or stopped is named with the reason.
- A suggestion is the model's own. Its one action is "**Open the launch dialog**": you choose where to start (a repository, a project, your home directory or a new space) and can open what Agent Fleet can read of the record under "**Details**" beside the drafted first prompt. Read and edit the prompt, then start. The first prompt is a fixed line by Agent Fleet and a link to the source: nothing a model wrote and none of the source's text.
- A draft stops working when its record changed, when that cannot be checked, or when its source is off, deleted or stopped. The dialog says so and keeps what you typed, so that you can copy it.
- A drafted prompt takes no attached files, is not kept in the prompt history and cannot be saved as a memo. If the session starts but the prompt is not sent, your text is shown on the Assistant pane for you to copy.
- The model writes one line about each record worth showing. Records that match what you wrote for the server are shown as cards, marked "**Needs you**" when only you can do them (a reply, an appointment). The rest are folded into one "**N others**" row.
- When no model can write about them, or for a record it left out, Agent Fleet shows what it can read: subject or title, who, when and the first words. "**Details**" shows the same and the tool that was read, never the record as the server sent it. A record with nothing to read is not listed and has no "**Details**".
- "**Later**" and "**Not needed**" work here too. "**Not needed**" holds until the record changes. For a result without ids, it holds only while the whole result stays the same.
- A link is offered only for an http or https address, and shows its host.

### Choose what it writes and looks at

Under **⚙ Settings → Assistant**, while the workspace is running:

| Setting | Description |
|---|---|
| Let the Assistant write by itself | When off, there are no messages during the day, and the daily summary has fixed wording and is written only when you open the pane. "**New summary**" still works. |
| Daily summary at | The hour of the daily summary, in your time zone. The default is 08:00. A day has one summary: when today's is already written, a new time counts from tomorrow. In the quiet hours its notification waits until they end. |
| Start the workspace for the daily summary | Off by default. When on, a stopped workspace is started at the hour of the daily summary and runs, at that cost, until it is stopped again. Turning it on the first time needs a running workspace whose Assistant pane you have opened. It is not offered where the deployment does not start workspaces by the clock. |
| Messages during the day, at most | What happens beyond the limit stands in "**To do**" alone. A new limit counts from the next day. |
| Quiet hours from / until | No message is written during the day in these hours. |
| Let it read your sessions' questions and last answers | When off, none of that text goes to a model, and the answer buttons stay: the Assistant knows that a session waits, but not what it asks. |
| What the Assistant looks at | Turns each source on or off, such as pull requests or schedules. A source that is off is in no new message, not in "**To do**", and is not given to a model. |

### While the workspace is stopped

Only work items, schedules and message queues are shown, including those you hid or turned off. Opening the pane does not start the workspace; press "**Start workspace**" for that.

With “Start the workspace for the daily summary” on, you can still turn it, and “Let the Assistant write by itself”, off or on here while the workspace is stopped. A workspace is started at most once for a date. A workspace that the summary started writes by itself only while this setting stays on and the time and time zone stay as they were booked. Otherwise it stays quiet until the workspace is started again; “New summary” and your conversations work as usual. A date that was missed, for example because the start failed, is not made up later. If the workspace turns out to run a version from before this setting, it is started once and the setting turns itself off.

## Start a chat

1. Click **+** ("**New chat**") in the header of the "**Assistants**" view.
2. Select an assistant. The conversation is not saved until you send the first message.

![The "New chat" list opened from "+" in the Assistants view: Agent Fleet Assistant, Fleet Operator and SRE Assistant marked "Built-in", the member's own Release-notes translator, and "Create assistant" at the bottom](../../assets/chatpages-picker-en-light.webp)

Three built-in assistants are available out of the box (marked **Built-in** in the list):

| Assistant | Role |
|---|---|
| Agent Fleet Assistant | Explains how to use Agent Fleet and checks live workspace state, such as running sessions, when answering. |
| Fleet Operator | Manages sessions from chat—launching, instructing, and stopping sessions, as well as reading and sending the memo queue ([the Fleet Operator](../fleet/operator.md)). |
| SRE Assistant | Assists with incident response and monitoring. When PagerDuty, Grafana, CloudWatch, Zabbix, or similar integrations are connected, it reads live operational state (read-only). |

To create custom assistants for translation or other recurring tasks, select "**Create assistant**" at the bottom of the same list ([Use translation and purpose-built assistants](purpose-assistants.md)).

## Send a question

- Enter your message and press **Ctrl+Enter** (⌘+Enter on macOS) by default. To send with Enter alone, change "**Send key**" under **⚙ Settings → Keyboard**.
- Paste images directly into the input field to send screenshots alongside your question.
- While the assistant generates a response, **Thinking…** is displayed.
- Each response displays the model that generated it (for example, `sonnet 5`). Earlier responses retain their model label if you switch models or agents later. When a CLI does not report a model name (such as Cursor Auto), the label remains blank.

## Switch the agent mid-conversation

Click the agent chip in the chat header (such as `Claude ▾`) and choose another CLI.

- Previous messages are preserved. The full history is sent to the new agent on **your next message**, which increases token usage for that turn.
- The model switches to the one configured for that CLI under "**Assistant models**" in **⚙ Settings → Assistant**.
- Switching back resumes the original agent from its last response, passing only the messages exchanged while it was inactive.
- Unconnected CLIs cannot be selected. You also cannot switch while a response is generating; stop generation first.

## Compact a long conversation

After the first response, a **Context** bar (`used / limit, %`) appears under the header. Beyond **80%** usage, the bar turns a warning color and a one-time notice appears in the chat.

![An assistant chat. The header holds the Claude chip and the "Work plan" button; below it the open work plan (constraints, givens, next steps) and the context bar in its warning color at 83% with a "Compact" button](../../assets/chatpages-chat-en-light.webp)

| Method | Behavior |
|---|---|
| Click "**Compact**" at the right end of the bar | Summarizes the conversation and carries only the summary into a new underlying session within the same chat. On-screen history remains visible. Summarization consumes one turn's worth of tokens. |
| Start a new chat | Copy only the essential points manually into a new chat. At a natural topic boundary, this is the cleanest option. |

Automatic safeguards prevent context overflow if you continue without compacting manually:

- Sending a message past **90%** usage triggers automatic compaction before generating the reply.
- Exceeding the "**Auto-compact threshold**" (150k tokens by default) also triggers automatic compaction even below 90%.
- If a request hits the context limit before compaction, the chat compacts automatically and retries the reply. If recovery still fails, a notice prompts you to use "**Compact**" or start a new chat.

## Put what must not be forgotten in the work plan

Click "**Work plan**" in the header to open the work plan panel. Content written here is never summarized and carries over verbatim across compactions and into new chats.

- Record **constraints** (rules that continue to hold), **givens** (decisions the next step depends on), and **next steps** (ordering and dependencies).
- Click "**Edit**" to modify the plan directly, or "**Refresh**" to regenerate it from recent messages—useful right after a change in direction.
- Compaction automatically updates the work plan to reflect recent conversation.
- Click "**Clear**" to empty the plan; conversation history and summaries remain intact.
- Keep it focused on what would cause the next step to go wrong if omitted rather than listing completed work.

## Choose the reply language and the models

Configure defaults for new chats under **⚙ Settings → Assistant**:

| Setting | Description |
|---|---|
| Reply language | "**Match input**" replies in the language of your prompt. Choosing Japanese or English forces replies in that language regardless of input. Does not affect "**Translate with assistant**" on files. |
| Agent priority | New chats start on the first connected CLI from the top and stay on that CLI. |
| Assistant models | Selects the model built-in assistants use per CLI for new chats. "**Recommended (currently: …)**" shows the resolved model. |
| Auto-compact chat context | Enables or disables automatic compaction above 90% usage. |
| Auto-compact threshold (tokens) | Compacts automatically once token usage exceeds this value (default: 150k). Lower values save tokens but compact more frequently. |
| Appearance | Theme and background color for the assistant view, stored in this browser only. |

When set to "**Recommended**", each agent defaults to a fast, low-cost conversational model:

| Agent | Default model |
|---|---|
| claude | Uses Sonnet 5. Administrators can override the deployment-wide default. |
| codex | Uses the newest Luna in the model list. |
| opencode | Uses `opencode-go/glm-5.2` if available, otherwise `opencode/nemotron-3-ultra-free`. |
| agy | Uses Gemini Hydrogen (Medium) (`gemini-4-hydrogen-medium`), or its newest version in the model list; without one, agy's own default. |
| muse | Uses the newest non-contributor model. |

- Hidden models are never selected. If no matching model is available, the CLI's own default is used.
- Changing these settings does not affect already-started conversations.
- To check which agent kinds support assistant chat, see the `Usable as the assistant chat` row in [Agents — what each kind can do](../../ref/agents.md). cursor is not offered for assistant chats for now: a chat or custom assistant set to cursor stays readable and runs its next turns on another signed-in agent. With only cursor signed in, sign in to claude, codex, opencode or agy under **⚙ Settings → Agents**.
- Model pricing and context limits are listed in [Check prices and usage](../agents/usage.md#model-list-prices).

The remaining settings on this tab (auto-responding to session reports, auto-pilot, auto-resuming interrupted turns, and the session output fetch limit) control Fleet Operator behavior ([Adjust the automatic replies](../fleet/operator.md#adjust-the-automatic-replies)).

## Troubleshooting

### "Your Claude login has expired"

The chat runs on `claude` and the workspace's Claude login has expired. Click "**Re-authenticate**" in the notice to log in again, then click "**Retry**" to resend the message ([An agent stopped with "your login has expired"](../troubleshooting/agents.md#the-agent-stopped-saying-its-login-has-expired)).

### A different agent answered

If the conversation's CLI fails before streaming any output due to a usage or rate limit, the next available CLI in "**Agent priority**" answers that turn once and a notice appears in the conversation.

- The conversation's assigned agent does not change; once the limit lifts, subsequent turns return to the original CLI.
- When a limit is close to resetting, no fallback occurs and the turn ends with an error.
- Turns that have already begun streaming output are not retried on another CLI.

### The target CLI cannot be selected

That CLI is not connected yet. Log in under **⚙ Settings → Agents** to make it available ([Choose an agent](../agents/choose.md)).

## Related

- [Use translation and purpose-built assistants](purpose-assistants.md): translate or summarize files and create custom assistants
- [Collect memos and hand them over](memos.md): collect instructions and send them to sessions or assistants later
- [Hand work to the Fleet Operator](../fleet/operator.md): orchestrate sessions with the Fleet Operator
- [Agents — what each kind can do](../../ref/agents.md): agent kinds usable as assistants
