# 0161. Third refactor: safe state writes first, then the session input path, each phase behind a start condition

English | [日本語](0161-third-refactor.ja.md)

- Status: **accepted** (2026-12-27). P0 to P4 are done; P5 is held until its start condition is met
- Follow-ups: #7209 (P1–P5), #7204 (terminal history)
- Tracking: #7199 (P0)
- Related: [0124](0124-second-refactor.md) (the second refactor and its ratchets) / [0067](0067-parallel-refactor.md) (how a move is verified) /
  [0159](0159-assistant-renewal.md) (changes the chat code while this waits)

## Context

Measured at `cca4b1e9b` (2026-12-27), non-test files. The first column is 0124's survey of 2026-10-28.

| | 2026-10-28 | Now |
|---|---|---|
| Agent package main | 129 files | 92 files / 29,380 lines |
| CP package main | 198 files / 75,582 lines | 233 / 90,718 |
| `internal/sessionx` | about 26,800 lines | 52,520 |
| `HandleSessionInput` | 509 lines | 623 |
| `MemoQueueSection.tsx` | 1,192 lines | 2,641 |
| `LaunchModal.tsx` | 1,084 lines | 2,236 |

- **0124 held where its ratchet had force.** In the Agent the allowlist of package-main files gained 6 lines and lost 42. In the CP it gained 47 and lost 25: a new file only needs a new line.
- **Growth moved into `sessionx`.** `session_io.go` was changed by 140 fix commits in 60 days, more than any other family in the package. `HandleSessionInput` holds the checks, the peer envelope, scheduled runs, the wait for a starting session, key presses and the confirmation of delivery. `/turn` is a second entry to the same delivery.
- **State files were written in place.** A cut lock ledger read as "nothing locked", and a conversation could leave the list while it was saved (#7199). #4269 had fixed the same defect for session meta only.
- **The Console's rule on hook dependencies is off**, while 112 comments suppress it. Turned on, it reports 84 places.

## Decision

1. **Defects before structure.** P0 makes the Agent's state writes atomic and freezes the direct writes that remain. It does not wait.
2. **Every later phase has a start condition.** Other sessions fix the same files daily, and git does not carry their edits through a split (0124 decision 4). Nobody else's work is stopped for this plan. While a split is under way, the queue gets no new item for the files it moves.

   | Phase | Work | Done when | Starts when |
   |---|---|---|---|
   | P1 | `HandleSessionInput` into stages: check, origin, delivery, record. Its answers are pinned by tests first | No stage above 150 lines; `/turn` uses the same delivery stage | #7164 and #7174 are merged, and the part of #7088 that changes how sessions start or take input has landed |
   | P2 | `resolveWorkingCopy` (377 lines) into space, existing branch, new branch and clone | Answers and error codes unchanged | P1 is merged |
   | P3 | Families with few ties leave `sessionx`: skills, then `cache_orphans`, then the usage-limit resume (it stayed, see "What P3 moved, and what it left") | No import back into `sessionx`; its line count falls | P2 is merged |
   | P4 | CP families leave package main, the SSH files first. The allowlist refuses a net increase | The file count falls with every PR | No open PR touches the family being moved |
   | P5 | `MemoQueueSection` and `LaunchModal` split; the hook rule on, with a ceiling | The ceiling is at most 84 and only falls | The Console's new components and its rules for toasts and notices are decided |

3. **P1 to P3 run one after another; P4 and P5 may run beside them.**
4. **P5 comes between the new components and their use in those two screens.** Splitting first and replacing buttons and toasts afterwards touches each part once.
5. **A package that leaves `sessionx` keeps its tests' process split** (`internal/testshard`) when they mostly wait. Otherwise the CI time won on 2026-12-26 is lost.
6. **0124's rules for a move stay in force**: a pure move and a change are separate PRs, and each phase leaves a check behind.

## What P3 moved, and what it left

Skills (`internal/skillsx`, #7438) and the cache orphan scan (`internal/cleanupx`, #7442) left `sessionx`, about 2,300 lines with the frontmatter parser they needed. None of them imports `sessionx` back. The package has about 52,300 lines, only some 240 fewer than at the survey, because other work kept adding to it.

**The usage-limit resume stays in `sessionx`** (about 3,400 lines). It was counted as a family with few ties, and it was not one:

| Names used across the boundary | Before #7444 | After |
|---|---|---|
| Of the family, by the rest of `sessionx` | 46 | 28 |
| Of the rest, by the family | 12 | 13 |

Before #7444, session move, route switch and retire took the family's lock and wrote its record themselves. They now call entry points that hold the lock and the order of the writes, and `TestRateLimitInternalsStayInTheirFiles` fails when another file uses the lock, the record or the ledger of cancellations. That was the risk a move would have removed.

A move would now cost more than it gives. The family's own tests (about 6,000 lines) drive move, route switch and archive directly, and the tests of those features use the family's internals. They would have to be rewritten together with the move, and unchanged tests are the evidence that a resume is neither lost nor booked twice. Count again if something outside `sessionx` needs the family too.

## Rejected

- **Splitting `sessionx` in one go.** It changes every day, so every open branch would conflict.
- **Splitting the CP's `manager`.** Rejected in 0124, for the same reason: it changes the scope of its locks.
- **Stopping other sessions while this runs.** The start conditions protect the same files at a lower cost.

## Consequences

- `sessionx` keeps growing with the features that land in it. P3 took out what had few ties; a further split starts with entry points, as #7444 did, and not with a move.
- The frozen list of direct writes records what existed, not what was reviewed. A line in it is no proof that the write is safe.
