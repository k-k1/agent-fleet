# 0158. Projects: one piece of work across repositories, with a coordinator session

English | [日本語](0158-projects.ja.md)

- Status: **proposed** (2026-12-26). Nothing is built
- Tracking: #7059
- Related: [0036](0036-working-sets.md) (working sets) / [0073](0073-session-spawned-sessions.md) (child sessions) /
  [0108](0108-af-owned-agent-memory.md) (memory per repository) / [0113](0113-member-origin-mark.md) (telling a member's write from a session's) /
  [0142](0142-spaces-start-hub-terminal-view.md) (spaces). The future of the Fleet Operator is #7088

## Context

The owner's work often spans several repositories. Nothing in Agent Fleet belongs to such a piece of work as a whole:

- **Instructions have two scopes a member can write.** Settings > Agent instructions reaches everything the member does; `CLAUDE.md` and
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
| A container for one piece of work | [Claude Code Projects](https://code.claude.com/docs/en/projects), [ChatGPT Projects](https://help.openai.com/en/articles/10169521-projects-in-chatgpt) | Instructions, files and memory per project. Claude Code adds a coordinator that turns requests into threads and sees their reports, not each step |
| One agent per person | [Claude Duet](https://support.claude.com/en/articles/17631495-get-started-with-claude-duet), [Dots](https://openai.com/index/introducing-dots/), [Muse](https://muse.ai/blog/how-we-designed-muse) | One long-lived assistant across everything, which also starts work by itself |

Work across repositories needs the first. The second is a separate question (#7088).

## Decision

1. **Add a project as an object of its own.** It holds a name, instructions, a list of repositories, one coordinator session, and the
   sessions that work for it. It belongs to one member. A repository can be in any number of projects.
2. **The coordinator is an ordinary session**, not a chat thread. The member picks its agent and model as for any session, among the kinds
   that can start child sessions. It starts work with the child-session tools of 0073 and gains no new power: it cannot approve anything for the
   member, and it can only message and read sessions it did not start.
3. **Work happens in sessions in the repositories**, by default each in its own worktree. A session joins a project in two ways: the
   coordinator starts it, or the member starts it from the project. The session's meta records the project's id, which is never derived later from the repository.
   A session belongs to at most one project.
4. **The Agent adds one marked block to the first prompt** of the coordinator and of every session of the project: the project's name, its
   instructions, and its repositories with their paths. The workspace policy and the repository's own instructions win over it. The
   block is added before `noteCreateOrigin` records the prompt, because the origin badge is matched by the prompt's text.
5. **A change to the instructions reaches new sessions only.** The Console says so where they are edited.
6. **The Agent stores projects in a store of its own**, not in ui-prefs, which a tab loaded before a new field exists writes back without it. Instructions are at
   most 16 KiB. Routes that change a project require the member's mark (0113), so a session cannot rewrite what later sessions are
   told through them. As in 0113, the mark guards the route and not the file.
7. **A project has its own view in the Console**: the conversation with the coordinator, and the project's sessions grouped by what they need
   (waiting for the member, working, finished).
8. **Deleting a project deletes no session and no working copy.** Its sessions stay as ordinary ones.
9. **The name is "project" (プロジェクト).** The Console already uses the word for one repository, among others in memory and in "Project settings" on a repository. Those
   labels change to "repository" before projects ship. The names of external products' own projects (Google Cloud, Jira, GitLab) stay.

Not in the first version: memory and files per project, schedules, work the coordinator starts by itself, and pausing a whole project.

## Open questions

1. **Where the coordinator runs.** (a) A folder the Agent manages for the project, outside `~/repos` (which Recreate deletes) and outside
   `~/spaces`; (b) one of the project's repositories. Recommended: (a), because no repository is the natural home of work that spans several.
2. **The limit on children.** A parent may have 1 to 10 children (default 3), and a stopped child can keep its slot. (a) Keep that limit for coordinators; (b) give projects
   their own. Recommended: (a) until it is seen to get in the way.
3. **A launch without a first prompt.** (a) Send no block and say so in the dialog; (b) add it to the first message the member sends.
   Recommended: (a) for the first version.
4. **Long conversations.** The block can be lost when a conversation is compacted, which matters most for the coordinator. To be measured before
   the coordinator is built.

## Order of work

1. The object, its instructions and repositories, and sessions the member starts from it.
2. The coordinator session and the project's view.
3. Then, from use: memory per project, schedules, pausing.

## Alternatives set aside

- **Instructions on a working set**, the first draft of this ADR, and **a coordinator in a space**: see Context.
- **Relying on Claude Code Projects.** Its cloud threads need github.com and do not apply a repository's hooks or permission rules, it directs Claude
  only, and it is not available in the terminal CLI that Agent Fleet runs.
- **Binding the Fleet Operator to a project.** It is a chat thread with a tool set of its own and no Agent Fleet memory, and its future is open (#7088).
- **A repository that holds the shared context.** It works today, but each session has to be told to read it.

## Consequences

- There is a third grouping next to working sets and spaces. The guide has to say which is for what: a working set filters the view, a space
  is a place without a repository, a project is one piece of work across repositories.
- Every session of a project spends the tokens of the block.
- The Fleet Operator and the coordinator overlap until #7088 is decided.
