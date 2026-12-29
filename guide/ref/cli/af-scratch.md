---
audience: "anyone looking up what af-scratch moves, where to, and its exit codes"
source_of_truth: "workspace/af-scratch.sh, installed as /usr/local/bin/af-scratch"
---

# af-scratch

English | [日本語](af-scratch.ja.md)

`af-scratch` moves build output to the workspace’s working disk and creates a symlink at the original path. Use it for regenerable build output on deployments with a working disk.

In those deployments, the home directory uses network storage, which is slower for directories containing many small files. The working disk provides faster local storage. Without a working disk, the command performs no relocation.

> [!WARNING]
> Stopping the workspace erases the working disk. Store only regenerable output there.

Separately from af-scratch, the workspace's start moves the Go build cache, the Go module cache and uv's cache onto
the working disk when it is 30 GiB or more (by default; a deployment can change the threshold and the list) and can be
written. By default nothing moves `node_modules` or npm's cache, and `.venv` moves only when you name it yourself.

## Synopsis

```sh
af-scratch <dir>...
af-scratch --status
af-scratch --auto [<root>]
af-scratch --repair
af-scratch --seed
```

| Form | Behavior |
|---|---|
| `<dir>...` | Moves each directory to the working disk and replaces it with a symlink. A directory that does not exist yet becomes a symlink to its place there. |
| `--status` | Lists what is moved now, with the size of each. |
| `--auto [<root>]` | Moves the output that builds under `<root>` (default: the current directory) are about to produce. The workspace runs this on every new clone and Git worktree. |
| `--repair` | Recreates the working-disk directory of each link on af-scratch's list that a stop left dangling, up to `AF_SCRATCH_REPAIR_MAX`. The workspace runs this at every start, before any session. |
| `--seed` | Until it has once scanned without an error: finds links made by an older af-scratch, which kept no list, adds them to it and recreates theirs too. The workspace runs this at start, for up to `AF_SCRATCH_SEED_TIMEOUT` seconds before any session, then in the background. |

With no argument it prints the usage and exits with status 1. There is no `--help`: af-scratch would treat it as a
directory name.

## Artifact paths

The destination is `$AF_WS_SCRATCH/artifacts/` followed by the directory’s original absolute path. Each build directory’s `target` therefore has a distinct destination.

```
$ af-scratch target
af-scratch: target を作業ディスクへ移しています…
af-scratch: target -> /scratch/artifacts/home/dev/repos/shop/target（ワークスペース停止で消えます）
```

After a stop the symlink stays, but what it points to is gone, and builds do not create it through the link: Gradle
fails with `Failed to create parent directory`, and Maven and cargo refuse a dangling link the same way. So af-scratch
keeps a list of the links it made, in `~/.local/state/af-scratch/links`, and at every start, before any session runs,
the workspace runs `af-scratch --repair` to recreate each one's directory, empty. Running `af-scratch target` or
`--auto` on a dangling link recreates it too. Entries whose link is gone are dropped from the list at the next start.

A directory is recreated only when the link points under `$AF_WS_SCRATCH/artifacts/` and no part of the path below
that is a symlink, `..`, a file or contains a newline. af-scratch also refuses to move a directory whose path contains a
newline, since such a link could never be recreated. The command leaves links to other locations unchanged. The startup log identifies rejected paths.

A link stays dangling after a start, and needs `af-scratch <dir>` (or `af-scratch --repair`) by hand, when:

- An older version created the link with a newline in its path, so it is absent from the list.
- The list has more valid dangling links than `AF_SCRATCH_REPAIR_MAX` (default 500), or more entries than
  `AF_SCRATCH_REPAIR_SCAN` (default 5000): the rest stay on the list, the start log says how many, and the next
  `--repair` continues. Links that point outside the working disk are dropped from the list and do not count.
- The link predates the list and `--seed` has not reached it or cannot find it. See [`--repair` and `--seed`](#--repair-and---seed).

## Manual relocation

| Directory state | Behavior |
|---|---|
| Symlink | Prints the target. If a target under `$AF_WS_SCRATCH/artifacts/` is missing, recreates it as an empty directory. |
| Existing directory | Moves the directory to the working disk and creates a symlink. This run reads all files from the home disk and can take longer. **It deletes any existing destination on the working disk first**. |
| Missing directory | Creates a symlink to the working disk. Creates an empty destination if needed or reuses the existing directory and its contents, for example after an earlier move before a stop. |
| `node_modules` | Refuses relocation. npm replaces the symlink with a directory on the next install, and `npm ci` empties the working-disk destination first. |
| `.venv` | Moves the directory with a warning. `uv venv` and `uv sync` work with the symlink. `python3 -m venv .venv` fails. |

af-scratch does not check whether git tracks what you name. **Never name tracked files or uncommitted work**: a stop
deletes them.

## Automatic relocation

It looks for project files up to three levels under `<root>`, without descending into `.git`, `node_modules`, `.venv`,
`target`, `build` or `dist`:

| Project file | Directory |
|---|---|
| `Cargo.toml`, `pom.xml` | `target` beside it |
| `build.gradle`, `build.gradle.kts` | `build` beside it |

For each of these directories it follows stricter rules than the manual form:

- Preserves existing symlinks, including links shared with another worktree. Recreates a missing target under `$AF_WS_SCRATCH/artifacts/`.
- Preserves existing directories that Git does not ignore.
- Moves and links existing directories that Git ignores.
- Links a missing directory to an empty destination so the first build writes to the working disk.

A fresh checkout has a `target` or `build` symlink to an empty directory. A check such as `[ -d build ] || …` can mistake the directory for completed build output. Run builds unconditionally.

`node_modules` and `.venv` are never moved by `--auto`. Where the workspace has no working disk, `--auto`, `--repair`
and `--seed` exit with status 0 and do nothing. They always exit with status 0.

## `--repair` and `--seed`

`--repair` reads only the list, so startup checks each listed link without scanning `~/repos`. Writes to the list take a
lock, so an `--auto` running at the same time is neither lost nor recorded twice. When `--repair` cannot read every
link, it leaves the list as it was, says so in the start log, and the next start tries again.

`--seed` covers links made before the list existed. It looks for `target` and `build` symlinks up to
`AF_WS_SCRATCH_AUTO_DEPTH` + 1 levels under `~/repos`, the depth `--auto` uses for a clone there. It adds the ones
pointing under `$AF_WS_SCRATCH/artifacts/` to the list and recreates their directories. When the whole scan succeeded it
leaves `~/.local/state/af-scratch/seeded` and does nothing on later starts. When a directory could not be read or a link
not recorded, it leaves no marker, and the next start scans again. At start the workspace waits for it up to
`AF_SCRATCH_SEED_TIMEOUT` seconds (default 20), then lets it finish in the background, so on that one start a link it
has not reached yet can still dangle for a while. A link made by hand deeper than that, before the list existed, is not
found: run `af-scratch <dir>` on it once.

## `--status`

```
$ af-scratch --status
/home/dev/repos/shop/target                                  412M
/home/dev/repos/app/build                                    96M
```

It lists directories whose original path is still a symlink, for original paths up to six levels deep counted from `/`
(`/home/dev/repos/shop/app/target` is six). When nothing was ever moved it prints `逃がしているものはありません。`;
when things were moved but none is linked any more, it prints nothing.

## Environment

| Variable | Effect |
|---|---|
| `AF_WS_SCRATCH` | The working disk. Set by the deployment; when it is unset, af-scratch does nothing. |
| `AF_WS_SCRATCH_AUTO=0` | Turns `--auto` off. |
| `AF_WS_SCRATCH_AUTO_DEPTH` | How many levels `--auto` looks under `<root>`. Default 3. `--seed` looks one level deeper, under `~/repos`. |
| `AF_SCRATCH_REPAIR_MAX` | How many dangling links one `--repair` recreates. Default 500. |
| `AF_SCRATCH_REPAIR_SCAN` | How many list entries one `--repair` looks at. Default 5000. |
| `AF_SCRATCH_SEED_TIMEOUT` | How many seconds the start waits for `--seed` before leaving it to the background. Default 20. |

## Exit status

| Status | Meaning |
|---|---|
| 0 | Done. `--auto`, `--repair` and `--seed` always end here. |
| 1 | No working disk (`AF_WS_SCRATCH` is unset), no argument, or a `node_modules` was named (the other directories named are still handled). Also a move or link that failed, with the shell's error, and nothing after it is handled. |

## Related

- [Recreate the workspace](../../user/workspace/recreate.md): what survives a stop, a recreate and a clean home
- [af-db](af-db.md): `af-db up --ephemeral` puts a database on the working disk
