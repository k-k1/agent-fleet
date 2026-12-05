---
audience: "anyone who wants patterns for what to ask the Fleet Operator"
source_of_truth: "The Fleet Operator in the Assistants view of the Console's left pane"
---

# Use the Fleet Operator in common workflows

English | [日本語](operator-patterns.ja.md)

Use these five workflow examples to draft prompts for the Fleet Operator. See [Delegate work to the Fleet Operator](operator.md) for setup and supported operations.

## Workflow selection

| Workflow | Use case |
|---|---|
| [Investigate and implement in parallel](#investigate-and-implement-in-parallel) | Work from investigation to fix that splits into several independent pieces |
| [Apply a fix across repositories or modules](#apply-a-fix-across-repositories-or-modules) | The same change across several repositories or modules |
| [Compare agents and cross-review](#compare-agents-and-cross-review) | Design problems with competing approaches, or a review by other eyes |
| [Sequence implementation, testing, and review](#sequence-implementation-testing-and-review) | Work where each step's result decides the next |
| [Check status and triage memos](#check-status-and-triage-memos) | Knowing how things stand before moving anything |

## Investigate and implement in parallel

Use one session to investigate the problem, then separate sessions to implement independent fixes.

1. **Research**: Start one session and ask it to investigate and write a plan with independent pieces of work, for example "find the cause and write a **fix plan split into pieces that can proceed independently**". For a large plan, have it written to a file and committed (the operator reads mostly the end of a session's output).
2. **Hand over**: ask the operator.

   > Read session ◯◯'s findings and run each piece of work in its own session

   The operator reads the original session's output and puts the key points into each new session's first task
3. **Implement in parallel**: each piece starts in a worktree session, to isolate file changes. You can also ask for smaller models for simple fixes and more capable models for complex work.
4. **Integrate**: when the reports are in, have the operator summarise them and tell an integrating session to "merge each branch and get the tests passing". The final review and merge are yours.

## Apply a fix across repositories or modules

When several repositories or modules need the same change, apply a first fix as a reference and then roll it out.

1. Fix one place in your own session first and settle the approach.
2. Ask the operator.

   > Apply the same fix as in session ◯◯ to △△ and □□, starting a session for each

   The operator distils the approach from the example session's output and passes it to each session
3. As each report arrives the operator checks the result and brings you only what was missed or failed.

## Compare agents and cross-review

The operator sees across agent kinds, so it can have claude, codex and opencode solve the same problem in parallel and compare.

> Have two sessions, claude and codex, solve this separately. When both report, compare their approaches in a table

> Have session B, on another agent, review session A's implementation, and send the findings back to A

## Sequence implementation, testing, and review

This pattern uses each report to trigger the next step. Lay out the steps up front, and the operator moves on as each report comes in.

> When the implementation is done, run the tests. If they fail, have it fix them; if they pass, do another round as a review

Automatic replies have a limit (10 by default, 50 at most). For a long run, say "continue" at milestones, or raise **Unattended auto-reply limit** in ⚙ Settings → Assistant.

## Check status and triage memos

Inspect session status and available resources before assigning work.

| Goal | Example prompt |
|---|---|
| Catch up after time away or the next morning | "Summarise where the sessions running since yesterday are, and why any have stopped" |
| Sort the memos that piled up | "Send the memos in the queue to the sessions that fit each one" |
| Clear away finished sessions | "Check which sessions are done and stop the ones not needed" "Show me what can be cleared away" |
| Assign work by remaining usage | "Which of claude and codex has more usage left?" "Given the limits, which should take this big task?" |
| Find sessions with a full context | "Are any sessions running out of context?" |

- A stopped session can be resumed. Approve the list and finished ones can be archived or deleted too.
- When a session is near its context limit, summarize the key points and hand off to a new session (step 2 of [Investigate and implement in parallel](#investigate-and-implement-in-parallel)).
- Collecting memos as ideas come is described in [Collect memos and hand them over](../chat/memos.md).

## Related

- [Delegate work to the Fleet Operator](operator.md)
- [Schedule tasks](schedules.md)
- [Run tasks with memo auto-run](memo-auto-run-practices.md)
