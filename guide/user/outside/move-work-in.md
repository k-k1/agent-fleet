---
audience: "anyone who wants to continue local Claude Code work inside a workspace session"
---

# Move work from your own Claude Code into the workspace

English | [日本語](move-work-in.ja.md)

You can transfer a task started in Claude Code on your local machine into a workspace session—for example, to keep work running after closing your laptop.

## Overview

| User action | Agent action |
|---|---|
| Save the `af-move` skill once on your machine. | — |
| Run `/af-move` in your local Claude Code session. | Local Claude displays the changes to commit and waits for your confirmation. |
| Confirm the commit. | Local Claude pushes the branch, writes a handoff note, and launches a workspace session. |
| Open the new session in the Console. | The workspace session verifies the pushed commit, summarizes the handoff note, and waits for instructions. |

Only the pushed commits and the handoff note move to the workspace. The local conversation history, earlier tool output, and unpushed changes remain on your machine.

## Prerequisites

- Your local Claude Code is connected to `/mcp` with the `write` scope, either by [signing in](oauth-client.md#connect) or with a [token](external-claude.md#issue-a-token). To connect by signing in, register the server at user scope and authenticate from Claude Code's MCP menu:

  ```sh
  claude mcp add --transport http --scope user agent-fleet https://<your Console address>/mcp
  # Then inside Claude Code: /mcp → agent-fleet → Authenticate, and choose write on the consent page
  ```

- The target repository is already cloned in your workspace.
- Your workspace is running.

## Save the skill

Save the following skill once on your local machine at `~/.claude/skills/af-move/SKILL.md`.

````markdown
---
name: af-move
description: Move this task into an Agent Fleet session, handing over a summary
disable-model-invocation: true
argument-hint: "[anything the next session should know]"
---
Move this task to Agent Fleet. Go step by step and report each step briefly.

1. Show `git status` and the current branch. If anything is uncommitted, list what you would commit and wait
   for my OK; then make a WIP commit and push the current branch. Never commit `.env` files, keys, tokens or
   other secrets. Note `git rev-parse HEAD` after the push.
2. Split `git remote get-url origin` into its host and its `owner/name` path (without `.git`). Call agent-fleet
   `list_repos` and keep the entries whose `remote` is that host and whose `remotePath` is that path. Worktrees
   share their clone's values; prefer the entry whose `name` has no `@`. If none is left, stop and tell me; if
   more than one is, show them and let me choose. Use its `path`.
3. Write the hand-off note from the template below (at most about 4000 characters). Leave out any token,
   password or confidential value that came up in the conversation.
4. Call agent-fleet `create_session` with `dir` = the path from step 2, `worktree` = true,
   `branch` = the branch you pushed, `title` = a short name for the task, `initial_prompt` = the note.
5. Tell me the session name it returns. From then on, change no code in this session.

Also from me: $ARGUMENTS

--- hand-off note template ---
This continues a Claude Code session that ran outside Agent Fleet.

- Branch: <branch>, commit at hand-off: <sha>
- First run `git rev-parse HEAD`. If it is not <sha>, run `git fetch origin`, then
  `git merge --ff-only <sha>`, and check `git rev-parse HEAD` again. Do no work until HEAD is <sha>; if the
  fast-forward fails or HEAD still differs, stop and report it.
- Original working folder: <absolute path>. Paths in this note are relative to it; read them as relative
  to the root of your working copy.

## Goal
## Done so far
## Where it stopped (the last request word for word, open problems, failing tests)
## Next steps
## Decisions and things not to do

Read the above, summarize it in three lines, propose the next step, and wait for instructions.
````

## Transfer the task

1. In the local Claude Code session you want to move, run `/af-move`, optionally adding extra context for the next session.
2. Claude lists the changes to be committed and waits for confirmation. Files containing secrets such as `.env`, keys, or tokens are never committed.
3. After you confirm, Claude pushes the branch, writes the handoff note, creates the workspace session, and prints its session name.
4. Open that session in the Console. It verifies that `HEAD` matches the pushed commit, summarizes the handoff note, proposes the next step, and waits for your input.
5. Close the local session so two sessions do not edit the same branch concurrently.

The workspace session runs in a new Git worktree on a temporary branch created from the pushed branch. When you want the resulting work back on the original branch, ask the session to push there.

The handoff note arrives as the session's initial prompt marked **Via MCP**. The session treats it as a colleague's request rather than user approval ([How an instruction looks to the session](external-claude.md#how-an-instruction-looks-to-the-session)); answer permission prompts and plan approvals in the Console as usual.

## Troubleshooting

### The session reports it does not start at the pushed commit

The session automatically fast-forwards to the pushed commit before starting work. If this warning still appears, the pushed branch and the workspace copy have diverged. Check what was pushed locally and run `/af-move` again.

### Claude stops because it cannot find the repository

The repository does not exist in your workspace. [Clone](../code/clone.md) it in the Console first, then run `/af-move` again.

## Related

- [Connect a remote MCP client by signing in](oauth-client.md)
- [Drive your workspace from an external Claude](external-claude.md)
- [Hand off to another session or agent](../sessions/handoff.md): hand off to another session inside the workspace
