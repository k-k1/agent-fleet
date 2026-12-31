# 0158. Projects: one piece of work across repositories, with a coordinator session

English | [日本語](0158-projects.ja.md)

- Status: **accepted** (2026-12-26). Decided with the owner; the two questions left open were measured and settled on 2026-12-31. Step 1 is implemented (`internal/projectx`, `internal/sessionx/session_project*.go`, `console/src/features/projects`). Step 2 is not built yet
- Follow-ups: #7059 (step 2)
- Tracking: #7059
- Related: [0036](0036-working-sets.md) (working sets) / [0073](0073-session-spawned-sessions.md) (child sessions) /
  [0108](0108-af-owned-agent-memory.md) (memory per repository) / [0113](0113-member-origin-mark.md) (telling a member's write from a session's) /
  [0142](0142-spaces-start-hub-terminal-view.md) (spaces). The renewal of the assistants, the Fleet Operator included, is [0159](0159-assistant-renewal.md)

## Context

The owner's work often spans several repositories. Nothing in Agent Fleet belongs to such a piece of work as a whole:

- **Instructions have two scopes a member can write.** Settings > Agent instructions reaches all of the member's work, for the agents that support it (not Cursor); `CLAUDE.md` and
  `AGENTS.md` reach one repository. "The API lives in repository A, its client in B, change A first" fits neither, so the member repeats
  it in every first prompt.
- **Nothing holds the thread of the work.** A session can start children in other repositories, but nothing says which sessions belong
  together beyond that lineage, and a session the member starts by hand is outside it.

Two existing groupings were considered and rejected by the owner:

- **Working sets** filter what the Console shows. Tidying the view must not change what an agent is told, and a repository can be in several sets.
- **Spaces** are for work without a repository. Using one to direct repository work would blur what a space is.

Other products fall into two families (official pages read on 2026-12-26; none was tried):

| Family | Products | Shape |
|---|---|---|
| A container for one piece of work | [Claude Code Projects](https://code.claude.com/docs/en/projects), [ChatGPT Projects](https://help.openai.com/en/articles/10169521-projects-in-chatgpt), [Codex projects](https://learn.chatgpt.com/codex/projects) | Instructions, files and memory per project. Claude Code adds a coordinator that turns requests into threads and sees their reports, not each step. A Codex project on the desktop is one or more folders; its main chat can run [subagents](https://learn.chatgpt.com/codex/agent-configuration/subagents), and no instructions per project are documented |
| One agent per person | [Claude Duet](https://support.claude.com/en/articles/17631495-get-started-with-claude-duet), [Dots](https://openai.com/index/introducing-dots/), [Muse](https://muse.ai/blog/how-we-designed-muse) | One long-lived assistant across everything, which also starts work by itself |

Work across repositories needs the first. The second is [0159](0159-assistant-renewal.md).

## Decision

1. **Add a project as an object of its own.** It holds a name, instructions, a list of repositories, and at most one coordinator session. It
   belongs to one member and works without a coordinator. A repository can be in any number of projects.
   - An entry of the list is a base working copy and the identity of its repository. When the folder is missing, or holds another repository
     (after a Recreate, say), the entry is shown as missing and cannot be launched from until the member links it again.
     *Note (2026-12-29, decided with the owner):* the member need not link it again when the same repository comes back. A new clone in the
     folder counts as the same one when it is a base working copy with the same remote address and a first commit in common. When that cannot be
     told (a shallow clone, no remote or one written differently, no commit), the entry stays unusable until it is linked again. The row "Workspace Recreate" of decision 9 is read this way too.
   - The list tells agents where things are and offers launch targets. It is not an access limit. Removing an entry changes no session.
2. **The coordinator is an ordinary session**, not a chat thread. The member picks its agent and model among the kinds that can start child sessions and get the block back after a compaction ([measured](#long-conversations)),
   and it needs session steering (`sessionFleetSpawn`, off by default) to be on. It gains no new power: it steers its own children as in 0073, sees the status of
   any session, and peeks at or messages sessions it did not start only while messages between sessions are on. It approves nothing for the member.
3. **Work happens in sessions in the repositories**, by default each in its own worktree. SVN has none, so there the existing rules for a
   working copy in use apply. A session belongs to at most one project, recorded in its meta and never derived later from the repository.
4. **A session joins a project in one of two ways.**
   - *The member starts it from the project*, as a working session or as the coordinator. The launch goes through a route the CP signs and the Agent verifies (0113). So do
     creating, editing and deleting a project. The general create route refuses a project id. An existing session cannot be made the coordinator: it would lack the block, and it might be a child, which cannot start children.
   - *The project's current coordinator starts it as a child in a repository of the list.* The Agent derives this from the parent and the directory; the tool takes no project argument.
     A child started anywhere else, and every child of the project's other sessions, follows 0073 alone and does not join.
5. **The Agent puts one marked block into the first prompt** of the coordinator and of every session of the project: the project's name, its instructions, and
   its repositories with their paths. Decision 6 names the exceptions.
   - The order is the origin line, when there is one (`[agent-fleet:spawn …]` has to stay first), then the block, then the task. The Agent composes them from separate
     fields, escapes names and paths, and neutralizes the block's marker inside the task.
   - The block is context for the task. It overrides none of the instructions the agent already has (the workspace policy, the member's, the repository's), which some kinds
     receive in a stronger place, the system prompt. It is never an approval.
   - The composed text is what is recorded for matching, before delivery. The Agent also records which part of it is the block, so the mirror can show it apart from the
     task, and titles are generated from the task alone.
6. **Only a launch with a first task carries the block.** The Agent stores the composed first prompt, with an id, when the session is created.
   - *Attachments*: today the Console creates the session without a prompt and sends the prompt after the uploads. A launch from a project instead hands the Agent the uploaded files' paths
     for the stored prompt, so the block and the task cannot come apart.
   - *Retries* name the stored prompt, so a repeated request makes one delivery. When the Agent cannot tell whether it arrived, it does not send it again by itself: the Console says that a
     repeat may duplicate the task, and the member decides, as for a moved session (0115).
   - *A working session started without a task* gets no block, and the dialog says so. The Console offers to insert the project's current instructions into the message box
     of a session that has none; the member sees the text and sends it. The same goes for a first task that is a slash command, which text in front would break.
   - *The coordinator* always starts with a task that can carry the block, so not with a slash command. Shell and SSM sessions cannot be started from a project.
7. **A change to the instructions reaches new sessions only.** The Console says so where they are edited. A running session gets the new text only if the member inserts it. A stored first prompt keeps the version it was composed from.
8. **Definitions and session links are stored apart.** The definition is what the member wrote and goes under `AgentConfigDir`, which survives Recreate and Clean home; it is not
   in ui-prefs, which a tab loaded before a new field exists can write back without it. Instructions are at most 16 KiB. Which session belongs to which project goes with
   the session's state. When the coordinator's session is gone, the project has none. Settings export does not include projects at first.
9. **Life cycle.**

   | Event | Membership and block |
   |---|---|
   | Fork | Keeps the project. No second block: the conversation holds what the source had. A fork of the coordinator is an ordinary session of the project |
   | Recreate of a working session, or a fresh start after its transcript is lost | Keeps the project. The conversation is empty, so the Console offers to insert the current instructions (decision 6) |
   | Move of a working session to another agent | The target keeps the project. No block is added by itself: the moved conversation may already hold one, and the working copy may have left the list and be shared. The Console offers to insert the current instructions |
   | Recreate, fresh start or move of the coordinator | Refused by the Agent, not only hidden in the Console, which offers to start a new coordinator instead. Those routes do not need the member's mark, and the first two would leave a coordinator without the block |
   | Launch from a handoff proposal | None, unless the member chooses the project in the dialog |
   | Resume, or later input from anywhere | Keeps the project; no second block |
   | Replacing the coordinator | The member starts a new one with a first task. The old one stays as an ordinary session of the project. The old one's children stay in the project, but 0073 ties steering and slots to the old parent, and the Console says so |
   | Archive or deletion of the coordinator | The project has none. Restoring the session does not reinstate it. Only the member archives it: a stopped coordinator is not archived for its age |
   | Workspace Recreate | The project and the sessions' membership stay. Listed repositories are missing until linked again. Resuming an old session follows today's rules, which check that the folder exists and not which repository it holds |
   | Deletion of the project | Deletes no session and no working copy. Sessions lose the project; a stored prompt whose delivery has not begun loses its block. The coordinator's folder stays while a session uses it |

   A replacement is recorded in this order: the session exists, then the project points at it (only if it still points at the one being replaced), then the first prompt is delivered. Otherwise
   children it starts in its first turn would not join. A launch that fails leaves the old coordinator in place, and there is never more than one.
10. **Every other launch carries no project at first**: schedules, message queues, chat threads (`!start` included), the Fleet Operator, the Assistant of 0159 and `/mcp`. In the launch dialog the member can choose a project, also when it was opened from one of the Assistant's proposals.
11. **The block is part of the conversation**, so it is visible to everybody the session is shared with, and session search finds it. Sharing a repository also shares sessions started there
    later. The project's settings and the launch dialog therefore warn when a repository of the project is shared.
12. **A project has its own view in the Console**: the conversation with the coordinator, and the project's sessions grouped by the states the Console already
    shows. An idle or stopped session is not called finished, because nothing records that.
13. **The name is "project" (プロジェクト).** The Console and the guide already use the word for a repository (its "Project settings", the share dialog) and for a scope of memory.
    Those become "repository" and "memory scope" before projects ship; stored ids do not change. The names of external products' own projects (Google Cloud, Jira, GitLab) stay.
14. **A session of a project can use the memory of every repository in the list**, the coordinator included, when Agent memory is on (off by default). 0108 picks one repository from the session's
    folder; this adds the memory of each listed base working copy, by the id 0108 gives it. Two clones of one remote therefore have two memories, as today, and are told apart by their folder.
    - *Reading*: `memory_search` and `memory_read` cover them, and each result carries that id next to the repository's name. `memory_read` takes the id. Without one it looks in the session's own repository, then the user-wide scope, as today, and then in the
      listed ones; a name found in several of those is refused with the candidates. `memory_index` stays as it is, the session's own repository and the user-wide scope: it has a size budget, and other repositories
      would push out the session's own entries. It says which others can be searched.
    - *Writing*: a save, change, feedback or forget goes where its scope or id says: the user-wide scope, as today, or a repository of the list. With neither it goes to the session's own repository; a scope and an id that disagree are refused. Whoever acts on a memory it read there gives the id it was read with. A session outside any repository (the coordinator, or a fork of it) always gives an id or the user-wide scope.
    - The session's own scope follows its folder and does not depend on the list. Taking a repository off the list, or its folder being missing or replaced, ends only what the list added. This is about relevance, not protection: any session's shell can read the store. What a session reads becomes part of its
      conversation, so the warning of decision 11 covers memory too.
15. **The member can pause a project**, from step 2 on, because a coordinator starts work without the member at hand.
    - Pausing stops every session recorded in the project and every child of one, wherever it runs, at once and resumably, as a stop does today. The pause is recorded first and checked where a session is created, so a child being started at that moment is refused or stopped too.
    - While it is paused, new launches into the project are refused, by the member too. The member can resume an existing session by hand. It then takes the member's input only, and cannot start, resume or message other sessions.
    - The Agent checks the pause wherever a session is started, given input or handed something stored:

      | Arrives | While paused |
      |---|---|
      | Message from another session | Refused, and the sender is told. One already held stays held, and expires as usual |
      | An instruction, an answer to a question or plan, a start or a resume by the Assistant (0159), a member-made assistant or `/mcp`, also one the member approved | Refused, with the pause as the reason |
      | The member's own reply in a chat thread of the session, or with an answer button of the Assistant's main conversation (0159 decision 2) | Taken like input in the Console when the member has resumed the session. It does not resume one |
      | Watch | Waits without starting the session, and expires as usual |
      | Booked resume after a usage limit, or a schedule that reuses the session | Not run, and its history says the project was paused. The Agent decides, because it holds the project: every request of such a run (halt, start, input, stopping after the run) names the session it was meant for and that session's project, and the Agent checks the pause as it carries the request out, also when the session is archived or deleted. Such a schedule gets no replacement session: while the target is missing it does not run, and its history says so until the member points it elsewhere. A stop after the run belongs to that run's turn and does not touch a later one. So a pause set a moment earlier still holds. The Control Plane keeps no copy, and a run may start a stopped workspace only to be refused |

    - Lifting the pause starts no turn, not even in a session the member resumed during it. For each session with something held, the Console offers to take it up; only that press, after the lift, starts or feeds the session. It goes through a signed route bound to that session, running or stopped. Until then its messages and watches stay held.
    - Stopped sessions, the coordinator excepted, keep ageing towards auto-archive during a pause. The Console shows which sessions the pause stopped, the archived ones too, and offers to resume or restore them.
    - Pausing, lifting, resuming by hand and taking up what was held go through signed routes, as in decision 4. A pause is a brake on ordinary work, not on a session that means to get around it.

Not in the first version: a memory scope and files of the project's own, schedules, and triggers of the project's own. Watches and messages between sessions work as
they do today.

### What this does not protect

As in 0113, the mark guards routes. Every session's shell holds the same `AGENT_TOKEN` and runs as the uid that owns the files, so a session can edit the stored
instructions directly, and can claim the coordinator as its parent to appear in the project. A project is a way to organize work, not a boundary between sessions.

## Settled by the owner

On 2026-12-26 the owner took the recommended answer to three questions this record had left open.

1. **The coordinator runs in a folder the Agent creates for the project** in the home directory, outside `~/repos` (which Recreate deletes) and outside `~/spaces`, and which never moves. No repository is the
   natural home of work that spans several. The cost: the coordinator must name a repository for every child. Set aside: running it in one of the project's repositories.
2. **The limit on children stays as it is** for coordinators: 1 to 10 (default 3), where a stopped child keeps its slot until it is archived or deleted. Sessions the member starts do not count. That finished children
   hold slots concerns every parent; #7101 waits for some use of the coordinator. Set aside: a limit of the project's own.
3. **A working session started with no first task gets no block** (decision 6). Set aside: adding the block to the first message that arrives. The Agent would have to decide which input counts as first (the
   Console, the terminal, another session, a chat), and forks, slash commands and uncertain deliveries would each need a rule.

## Measured before the coordinator

Measured on 2026-12-31 with Claude Code 2.1.358 (Sonnet and Opus) and codex-cli 0.180.0 (gpt-6.1-terra). The owner settled both points the same day. Each condition ran one to three times, so the numbers show
what can happen, not how often.

### Long conversations

A block with 139 short instructions, each with a value of its own (14 KB, near the 16 KiB limit), was followed by reports of up to 15 KB, as children send them, and a compaction. The agent then wrote down the
instructions it still had.

| Condition | Instructions left |
|---|---|
| Claude Opus, 3 reports, and 3 more with a second compaction | 139 and 139 |
| Claude Sonnet, 2 or 3 reports | 139 in two runs, 2 in one |
| Claude Sonnet, 12 reports | 0 in one run. Another, asked only for a task, still had the 11 values that task needed |
| Managed Codex, up to 12 reports | 139 |
| Managed Codex, 20 reports | 0, and the repositories' paths were gone too. The controls agree |

Claude's summary decides what is kept, so the result varies. Codex kept the messages it had received word for word until they were too many, and then the first one, which holds the block, was gone. Eight short
instructions all stayed with Claude; Codex left one out.

Ways to present the block again, each after the loss had been possible:

| Way | Result |
|---|---|
| A tool that returns the block, with a description that says to call it after a compaction | Claude called it. Codex did not: it wrote the next task with none of the 11 values that applied |
| Claude's `SessionStart` hook with source `compact`, the block in one piece | 17 of 139: over 10,000 characters Claude Code passes on only a preview |
| The same hook, the block split into parts of at most 9,000 characters | 139 of 139 |
| Managed Codex, `thread/inject_items` when the compaction has ended | 139 of 139. The next task used 6 of the 11 values, against 0 without it |
| A `SessionStart` hook given to Codex's app-server with `-c` | Did not run |

**Decided: the Agent presents the block again by itself, right after each compaction of the coordinator.** It is the block the coordinator was started with, so decision 7 holds: changed instructions still reach
only new sessions. The agent is not relied on to notice the loss.

A kind can coordinate only when presenting the block again has been measured for it: at first Claude, and Codex as a Managed session. Not measured: Codex in a terminal, every other kind, and an injection into Codex
when it compacts in the middle of a turn, which has to be tried before Codex is offered.

Set aside: the tool alone, for the result above; and a button in the Console, because the coordinator works while the member is away.

### What waking the coordinator costs

Three short answers reached a conversation of 139,000 tokens (Claude Sonnet, at list price):

| | Cost |
|---|---|
| Three answers, three turns | $0.057 |
| The same answers in one turn | $0.021 |
| One wake after the prompt cache has expired (calculated from the unit prices) | about $0.56 |

**Decided: answers are not put together.** They arrive as messages between sessions do today. Joining them saves about $0.02 for each answer. The expensive wake is the one after a long gap, which joining does not
avoid, and holding answers back could cause it.

## Order of work

1. The object with its instructions and repositories, a list of projects in the Console with an entry to edit one and start sessions from it, delivery of the block, attachments included, and memory across the listed repositories. It is useful
   without a coordinator.
2. The measurements above, then the coordinator, the project's view and pausing.
3. Then, from use: a memory scope of the project's own (for what belongs to no single repository), schedules, export.

## Alternatives set aside

- **Instructions on a working set**, the first draft of this ADR, and **a coordinator in a space**: see Context.
- **Relying on Claude Code Projects.** Its cloud threads work on GitHub repositories and do not apply a repository's hooks or permission rules. Its local threads do apply those of the
  machine, but both kinds run Claude only, and projects are not available in the terminal CLI that Agent Fleet runs.
- **Relying on Codex projects.** They run Codex only, and pull request and worktree actions apply to the primary repository of the project.
- **Binding the Fleet Operator to a project.** It is a chat thread with a tool set of its own and no Agent Fleet memory, and 0159 retires it.
- **A repository that holds the shared context.** It works today, but each session has to be told to read it.

## Consequences

- There is a third grouping next to working sets and spaces. The guide has to say which is for what: a working set filters the view, a space
  is a place without a repository, a project is one piece of work across repositories.
- Every session that receives the block spends its tokens.
- The Fleet Operator and the coordinator overlap until 0159 retires the operator.
- These records get a note when the part that changes them is built: 0021 (a schedule that reuses a project's session gets no replacement), 0073 (which children join a project, and what a pause refuses), 0097 (a stopped coordinator is not archived for its age), 0108 (memory of listed repositories, and the id) and 0113 (the new signed routes).
