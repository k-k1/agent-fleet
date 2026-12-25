# 0158. A working set can carry instructions for the sessions launched from it

English | [日本語](0158-working-set-instructions.ja.md)

- Status: **proposed** (2026-12-25). Nothing is built
- Tracking: #7059
- Related: [0036](0036-working-sets.md) (working sets as a display filter) / [0042](0042-user-instructions.md) (the member's own instructions) /
  [0073](0073-session-spawned-sessions.md) (child sessions) / [0108](0108-af-owned-agent-memory.md) (memory per repository) /
  [0113](0113-member-origin-mark.md) (telling a member's write from a session's) / [0142](0142-spaces-start-hub-terminal-view.md) (spaces)

## Context

The owner's work often spans several repositories. On 2026-12-25 the owner asked whether Agent Fleet should have something like
[Projects in Claude Code](https://code.claude.com/docs/en/claude-projects): one conversation that directs several sessions, which share
instructions, memory and files.

Most of the parts exist: the Fleet Operator directs sessions, sessions start children in their own worktrees, and the overview, the lanes
and the graph show them. What is missing is anything that belongs to a group of repositories:

1. **Instructions have two scopes a member can write.** Settings > Agent instructions reaches everything the member does; `CLAUDE.md` and
   `AGENTS.md` reach one repository. "The API lives in repository A, its client in B, change A first" fits neither.
2. **A working set already names the group**, but only the Console reads it. A session does not know that it was launched from one.
3. **Memory is kept per repository**, with one more scope for the whole member.

So the member repeats the cross-repository context in every first prompt.

Three facts in the code limit the design:

- **The definitions of working sets are one key of ui-prefs.** The Console rebuilds each set from the fields it knows
  (`normalizeWorkingSets`, `console/src/lib/workingSets.ts`) and saves the whole object. A tab loaded before a new field exists would
  delete that field from every set the next time it edits one.
- **A session can write ui-prefs.** The route accepts the `AGENT_TOKEN` that every session's shell holds (`handlePutUIPrefs`,
  `workspace/agent/ui_prefs.go`).
- **The origin badge of a first prompt is matched by its text** (`noteCreateOrigin`, `workspace/agent/internal/sessionx/session_handlers.go`).
  Whatever is added to the prompt has to be added before that record is made.

## Decision

1. **Extend the working set; add no new kind of object and no new name.** The text is called the working set's instructions. A set without
   instructions behaves as today, and a set stays a display filter in every other respect.
2. **The text is stored by the Agent, apart from ui-prefs**, keyed by the set's id, at most 4096 bytes per set. An old tab cannot drop it. The
   route that writes it requires the member's mark (0113). As in 0113, the mark guards the route and not the file: a process with the
   session's rights can still edit files in the home directory. A set's text is removed only when the member deletes the set or clears the text, never because an id is
   missing from ui-prefs.
3. **The launch names the set; membership does not decide it later.** The create request carries the set's id, the Agent reads the text, and
   the session's meta records the id. Changing or deleting the set does not touch a running session.
4. **The launch dialog shows the set and lets the member change it or choose none.** The preselected value is:
   - the set selected in the left pane, when the launch target belongs to it;
   - otherwise the only set *with instructions* that contains the target;
   - otherwise none. **A target in several sets is never resolved by a guess.**

   A quick launch without a dialog follows the same rule.
5. **The Agent adds one marked block to the first prompt**, for every agent kind that takes one. It holds the set's name, the instructions,
   and the set's repositories with their paths. It says that the working copies of the other repositories are for reading, and that changes
   there belong in a session of that repository. The workspace policy and the repository's own instructions win over it.
6. **Inheritance.** A child session gets its parent's recorded set and the block, wherever it starts; a parent cannot name another set.
   Fork keeps the id and adds no second block, because the conversation already holds it. A session that starts a new conversation (recreate, handoff) keeps
   the id, and its next first prompt carries the block again.
7. **Only launches by the member and by sessions are covered at first.** Schedules, message queues, chat threads and `/mcp` send no set. Each of
   them has its own rule for whose words a first prompt holds.

## Open questions

1. **A launch without a first prompt.** (a) Send nothing, and say so in the dialog; (b) add the block to the first message the member
   sends; (c) deliver the block through the instructions of the session's own `af` MCP server, which would also survive compaction.
   Recommended: (a) for the first version. (c) has to be measured for each agent kind first.
2. **Long conversations.** A block in the first prompt can be lost when the conversation is compacted. Whether this matters in practice is to
   be observed before anything is added.

## Alternatives set aside

- **A new "project" object that owns repositories, conversations, memory and files.** It would be a second grouping next to working
  sets and spaces, and three of its four parts have not been shown to be needed.
- **Relying on Claude Code's Projects.** It directs Claude sessions only, and is not available in the terminal CLI that Agent Fleet runs.
- **A field on the working set in ui-prefs.** Old tabs delete it and sessions can write it (see Context).
- **A repository that holds the shared context.** It works today and needs nothing from Agent Fleet, but each session has to be told
  to read it.
- **Writing the text into each repository's `CLAUDE.md`.** It would be committed for the whole team, and copied once per repository.
- **Writing the text into each agent's user-level instruction file.** That file is shared by all sessions of the member, so sessions of
  different sets would receive each other's text.
- **Deriving the set from membership whenever it is needed.** A repository can be in several sets, and a later edit would change what a
  running session is recorded as having been told.

## Consequences

- The statement in 0036 that the server is not involved no longer holds for instructions. The definitions stay in ui-prefs.
- Every session launched with a set spends the tokens of the block, children included.
- The next steps, a Fleet Operator conversation that knows its set and a memory scope per set, are not decided here. They are worth
  an ADR only if members use the instructions.
