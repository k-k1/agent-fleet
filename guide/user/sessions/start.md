---
audience: "Anyone starting to delegate tasks to coding agents"
source_of_truth: "The Console's Start button on the workspace action bar, and the Start working dialog"
---

# Start a session

English | [日本語](start.ja.md)

From **Start**, you can launch an agent in a space, a repository, or your home folder, or open a shell. A session encapsulates one piece of work handed to an agent: its conversation, working directory, and execution state.

In the Sessions view of the left pane, sessions appear under **Repositories** beneath their working copy; space sessions appear under **Spaces**, standalone sessions appear under **Other sessions**, and shells and SSM sessions appear in the **Terminals** view ([Find your shells and SSM sessions](terminals.md)). You can run as many concurrent sessions as needed, each with its own conversation and working directory.

## Pick a place in Start

Press **"＋ Start"** on the workspace action bar to open the **Start** screen. Three sections are available, with one expanded at a time (reopening the section you used last, or **"Start in a space"** on your first visit). **"Start from a project"** opens your projects instead.

![The Start screen with "Start in a space" open: the "What would you like done?" box, the agent, route and model strip under the box, the "New space" place with an optional name, the folded Details and a "Start · Claude Code · Sonnet" button. "Start in a repository", "Start from a project" and "Other" are below](../../assets/sessions-start-en-light.webp)

| Item | Contents |
|---|---|
| Start in a space | Creates a dedicated folder under `~/spaces` and launches an agent directly ([Start work in a space](spaces.md)). |
| Start in a repository | Search and select a cloned repository to proceed to **Start working** (team repositories appear first). |
| Start from a project | Opens your projects, where you create one or start a session with its instructions ([Give sessions shared instructions with a project](projects.md)). |
| Other | Launch an agent in home, open a shell or SSM session, clone a new repository, or start in a new folder. |

The **"What would you like done?"** input acts as one shared draft across the three sections, keeping your text and attached files as you switch sections. Picking a repository carries them into **Start working**; under **"Other"**, only **"Launch an agent in home"** uses the draft (kept until you close Start).

| Item under Other | Action |
|---|---|
| Launch an agent in home | Starts an agent in home (`~`) for drafts, research, or throwaway tasks using the Start working dialog (file/image attachments supported; no worktree or branch fields). |
| shell | Opens a plain bash shell immediately. |
| SSM — log in to another host | Logs in to an EC2 instance via SSM (shown only when an SSM profile exists; see [Log in to EC2 with SSM](../integrations/aws-ssm.md)). |
| Clone a new repository… | Clones from a connection or URL and proceeds straight to Start working. |
| Start in a new folder… | Creates a new folder under `~/repos`, runs `git init`, and launches there when no remote exists yet. |

- Pressing **"Launch"** on a repository row in the Sessions view opens the same Start working dialog.
- **"Back to Start"** at the bottom left of Start working (or browser Back) returns one step.
- To start a repository-free assistant chat, use the **Assistants** view ([Ask an assistant](../chat/assistant.md)).

> [!TIP]
> You can press **"Start"** even while the workspace is stopped. Press **"Start"** in **Start the workspace and begin** to open the Start screen automatically once the workspace finishes starting.

## Launch from Start working

![The "Start working: webshop" dialog. From the top: the First prompt box, the agent, route and model strip attached under it, the folded Location and Details sections, and a launch button at the bottom that names the agent and model](../../assets/sessions-launch-en-light.webp)

The dialog configures the prompt, execution environment, location, and details from top to bottom:

1. Optionally enter an instruction in **"First prompt (optional)"**. It is sent once automatically as soon as the session is ready (if blank, the session opens without sending a prompt).
2. Confirm the agent, model route, and model in the **run-with strip** beneath the prompt ([Run with](#run-with)).
3. **"Location"** displays where the session will run (a new worktree by default); press **"Change"** only to modify it.
4. While collapsed, **"Details"** summarizes settings such as reasoning effort, start mode, and permissions including defaults (e.g., `"effort default · Normal start · Approvals skipped"`). Press **"Change"** to customize them ([Details](#details)).
5. Press the launch button (for example, **"Start in a worktree with Claude Code · Opus"**, or **"Start with Claude Code · Opus"** when starting directly in the working copy).

Your last used agent in that repository and its last used model are preselected, so most launches only require typing a prompt. **"Details"** stays open across launches once opened; it opens automatically only if a field inside it blocks launch (such as an invalid budget), whereas agent, route, or model issues are reported in the strip.

If no agent can be listed, the dialog explains why in one line: **No model route is available to you. Ask your administrator.** when your organization disallows all routes, or **You have switched off every agent.** with **"Reset my settings"** if you disabled all agents in **⚙ Settings → Agents**.

Inside the First prompt box, you can also:

- Paste, drag and drop, or attach files via **＋**.
- Insert saved text or previous prompts via **"Templates"**.
- Park your draft and attachments in the memo queue via **"Save to memo"** (restore later with **"Start with this"**).

If an attachment fails to upload after creating the session, the initial message is held rather than sent without its files. Click **"Review draft"** in the notification to edit text or replace files and press **"Send to session"**. Held drafts persist in this browser across reloads (or fall back to saving a text copy as a memo).

### Run with

The strip below the first prompt configures the agent, route, and model across two lines:

- **Agent chip (icon and name)**: Opens agent tiles; switching agents updates the model row accordingly.
- **Route chip (`Route: default`)**: Shown for agents supporting multiple model routes to inspect options and explanations.
  - Non-default routes (API keys, Bedrock, or organization-provided routes) appear in an accent color because billing changes (routes saved as defaults in **⚙ Settings → Agents** are also accented to distinguish them from the plain default).
  - Your default route from **⚙ Settings → Agents** is preselected when usable; routes showing `"no credential yet"` become selectable after adding a key or login there.
  - When the organization restricts routes and your saved default route cannot be used now, the list offers no "Default": choose a route for this launch, or, if none can be chosen, change the default in **⚙ Settings → Agents**.
  - Only organization-permitted routes appear ([Amazon Bedrock route](../../ref/bedrock-route.md)).
- **Model row**:
  - **Fixed-list agents** (such as Claude Code): Displays one single-select row where exactly one button is active at a time—aliases (`Fable`, `Opus`, `Sonnet`, `Haiku`; `Fable` is hidden by default until enabled in Settings), a divider, up to 3 recent registered models, and **+N** for the rest. Common `claude-` prefixes are omitted from labels (full IDs appear in tooltips), and selections from **+N** are added to the row.
  - **Live-catalog agents** (such as Codex and OpenCode): Displays a searchable model picker without recent models.
  - **Bedrock model-ID routes**: Replaces the row with a Bedrock model input field.

Candidates narrow left to right (agent → route → model):

- If changing agent or route invalidates the selected model, the model resets to the agent default with a notice (routes requiring route-specific models, such as OpenCode on Bedrock, block launch until one is picked).
- Launches requiring a route choice (no usable default route, route model selection, or Bedrock region/model) remain disabled until chosen, with the route chip explaining why.
- Recent models are stored per agent in your browser (not per repository), so they carry across repositories; routes are not remembered and reset to default each launch.
- On narrow screens, line 1 collapses to one chip (agent + route) and line 2 to one model button.

### Location

By default, each session creates and launches in a new worktree (an isolated working copy). See [Work in parallel with worktrees](worktrees.md) for branch selection and launching inside repository subfolders.

### Details

Agent, route, and model are configured in the [run-with strip](#run-with) above. **"Details"** shows only options supported by the chosen agent:

| Item | Configuration |
|---|---|
| Execution method | Managed (recommended) or Terminal (CLI) ([Choose the execution method](#choose-the-execution-method)). |
| Reasoning effort | Uses the model default if unset. For Codex, **Use setting (…)** follows **Default effort** in **⚙ Settings → Agents** (**Use setting (unspecified)** defers to the agent). Repository launches remember the last successful choice; home and space launches start on Use setting. |
| Start mode | Choosing **Plan** dedicates the first turn to research and planning. |
| Tool permissions | **"Skip approvals (default)"** or **"Ask every time"** (pauses for approval before edits and commands). |
| Session name | Auto-generated from repository name and timestamp if left empty. |
| Budget (USD) | Automatically stops the session at turn end once estimated cost reaches this amount (`0` = no budget). |

## Session types

Start lists connected agents plus `shell` (see [Choose an agent](../agents/choose.md) to connect agents):

| Type | Launches |
|---|---|
| `claude` | Claude Code |
| `codex` | Codex |
| `cursor` | Cursor (requires a Cursor plan) |
| `grok` | [Grok Build](../agents/grok.md) (requires its own sign-in with a Cursor account) |
| `copilot` | GitHub Copilot (reuses your GitHub connection) |
| `kiro` | Kiro |
| `agy` | Antigravity |
| `opencode` | OpenCode |
| `lcpp` | Workspace llama.cpp engine (no login required; shown only when **Use llama.cpp** is on in **⚙ Settings → Agents**) |
| `muse` | Muse Code (shown once installed and signed in) |
| `pi` | [Pi](../agents/pi.md) (shown once an API key is saved or ChatGPT is signed in) |
| `shell` | Plain bash shell |

See [Agents — what each kind can do](../../ref/agents.md) for per-kind capabilities.

## Choose the execution method

For kinds supporting both Managed and Terminal (CLI), pick **"Execution method"** under **"Details"**. Conversation storage and working directory are identical in both modes.

| Execution method | When to use |
|---|---|
| Managed (recommended) | Everyday work in the chat view without a terminal; Codex and OpenCode avoid per-session CLI processes, saving memory. |
| Terminal (CLI) | When you need the CLI's native interactive UI or commands; starts a CLI process per session, consuming extra memory. |

- New sessions default to Managed.
- GitHub Copilot, Cursor, Grok Build, and Kiro run a CLI process for each session in both execution methods.
- `lcpp`, `muse` and `pi` always run Managed.
- Terminal (CLI) sessions keep running in the background after closing the browser.

### Switch later

When the agent is idle, switch modes via **"Switch to managed execution"** or **"Switch to terminal execution"** in the session's ⋯ menu without losing conversation history.

> [!NOTE]
> A `codex` session can switch to Terminal (CLI) only while stopped. For roughly one minute after stopping, both switching and resuming in Terminal (CLI) are refused; wait briefly and retry.

## Rename a session or its branch

Both actions live in the session's ⋯ menu (or right-click menu):

| Menu item | Action |
|---|---|
| **"Rename"** | Updates the display name in the list (saving empty reverts to the automatic name). |
| **"Rename the branch"** | Available only for worktree sessions; renames that worktree's branch without moving the folder or session. |

- Both offer **"Ask AI to suggest"** (generating a name from the conversation) and **"Use this"** (preserving issue keys/numbers on issue-linked sessions).
- Branch prefixes can be swapped via buttons from repository naming rules (`feature/`, `fix/`, `hotfix/`, etc. by default); non-conforming names show a warning only.
- Useful for replacing temporary `temp/…` branch names with descriptive names later.

**"Menu of repository ‹name›"** in the same menu opens the parent repository's menu for quick commits or branch switching.

## Start from your team's defaults

If a tenant administrator configured launch defaults (agent, model, execution method, permissions, and budget), the dialog opens prefilled with those values. **Start** lists team repositories first with a `"Team"` badge; uncloned team repositories can also be picked to clone and start directly (offered only when exactly one of GitHub or Bitbucket is connected; with both or neither connected, use **"Clone a new repository…"**).

- **Personal choices take precedence.** Your last choice in that repository and values in **⚙ Settings → Agents** override team defaults (Settings values matching Agent Fleet's built-in defaults count as unset; save them explicitly with **"Use as my default"** to override team defaults).
- In **"Details"**, **"Use as my default"** saves the current agent, model (per agent), execution method, permissions, and budget as personal defaults (blank model or budget fields fall back to team values).
  - Server-disallowed values (unlisted agents, budgets over `$10000`) disable the button with an explanation. **"Clear my default"** restores team defaults without changing Settings.
- Cached defaults remain saved in your browser from the last Agent Fleet response and continue applying while the workspace is stopped or unreachable.

## Troubleshooting

### "No agents available" appears

No agent is connected. Sign in to an agent under Connections in **⚙ Settings** ([Choose an agent](../agents/choose.md)).

### A codex session will not switch to Terminal (CLI)

If prompted with `"Stop this codex session first, then switch it to terminal execution (about a minute after the stop)."`, stop the session, wait roughly one minute, and retry the switch.

## Related

- [Start work in a space](spaces.md): dedicated folders for repository-free work
- [Give sessions shared instructions with a project](projects.md): one set of instructions for work across repositories
- [Work in parallel with worktrees](worktrees.md): selecting locations and branches
- [Start from an issue or a ticket](from-issues.md): launching sessions from the Issue tracker list
- [Read a session's state](status.md): row indicators and notifications
- [Reply to a session](reply.md): interacting with a running session
