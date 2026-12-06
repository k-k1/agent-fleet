---
audience: "People who want memo auto-run to work through items with nobody watching, and want the habits that make it hold up"
source_of_truth: "The behaviour in [Run memos automatically](../chat/memo-auto-run.md), and a category's \"Auto-run settings\" and \"Run history\" in the Console's Memo queue view"
---

# Run tasks with memo auto-run

English | [日本語](memo-auto-run-practices.ja.md)

Use [memo auto-run](../chat/memo-auto-run.md) to process queued work without supervising each item. This page covers queue configuration and instructions for unattended runs.

## Overview

| User action | Agent action |
|---|---|
| Keep the detailed procedure in the repository, and write a short standing instruction that points at it | Reads the instruction when the session starts, then follows the procedure it points at |
| Write one memo per work item, with its scope and what is out of scope | Takes the memos waiting to run in order, as many per run as "Memos per session" says |
| Put what is left of a large task on the issue, and cap how many parts it may queue | Does one part, records the rest, and ends |
| Read the run history, approve what sessions add, end a run that hangs | Ends the run when its session has nothing left to wait for, and stops the session |

## Use cases

| For this | Use |
|---|---|
| Items that pile up, each done by following the same instruction | Memo auto-run |
| The same prompt at set times | A [schedule](schedules.md) |
| Splitting one task you are watching into parts | [Child sessions](child-sessions.md) |
| Steering several sessions through chat, with you deciding along the way | The [Fleet Operator](operator.md) |

Auto-run works best for clearly defined items that can finish in one run without user input. If most items need a decision, the user still has to handle those decisions during the run or through its follow-up.

## Configure an auto-run queue

1. Write a short [standing instruction](#write-standing-instructions) and save the settings with **Run by itself** off. Saving alone does not start a run.
2. Add one or two memos with a clear scope.
3. Select **Run now** and check the session and its result.
4. Update the instruction as needed. Run again after substantial changes.
5. Turn on **Run by itself**.

The following are starting points. See the [settings reference](../chat/memo-auto-run.md#the-fields) for details.

| Field | Suggested value |
|---|---|
| Spend limit (USD) | Set a numeric [budget](../sessions/budget.md). A value of 0 leaves the run without a spending safeguard if it goes off track. |
| Memos per session | Set 1 for one run and one pull request to review per work item. With 2 or more, one run processes several memos. |
| Sessions at the same time | Start at 1 or 2. The limit is 6 open runs per category and 4 across all auto-run categories. |
| Runs per day | Set this slightly above the expected count to limit excessive execution. |
| When it runs | Select **In a time window** to run only while you are away or while the host has low load. |
| Follow-ups a run may add without approval | Leave this at 4 for work split into parts. Set 0 to require approval before a run can add any [follow-up](../chat/memo-auto-run.md#follow-ups-of-an-approved-memo). |
| Accept notes from sessions I started without approval | Keep this off until you have reviewed a few memos added by sessions ([approval settings](../chat/memo-auto-run.md#skip-the-approval-for-your-own-sessions)). |

Memos added by sessions wait for approval. A run can add an unapproved [follow-up](../chat/memo-auto-run.md#follow-ups-of-an-approved-memo) only for the same work item and within the category limit. Memos on the [approval card](../chat/memo-auto-run.md#approve) become instructions for the next session.

## Write standing instructions

**Keep the instruction short, and keep the procedure in the repository.** A skill or an instructions file in the repository is versioned, reviewed and shared. The instruction says which one to follow:

```text
Follow <the skill or file that holds the procedure> for each memo.
Work only in this repository. Work on one memo's item and nothing else.
Open a pull request for the change. <Say here whether the session may merge.>
Before your last answer: stop any watch you started and any child session.
Your last answer is a summary that starts with "Done:" when the item is finished,
else "Partial:", "Deferred:" or "Too large:", then one line on what a person must decide.
```

A session reads its instructions when it starts. Editing the instruction or the file does not change a run that is already going; the next run reads the new text.

The category's settings, the instruction included, can live in the repository too: [Keep auto-run settings in the repository](../chat/memo-auto-run-repo-file.md). A change there applies only after you approve it in the Console.

Include the following instructions for unattended execution:

- **Never end on a question.** "Tell me if I should continue" is never read in time, and the run stays open "waiting for you" and holds its place. Decide, or stop and say why.
- **Put what a person must decide on the pull request or the issue**, and say so in the summary. This keeps the decision visible after the session stops.
- **Say when to skip an item**: the issue is closed, the problem is already fixed, or it waits on a decision that is not made. Start the summary of a skipped item with `Deferred:`.
- **End a finished run with `Done:`.** A run that opened no pull request lets the memos that wait for it run only when its last answer starts with `Done:`; any other start, or no answer, sends them back for your approval ([Make a memo wait for another](../chat/memo-auto-run.md#make-a-memo-wait-for-another)).
- Instruct the session to start its summary with `Done:` only once the work item is complete. A prefix inside a quote, list, or code block does not count.
- **Clean up before the last answer.** Stop the watches and timers you started and the child sessions you started. A run ends only when nothing is left to wait for ([How long a run stays open](../chat/memo-auto-run.md#how-long-a-run-stays-open)).
- **Say what the session must not do**, as in [Use it more safely](../chat/memo-auto-run.md#use-it-more-safely). Do not put a password or a token in the instruction.

## Write the memos

Each memo is one work item. A memo says what to work on and cannot widen the instruction ([What the session is given](../chat/memo-auto-run.md#what-the-session-is-given)).

```text
<Name of the item, or a link to the issue>
Scope: <what to change>
Out of scope: <what to leave alone, and which other item covers it>
Depends on: <item, or "none">
```

- **State scope and out-of-scope.** Specifying scope keeps each run within a single pull request.
- **Keep a fixed dependency line** such as `Depends on: …` in the text, so a reader and the next session see it. Where order matters, also set the memo to wait for the other one ([Make a memo wait for another](../chat/memo-auto-run.md#make-a-memo-wait-for-another)). The line is for people; the waiting is what the queue obeys.
- **Link a work item instead of copying its text.** The session reads the issue itself ([Add a work item](../chat/memo-auto-run.md#add-a-work-item)).
- **Record the decision before queuing.** Write the chosen option in an issue comment and tell the agent to implement it as specified in the latest comment. In the standing instruction, use `Deferred:` for undecided items to avoid waiting for an answer during unattended runs.
- **Keep the memo short.** The item's detail belongs on the issue, where a person can read it too.

## Order and concurrency

- **Queue order is priority.** A run takes the oldest memos waiting to run, so put the item you want first at the top.
- **Do not run items that touch the same files at once.** Two runs working on the same files conflict when their pull requests meet. Set "Sessions at the same time" to 1 for such a category, or make one memo wait for the other.
- **A memo that waits for another takes no place.** The queue holds it, and memos behind it still run. It is released once the memo it waits for ended well and every pull request of that run is merged, or, for a run that opened none, once that run's last answer started with `Done:`. A memo can also wait for a memo queued after it, such as a continuation added for work a run left undone.
- **A session that waits on a watch keeps its run open and holds a place.** A run that waits for a long time on a review or a build uses one of the "Sessions at the same time" the whole while. Where the order is known, prefer making the memo wait for the other one over a session that waits.

## Split large tasks

Split work that exceeds one run into independently releasable parts. Identify the part in the memo and process one part per run.

- Keep the main branch releasable after each merge. Make new behavior unreachable or keep it behind a setting that preserves the current default. Rework the split if a part cannot be released on its own, for example if merging it would expose a partially integrated UI.
- Record the remaining work in an issue checklist before the run ends. The queue does not rerun a started memo automatically. If a run [hands the memo back](../chat/memo-auto-run.md#a-run-hands-its-memo-back) because the work cannot proceed, it runs again later as a new run.

### Follow-up memos and approval

Write a limit such as `Part 2 of at most 5` in the memo. Instruct each run to queue the next part with the same work item and reference only after its pull request merges. At the limit, the run reports the result and adds no memo. Tell the agent to leave the queue unchanged when it stops early or its PR is still open. This avoids leaving a memo waiting on a PR that may never merge.

The Control Plane enforces the category's **Follow-ups a run may add without approval** setting. The count in the memo guides the agent. The first approval covers follow-ups for the same work item. With the default of 4 follow-ups, a five-part task needs one approval. To cover all parts with the first approval, set the limit to at least the number of parts minus one. A memo beyond the limit waits on the approval card, and approving it starts a new chain. See [follow-ups of an approved memo](../chat/memo-auto-run.md#follow-ups-of-an-approved-memo).

### Run summary

Start the summary with a status so that it can be identified in the [run history](../chat/memo-auto-run.md#read-the-run-history).

| Prefix | Status |
|---|---|
| `Done:` | Work item complete |
| `Partial:` | Work remains |
| `Deferred:` | Work item skipped |
| `Too large:` | Split required |

## Unattended review and merge

Use unattended review and merge for changes that can merge after a second model reviews them. Merge manually when the change requires a user decision.

**State what blocks a merge, in the standing instruction and in the reviewer's brief.** These block it: a regression against the main branch, the change's own behaviour broken under a single fault, data loss, a security hole, and missing tests for the change. A finding that needs two or more independent faults at once, or that only a design change beyond the pull request would close, and that leaves the case no worse than the main branch, goes to a follow-up issue and a `Known limits` section, and the pull request merges. Without this, a strict reviewer finds a deeper composition every round and the part never merges.

1. **Review with another model.** A reviewer session on a different model reads the pull request and reports to the session that opened it ([Child sessions](child-sessions.md)).
2. **Merge only the commit that was reviewed.** Pin the merge to the head the reviewer saw, for example `gh pr merge --match-head-commit <sha>`. A merge of a changed head is refused.
3. **Treat the last review round with care.** A commit after the last review leaves the head unreviewed. In the last round fix only what blocks the merge, and file the minor findings as a follow-up issue.
4. **Keep some merges for a person**: changes to CI or release workflows, and migrations that drop or rewrite data. A forward-only migration cannot be rolled back with a release.
5. **Move human checks to a release gate or a staging environment.** Label the pull requests that need a live check and list them there, so the check happens once per release and not once per pull request.

The instruction states which of these the session may do. A session that must not merge says so in the summary and leaves the pull request.

## Monitor runs

- Read the [run history](../chat/memo-auto-run.md#read-the-run-history). The summary opens with the words above, to identify each run's outcome.
- A run that stays open shows why under "Not finished". For one you no longer need, press "End" on its row: the place is freed and the session and the sessions it started are stopped ([End a run yourself](../chat/memo-auto-run.md#end-a-run-yourself)).
- Two failed first turns in a row pause the category. Fix the cause and resume ([Pause and resume](../chat/memo-auto-run.md#pause-and-resume)).
- Check the "Auto-run" row of the notification settings, so an overdue run and a pause reach you ([Get notified](../settings/notifications.md)).

## Troubleshooting

- **Editing the instruction does not change a run that is going.** It applies from the next run.
- **Issues left open after their pull request merged waste runs.** The next run picks them, finds nothing to do and ends with `Deferred:`. Close the issue, or check before you queue it.
- **A waiting run holds a place.** Four runs waiting on watches leave a category with 4 places full and nothing else starts. End them, or make the order explicit with a memo that waits.
- **A started memo does not run again by itself**, except when its run handed it back ([A run hands its memo back](../chat/memo-auto-run.md#a-run-hands-its-memo-back)). When a run ended with work left, check the issue for the remaining work.
- Use "Return to queue" only after you have checked the pull request ([Return a run's memos to the queue](../chat/memo-auto-run.md#return-a-runs-memos-to-the-queue)).
- **Several chains in parallel can require more approvals.** A chain's first memo needs no approval when you wrote it yourself or a session you launched added it with that setting on; a memo from any other session needs approval.
- A part past "Follow-ups a run may add without approval" waits on the card too; approving it starts a new chain of up to that many more ([follow-ups](../chat/memo-auto-run.md#follow-ups-of-an-approved-memo)). Set that number to at least the parts minus one.
- **Follow-up issues need triage.** Runs file an issue for each finding they set aside, so the issue count rises while the queue converges. They are not queued automatically; triage them from time to time.
- **Do not turn on "Run by itself" first.** Try once with "Run now", then switch it on, and set the spend limit before you do.

## Related

- [Run memos automatically](../chat/memo-auto-run.md): every screen, state and limit
- [Keep auto-run settings in the repository](../chat/memo-auto-run-repo-file.md)
- [Use the Fleet Operator in common workflows](operator-patterns.md)
- [Schedule tasks](schedules.md)
- [Start child sessions from a session](child-sessions.md)
- [Stop a session that spends too much with a budget](../sessions/budget.md)
