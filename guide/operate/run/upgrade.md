---
audience: "Whoever moves a deployment to a new release"
source_of_truth: "`deploy/compose/update.sh`, `control-plane/version_info.go` (the new-release notice), `deploy/compose/docker-compose.yml`, the ECS runbook and `deploy/aws/ecs/update.sh` (where they disagree, the runbook and the script win)"
---

# Upgrade

English | [日本語](upgrade.ja.md)

Upgrade a deployment and move member workspaces to the new image. Use the procedure for the deployment type.

| Type | Runbook |
|---|---|
| Docker Compose | [Upgrade Docker Compose](#upgrade-docker-compose) below |
| ECS (`ecs` / `ecs-ec2`) | [Upgrade on ECS](../aws-ecs/upgrade.md) |
| Kubernetes | [Upgrade the CP](../kubernetes/upgrade.md) |

## Prerequisites

- **Always take a backup.** A schema the new release migrated cannot be read by the old Control Plane. If something goes wrong, restore from the backup rather than going back to the old image ([Back up and restore](backup-restore.md)).
- Check the release notes for incompatible changes.
- Schema migrations are built into the Control Plane and run at start. There is nothing to run by hand.

## Upgrade Docker Compose

`update.sh`, in the same directory as `docker-compose.yml`, does it in one run.

```bash
./update.sh                    # to the latest release
AF_VERSION=0.54.0 ./update.sh  # to a named release
./update.sh --dry-run          # show what it would do; take no backup, change nothing
```

| Step | What it does |
|---|---|
| 1 | Resolves the target version and **refuses a downgrade**. Going back means restoring a backup. It also refuses when the running Control Plane is not on the `VERSION` in `.env`. |
| 2 | Fetches the target release's bundle (checked against its `SHA256SUMS`) and compares it with your files. **It stops if the release changed `docker-compose.yml`, `docker-compose.macos.yml` or `Caddyfile`, or added a key to `.env.example`**. |
| 3 | Pulls the new control plane, proxy and workspace images, and prepares the new `.env` next to the old one. A failure here changes nothing. |
| 4 | Stops `cp` and `caddy` (Caddy only if it was running, including when enabled via a profile) and runs `backup.sh --no-stop`. **It stops if either fails, or if you interrupt it, and starts the services again**. |
| 5 | Installs the new `.env` (`VERSION` and, when applicable, `WS_IMAGE` and `COMPOSE_PROFILES`) and runs `docker compose up -d`. |
| 6 | Waits for `/healthz`, checks that the Control Plane runs the new tag (it fails otherwise), and lists the running workspaces. |

- **A first run from an older install:** a bundle from before `update.sh` existed does not contain it. Download the latest bundle with its `SHA256SUMS`, check it, and take the script out of it before running it:

  ```bash
  V=<latest>; B=https://github.com/k-k1/agent-fleet-dist/releases/download/v$V
  curl -fsSLO "$B/agent-fleet-$V.tar.gz" && curl -fsSLO "$B/SHA256SUMS" \
    && grep " agent-fleet-$V.tar.gz\$" SHA256SUMS | sha256sum -c - \
    && tar xzf "agent-fleet-$V.tar.gz" --strip-components=1 "agent-fleet-$V/update.sh"
  # macOS: shasum -a 256 -c - in place of sha256sum -c -
  ```
- **`WS_IMAGE`** is rewritten only when it is the shipped workspace image of the version you are leaving (`<REGISTRY>/workspace:<old version>`). A custom `WS_IMAGE` is left alone, and `update.sh` says so: point it at the image your members should get, and pull or build it yourself.

### Release bundle changes

When a release changes the bundle, `update.sh` stops before taking the backup. It prints the release changes and saves the new bundle under `.update/`. Apply those changes to the local files, then run `AF_VERSION=<v> ./update.sh --bundle-reviewed`.

When upgrading to the bundle that introduces the Caddy profile, apply the new Compose file and copy the new `update.sh` and `backup.sh` before re-running the upgrade. If bundled Caddy handles TLS, set `COMPOSE_PROFILES=caddy` in `.env` or add `caddy` to the existing list, for example `COMPOSE_PROFILES=caddy,egress`. Keep Caddy running during preparation so the script can detect it. If an external proxy handles TLS, stop any running Caddy and omit `caddy` from the list, leaving `COMPOSE_PROFILES=` when there are no other profiles.

Files that already match the new release or that did not change in that release do not interrupt the upgrade. If the installed release’s bundle is unavailable, the script cannot distinguish local edits from release changes. It lists every difference and identifies new `.env.example` keys by comparing with the `.env.example` in the script’s directory.

### Runtime constraints

- It never stops a workspace. They stay on the old image until their members restart them ([Move workspaces onto the new image](#move-workspaces-onto-the-new-image)).
- If the stack was started with `-f docker-compose.yml -f docker-compose.macos.yml`, it recreates it with the same files (unless you set `COMPOSE_FILE` yourself), and stops before changing anything when one of those files is gone. It runs on the bash 3.2 a Mac ships, `backup.sh` included.
- A running Caddy is quiesced and brought back with the Control Plane, including when you started it with `--profile caddy`. If `.env` has no `COMPOSE_PROFILES` assignment, the script adds `COMPOSE_PROFILES=caddy` so later starts also include it. An explicit value, even an empty one, is preserved.
- The `.env` file supports leading whitespace and `export`. Use `KEY=value` without spaces around `=`.
- `backup.sh` reads `DATA_DIR` as text. Secrets containing characters such as `;` or `(` do not affect parsing.
- `update.sh` edits `.env` line by line and rejects multiline quoted values. Set `VERSION` and `WS_IMAGE` manually in this case.
- The script rejects a symbolic link as `DATA_DIR` because `backup.sh` would archive the link without the data.
- The script stops before making changes if the shell and `.env` disagree on `DATA_DIR`, or if the Control Plane mounts data from a different location (for example, `WS_DATA` points elsewhere). This prevents a backup of the wrong directory.
- It only moves release installs. With `VERSION=dev` (built from source) it refuses; update the checkout and rebuild instead.
- If `docker compose up -d` fails after `.env` was rewritten, run `update.sh` again: it says the Control Plane is not on `VERSION` and tells you to run `docker compose up -d`; the backup it took is named in the failure message.
- When the new bundle carries newer `update.sh`, `backup.sh`, `restore.sh` or `load-images.sh`, it says so at the end. Copy them from the bundle when convenient.
- To mirror the bundle (a closed network), set `AF_DIST_URL_BASE` with `AF_VERSION`; the layout is `<base>/v<version>/agent-fleet-<version>.tar.gz` and `SHA256SUMS`.

### Manual upgrade

To upgrade without `update.sh`, back up the deployment, set `VERSION` in `.env` to the new tag, fetch or build the images, and run `docker compose up -d`. Include `caddy` in `COMPOSE_PROFILES` first if bundled Caddy handles TLS.

```bash
./backup.sh
# edit .env: VERSION=<new tag>, and point WS_IMAGE at the matching workspace tag
# (WS_IMAGE is an independent variable — it is not derived from VERSION)
docker compose pull            # or rebuild: docker compose build
# the workspace image is not a compose service — pull/rebuild it separately:
docker pull <WS_IMAGE>         # or rebuild: docker build -t <WS_IMAGE> ../../workspace
docker compose up -d
```

- Images come from GHCR (`ghcr.io/k-k1/agent-fleet/*`), resolved from `REGISTRY` and `VERSION`. No registry login is needed.
- **The workspace image is not a compose service.** `docker compose pull` does not fetch it, so `docker pull` it separately or rebuild it. `WS_IMAGE` is a separate variable, not derived from `VERSION`; point it at the matching tag.
- `docker compose up -d` does not touch running workspaces, and a Docker restart keeps the environment they were created with. After upgrading (and after changing `AF_WS_WORKLOAD_AWS`), stop and start each workspace ([Move workspaces onto the new image](#move-workspaces-onto-the-new-image)).
- On a cloud VM, check the protection of the host's cloud identity afterwards ([Configure deployment security controls](../secure/controls.md#restrict-access-to-host-cloud-credentials)).
- The native package is in [Update the native package](../native/update.md).

## Upgrade ECS

`deploy/aws/ecs/update.sh` does it in one run: it pushes the images to ECR, deploys the ingress stack with only `ImageTag` changed (and `McpCatalog` when `--mcp-catalog` is given), and waits for the Control Plane service to roll over. The AWS CloudShell command passes `--mcp-catalog off` when `AF_INSTALL_MCP_CATALOG=off` is set ([Build from AWS CloudShell](../aws-ecs/install.md#build-from-aws-cloudshell)).

| Component or requirement | Upgrade behavior |
|---|---|
| Required stack updates | `update.sh` checks this first and stops before touching anything. It prints the standalone `aws cloudformation deploy` command; run it, then run `update.sh` again. |
| Data stack | `update.sh` does not update this stack. It detects, read-only, a `Persistence=retain` deployment with no daily EFS backup, warns, and prints the change-set commands. The procedure is in [Check that the EFS backup exists](../aws-ecs/upgrade.md#check-that-the-efs-backup-exists). |
| Network stack (`00-network`) | `update.sh` does not update this stack. Update it by hand. Deploying the new template with its defaults makes its S3 endpoint deny every S3 request from workspaces that have not restarted yet (AccessDenied). Schedule a maintenance window in which every running workspace restarts. The procedure is in [Upgrade from v0.34.x](../aws-ecs/upgrade.md#upgrade-from-v034x). |
| `ecs-ec2` slot launch template | Existing slots only get it when they are replaced ([Replace and stop slots](../aws-ecs/slot-maintenance.md#outdated-slots)). |

### EFS backup warning

When the data stack has no daily EFS backup, every section of the Console's admin screens shows a notice for deployment administrators.
It starts "This deployment keeps member data on EFS (Persistence=retain) but its data stack has no daily EFS backup".

- `update.sh` records its finding in the ingress stack's `EfsBackup` parameter, and the notice clears once a run confirms the data stack has the backup.
- When `update.sh` cannot read the data stack, it keeps the previous finding, so the notice stays until a run confirms the fix.
- A deployment where nothing has ever been recorded shows no notice.
- The same check runs on its own as `deploy/aws/ecs/efs-backup-check.sh`. It exits with status 0 only when the backup exists or the deployment needs none (`Persistence=delete`).

## New release notifications

A Docker Compose, ECS or Kubernetes deployment otherwise learns about a release only from the release notes. The Control Plane can look it up for you:

- Now and then (once every six hours at most) it asks `https://github.com/k-k1/agent-fleet-dist/releases/latest` which release is latest. That is the same address `update.sh` and the installers use; it needs no token. Setting `AF_DIST_REPO` in the Control Plane's own environment changes the repository it asks (the variable `update.sh` reads when you run it does not reach the running Control Plane).
- When that release is newer than the version this Control Plane runs, the **deployment administrator**, and nobody else, gets a notice in the Console. It names the release, links its release notes, and links this page's runbook for the deployment's type. On Docker Compose it also says to run `./update.sh`.
- The notice appears once per release in each browser, and **Admin → Deployment → New releases** always shows the current state.
- A failed lookup (no route to GitHub, a rate limit) changes nothing on screen, keeps the last answer it had, and leaves one line in the Control Plane's log. It is not retried before the next six-hour round. A deployment that has never reached GitHub shows nothing at all.
- The native deployment is left out: its launcher already stages updates, and the Console shows them.

To turn it off, clear **Tell deployment administrators when a newer release is out** under **Admin → Deployment → New releases**. With it cleared the Control Plane makes no request at all, which suits a closed network and a deployment that pins its version on purpose. Each change is recorded in the audit log as `release_notice.set`.

## Move workspaces onto the new image

Running workspaces do not update by themselves. They get the new image the next time they are created.

| How | What happens |
|---|---|
| The member stops and starts the workspace in the Console | The container is recreated with the new image and environment. Members on an old workspace see the "**Restart needed**" badge, so they choose when to stop. |
| The member turns on "**Automatic image refresh**" | The workspace restarts onto the new image when idle ([Restart onto a new image automatically](../../admin/resources/idle-stop.md#restart-onto-a-new-image-automatically)). |

What a deployment administrator should know about automatic refresh:

- How long it must be quiet is a tenant limit. The deployment default is `AF_IMAGE_REFRESH_QUIET`, 15 minutes; `0` turns it off.
- It honours every idle-stop activity signal, including those held by another Control Plane replica.
- It restarts, never recreates, and tries each image once per workspace. If the start fails, the workspace stays stopped.
- Each time, the audit log gets `workspace.image_refresh` and the member gets one notification.

### Before relying on definitions from the MCP catalog

A tenant definition distributed from the MCP catalog is pinned to the Registry entry's URL and sign-in server ([What a definition from the catalog keeps](../../admin/mcp-distribute.md#what-a-definition-from-the-catalog-keeps)). An Agent keeps to that pin only when it also asks the Control Plane for the live pin before each token exchange and renewal. No release up to v0.56.0 has either, so such an Agent treats a pinned definition as an ordinary tenant definition: its sign-ins are not held to the pinned server, and it can keep renewing at an old one for as long as that server accepts its refresh token. A workspace image built from source between releases may use the pin it fetched but not ask the Control Plane for the live pin at an exchange or renewal, so it can renew at the old issuer until it fetches the change.

The upgrade order stays as above: the Control Plane first, then each workspace at its next start. **Stop and start every running workspace whose Agent has no live pin check before you distribute from the catalog, or before relying on definitions already distributed.** Before the first distribution, you can instead keep `AF_MCP_CATALOG=off` while older Agents remain. It stops new distributions and adoptions (and the rest of the catalog, see [The MCP catalog](../secure/mcp.md#the-mcp-catalog)), but definitions already distributed still reach older Agents, so once you have distributed, it is no substitute for the restart. A stopped workspace takes the new image at its next start and needs nothing. How a rollback of the Control Plane differs is in [Limits of definitions distributed from the catalog](../secure/mcp.md#limits-of-definitions-distributed-from-the-catalog).

To tell whether any remain, compare the image a running workspace was started from, or the output of `workspace-agent --version` inside it, with the first release after v0.56.0. A build from source can report `dev` or a version of its own, so check that the source it was built from includes the live pin check. These point at candidates, but do not read the Agent's version:

| Where | What it shows |
|---|---|
| Any deployment | The "**Restart needed**" badge compares what a workspace started from with what it would start from now. It does not appear when that cannot be compared. |
| ECS | `update.sh` lists the running workspaces after an update ([Lists the running workspaces](../aws-ecs/upgrade.md#lists-the-running-workspaces)); it does not check their images. |
| Kubernetes | The Console marks a workspace as stale when what it started from differs from what it would start from now ([Upgrade the CP](../kubernetes/upgrade.md#upgrade)). |
| Docker Compose | `WS_IMAGE` sets the image of the next start only: point it at the new release's workspace image, then restart the running workspaces. |

## Related

- [Back up and restore](backup-restore.md)
- [Install on a restricted network](air-gapped.md): preparing images on a host that cannot reach a registry
