---
audience: "People who want a session stopped automatically before its spend exceeds a limit"
source_of_truth: "The Console's start dialog (\"Budget (USD)\"), the session ⋯ menu's \"Spend budget…\", and Settings > \"Sessions\""
---

# Stop a session that spends too much with a budget

English | [日本語](budget.ja.md)

Assigning a US dollar budget to a session stops it automatically when its estimated spend reaches that limit. A stopped session keeps its conversation, so you can raise the budget and resume from where it stopped.

- **Normal stop**: When estimated spend reaches the budget, the session stops once the current turn ends.
- **Mid-turn halt**: If the session's cumulative estimated spend is detected reaching **twice** the budget while a turn is running, the session halts immediately mid-turn and sends the notification "Halted mid-turn: far past its budget".

Both stops are resumable and preserve the conversation.

## Set a budget

| Where | How |
|---|---|
| At launch | Enter an amount in **"Budget (USD)"** under **"Details"** in the start dialog. |
| After launch | Choose **"Spend budget…"** in the session's ⋯ menu, or click the spend indicator in the chat. |
| For all new sessions (default) | Set **"Budget for new sessions"** under **⚙ Settings → "Sessions"**. |

- **"Budget for new sessions"** applies to every session launched without its own explicit budget, including sessions started by `create_session` or schedules.
- Enter `0` or leave the field blank for no budget.
- Amounts can be specified to the cent.

## View current spend

The chat's context row displays the cumulative spend against the budget, such as **"≈$1.84 / $5.00"**.

- The indicator turns amber at 80% of the budget and red once the budget is reached.
- Click the indicator to open the budget dialog.
- If a session started child sessions with `create_session`, their spend appears beside it as `children ≈$0.42`. Child spend is shown for visibility only and does not count against the parent's budget; each child has its own budget.

## When it stops

When a session stops at its budget, its row displays the **"paused: budget"** mark and the notification center shows **"Stopped after its turn: budget reached"** (or **"Halted mid-turn: far past its budget"** for a mid-turn halt).

1. Click **"Raise budget & resume…"** in the row's ⋯ menu or **"Raise budget & resume"** on the notification.
2. Check the spend so far and enter a higher budget (or enter `0` / leave blank to remove the budget).
3. Press **"Raise & resume"**.

![The "Raise budget & resume" dialog: it says the session stopped because its estimated spend reached its budget of $5.00, shows the spend so far as ≈$5.18, and has a field for the new budget](../../assets/sessions-budget-en-light.webp)

- When setting a positive budget, only an amount strictly greater than the spend so far is accepted.
- To remove the budget and resume, enter `0` or leave the field blank and press **"Raise & resume"**. If the spend so far cannot be loaded, only removing the budget (`0` or blank) can resume.
- Resuming the session separately without raising or removing the budget allows one more turn before the session stops again.

## Cost estimation and exclusions

Displayed spend is an **estimate** and **not your bill**.

- Spend is estimated at list price from the session's transcript, or taken from the CLI's reported cost where available (such as opencode).
- On a subscription plan, the estimate reflects the equivalent API cost for that usage.
- For Claude Code, the estimate includes subagents and Workflow agents, matching the totals in the usage view.
- A forked session starts at $0 and does not include the cost of copied history.

Budgets do not stop the following sessions:

| Case | Reason |
|---|---|
| Model without pricing | Spend cannot be estimated, so the budget has no effect (noted in the dialog). |
| Kiro, Cursor, Antigravity | Transcripts do not include token counts. |
| Self-hosted engine | Spend is $0. |

## Related

- [Stop when done, or keep a session awake](auto-stop.md)
- [Stop and resume a session](stop-resume.md)
