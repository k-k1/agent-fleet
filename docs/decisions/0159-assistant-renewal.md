# 0159. The assistant is renewed: it proposes today's work, and its conversation becomes an ordinary session

English | [日本語](0159-assistant-renewal.ja.md)

- Status: **proposed** (2026-12-26). Nothing is built
- Tracking: #7088
- Related: [0158](0158-projects.md) (projects and their coordinator) / [0021](0021-scheduled-execution.md) (schedules) /
  [0061](0061-work-item-inbox.md) (work items) / [0073](0073-session-spawned-sessions.md) (child sessions) / [0113](0113-member-origin-mark.md) (telling a member's write from a session's) /
  [0117](0117-background-memory-skill-review.md) (the one-shot without tools) / [0133](0133-external-watch-engine.md) (reading an external MCP server without a session)

## Context

Three assistants are built in: the Agent Fleet Assistant (guide, read-only), the Fleet Operator (directs sessions) and the SRE Assistant (monitoring, read-only). They answer when
spoken to. The only turns they take without the member are the operator's turn on a session's report and a schedule that names a conversation.

The owner wants an assistant that says what to do next: from the progress of the work so far, from what is broken (an MCP connection that needs a new sign-in), and from what MCP servers
know (calendar, mail, tickets). Claude Duet, OpenAI's Dots and Meta's Muse have this shape (compared in 0158). Most of the facts already exist in Agent Fleet, spread over
several views; an MCP server whose sign-in ended shows so in Settings and is not among the kinds of notification.

Two properties of today's assistants stand in the way:

- **Directing sessions by automatic turns is expensive.** Each report makes the operator re-read its whole conversation (the code bundles reports over 60 seconds for that reason,
  `chatx/chat_report_autoturn.go`), and it then reads the session's output, which the session already paid for.
- **The conversation is a runner of its own.** Each turn starts the CLI headless and resumes its conversation (`claude -p --resume`, and an equivalent for five other kinds), with its own compaction, tool wiring and fallback.
  Re-reading the history is not caused by this, since a session sends its history too. The cost is a process start per turn and a second implementation of what sessions do. No token use was measured for this ADR.

## Decision

1. **One built-in assistant replaces the three.** It keeps the name "Assistant" (アシスタント) and its place in the Console. It explains Agent Fleet, shows today's candidates, does what the member asks
   (direct sessions, schedules, memos), and reads monitoring when the member attaches those servers to it. Assistants the member made stay, beside it.
2. **The Assistants view opens with today's candidates.** A candidate says what to do, why, where it comes from (a link), and has one action: open, answer, reconnect, or start a session.
   No action runs by itself. Starting a session opens the launch dialog with a drafted first task, which the member reads and sends.
3. **The Agent collects the facts without a model.** In the first step they come from Agent Fleet alone:

   | Fact | Action |
   |---|---|
   | A session waits for an answer, a plan approval, a permission or a sign-in, or its last turn failed | Open the session |
   | A stopped or idle session whose working copy has uncommitted or unpushed work | Open the session |
   | A pull request of the member's sessions has failed checks, a conflict or requested changes, or is ready to merge | Open it, or start a session |
   | A work item of the member's saved queries | Start a session |
   | A schedule that failed, was skipped or awaits approval; a message queue that is paused or waits | Open it |
   | An MCP server registered in Agent Fleet whose OAuth sign-in ended or lacks a permission; a cloud or agent sign-in that ended | Reconnect |

   - Each fact has a stable key and a version of its state, so that it can be recognized in the next collection.
   - A source that could not be read is named as such. It never counts as "nothing to do".
   - What Agent Fleet cannot see is not claimed: connectors a member added in a vendor's own account, and the health of an MCP server that uses no OAuth, which only a connection test shows.
   - An idle session is not called finished, because nothing records that (as in 0158).
4. **One model call puts them in order and writes the reasons.** It starts fresh each time and receives only the collected facts, capped in size, never a conversation.
   - It runs on the route of 0117 that has no tool, no MCP server, no files and no network, because titles and messages are other people's text. Only claude is verified for that route today.
     Without it, or when the call fails, the list appears in a fixed order (what waits for the member first) without reasons.
   - It refers to facts by key. A key that was not in the input is dropped, and facts it leaves out are still listed below its choice. Links and actions come from the fact, never from the model.
   - The call has a feature of its own in the usage ledger (0029).
5. **When it runs.** Opening the view collects the facts again and shows the last order with its time. The model is called when the member presses Refresh, and once a day at a set time when the member has turned that on (off by default).
   The daily run follows the wake policy of schedules, and by default does not start a stopped workspace. Collecting does not count as activity that keeps the workspace running.
6. **"Later" and "Not needed" are remembered** by the fact's key and version. "Later" hides it until the next day. "Not needed" hides it until its state changes, so checks that fail again after a new push come back. A whole source can be turned off.
7. **What MCP servers know comes in the second step, read by the Agent and not by a model.** The member picks a server, a tool and fixed arguments (with placeholders for the date), sees a test result, and saves that as a source.
   - The Agent makes exactly that call when it collects, with the limits 0133 §8 sets for external sources (time, size, a pause after repeated failures) and, for a member's local server, its narrow environment.
     A model never chooses a tool or an argument here, so text in a mail cannot make it call anything.
   - A tool that does not declare itself read-only needs the member's explicit confirmation. The declaration is the server's word, not a guarantee. A call that asks for a confirmation is dropped and reported.
   - Results are untrusted text for the call of decision 4. From them the model may propose work, such as "prepare for the 14:00 meeting". It cites the source, is marked as the model's suggestion, and its only action is the launch dialog of decision 2.
   - Results stay in the Agent and are replaced by the next collection. The Control Plane does not get them (0061 decision 2).
8. **A conversation with the Assistant is an ordinary session** in a folder the Agent manages, outside `~/repos` and `~/spaces`, marked as the Assistant's by a launch the CP signs (0113). The member picks its agent, and can have several conversations.
   - It gets the operator's Agent Fleet tools of today, except `ask_assistant`. Other sessions do not get them.
   - It has no shell and does not write files, as today. Only agent kinds for which that has been verified can be chosen (open question 1).
   - **Only the member starts its turns**: from the Console, from Discord or Slack, or through a schedule the member made or approved. Reports, messages from other sessions, watches and memory notices are refused, so nothing reaches it that could make it change something unasked.
   - Destructive operations ask for the member's approval through the Agent, in the Console too. Today only turns from Discord or Slack have that gate, and in the Console the persona asks.
   - Agent Fleet memory works as in any session outside a repository: the user-wide scope.
9. **Automatic direction of sessions ends.** No model turn runs on a session's report, and auto-pilot (answering questions and plans for the member) goes. A finished instruction leaves a notification. A question or a failure leaves one too, and is a candidate.
   - Continuing an interrupted turn stays: the Agent does it without a model (`sessionx/abort_resume.go`).
   - Work that needs several sessions belongs to a parent with child sessions (0073), or to a project's coordinator (0158). A coordinator is woken by its children's reports too, so the same cost has to be kept in check there.
10. **Member-made assistants keep running as they do today** until the cost of moving them is measured. A session carries the CLI's own system prompt and tools, so a plain translation may become dearer as a session.
    An assistant with **AF write** can still instruct sessions, but loses the automatic turn on reports, as in decision 9. One-shot helpers (titles, reply suggestions, tidying memos, spoken summaries) are not conversations and stay as they are.
11. **What exists moves before anything is removed.**

    | Today | After |
    |---|---|
    | Conversations with the three built-ins | Stay readable, and can be deleted. They take no new message; the Console offers a new conversation |
    | Schedule results, delivered to the operator's conversation by default | Delivered to the notification center |
    | Schedules that run a turn in a built-in's conversation | Each fire starts a new conversation with the Assistant and the same prompt. The member is told, and the schedule keeps its approval state |
    | The operator's thread in Discord and Slack | Talks to a conversation with the Assistant. A command in the thread starts a new one |
    | The SRE Assistant's monitoring servers | Attached to the Assistant only when the member chooses them, because their tool definitions cost tokens in every turn |
    | "Translate / Summarize with assistant" on a file, sending memos to a built-in | Open a conversation with the Assistant, prefilled as today |

12. **One switch pauses everything the Assistant starts by itself**: the daily run and its model call, and reading MCP sources. Collecting Agent Fleet's own facts when the view is opened continues.

### What this does not protect

The signed launch guards routes. Every session's shell holds the same `AGENT_TOKEN` and runs as the uid that owns the files (0113), so a session can call what the Assistant's tools call. Decision 8 keeps
ordinary work and hostile text in a mail from turning into actions; it is not a boundary between sessions. Text the member asks the Assistant to read, such as a session's output, does enter its conversation.

## Open questions

1. **Which agent kinds can hold the conversation.** Six kinds run assistant chats today, each restricted in its own way for a headless run. Whether the same restriction holds in a session has to be measured per kind.
   (a) Offer only the kinds that pass; (b) offer every kind and let its permission mode decide. Recommended: (a).
2. **The daily run.** (a) Off until the member turns it on; (b) on by default. Recommended: (a), because it spends tokens unasked and may find the workspace stopped.
3. **Member-made assistants.** Compare tokens and time of the same short translation and the same tool-using conversation in both forms, then decide whether they move or keep the headless runner. Until then that runner stays in the code.

## Order of work

1. Today's candidates from Agent Fleet's own facts, in the present Assistants view (decisions 2 to 6, and 12). Nothing is taken away.
2. MCP sources (decision 7).
3. The conversation as a session, and the moves of decision 11.
4. Removal of the three built-ins and of the automatic turns (decisions 1 and 9), once step 3 has been in use.

## Alternatives set aside

- **A new "secretary" next to the assistants.** It adds a fourth thing to choose from; the members' own assistants need the present place anyway.
- **Retiring the built-ins first.** Schedule results and the Discord and Slack thread would lose their other end.
- **An agent that collects by itself with MCP tools.** It decides what to read while reading other people's text, and costs a conversation instead of one call.
- **Keeping one long conversation that also proposes.** Every proposal would re-read the history, which is the cost this removes.
- **Leaving it to a vendor's assistant** that reaches Agent Fleet over `/mcp`. It does not see the state of a member's connections, and it was not tried.

## Consequences

- The three assistants, their settings for automatic turns and the operator pages of the guide go in step 4. Members who rely on automatic direction have to use child sessions or a project.
- The headless runner stays while member-made assistants use it, so the saving in code comes only after open question 3.
- The candidates are only as good as the facts. The usage ledger shows their cost; whether they are useful shows in how often one is opened or dismissed, which is counted in the workspace.
