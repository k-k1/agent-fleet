---
audience: "People who want to reset their workspace's environment"
source_of_truth: "The Console's Settings > Danger zone, and Stop / Start in the workspace bar"
---

# Recreate the workspace

English | [日本語](recreate.ja.md)

When the environment is broken, you can recreate the workspace from the latest image. Within your home directory,
recreating deletes `~/repos` and keeps your logins and other files.

## Workspace reset options

| Operation | Effect |
|---|---|
| Stop and start | The latest image starts with the home directory intact. Deployments with a working disk clear `/scratch`. |
| **Recreate** | The latest image starts after deleting `~/repos`. |
| **Clean** | The latest image starts after deleting everything in the home directory except sign-ins and connections ([Data retention](#data-retention)). |

All three operations reset files outside the home directory, including `/usr`, `/opt`, and `/tmp`, to the image contents. Install additional tools under `~/.local`.

## Data retention

| | Stop → Start | Recreate | Clean home |
|---|---|---|---|
| `~/repos` (working copies, including uncommitted changes) | stays | **deleted** | **deleted** |
| `~/spaces` (your [spaces](../sessions/spaces.md), where agents work without a repository) | stays | stays | **deleted** |
| The rest of your home (`~/.local`, caches, dotfiles, `~/.af-work`, `af-db` data) | stays | stays | **deleted** |
| Logins and connections (`~/.config`, `~/.ssh`, `~/.gitconfig`, `~/.git-credentials`, `~/.claude`, `~/.claude.json`, `~/.codex`) | stays | stays | stays |
| AWS SSO, Google Cloud, agy, Grok, Kiro and opencode Console sign-ins (stored under `~/.aws`, `~/.gemini`, `~/.grok`, `~/.local`) | stays | stays | stays (only the sign-in files) |
| Claude's settings and state (`$CLAUDE_CONFIG_DIR`, saved memory included) | stays | stays | stays |
| Outside your home (`/usr`, `/opt`, `/tmp` and so on) | back to the image | back to the image | back to the image |
| `/scratch` (only on deployments with a working disk, [af-scratch](../../ref/cli/af-scratch.md)) | **deleted** | **deleted** | **deleted** |
| Running sessions | stopped (you can resume them later) | **lost** | **lost** |

> [!WARNING]
> **Recreate and Clean home delete uncommitted changes too.** Commit and push first.

## Start from the latest image

To use a new image you do not need to recreate anything. Stop the workspace from the workspace bar and start it again:
it then runs on the latest image.

- When a new image is out, the workspace bar shows **Restart needed**. Press it, then **Restart now**, to stop and start.
- To update automatically, set up [Automatic image refresh in Toolchains](toolchains.md#restart-onto-a-new-image-automatically).

## Recreate

1. Open **⚙ Settings → Danger zone**.
2. Under **Recreate the workspace**, press **Recreate**.
3. Review which data is retained and deleted, then press **Recreate** in the confirmation dialog.

![The "Recreate the workspace?" confirmation. It says logins/connections and the home outside ~/repos are kept, and running sessions and cloned repositories are lost](../../assets/ws-recreate-en-light.webp)

After the recreate, clone your repositories again.

## Clean home

Recreate deletes only `~/repos`, so it does not help when the cause sits elsewhere in your home: a tool you installed
in `~/.local` is broken, or a cache or dotfile has gone wrong. For that, use **Clean** under **Clean home** on the same tab.

Try **Recreate** first, and clean home only when that does not fix it. The logins and connections you made in the Console
keep working after a clean. A sign-in you made directly in another tool is deleted when that tool keeps it in a folder the
table above does not list.

Kiro and opencode keep their sign-in in the same database as their conversations, so a clean keeps that database, and the
conversations in it, whole.

## Troubleshooting

### There is no Danger zone tab

This deployment cannot recreate the workspace or clean its home, because the home is somewhere the Control Plane
cannot reach. Stop and Start still work from the workspace bar.

### The recreate takes a long time

On some deployments it takes a few minutes. Meanwhile the workspace shows as starting, with
**Removing what Recreate / Clean home deletes from your home…**.

### "Recreate / Clean home did not finish, so the workspace was left stopped"

Deleting the files, or the start after it, failed, and the workspace is stopped. Read the reason shown, then start the
workspace again or recreate it again.

## Related

- [Choose your toolchains](toolchains.md)
- [See your machine and its usage](machine.md): free up space on the home disk
