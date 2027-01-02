# 0158. Projects: one piece of work across repositories, with a coordinator session

English | [日本語](0158-projects.ja.md)

- Status: **accepted** (2026-12-26). Decided with the owner; the two open questions were measured and settled on 2026-12-31 ("Measured before the coordinator"). Step 1 is implemented (`internal/projectx`, `internal/sessionx/session_project*.go`, `console/src/features/projects`). Of step 2 the coordinator and the project's view are implemented (`internal/sessionx/session_coordinator.go`, `console/src/features/projects`). Pausing: the stop, the refusal of starts and what arrives for a paused session are implemented (`internal/projectx/pause.go`, `internal/sessionx/session_project_pause.go`, `session_project_arrivals.go`), and so are schedules that reuse a session (`session_project_schedule.go`) and the Console (`ProjectPause.tsx`, `HeldBand.tsx`). Step 2 is thereby implemented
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
2. **The coordinator is an ordinary session**, not a chat thread. The member picks its agent and model among the kinds that can start child sessions,
   and it needs session steering (`sessionFleetSpawn`, off by default) to be on. It gains no new power: it steers its own children as in 0073, sees the status of
   any session, and peeks at or messages sessions it did not start only while messages between sessions are on. It approves nothing for the member.
   *Note (2026-12-31, decided with the owner):* only kinds shown to get the block back after a compaction can coordinate; see "Measured before the coordinator".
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
   | Resume, or later input from anywhere | Keeps the project; no second block. *Note (2026-12-31):* a compaction of the current coordinator's conversation is the exception, also when it happens during a later input; see "Measured before the coordinator" |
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
    > **Note (2027-01-01, #7630).** The pane also opens from the left pane: a **Projects** section at
    > the top of the Sessions view lists every project with its coordinator's state, and each
    > project's heading in the Active view has a button. The coordinator is no longer listed under
    > "Other". Working sessions stay under their working copy and name their project, because that
    > view says which worktree is in use. A stopped workspace shows neither: the project list is the
    > Agent's, and the mirrored session list has no `projectId`.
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
      *Note (2026-12-31):* each session notes the projects it is paused with when it is made, and a fork, a recreate and a move carry the note, so a child is reached after its parent is deleted. A child outside the project made before this version is found through its parent only. The member's resume is leave for that one start; the session is then left running, and any other start of it is refused. While the store of the projects cannot be read, no session of a project is started.
    - While it is paused, new launches into the project are refused, by the member too. The member can resume an existing session by hand. It then takes the member's input only, and cannot start, resume or message other sessions.
    - The Agent checks the pause wherever a session is started, given input or handed something stored:

      | Arrives | While paused |
      |---|---|
      | Message from another session | Refused, and the sender is told. One already held stays held, and expires as usual |
      | An instruction, an answer to a question or plan, a start or a resume by the Assistant (0159), a member-made assistant or `/mcp`, also one the member approved | Refused, with the pause as the reason |
      | The member's own reply in a chat thread of the session, or with an answer button of the Assistant's main conversation (0159 decision 2) | Taken like input in the Console when the member has resumed the session. It does not resume one |
      | Watch | Waits without starting the session, and expires as usual |
      | Booked resume after a usage limit, or a schedule that reuses the session | Not run, and its history says the project was paused. The Agent decides, because it holds the project: every request of such a run (halt, start, input, stopping after the run) names the session it was meant for and that session's project, and the Agent checks the pause as it carries the request out, also when the session is archived or deleted. Such a schedule gets no replacement session: while the target is missing it does not run, and its history says so until the member points it elsewhere. A stop after the run belongs to that run's turn and does not touch a later one. So a pause set a moment earlier still holds. The Control Plane keeps no copy, and a run may start a stopped workspace only to be refused |

      *Note (2027-01-01), schedules:* the Agent finds the project itself, so a run names only the session and the instant it began, which the Agent gave it (0021, note of the same day). A pause that came and went since then refuses the rest of the run too. For a deleted session the Agent keeps which projects it counted under, for the last 2,000 of them; one deleted before this version is not known, and its schedule replaces it as before.
    - Lifting the pause starts no turn, not even in a session the member resumed during it. For each session with something held, the Console offers to take it up; only that press, after the lift, starts or feeds the session. It goes through a signed route bound to that session, running or stopped. Until then its messages and watches stay held.
      *Note (2027-01-01):* held is what waited when the pause was lifted. A message that is sent afterwards waits behind the held ones, so the order is kept; a watch event that is seen afterwards starts the session as usual unless an older one is held, and a newer state of a held event stays held with it. Deleting the project counts as lifting its pause: what waited stays held and can still be taken up. What the Agent would say of its own during a pause (the resume of a turn that was cut off, the notices about background work, resting children and a shared copy) is dropped, not held.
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

## Open questions

*Note (2026-12-31):* both are answered in the next section.

**Long conversations.** The block can be lost when a conversation is compacted, which matters most for the coordinator. It is measured before
the coordinator is built, and how to present the instructions again is decided then.

**What waking the coordinator costs.** Each child's answer wakes it, and it reads its whole conversation again. This is the cost 0159 decision 9 ends for the operator, whose reports were at least delivered together. It is measured in the same step, and whether answers that arrive close together become one
turn is decided before the coordinator is offered.

## Measured before the coordinator

Measured on 2026-12-31 with Claude Code 2.1.358 (Sonnet and Opus) and codex-cli 0.180.0 (gpt-6.1-terra, through its app-server as in a Managed session). The owner settled both points the same day. Each condition
ran one to three times, so the numbers show what can happen, not how often.

### Long conversations

The block held 139 short instructions, each with a value of its own (14 KB, near the 16 KiB limit). Reports of up to 15 KB followed, as children send them, and then a compaction asked for by the test. The agent was then told to write
down every instruction it still had. The score counts the values it reproduced, not whether the sentence or its number was right.

| Condition | Values reproduced, of 139 |
|---|---|
| Claude Opus, 3 reports, and again after 3 more and a second compaction | 139, 139 |
| Claude Sonnet, 2 reports (two runs) | 139, 139 |
| Claude Sonnet, 3 reports, and again after 3 more and a second compaction | 2, 2 |
| Claude Sonnet, 12 reports | 0 |
| Codex, 3 reports, and again after 3 more and a second compaction | 139, 139 |
| Codex, 12 reports | 139 |
| Codex, 20 reports | 0, and none of the repositories' paths |

So the block can be lost with both. With 8 short instructions Claude reproduced all of them, and Codex left one out.

Ways to present the block again:

| Way | Result |
|---|---|
| A tool that returns the block, with a description that says to call it after a compaction | Codex, 20 reports: did not call it, and wrote the next task with none of the 11 values that applied. Claude, 12 reports: called it once; its control had the 11 values without the tool, so this run confirmed the call but did not establish whether it restored lost values |
| Claude's `SessionStart` hook with source `compact`, the block in one piece (two runs) | 17 of 139 in both. The [hooks reference](https://code.claude.com/docs/en/hooks) gives 10,000 characters as the limit, past which Claude gets a preview and a file path |
| The same hook, the block split into parts of at most 9,000 characters, 12 reports | 139 of 139 |
| Codex, `thread/inject_items` once after the compaction, 20 reports, with the role `user` | 139 of 139. The next task used 9 of the 11 values, against none in the controls |
| Codex, the same with the role `user` at each of two automatic compactions in one turn: at its start, before the user message item, and again during its tool calls | 139 of 139. The task written in that turn used 11 of the 11 values, against none without the injection |
| A `SessionStart` hook given to Codex's app-server with `-c` | Did not run |

An injection with the role `developer` worked as well and is not used: it would rank the block above the member's own messages, against decision 5.

**Decided: the Agent presents the block again by itself, right after each compaction of the current coordinator's conversation.**

- It is the block the coordinator was started with, so decision 7 holds: changed instructions still reach only new sessions. The first task is not sent again.
- It has the standing it had in the first prompt (decision 5): context that overrides none of the other instructions and approves nothing. For Codex that is the role `user`. A hook's text reaches Claude as a system reminder, so
  the block keeps the sentence that says this.
- Working sessions, a fork of the coordinator and a former coordinator do not get it.
- The agent is not relied on to notice the loss.

A kind can be chosen as the coordinator only when this has been shown for it in a real session. The candidates are Claude and Codex as a Managed session. The tests above drove the CLIs directly. Still to be shown in Agent Fleet
itself, before each is offered (#7059): the delivery through the Agent, for Claude at an automatic compaction and at a second one, and for Codex at an automatic compaction in the middle of a turn. Codex in a terminal and every other kind are not candidates until they are measured.

*Note, 2026-12-31:* shown for both candidates in Agent Fleet itself, in the cases named above (the result is on #7059). The Console offers these two.

Set aside: the tool alone, for the result above; and a button in the Console, because the coordinator works while the member is away.

### What waking the coordinator costs

Three short answers reached a conversation of 139,000 tokens (Claude Sonnet, one comparison, at list price, with the prompt cache warm):

| | Cost |
|---|---|
| Three answers, three turns | $0.057 |
| The same answers in one turn | $0.021 |

A wake after the cache has expired was not observed. Writing 139,000 tokens to the cache again at $4 per million, the rate that fits the costs the CLI reported, comes to about $0.56.

**Decided: answers are not put together.** They arrive as messages between sessions do today. Joining the three saved $0.036, about $0.02 for each turn avoided. The expensive wake is the one after a long gap, which joining does not
avoid, and holding answers back could cause it.

## Order of work

1. The object with its instructions and repositories, a list of projects in the Console with an entry to edit one and start sessions from it, delivery of the block, attachments included, and memory across the listed repositories. It is useful
   without a coordinator.
2. The measurements of the open questions, then the coordinator, the project's view and pausing.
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

## Note 2027-01-01 (#7625): the coordinator does not implement

Decided by the owner. It adds to decisions 3, 5 and 6; nothing above is rewritten.

- **The role is fixed text** in the coordinator's block, in English, the same for every project and not editable (`projectx.WithRole`): it changes no repository file, commits and pushes nothing, hands the work to one child session for each repository, in a new worktree, which looks after the work there, settles what crosses repositories itself, merges only what the member allowed, and says so when it has no child slot instead of doing the work. Working sessions do not get it. The block is presented again after a compaction as before, role included; a coordinator started earlier gets the role then.
- **A coordinator starts without a first task**, replacing decision 6's "the coordinator always starts with a task". The Agent sends its own line, which asks it to confirm and wait. That line is outside the block, so that a compaction does not tell a working coordinator to stop and wait. A task sent by a Console from before this is kept.
- **The Agent enforces two limits on the current coordinator only**, read from the role at each call:
  - `create_session` starts a child only in a new worktree of a listed repository, or in the working copy of a child the coordinator started (0073 decision 7). An SVN working copy of the list is used in place, under the ordinary rule for one in use.
  - Claude's file-editing tools are refused inside any repository's working copy, links followed, by a `PreToolUse` hook given only to a session launched as a coordinator. Its own folder, `~/.af-work`, temporary folders and Claude's config directory stay writable; the nearest working copy decides, so a clone under one of them is refused too. The hook refuses only when it is sure, and an Agent that lacks it cannot turn it into a refusal.
- **Codex gets the text alone.** Measured with codex-cli 0.180.0 in a Workspace container: every filesystem-restricted sandbox policy needs bubblewrap, which cannot start there (`bwrap: Failed to make / slave: Permission denied`), and the legacy landlock backend is refused, so no command runs at all. Codex hooks were not measured.

A shell command still writes anywhere. The limits prevent a slip and are no boundary ("What this does not protect").

## Note 2027-01-01: a coordinator archives the children that finished ([0073](0073-session-spawned-sessions.md), #7101)

With no child slot left, the coordinator first archives the children that finished, and only then tells the member and waits. The fixed role text says so.

## Note 2027-01-02: the coordinator gives each repository one session, which runs its workers ([0073](0073-session-spawned-sessions.md), #7626)

A child the coordinator starts into the project is a repository session. Its block carries a short fixed role: it may start workers, follows and archives them, and reports to the coordinator. The coordinator's role text says to start one session per repository and no workers of its own. Workers that run in a listed repository join the project and get the block. Only the coordinator's role is presented again after a compaction.

## Note 2027-01-02 (later): the repository session's text after a compaction (#7626)

It is given again on the coordinator's path: claude's `SessionStart` hook in Terminal (CLI) (without the edit guard) and the injection into a Managed Codex thread. A repository session of any other kind or execution method does not get it back; its tool descriptions and refusals still say what it may do. One recreated or started without a task never had the text and gets none. The Console labels a repository session and, under its name, its workers.

## Note 2027-01-02: the member can let repository sessions merge (#7629)

Decided by the owner. A message from another session never stands in for the member's approval, so a repository session could not finish its work by merging. A project has a switch, off by default, changed only by the member's signed create and update routes; a write that does not carry it keeps the stored value.

- **What is given.** The block of a repository session states it as the member's own permission, with its limits: pull requests of its repository that it or its workers made, review without an open finding, CI green, `--match-head-commit`; no release, no deployment, no going around branch protection, no pull request of others. The block's "approves nothing" is changed with it. Workers and the coordinator get no such text.
- **The current value.** The session asks `list_child_sessions` for `mayMerge` right before each merge; off, paused, unreadable or missing is no. After a compaction the text is given with the value of that moment. A session that started while the switch was off has no such text until then; only claude in Terminal (CLI) and Managed codex are given the text again, so any other such session never gets it.
- **Policy.** `workspace-notes.md` names this one case; the rule about messages from other sessions is otherwise whole.
- **No boundary.** A session with a shell can merge with the member's credentials anyway. The switch says what it may do, it does not enforce it.

## Note 2027-01-02: a reset keeps the session, and the chat marks it (#7632)

The owner decided that a coordinator's conversation can be reset while it stays the same session. This note covers the first step, `/clear` typed in Claude Code; the button, Codex and the handover note follow.

- **A ledger of conversations** per Claude session slot (`claude-conversations`): the conversations left, each with the time and its length then, and the current id. It is written from claude's hooks, once per change of id. The ids moved off are kept, and a hook of one is ignored altogether, except a resume; so is any hook whose process started before the last change. The ledger is the one commit point: the sid ledger follows it and is read only for a slot it says nothing about. Only plain files of this session, really under claude's projects directory, are read or removed; another session's id is never recorded; a change that cannot be written is handed to the Agent, which keeps it in memory, goes by it and tries again at every later hook, poll, stop and launch, while the mirror and the session say it is not saved. Only when it still cannot be written at the stop and the Agent's memory is gone may the next start take the conversation from before it, and the mirror then says so (best effort: the note is a file too). A left log that is gone keeps its place in the numbering. A fresh start moves the slot to a new id in the ledger and moves no log; only the Agent's backup is set aside, and tried again before the next backup when that fails.
- **The ledger decides over the log on disk.** A current conversation with no log is started with `--session-id` under its id; `--resume` of the one left is not the fallback (the one exception is a change lost as above).
- **One numbering.** The mirror's lines are the left conversations, each closed by a divider line, then the current one. A cursor held across a reset goes on into the divider. Export and search read the same; usage merges all logs by time and counts a line once. Fork, move, titles, the file list and the task list stay with the current conversation.
- **The block is given again** to whoever has one after a compaction; a coordinator's is composed from the project as it is now and kept. Measured with Claude Code 2.1.358: `/clear` announces `SessionStart` with `source=clear` and a new id, context from that hook reaches the model and survives `--resume`, and the new log exists at once. Until the new log holds the block and before the first finished turn, a launch gives it again.
- Deleting the session takes the left logs too; the trash keeps them. The Agent's log backup still holds the current conversation only, so a left log claude deletes by its own retention is gone and the divider says so.

## Note 2027-01-02: "Reset conversation" in the project's pane (#7632)

Claude Code and Codex Managed; the handover note is the next note.

- **One path.** `POST /projects/reset-conversation`, signed as the member's (no session, message, queue or `/mcp` call can make it), types `/clear` into the coordinator's input box. It changes no id itself: claude's hook records the switch as for one typed by hand, with the same ownership check.
- **The Agent answers** done, refused with a reason, not confirmed, or not available for this kind; `check` asks without changing anything, before the member is asked. It refuses while stopped, during a turn, with a question, plan or permission open, with anything in the input box, and for a process launched before the block was given after `/clear`. A paused project does not refuse it.
- **Typed once.** The terminal lock is held until the hook reports the new id, so no other send goes to the conversation being left. Without a report in time the answer is "not confirmed"; the command is not typed again until that report, or the session's next launch. The note of it is written before the keys, so a restart of the Agent does not repeat it. A conversation nothing was said in is answered "done" without typing. A confirmation names the conversation the member was asked about and resets no other. The member's raw keys wait while the command sits in the box, and Enter is pressed only into a box read back as the command alone. Past the time limit other sends go on: the command is ahead of them in the terminal, so they reach the new conversation if it takes, and the one still in use if it does not.
- **Codex Managed** is reset behind the same route and answers. Input waits on the session's lifecycle gate while the Agent starts a new thread, injects the project block (composed from what the project says now) and only then records the switch; any failure leaves the old thread as the conversation. The switch is the Agent's own write, so it is never "not confirmed". The old rollouts stay and a ledger (`codex-conversations`) names them for the mirror, export, search and usage; queued input goes to the new thread.

## Note 2027-01-02: a project's notifications are a group of their own (#7683)

The Agent stamps origin `project`, with the project's name, on the notifications of a coordinator and of every session below one (at any depth). A session the member started in a project, and what it starts, stays an ordinary one. By default the coordinator sends to the phone like an ordinary session; below it only what needs an answer is sent, since the coordinator collects the finished turns. A member can turn those on. Each project switch follows the saved own or own-child switch by itself until the member flips it, so one turned off stays off.

## Note 2027-01-02: a handover note before the reset (#7632)

- **One turn of the conversation writes it.** Only when the member chooses it in the dialog, a fixed request goes to the coordinator as the member's input. No new tool, the same for Claude and Codex. It is sent only while the conversation the member looked at waits for input, with no other input able to come between that look and the send. The request carries an id; the note is what is wrapped in a tag with that id in the last answer of that request's own turn, once the turn is over. An answer to another input, a tool's output, a subagent's words and a fragment are not taken. It asks for work in progress, decisions and what is waited for, to name no secret and to change nothing. When no note comes or the note cannot be read the dialog says so and offers the reset without one, which does not depend on the note store.
- **What the member sends is what is given.** The Agent keeps one draft a session and shows it again when the dialog is reopened, saying it is out of date when something was said after it, in a dialog left open too. An edit belongs to that conversation and that note, is dropped when either changes, and both are checked again right before sending. The text (6000 UTF-16 units at most) is kept under the id of the conversation left, right before the Enter of `/clear` (for Codex, before the new thread is made), so a command never sent leaves nothing; the screen and the conversation are checked once more after that write, which is taken back if they changed. A reset without a note writes only when there is a note to take back, and an unreadable store is moved aside, not deleted.
- **It goes to one conversation only**, after the project block, framed as information written by the previous conversation, neither instructions nor approval. `<`, `[agent-fleet` and the block's own label are broken in the note, so it can neither close the frame nor imitate an envelope. Only the project's present setting gives a permission to merge. The id of the first conversation given it is recorded and no other gets it; when it cannot be recorded it is not given and is tried again at the next launch. Claude gets it from the `SessionStart` hook of the conversation switched to, again at each launch while that log lacks the block. A process launched without the hook for the note's part is not reset with a note (without one it is). Codex gets it injected into the new thread, and a thread that replaces one lost before any turn began gets it instead (the start of a turn is recorded apart from the log). It is not given again after a compaction. No turn starts.
- **It reads under the divider.** The last 20 are kept, and go with the session.

## Note 2027-01-02: the Console shows notifications by group (#7683)

The notification center filters by All, Sessions, Projects and Assistant, each with its own unread count and "mark all as read" (by the shown rows' ids). The list carries each group's 50 newest rows and up to 50 unread ones; a project's row carries its name. Settings > Notifications has a second table for projects: an unset cell reads as the ordinary one, and a finished turn below a coordinator starts off, as on the phone. The Assistant needs no table of its own, its notifications being one kind.
