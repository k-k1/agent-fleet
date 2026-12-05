---
audience: "users who want to store and review memo auto-run settings in a repository like code"
source_of_truth: "the \"Repository settings file\" section of a category's \"Auto-run settings\" in the Memo queue view, and .agent-fleet/autorun.yaml on the repository's default branch"
---

# Keep auto-run settings in the repository

English | [日本語](memo-auto-run-repo-file.ja.md)

Store a memo category's [auto-run](memo-auto-run.md) settings in `.agent-fleet/autorun.yaml` inside the repository. The file goes through your regular code review and version history, and nothing takes effect until you review the diff against your current settings and approve it in the Console.

## Overview

| User action | Agent Fleet action |
|---|---|
| Commit `.agent-fleet/autorun.yaml` to the repository's default branch with entries keyed by category name. | Takes no action yet. The file is read only when you check it or when deployment-level periodic re-reading is enabled. |
| Open the category's "**Auto-run settings**" and click "**Check the file**". | Your workspace reads the file from the remote default branch and lists every differing setting, with all rows checked by default. |
| Uncheck any setting you do not want to apply and approve the rest. | Saves the file's values for checked settings to your category and records the approved commit. |

- Settings remain per member. Each member with a matching category name in that repository approves changes for themselves; one member's approval never modifies another's settings.
- The file is read only from the remote default branch, never from a local working directory or working branch, so local edits are not picked up automatically.
- This is a guardrail rather than complete isolation: workspace sessions share your Git credentials. Only changes whose file path, branch, commit, and full diff you review and approve on the card take effect. Because the card does not display the remote name, verify the repository's `origin` in your workspace if unsure.
- Certain settings are never read from the file ([What the file cannot set](#what-the-file-cannot-set)), including enabling auto-run itself.

## Prerequisites

- The category must belong to a repository. Categories without a repository do not display "**Repository settings file**".
- Your workspace must be running during both checking and approval, as the file is read there each time.
- If the deployment disables this feature, "**Repository settings file**" is hidden ([deployment variables](../../ref/settings.md#deployment-variables)).
- To approve changes, a tenant administrator must have enabled memo auto-run ([Allow memo auto-run](../../admin/defaults/memo-auto-run.md)). Until then, you can inspect diffs but cannot approve them.

## Write the file

To start from an existing category, click "**Export as YAML**" inside "**Auto-run settings**", then "**Copy**" or "**Download**". The export contains only that single category.

- If the repository has no settings file yet, commit the export as `.agent-fleet/autorun.yaml` through your standard review flow.
- If the file already exists, copy only that category's entry under `categories`. Overwriting the entire file with a single-category export deletes other categories' entries.

Example file:

```yaml
version: 1
categories:
  issue-rounds:
    agent_kind: claude
    model: opus
    effort: high
    spend_cap_usd: 30
    max_active: 2
    batch: 1
    open_cron: ""
    open_after: 3
    max_fires_per_day: 20
    max_task_hours: 12
    continuation_max: 4
    instruction_file: docs/runbooks/issue-rounds.md
```

- `version: 1` is required. Other versions are rejected as errors rather than guessed.
- Each key under `categories` must match the category name shown in the Memo queue. Renaming a category in the Console causes it to match another entry or none.
- Keys omitted from the file are not compared and keep your existing values. One exception: switching from a time window to a threshold clears `open_minutes` and `tz` automatically ([When it runs](#when-it-runs)).
- Unknown keys produce an error instead of being ignored silently, preventing typos from going unnoticed.
- Maximum file size is 64 KiB.

### Keys

| Key | Setting in Auto-run settings |
|---|---|
| `agent_kind`, `model`, `effort` | Agent, Model, and Effort. |
| `route` | Model route used by the agent session. Has no Console field and can be set only via the file; must be valid for the selected agent. |
| `spend_cap_usd` | Spend limit (USD); `0` means unlimited. |
| `max_active` | Sessions at the same time. |
| `batch` | Memos per session. |
| `open_cron`, `open_minutes`, `tz` | "**When it runs**" time window settings: start cron expression, length in minutes, and time zone. |
| `open_after` | "**When it runs**" threshold: number of waiting memos before starting. |
| `max_fires_per_day` | Runs per day. |
| `max_task_hours` | Overdue after (hours). |
| `worktree` | Run each time in a new worktree. Only `true` can be specified in the file. |
| `tidy` | Tidy waiting memos before a run. Only `false` can be specified in the file. |
| `continuation_max` | Follow-ups a run may add without approval. |
| `instruction` | Standing instruction written inline in the file. |
| `instruction_file` | Path to another file in the repository containing the instruction ([Keep the instruction in its own file](#keep-the-instruction-in-its-own-file)). |

Values must fall within the same ranges as in the Console ([the fields](memo-auto-run.md#the-fields)) and form a valid combination that the Console would accept. Invalid values or combinations appear as line errors. Quote strings that YAML might otherwise parse as another type (for example, `model: "1.5"`).

### When it runs

A time window and a waiting-memo threshold cannot both be active. Because the file overlays each member's existing configuration, explicitly turn off the unused trigger:

- Threshold mode: set `open_after` together with `open_cron: ""` (as shown in the example). Omitting `open_cron: ""` causes an error for members who previously used a time window.
- Time window mode: set `open_cron`, `open_minutes`, and `tz` together with `open_after: 0`.

Switching from a window to a threshold clears `open_minutes` and `tz` automatically. Setting non-zero `open_minutes` or non-empty `tz` without a window produces an error.

The file cannot clear both a window and a threshold on a category that currently has one (which would start a run whenever a memo is ready and a slot is free); that change is Console-only. Categories that already have neither can stay that way.

### Keep the instruction in its own file

`instruction_file` points to a single file in the repository whose content becomes the instruction, allowing long runbooks to be reviewed as plain Markdown. Leading and trailing whitespace and blank lines are trimmed, matching the Console input field.

- Specify a plain path relative to the repository root using `/` separators (no `..`, leading `./`, or trailing `/`).
- Read from the same commit as `autorun.yaml`, never from another branch.
- Must be a regular UTF-8 text file (not a symlink, directory, or submodule) with no NUL bytes and at most 16 KiB (matching the instruction field limit).
- Specify either `instruction` or `instruction_file`, never both.

### What the file cannot set

These settings remain Console-only regardless of file contents. Setting them produces a warning under **Never applied from the file:** while the rest of the category entry still applies.

| In the file | Reason it is Console-only |
|---|---|
| `enabled` | Turns auto-run on or off. |
| `accept_own_sessions` | "**Accept notes from sessions I started without approval**" bypasses approval. |
| `tidy_destinations` | Lists destination queues a tidy may move memos into while keeping them ready to run. |
| `worktree: false` | Runs in the base working directory instead of a worktree. |
| `tidy: true` | Enables automatic memo tidying before runs. |
| Clearing both window and threshold on a category that currently has one | Would allow the category to start a run whenever a memo is ready and a slot is free. |

### Never put a secret in the file

Store only names and configuration values in the file, never secrets. Known credential patterns (AWS access keys, GitHub or GitLab tokens, Slack/Anthropic/OpenAI/Google API keys, private key blocks, JWTs, passwords in URLs, or quoted values after `password:`, `api_key:`, and similar keys) are rejected in both `autorun.yaml` and `instruction_file`.

This check is a heuristic net rather than a complete scanner; it misses unfamiliar formats and skips Console-only keys. Files that pass validation may still contain secrets and persist in Git history once committed. Review both exports and files before committing.

## Approve the difference

1. In the "**Memo queue**" view, open the category's "**Auto-run settings**".
2. Under "**Repository settings file**", click "**Check the file**". The card shows the branch and commit read, along with your previously approved commit.
3. Under "**Repository settings differ**", each row shows your current value, the file's value, and the line number. **All rows start checked**.
4. Uncheck any rows you do not want to apply, then click "**Approve N selected**" (`N` counts settings rather than rows; "**When it runs**" can count as multiple settings).

- Rows marked **Increase** raise a limit (higher or unlimited spend cap, more concurrent sessions, more follow-ups, or more runs per day). Uncheck them unless intended.
- "**When it runs**" appears as a single row; window and threshold settings are approved or skipped together.
- Approving a subset that produces an invalid combination in the Console (such as an agent paired with a route exclusive to another agent) is rejected. Check related rows together.
- Approval re-reads the file and applies the exact diff displayed. If a new commit lands on the default branch (even touching other files), or your settings or category name change after checking, approval is rejected and the card reloads. **The refreshed diff starts with every row checked again**; uncheck unwanted items before approving.
- Save or cancel any unsaved manual edits in the dialog before approving.
- If the category was renamed (for example, in another tab), the card notifies you and blocks approval; close and reopen "**Auto-run settings**".
- After approval, the dialog closes. Reopen it to verify the saved settings.

If the file as a whole or the category entry has syntax or validation errors, the card displays "**The file cannot be applied. Your current settings stay in force.**" with a list of errors and line numbers. Errors in other categories do not block comparison for yours. While the file as a whole or your entry has an error, nothing is compared until it is fixed on the default branch. When the file cannot be read at all, the card shows the read errors in the troubleshooting table below.

## See that the file changed

A category with saved auto-run settings retains the result of its most recent completed file read. When that read detected a diff or an error, the category header in the Memo queue displays an indicator, and "**Auto-run settings**" shows when and at which commit it was read. Categories without saved settings retain no read state.

This state updates when you click "**Check the file**" and, if enabled by the deployment, during periodic re-reads of running workspaces for categories with "**Run by itself**" enabled. Periodic re-reads never start a stopped workspace and never apply changes automatically.

The indicator reflects the **last completed read**, not necessarily the live remote file:

- No indicator appears if the last read found no diff, no file, or no entry for the category.
- Renaming the category or changing its settings clears the indicator because the previous comparison no longer applies.
- Failed reads (unreachable remote, oversized file, or non-UTF-8 content) preserve the previous record as-is.
- New commits to the file are not detected until the next manual check or periodic re-read.

Click "**Check the file**" ("**Check again**" after the first check) to read the current commit.

## Troubleshooting

| Message | Resolution |
|---|---|
| `The owner's workspace must be running.` | Start your workspace and check again. |
| `The default branch has no .agent-fleet/autorun.yaml.` | Merge the file onto the remote default branch; working branches are never read. |
| `The file has no entry for “…”.` | Ensure `categories` contains a key matching the exact category name. |
| `The settings file could not be read from the repository's default branch. Your current settings stay as they are.` | A read failure (unreachable remote, file over 64 KiB or not UTF-8, missing clone in workspace, or an Agent too old for `instruction_file`). If the workspace shows [Restart needed](../troubleshooting/workspace.md#restart-needed-appears-beside-the-power-button), restart it; otherwise ask your deployment administrator whether workspace updates are deployed, then check again. |
| Error on `instruction_file` | Verify the file exists in that commit, is a regular UTF-8 text file within 16 KiB with no NUL bytes, holds no credential-like strings, and uses a valid relative path. |
| `a queue opens in a window or after a number of messages, not both` | Overlaying the file onto your settings left both triggers active: the file sets one while your settings use the other, or the file sets both. Explicitly disable the unused trigger in the file ([When it runs](#when-it-runs)). |
| `The repository settings file or your settings changed since you looked at the difference. Check again before approving.` | The default branch or your settings changed after checking. Review the reloaded diff and re-approve; if the category was renamed, reopen "**Auto-run settings**" first. |

## Related

- [Run memos automatically](memo-auto-run.md): auto-run fields and execution behavior
- [Run tasks with memo auto-run](../fleet/memo-auto-run-practices.md): keeping procedures in the repository and instructions concise
- [Settings reference](../../ref/settings.md#deployment-variables): deployment variables controlling the file and periodic re-reads
