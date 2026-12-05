---
audience: "anyone looking up what af-arch-repair restores after a CPU architecture change, and what it leaves to you"
source_of_truth: "workspace/af-arch-repair.sh, installed as /usr/local/bin/af-arch-repair"
---

# af-arch-repair

English | [日本語](af-arch-repair.ja.md)

`af-arch-repair` reinstalls packages installed by the user in the home directory at the same versions after a workspace moves between `amd64` and `arm64`. The workspace runs it automatically during startup. Run it manually to retry a reinstall or check for remaining items.

The workspace retries failed reinstalls on subsequent starts. The Console reports items that require manual recovery and failures that have exhausted automatic retries. See [Detection limits](#detection-limits) for the scope of the check.

Workspace startup reinstalls Agent Fleet’s own tools, including agent CLIs, the selected JDK and Node.js, and Chromium.

## Synopsis

```sh
af-arch-repair <was> <now>
```

`<was>` and `<now>` are the architecture before and now, `amd64` or `arm64`. `<was>` only appears in the messages.
Without `<now>` it prints `usage: af-arch-repair <was> <now>` and exits with status 2.

```sh
af-arch-repair amd64 arm64
```

```sh
af-arch-repair --due
```

`--due` changes nothing and prints nothing. It exits with status 0 when a failed reinstall is waiting for an automatic
retry, or for the start that gives up on it and raises the notification (see [Retries](#retries)), and 1 otherwise. The
workspace's start uses it.

## Reinstalled packages

| Package type | Eligibility | Reinstall command |
|---|---|---|
| `pip install --user` packages | Those whose file list names a native extension built for the other architecture. Pure-Python ones are left alone. | `pip install --user --force-reinstall --no-deps <name>==<version>`, one package at a time. `--no-deps` keeps their dependencies as they are. |
| `uv tool` tools | Those whose environment holds a native extension (`*-linux-gnu.so`) built for the other architecture. | `uv tool install --force --reinstall <tool>==<version>`. When the tool's version cannot be read, without `==<version>`, so it gets the latest. |
| `npm install -g` packages in `~/.local` | The ones listed when the workspace removed `~/.local/lib/node_modules` at the start of the change. | `npm install -g --prefix ~/.local <name>@<version>`, one package at a time. |

The workspace writes the npm list at a start that changes architecture, adding what it is about to remove to any
entries still pending from an earlier change. The list then stays until each of its packages is reinstalled (see
[Retries](#retries)). Run by hand, af-arch-repair reinstalls npm packages only while that list exists.

## Manual recovery

The command reports the following items for manual recovery.

| Reported item | Reason | Recovery |
|---|---|---|
| Build output under `~/repos`: `node_modules`, `target`, `.venv` holding binaries for the other architecture | Possible uncommitted work | `npm ci`, `cargo clean && cargo build`, or recreate the `.venv` |
| Programs you put into `~/.local/bin` yourself, built for the other architecture | Unknown installation source | Download again or rebuild |

af-arch-repair checks the binaries themselves, not whether a directory exists: a pure-JavaScript `node_modules` is not
reported, and a fixed one is no longer reported the next time it runs.

## Detection limits

The command repairs or reports only items it detects. Detection is subject to the following limits.

- A pip package is found only through native extension files whose names carry the architecture, and only when its
  name and version can be read. Others are not reinstalled.
- For each directory directly under `~/repos`, including clones and Git worktrees, it checks only the immediate `node_modules`, `target` and `.venv` directories. It skips nested subprojects. It judges each by the first `.node` file (`node_modules`) or `.so` file (`target`, `.venv`)
  it finds, so a directory with a mix can go unreported, and programs built there are not checked.
- In `~/.local/bin` it looks only at programs placed there directly.

When something still fails with `Exec format error` or a missing module after the move, rebuild or reinstall it as
you would on a new machine.

## Output

Lines from `af-arch-repair` start with `[arch-repair]`. Output from `pip`, `uv` and `npm` is passed through unchanged.

```
[arch-repair] pip: 2 件を同じ版で入れ直します: greenlet==3.0.3 PyYAML==6.0.1
...
[arch-repair] pip: 完了
[arch-repair] ⚠️ ~/repos のビルド生成物が amd64 用のままです（~/repos は触っていません）:
[arch-repair] ⚠️  shop/node_modules
[arch-repair] ⚠️  直す: node_modules → npm ci ／ target → cargo clean && cargo build ／ .venv → 作り直し
[arch-repair] 完了
```

When a reinstall fails it prints a `WARN:` line with the command to run by hand, and the last line names what is
still to be reinstalled and whether a later start will try again:

```
[arch-repair] 入れ直せなかったものが残っています: pip:greenlet==3.0.3（次の起動で自動でもう一度試します。自動で試すのはあと 3 回です）
```

During startup, the output goes to the startup log and is unavailable to users. The Console displays the notification
**Some things could not be restored automatically**, listing the leftover `~/repos` directories, `~/.local/bin`
programs, and the reinstalls no start will retry any more (such as `pip:greenlet==3.0.3` or `npm:cowsay@1.6.0`), or, when
the check after the change never finished, the command to run. It is
raised from the file af-arch-repair writes, `~/.local/share/agent-fleet/arch-residue`, which holds the
current leftovers and is removed when there are none. A notification already shown for the same leftovers is not
shown again.

Reinstall failures appear in the notification only after the automatic retries are exhausted. A failed tool may remain unavailable across several starts while retries are pending. Run `af-arch-repair <was> <now>` in a terminal to retry immediately and inspect the `WARN:` lines.

## Retries

A failed reinstall leaves a list in `~/.local/share/agent-fleet` (`arch-repair-npm`, `arch-repair-pip`, or `arch-repair-uv`). While a list remains, the workspace retries on the next start even if the architecture is unchanged.

### Packages and versions

- Each package is reinstalled separately and removed from the list only after its command succeeds. An interrupted run retains every unfinished package.
- An automatic retry reinstalls only the package types that failed (pip, uv or npm). It retries every listed package regardless of which files are present, because failed installs can leave files behind. It also rescans pip and uv for additional broken packages.
- It uses the currently installed version, or the higher one if an interrupted upgrade left two. This preserves later upgrades and rebuilds their native components. It uses the recorded version only if the package is absent.
- If the Python major version changes during startup, pending pip failures are removed without a retry because the same package versions may be unavailable for the new version of Python.

### Automatic retry limit

The workspace retries on at most three starts after the architecture change. This limits the startup delay caused by packages that cannot be installed. A retry counts as soon as it begins, including if interrupted. An architecture-change start interrupted before the repair completes is repeated in full on the next start and counts toward the same limit.

On the first start after the third retry, the workspace reports the remaining items and records that automatic retries have ended. No package is installed on that start or on later starts for those entries. If the original architecture-change check did not finish, the lists can be incomplete and the notification includes `af-arch-repair <was> <now>`.

### Manual retries

The lists remain after automatic retries end. Run the command printed in the `WARN:` line or run `af-arch-repair <was> <now>`. Manual runs retry all broken packages regardless of the retry count. A successful run clears the lists and the remaining items from the notification.

## Environment

| Variable | Effect |
|---|---|
| `AF_REPAIR_PY=0` | Skips the pip reinstall. The workspace sets it when the Python major version changed in the same start, because the same package version may not exist for the new Python. |
| `AF_ARCH_REPAIR_AUTO` | Set by the workspace's start: `change` resets the retry count; `retry` counts one retry and reinstalls only what failed before; `rerun` redoes a change start that was stopped and counts one retry. Past the cap, `retry` and `rerun` install nothing and only report. Do not set it yourself. |

## Exit status

| Status | Meaning |
|---|---|
| 0 | It ran, including when a reinstall failed (the output says so). With `--due`: a list is pending and the give-up has not been recorded |
| 1 | With `--due` only: nothing is pending, or the workspace already gave up on it |
| 2 | `<now>` is missing |

## Related

- [See your machine and its usage](../../user/workspace/machine.md): the workspace's architecture
- [Choose your toolchains](../../user/workspace/toolchains.md)
