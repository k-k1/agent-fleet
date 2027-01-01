---
audience: "Whoever protects a deployment's data and brings it back when it breaks"
source_of_truth: "`deploy/compose/backup.sh` and `restore.sh` (where they disagree, the scripts win)"
---

# Back up and restore

English | [日本語](backup-restore.ja.md)

Back up the entire `DATA_DIR` of a Docker Compose deployment on a schedule to a timestamped `tar.gz` archive. After data loss, restore the archive on the original host or on another host.

## Backup contents

| Included | Not included |
|---|---|
| `control-plane.db` (tenants, members, ports, tokens) | `shared/jvm` (a large JDK that can be fetched again) |
| Each member's home (working trees, dotfiles, the encrypted `secrets.enc`) | **`AF_MASTER_KEY`** (it lives in `.env` and is left out on purpose) |
| Each member's `claude-config` (**Claude login state, in plaintext**) | |
| Caddy's certificates (so a restore does not run into Let's Encrypt's rate limits) | |

That is everything needed to restore on another host.

> [!WARNING]
> **Back up the data and the key separately. Keep the key in a vault separate from the data.**
>
> - The archive includes unencrypted Claude login data. Restrict access to the storage location and encrypt the archive.
> - The archive also holds the client secrets of the sign-in methods tenants registered, sealed with this key. A key kept next to the data defeats the encryption.
> - Lose `AF_MASTER_KEY` and every past archive becomes undecryptable.
> - Leave `AF_MASTER_KEY` empty and members' credentials are stored unencrypted in their homes, and go into the archive as they are. That is for `AUTH=dev` only ([Manage deployment keys](../secure/deployment-keys.md#add-a-key-to-an-existing-deployment)).

## Take a backup

Run `deploy/compose/backup.sh`. In production, run it from cron.

```bash
deploy/compose/backup.sh              # -> deploy/compose/backups/agent-fleet-<ts>.tar.gz
OUT_DIR=/mnt/backups KEEP=14 deploy/compose/backup.sh
```

| Setting | Meaning |
|---|---|
| `OUT_DIR` | Where archives go. Point it at another volume or remote storage. The default is `deploy/compose/backups/`. |
| `KEEP` | How many generations to keep. The default is 7; `0` keeps them all. |
| `--no-stop` | Takes the snapshot without stopping the Control Plane. Use it only when the caller guarantees nothing is writing. |

After each run, generations beyond `KEEP` are deleted automatically.

### Deployments with an external reverse proxy

With your own proxy in front, stop Caddy if it was running and remove `caddy` from `COMPOSE_PROFILES` in `.env`. Keep other profiles such as `egress` if you use them. Run `backup.sh` as usual, in cron too. It stops and restarts `cp`. Your proxy keeps running and answers with an error while the Control Plane is down.

`backup.sh` exits non-zero without writing an archive when the Control Plane is still running after the stop, and it still tries to start the services again; if that start fails, it exits non-zero too. It never archives a database that is being written, unless you pass `--no-stop`.

### Verify a backup

1. Confirm that `backup.sh` exits with status 0 and that `tar tzf <archive>` lists the archive contents.
2. Confirm that `curl -s https://<PUBLIC_DOMAIN>/healthz` returns `ok`. If an authentication gateway (`AUTH=proxy`) also protects `/healthz`, sign in through the same path as members and open the Console.
3. [Restore](#restore) the archive on another host to verify that it is usable.

`backup.sh` exits with a nonzero status if it cannot restart the services. It does not check whether they respond. Checking only `CP_ADDR` cannot detect a failure to restart Caddy.

### Effect on members

- By default `backup.sh` **stops the Control Plane (and Caddy, when running or restarting) while it tars `${DATA_DIR}`**, so that the SQLite database is consistent, then starts them again. The larger the homes, the longer the stop.
- **Members' workspaces (`af-ws-*`) keep running.** They are not compose services, so the agents' work inside them carries on.
- While they are stopped, Console sign-in, API relaying, and the connections through the Console (terminals, previews) do not answer. An open terminal is cut and has to reconnect.

## Restore

Do this on a clean host, or on a host that lost its data. To overwrite a `DATA_DIR` that is not empty (`--force`), Docker has to be running: `restore.sh` stops the Control Plane and refuses when it cannot confirm that it stopped. `restore.sh` also refuses a `DATA_DIR` it cannot list, with or without `--force`: fix its permissions, or run it as a user who can read the directory.

1. Prepare `.env` and put back **the same `AF_MASTER_KEY` as the source**, from your vault. Restore `COMPOSE_PROFILES` for the services you use. Include `caddy` if bundled Caddy handles TLS.
2. Run `deploy/compose/restore.sh <archive>`.
3. Bring up the Control Plane and any enabled profiles with `docker compose up -d`.
4. Members (or an administrator) press **Start** on each workspace in the Console.

```bash
# 1) recreate .env with the SAME AF_MASTER_KEY (from your vault)
# 2) restore the archive:
deploy/compose/restore.sh /mnt/backups/agent-fleet-<ts>.tar.gz
# 3) bring it up; Start each workspace from the Console to rehydrate containers
docker compose up -d
```

Review the following requirements and behavior before restoring.

| Item | Requirements and behavior |
|---|---|
| Matching `AF_MASTER_KEY` | With a different key, or none, members' credentials cannot be decrypted. Check the vault restore first. |
| Matching **final directory name** in `DATA_DIR` | The parent path may differ (`/srv` → `/mnt`, say); the Control Plane re-roots it at start. The last name must match the archive's top-level directory, or `restore.sh` refuses. |
| Workspace container recreation | They are not compose services, so the archive does not hold them. Start has the Control Plane recreate them with the restored database's ports and tokens, and the home's `secrets.enc` and `claude-config` bring back connections and the Claude login. |

> [!TIP]
> Test restoration before relying on it in production. Include the `DATA_DIR` directory name requirement in the test.

## After restoring a database another way

Members can permit a schedule to post to Microsoft Teams, or a session to answer mentions there, without a confirmation. A restored database also brings back permissions that a member stopped after the backup. `restore.sh` therefore has every such permission stopped at the next start, until the member gives it again.

After any other restore (a managed database, a volume or disk snapshot), suspend them yourself with `af-cp suspend-teams-permissions`, **while the Control Plane is stopped and before it starts on the restored database**.

Do the same **when you upgrade again after having run v0.61.0 or earlier on a database that a later version had used**, also when nothing was restored. v0.60.0 and earlier do not know the permissions, and v0.61.0 does not know those for replies, so they stay in place when a member edits the schedule or disconnects Teams. Run the command with the newer image, before its Control Plane starts for the first time.

> [!WARNING]
> Run it with the image you are about to start, never a newer one: the command migrates the database to its own version.
> Images up to v0.60.0 have neither these permissions nor the command, and would start a whole Control Plane instead. When you go back to one of them, skip the command then, and run it when you upgrade again.

It uses the Control Plane's own settings, so run it as a one-off in its place. Success prints `suspended N permissions to post to Teams …` and exits with status 0. On any other result, do not start the Control Plane until the command succeeds. If Microsoft Teams is not used, N is 0.

**Docker Compose**

```bash
# in deploy/compose, with VERSION in .env set to the version you are about to start
docker compose stop cp
docker compose run --rm cp suspend-teams-permissions && docker compose up -d
```

**ECS**

Keep the Control Plane service at a desired count of 0 until the task has stopped with exit code 0. The task definition must point at the restored database. The output is in the Control Plane's log group.

```bash
aws ecs run-task --cluster <cluster> --launch-type FARGATE \
  --task-definition <the Control Plane task definition you are about to start> \
  --network-configuration 'awsvpcConfiguration={subnets=[<private subnet>],securityGroups=[<Control Plane security group>]}' \
  --overrides '{"containerOverrides":[{"name":"cp","command":["suspend-teams-permissions"]}]}'
```

**Kubernetes**

Keep the Deployment at 0 replicas. This starts one pod with the Deployment's settings and database connection, and without the data disk.

```bash
CP_IMAGE=<registry>/control-plane:<version you are about to start>
kubectl -n "$PREFIX-cp" get deployment af-cp -o json | jq --arg image "$CP_IMAGE" '
  {apiVersion: "v1", kind: "Pod",
   metadata: {name: "af-cp-suspend-teams", namespace: .metadata.namespace},
   spec: (.spec.template.spec
     | .restartPolicy = "Never"
     | .volumes |= map(if .name == "data" then {name, emptyDir: {}} else . end)
     | .containers |= map(if .name == "cp"
         then .image = $image | .args = ["suspend-teams-permissions"]
              | del(.readinessProbe, .livenessProbe, .startupProbe, .ports)
         else . end))}' | kubectl create -f -
kubectl -n "$PREFIX-cp" wait --for=jsonpath='{.status.phase}'=Succeeded pod/af-cp-suspend-teams --timeout=180s
kubectl -n "$PREFIX-cp" logs af-cp-suspend-teams -c cp     # "suspended N permissions ..."
kubectl -n "$PREFIX-cp" delete pod af-cp-suspend-teams
```

### Restored homes

A restored workspace home can likewise bring back a Teams sign-in the member had disconnected. Ask members to check **Settings → Connections → "Microsoft Teams"** after such a restore.

## Other deployment types

| Type | Backup and restore |
|---|---|
| ECS (`ecs` / `ecs-ec2`) | [Back up and restore EFS](../aws-ecs/backup.md) |
| Kubernetes | [Back up and restore on Kubernetes](../kubernetes/backup.md) |

## Related

- [Upgrade](upgrade.md): always take a backup before an upgrade
- [Manage deployment keys](../secure/deployment-keys.md): what losing `AF_MASTER_KEY` means
