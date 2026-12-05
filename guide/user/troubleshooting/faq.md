---
audience: "anyone using Agent Fleet with a quick question"
source_of_truth: "the Console itself and the pages linked from each answer"
---

# Read the frequently asked questions

English | [日本語](faq.ja.md)

Initial troubleshooting checks and brief answers to common questions. For specific symptoms, follow the pages listed under [Related](#related).

## What to try first

1. **If items are missing from the left pane**, check that the bar at the top of the left pane (in the **Sessions**, **Assistants**, **Schedules**, and **Files** views) is set to **"All"**. When a working set is active, only items in that set appear.
2. **Reload** the page in your browser.
3. **Verify that the workspace is running.** Most features are unavailable while stopped.
4. **Contact your administrator** if the issue persists; logins, connections, and permissions are managed by administrators.

## Restoring a removed session

Removed sessions can be restored; the method depends on how they were removed.

| Action | Recovery method |
|---|---|
| Archived session | Select **"Restore"** in the archive list. |
| Stopped session | The session remains in the list as stopped; open it to resume. |
| Deleted session (including `shell` and `ssm`) | The session is in the trash; restore it from the cleanup screen. |

See [Clear away finished sessions](../sessions/cleanup.md#what-stays-and-what-goes) for what is retained and deleted.

## Differences between stop, delete, archive, and recreate

| Action | Behavior |
|---|---|
| Stop | Pauses execution; you can resume later. |
| Delete | Removes the session from the list and moves it to the trash. |
| Archive | Hides the session from the list; you can restore it later. |
| Recreate | Starts a new conversation in the same directory; the previous conversation moves to the archive. |

See [Stop and resume a session](../sessions/stop-resume.md#choose-how-to-stop) for details.

## Work preservation when stopping the workspace

Stopping the workspace preserves clones, uncommitted changes, the session list, and connections. Because uncommitted changes exist only inside the workspace, commit and push work you want to keep remotely ([Connect a Git service](../code/connect-git.md#push)).

## Using multiple computers

You can access Agent Fleet from multiple computers and browsers (such as work and home). Logins, connections, and display preferences including font and text size are stored on the server and follow your account.

## Using Agent Fleet on a phone

You can monitor progress and send short replies from a phone; open the left pane from **≡** at the top left. For extended work, a desktop browser is more practical ([Fix the terminal, keys and phone layout](terminal-phone.md)).

## Using Agent Fleet without the terminal

You can use Agent Fleet without opening the terminal. Giving instructions to sessions, answering prompts, reading files, and committing changes all work through Console buttons and input fields.

## Differences between assistant chat and sessions

| Feature | Suited to |
|---|---|
| Assistant chat | Repository-free questions, translation, and drafting or editing text. |
| Session | Development tasks in a repository, such as having an agent read and edit files or run commands. |

See [Ask an assistant](../chat/assistant.md#choose-between-a-chat-and-a-session) for chat usage.

## Where memos are delivered

Memos are never delivered automatically. When you trigger delivery, they are sent to the running session you select ([Collect memos and hand them over](../chat/memos.md)).

## Running multiple tasks in parallel

You can run multiple tasks concurrently. Giving each session its own worktree prevents edits from colliding. A separate worktree is created by default ([Work in parallel with worktrees](../sessions/worktrees.md)).

## opencode does not appear under new session kinds

Both of the following conditions must be met on the `opencode` card under **⚙ Settings → Model credentials**:

- **"Use opencode"** is enabled (when off, `opencode` is hidden even if keys are configured).
- The option chosen under **"opencode.ai billing"** has its required credentials configured.

| Billing choice | Requirements |
|---|---|
| **"Free models only"** | No additional credentials are required. |
| **"Go (subscription)"** | An `opencode.ai` API key is required. |
| **"Zen (metered)"** | An `opencode.ai` account login or API key is required. |
| **"None (my own keys)"** | Your own provider API key or a deployment-provided engine is required. |

See [Connect OpenCode](../agents/opencode.md#configure-opencodeai-billing) for details.

## Models to exclude and billing

This setting does not prevent billing; it prevents accidental selection. Excluded models disappear from the launch dialog, settings, and assistant lists, and launches specifying them by name are refused, but direct CLI commands inside a terminal (such as `/model`) are not blocked ([Choose an agent](../agents/choose.md#exclude-models)).

## Recipient access after stopping a share

Stopping a share revokes future access only; anything the recipient already viewed or saved cannot be recalled. Always confirm a conversation contains no secrets before sharing, as nothing detects them automatically ([Share a conversation](../team/share.md)).

## Builds fail or freeze due to out-of-memory errors

The host is shared and memory is capped.

- Increase the Node heap only for commands that require it (for example, `NODE_OPTIONS=--max-old-space-size=2048`).
- Limit test runner parallelism.
- Do not leave file watchers or dev servers running when idle.
- Run `./gradlew --stop` after Gradle builds.
- Run heavy builds one at a time.

Check memory limits and current usage in [See your machine and its usage](../workspace/machine.md).

## Why `sudo` and `git-delta` are not preinstalled

They are omitted from the workspace image intentionally. Install tools you need inside your home directory; packages installed with tools such as `pip install --user` persist across workspace restarts.

## Related

- [Fix a workspace that will not start or has stopped](workspace.md)
- [Find a missing session or one that will not resume](sessions.md)
- [Fix an agent's login or a missing model](agents.md)
- [Fix a failed clone or Git authentication](git.md)
- [Fix a preview or browser pane that does not show](preview.md)
- [Fix MCP, cloud and Jira integrations](integrations.md)
- [Fix the terminal, keys and phone layout](terminal-phone.md)
- [Report a bug or request a feature](report.md)
