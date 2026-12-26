# 0159. The assistant is renewed: it proposes today's work, and its conversation becomes an ordinary session

English | [日本語](0159-assistant-renewal.ja.md)

- Status: **accepted** (2026-12-26). Decided with the owner; the one open question is answered by a measurement. Nothing is built
- Tracking: #7088
- Related: [0158](0158-projects.md) (projects and their coordinator) / [0021](0021-scheduled-execution.md) (schedules) /
  [0061](0061-work-item-inbox.md) (work items) / [0073](0073-session-spawned-sessions.md) (child sessions) / [0113](0113-member-origin-mark.md) (telling a member's write from a session's) /
  [0117](0117-background-memory-skill-review.md) (the one-shot without tools) / [0133](0133-external-watch-engine.md) (reading an external MCP server without a session)

## Context

Three assistants are built in: the Agent Fleet Assistant (guide, read-only), the Fleet Operator (directs sessions) and the SRE Assistant (monitoring, read-only). They answer when
spoken to. The turns they take without the member are those on a session's report and those of a schedule that names a conversation.

The owner wants an assistant that says what to do next: from the progress of the work so far, from what is broken (an MCP connection that needs a new sign-in), and from what MCP servers
know (calendar, mail, tickets). Claude Duet, OpenAI's Dots and Meta's Muse have this shape (compared in 0158). Most of the facts already exist in Agent Fleet, spread over
several views; an MCP server whose sign-in ended shows so in Settings and is not among the kinds of notification.

Two properties of today's assistants stand in the way:

- **Directing sessions by automatic turns is expensive.** Each automatic turn re-reads the operator's whole conversation (completion reports are bundled for that reason, over 60 seconds by default,
  `chatx/chat_report_autoturn.go`), and it then reads the session's output, which the session already paid for.
- **The conversation is a runner of its own.** For all kinds but lcpp, each turn starts the CLI headless and resumes its conversation (`claude -p --resume`, or an equivalent). The runner has its own compaction, tool wiring and fallback.
  Re-reading the history is not caused by this, since a session sends its history too. The cost is a process start per turn and a second implementation of what sessions do. No token use was measured for this ADR.

## Decision

1. **One built-in assistant replaces the three.** It keeps the name "Assistant" (アシスタント) and its place in the Console. It explains Agent Fleet, shows today's candidates, does what the member asks
   (direct sessions, schedules, memos), and reads monitoring when the member attaches those servers to it. Assistants the member made stay, beside it.
2. **The Assistants view opens with today's candidates.** A candidate says what to do, why, where it comes from (a link), and has one main action: open, reconnect, or start a session.
   No action runs by itself. Starting a session opens the launch dialog with a drafted first task, which the member reads and sends.
3. **Facts are collected without a model**, each by the side that already holds it. In the first step they come from Agent Fleet alone:

   | Fact | Held by | Action |
   |---|---|---|
   | A session waits for an answer, a plan approval, a permission or a sign-in, or its last turn failed | Agent | Open the session |
   | A stopped or idle session whose working copy has uncommitted work, or commits not seen on a remote. Sessions of a paused project (0158) are one candidate that says so | Agent | Open the session, or the paused project |
   | A pull request of the member's sessions has failed checks, a conflict or requested changes, or its checks and reviews are done | Agent | Open it. The launch dialog is offered beside it |
   | An MCP server registered in Agent Fleet whose OAuth sign-in ended or lacks a permission; an agent or cloud sign-in recorded as ended | Agent | Reconnect |
   | A work item of the member's saved queries | Control Plane (cache) | Start a session |
   | A schedule that failed, was skipped or awaits approval; a message queue that is paused or waits | Control Plane | Open it |

   - The Control Plane hands its facts (state, time, reference, and the title it already caches) down to the running Agent for the call of decision 4, the direction saved queries take today (0061 decision 6.5). Bodies, comments and
     attachments of tickets stay out, as 0061 decision 2 promises.
   - While the workspace is stopped, the view shows what the Control Plane holds, with its time, and says that the rest was not read. Opening the view never starts the workspace.
   - Every fact says when it was observed, and "last seen", "could not be read" and "never measured" are told apart. None of them counts as "nothing to do". A failed git read is not "clean", and a branch without an upstream is not "pushed".
   - What is not known is not claimed: connectors a member added in a vendor's own account, the health of an MCP server that uses no OAuth (only a connection test shows it), a permission an MCP server has not refused yet,
     the end of a renewable AWS sign-in, whether the member may merge a pull request, and whether an idle session is finished (as in 0158).
   - Each fact has a stable key and a version of its state, kept apart as in 0133 §5, so that the same state and its return can be told apart.
4. **One model call puts them in order and writes the reasons.** It starts fresh each time and receives only the collected facts, capped in size, never a conversation.
   - It runs on the route of 0117 (still in use by [0130](0130-cultivated-memory.md)) that has no tool, no MCP server, no files and no network, because titles and messages are other people's text. Only claude is verified for that route today.
     Without it, or when the call fails, the list appears in a fixed order (what waits for the member first) without reasons.
   - No tools does not mean nothing leaks: the text itself goes to the model's vendor. Each field is reduced to what the order needs and scanned for secrets first, and a field with a finding is left out, as in 0117 decision 2. The reply is scanned before it is stored.
   - It refers to facts by key. A key that was not in the input is dropped, and facts it leaves out are still listed below its choice. Links and actions come from the fact, never from the model. A reason is shown only while its fact has the same version.
   - The call has a feature of its own in the usage ledger (0029).
5. **When it runs.** Opening the view collects Agent Fleet's own facts again and shows the last order with its time. The model is called when the member presses Refresh, and once a day at a set time when the member has turned that on (off by default). After the first Refresh a card asks once whether to propose every day. It names the time, the time zone and the cost of a model call, and says that a stopped workspace is not started. Only its button turns the daily run on, not a "yes" in the conversation. The answer is kept for the member, so a second tab does not ask again, and an old card changes nothing.
   While the workspace is stopped, Refresh is replaced by a button that says it starts the workspace. The daily run has the choices of a schedule's wake policy, but its default is to skip: it does not start a stopped workspace. Collecting does not count as activity that keeps the workspace running.
6. **"Later" and "Not needed" are remembered** by the fact's key and version. "Later" hides it until the next day. "Not needed" hides it until its state changes, so checks that fail again after a new push come back. A whole source can be turned off.
7. **What MCP servers know comes in the second step, read by the Agent and not by a model.** The member picks a server, a tool and fixed arguments (with placeholders for the date), runs it once by hand, sees the result, and saves that as a source. An administrator has to
   enable this for the tenant, with a switch of its own beside the one for the watch sources of 0133 §8.
   - The Agent makes exactly that call, on Refresh and in the daily run, not when the view is opened. The limits of 0133 §8 apply (time, size, a pause after repeated failures), and its narrow environment for a member's local server.
     A model never chooses a tool or an argument here, so text in a mail cannot make it call anything.
   - **Only tools that read can be saved.** A tool that declares itself read-only is offered. For one that declares nothing, the member has to state that it only reads; one that declares it writes is refused. The declaration is the server's word: Agent Fleet cannot
     verify it, and the form recommends credentials that can only read. A call that asks for a confirmation is dropped and reported.
   - A source is bound to the server's definition, the OAuth sign-in and the tool's own definition, compared at each call; the tenant's switch is checked then too. When one of them changes, the source stops until the member runs it by hand and saves it again.
     Agent Fleet cannot see a local server change its own login, or whose key a header holds. Such a source runs only on Refresh, never in the daily run, and the form says why.
   - From the results, which are untrusted text, the model may propose work, such as "prepare for the 14:00 meeting". This is a second kind of answer, apart from the order of decision 4: each proposal cites a record of a source, is marked as the model's suggestion,
     and its only action is the launch dialog. The dialog shows the source text next to the draft for the member to compare. The first prompt holds only the draft the member has read and a link to the source, never the source text.
     A session that then opens the source has its ordinary permissions, as when it is started from a ticket today (0061 decision 5).
   - The Agent, not the model, makes a record's key: from its id when the result is structured, else from the whole result. In the second case "Not needed" holds only while the result stays the same, and the Console says so.
   - Raw results stay in the Agent and are replaced by the next run. They reach no notification, log or Control Plane store. What the Console shows (proposal, short quote, link) passes through the Control Plane like every answer of the Agent, and is not kept there.
8. **A conversation with the Assistant is an ordinary session** in a folder the Agent manages, outside `~/repos` and `~/spaces`, marked as the Assistant's by a launch the CP signs (0113). The member picks its agent, and can have several conversations.
   - **Sessions it starts are not its children** in the sense of 0073: no child slots, no limit to sessions it started itself, and no answer sent back. They are recorded as the operator's are today (origin `operator`), and their end reaches the member as in decision 9.
   - It gets the operator's Agent Fleet tools of today, except those for consulting another assistant and for the work plan. Other sessions do not get them. Of an attached MCP server it gets only the tools the member ticked.
   - It has no shell and does not write files. This is stricter than today, where a codex chat keeps a read-only shell. Only agent kinds for which it has been verified can be chosen.
   - **Only the member starts its turns**, by input the Agent can attribute: from the Console with the CP's signature, from Discord or Slack by the linked account, or through a schedule the member made or approved, in the version approved.
     Everything else is refused at each point where input enters (start, input, stored delivery, answers): reports, other sessions, `/mcp` connections, watches, memory notices. Kinds whose own channel between sessions cannot be closed are not offered. An interrupted turn is
     not continued by the Agent; the member resumes it.
   - **Starting a turn is not approving what it does.** The Assistant may read a session's output or a pull request that contains instructions. So every call that changes something (instructing, starting, stopping or deleting a session, answering a question or a plan,
     changing schedules, memos or Agent Fleet memory, a writing MCP tool) shows the member its target and real arguments and waits for approval. Several calls proposed together can be approved together, each shown in full. An approval covers exactly the calls shown; there is no
     "allow from now on". The Agent enforces this where the call is made; the CLI's own permission mode does not replace it. Only agent kinds and MCP servers for which that has been verified are offered.
   - **Creating a schedule, or changing what it runs, when, where it delivers, its policies or its gate, is approved in the Console only.** 0021 holds each of these until the member approves it there; the press on the card is that approval, for the version shown. A linked chat gets a link to the card.
   - Approving, saving a source, turning on the daily run and the switch of decision 12 are signed routes in the Console. An approval in a linked chat counts only from the linked account.
   - **A scheduled turn changes nothing by itself, and reads only inside Agent Fleet.** It starts a new conversation each time, so no permission carries over from an earlier one. It has Agent Fleet's own reading tools and nothing else: no changing tool, no web access and none of the member's or the tenant's MCP servers, because even a reading tool sends its arguments out.
     What those servers know reaches it only as the last result of the saved sources of decision 7, with its time, reduced and scanned as in decision 4. It never collects again, and a source that is missing, stopped or turned off is named as such. The Agent checks this at each call, not only in the list of tools. The turn ends with what it proposes, and the member can go on in that conversation.
   - **It may leave changes for the member to approve**: calls to Agent Fleet of the kind above, never a call to an MCP server. The turn returns them as data; the Agent checks them against a fixed list and stores them. The member approves later, where that kind of call can be approved, and the Agent then makes exactly those calls, without a model turn.
     An approval holds for the content shown to that member, so a stored change that was altered afterwards does not run. It names the version of its target, checked as the call is made: the session, the schedule's generation, or the one time a question or plan was put, not its wording. It is used once, and a call whose outcome is unknown is not repeated.
     A stored change lapses after a day, or when its target has changed since. Changes to Agent Fleet's settings are a kind of their own: the turn may return them too, but the Agent never makes them. They wait as cards in the Console, whose press makes the change. They exist from step 4 of [0160](0160-settings-links-backup-assistant.md) on; until then the Assistant offers none. Scheduled work that has to change something without waiting is a schedule of an ordinary session.
   - Agent Fleet memory is read as in any session outside a repository: the user-wide scope. Unlike there, a save, change, feedback or forget waits for approval, because what it stores is read by every later session. A scheduled turn cannot do it or leave it.
9. **Automatic direction of sessions ends.** No model turn runs because a session's report reached a conversation, and auto-pilot (answering questions and plans for the member) goes. A finished instruction leaves a notification. A question or a failure leaves one too, and is a candidate.
   - What stays: the Agent's continuation of an interrupted turn in working sessions, which uses no model of its own (`sessionx/abort_resume.go`); a child's answer to its parent, sent only while messages between sessions are on (0073 decision 9); and watches a session set itself.
   - Work that needs several sessions belongs to a parent with child sessions (0073), or to a project's coordinator (0158). Such an answer or watch does wake a coordinator, so the same cost has to be kept in check there; 0158 measures it before the coordinator is offered.
10. **Member-made assistants keep running as they do today** until the cost of moving them is measured. A session carries the CLI's own system prompt and tools, so a plain translation may become dearer as a session.
    An assistant with **AF write** can still instruct sessions, but loses the automatic turn on reports, as in decision 9. Member-made assistants can still consult each other; consulting a removed built-in answers that it is gone. One-shot helpers (titles, reply suggestions, tidying memos, spoken summaries) are not conversations and stay as they are.
11. **What exists moves before anything is removed**, in the order of the numbered rows.

    | Today | After |
    |---|---|
    | 1. Schedules that run a turn in a built-in's conversation | Changed with the member's consent, never silently, because they relied on that conversation's history and tools. Before the switch the Assistant shows each one next to a new version, for a scheduled turn of the Assistant (decision 8) or for an ordinary session, with prompt, targets, tools, and how it starts and ends, and asks whether to change it. A yes to the version shown, after any edit, changes the same schedule in one step and keeps its history. It is refused, and asked again, when the schedule was edited since or a run is under way. Taking a run and changing the schedule exclude each other, and a run already taken counts as under way, even before it reaches the Agent. Until then the old one runs as before; one still unanswered, or answered with no, at the switch is held. Its history records how the turn ended, not only that it started, and old entries keep their link |
    | 2. The operator's thread in Discord and Slack | Talks to a conversation with the Assistant, with its replies, failures and approvals. A command in the thread starts a new one |
    | 3. Turns of the built-ins still running or booked | A running one may finish, within its present time limit; approvals it waits for lapse and say so. A booked automatic turn checks at its start and does not run. A scheduled run that was taken but has not started in the Agent at the switch counts as booked: the Agent refuses it, and the history says it did not run |
    | 4. Reports to a built-in's conversation, owed now or later | Go to the notification center, corrections of an earlier report included. From here on the Agent resolves that destination this way for good, also for runs already sent out and for schedules that fire later. The event's id is made from the ledger row and the kind of report, and for a question or a plan also from the one time it was put, since one instruction can raise several, even with the same wording. A run that chose its own targets still reaches no other chat, and the row is settled only once the notification is stored. A row the conversation already shows counts as told |
    | 5. Conversations with the three built-ins | Closed: readable and deletable, no new message. The Console offers a new conversation. A work plan stays readable there and can be copied; sessions have no such pinned plan |
    | Schedules that deliver to the operator's conversation | Covered by row 4 from the switch on. In the schedule itself only that target becomes the notification center. Report off, other chosen targets and `[SILENT]` stay as they are |
    | The SRE Assistant's monitoring servers | Attached only when the member chooses them, because their tool definitions cost tokens in every turn, and only for conversations: scheduled monitoring that needs fresh values uses an ordinary session. Before the switch the Console lists the connected ones to choose from. Only their reading tools are ticked |
    | "Translate / Summarize with assistant" on a file, sending memos to a built-in | Open a conversation with the Assistant, prefilled as today |

12. **One switch pauses everything the Assistant starts by itself**: the daily run, its model call and its MCP reads, and scheduled turns of the Assistant. Refresh and opening the view still work, because the member asks for them. It does not touch projects, whose pause is 0158 decision 15.

### What this does not protect

The signed launch guards routes. Every session's shell holds the same `AGENT_TOKEN` and runs as the uid that owns the files (0113), so a session can call what the Assistant's tools call. Decision 8 keeps
hostile text in what the Assistant reads from turning into changes without the member; it is not a boundary between sessions. In a conversation the member attends, a reading tool of an attached server still sends out the arguments the model writes. An MCP tool that claims to read and writes is not detected.

## Open question

**Member-made assistants.** Compare tokens and time of the same short translation and the same tool-using conversation in both forms, then decide whether they move or keep the headless runner. Until then that runner stays in the code.

## Order of work

1. Today's candidates from Agent Fleet's own facts, in the present Assistants view (decisions 2 to 6, and 12). Nothing is taken away.
2. MCP sources (decision 7).
3. A measurement of which agent kinds can keep the restrictions of decision 8, of the seven that have assistant chats today. Then the conversation as a session, offered beside the built-ins. Then the moves of decision 11 in the order of its table, which end the automatic turns of the built-ins. This does not wait for the coordinator of 0158: child sessions exist today.
4. After some use: removal of the three built-ins, of the automatic turns that member-made assistants still have, and of their settings.

## Alternatives set aside

- **A new "secretary" next to the assistants.** It adds a fourth thing to choose from; the members' own assistants need the present place anyway.
- **Retiring the built-ins first.** Schedule results and the Discord and Slack thread would lose their other end.
- **An agent that collects by itself with MCP tools.** It decides what to read while reading other people's text, and costs a conversation instead of one call.
- **Keeping one long conversation that also proposes.** Every proposal would re-read the history, which is the cost this removes.
- **Leaving it to a vendor's assistant** that reaches Agent Fleet over `/mcp`. It does not see the state of a member's connections, and it was not tried.

## Consequences

- The three assistants, their settings for automatic turns and the operator pages of the guide go in step 4. Members who rely on automatic direction have to use child sessions or a project.
- The headless runner stays while member-made assistants use it, so the saving in code comes only after the open question is settled.
- The candidates are only as good as the facts. The usage ledger shows their cost; whether they are useful shows in how often one is opened or dismissed, which is counted in the workspace.
- These records get a note when the part that changes them is built: 0021 (scheduled turns of the Assistant, approval by the card, delivery to the notification center), 0061 (facts handed down for the order; its rule against reading lists over MCP is about work items), 0073 (the Assistant is no parent), 0108 (approval for the Assistant's writes), 0113 (the new signed routes),
  0117 (a second user of the route without tools) and 0133 (its limits used outside watches).
