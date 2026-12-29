---
audience: "anyone looking up af-clean's options, output and exit codes"
source_of_truth: "af-clean --help, from the workspace-agent in the workspace"
---

# af-clean

English | [日本語](af-clean.ja.md)

`af-clean` frees space on the home disk from a terminal in a running workspace. It uses the same list of items as **Clean regenerable items…** in the Console’s low-disk notice. See [See your machine and its usage](../../user/workspace/machine.md#free-up-the-home-disk).

## Synopsis

```sh
af-clean [--dry-run] [--json]
af-clean --apply [--json]
af-clean --help
```

| Option | Behavior |
|---|---|
| (none), `--dry-run` | Lists the items eligible for deletion. |
| `--apply` | Refreshes the list and removes the items. |
| `--json` | Prints one JSON document in place of text output. |

`--apply` and `--dry-run` cannot be combined.

## Cleanup candidates

| Kind | Removable items | Eligibility |
|---|---|---|
| `worktree` | `node_modules`, `.next`, `target` and `.gradle` within a Git worktree | The worktree has been untouched for 30 days, has no uncommitted or untracked changes, and is unused by sessions and processes. |
| `cache` | Package manager caches for go-build, npm, uv, pip, Maven, and Gradle versions that no Gradle wrapper under `~/repos` asks for and SDKMAN has not installed | The cache is nonempty, is unused by builds and installs, and is listed by the Agent. |

The command removes only these items and preserves the worktree itself. The Console provides separate views and confirmations for the trash, session archives, leftover files, `~/.af-work` and the home disk breakdown.

> [!WARNING]
> Deletion bypasses the trash and is permanent. The next build or install that needs a removed item takes longer because it regenerates the item.

## Deletion behavior

1. The command requests the current list from the workspace Agent on every run. The result can differ from an earlier dry run.
2. With `--apply`, the command requests deletion for each item in its current list, using the same Agent operations as the Console.
3. Before deleting a worktree’s output, the command refreshes that worktree’s list. If the folders changed, it returns `skipped` with “changed since it was listed” and deletes nothing for that item. Run `af-clean` again to see the current list.

The Agent receives only the worktree name in the deletion request. As in the Console, a folder such as `.next` created after the final check and before deletion is included.

The command reports `skipped` when the Agent refuses deletion, for example because a session is active or a cache is in use. If the command cannot complete the recheck because the Agent is unreachable or returns an HTTP error, it reports `failed` and deletes nothing for that item.

## Output

```
worktree  my-app-feature-x                    1.2 GiB
            node_modules                      1.1 GiB
            .next                           100.0 MiB
cache     npm                               800.0 MiB
dry run: 2.0 GiB can be freed; nothing was deleted. Run af-clean --apply to list again and remove these items.
```

A size with `+` is a lower bound (the measurement stopped at its budget). With `--apply` each line ends in
`removed (<size>)`, `skipped` or `failed`, followed by `freed <size>, <n> skipped, <n> failed`.

`--json` prints `mode`, `items` (`id`, `kind`, `name`, `bytes`, `dirs`, and with `--apply` `outcome`, `freed`, `detail`),
`total_bytes`, and with `--apply` `freed_bytes`, `skipped` and `failed`. `partial` is true when one of the two sources could not be read.

## Exit status

| Status | Meaning |
|---|---|
| 0 | Success, including skipped items |
| 1 | Item failure, Agent connection failure or unusable Agent response |
| 2 | Usage error with command syntax |

Errors go to standard error as `af-clean: <message>`. `cannot reach the Agent on this workspace` means the command was not run inside a running workspace.
