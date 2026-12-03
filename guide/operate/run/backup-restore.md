---
audience: "Whoever protects a deployment's data and brings it back when it breaks"
source_of_truth: "`deploy/compose/backup.sh` and `restore.sh` (where they disagree, the scripts win)"
---

# Back up and restore

English | [日本語](backup-restore.ja.md)

Pack a Docker Compose deployment's data into an archive on a schedule, so you can bring it back on another host or after losing data.

## How it works

| What you do | What happens |
|---|---|
| Run `backup.sh` from cron | All of `DATA_DIR` becomes a timestamped `tar.gz`, and old generations are pruned |
| Keep `AF_MASTER_KEY` in a vault separate from the data | Someone who steals only the archive cannot read members' credentials |
| To restore, put the same key back, then run `restore.sh` | The Control Plane comes up, and each workspace returns when a member presses Start |

## What the archive holds

| Included | Not included |
|---|---|
| `control-plane.db` (tenants, members, ports, tokens) | `shared/jvm` (a large JDK that can be fetched again) |
| Each member's home (working trees, dotfiles, the encrypted `secrets.enc`) | **`AF_MASTER_KEY`** (it lives in `.env` and is left out on purpose) |
| Each member's `claude-config` (**Claude login state, in plaintext**) | |
| Caddy's certificates (so a restore does not run into Let's Encrypt's rate limits) | |

That is everything needed to restore on another host.

> [!WARNING]
> **Keep the key and the data apart, and back up both.**
>
> - The archive includes unencrypted Claude login data. Restrict access to the storage location and encrypt the archive
> - The archive also holds the client secrets of the sign-in methods tenants registered, sealed with this key. A key kept next to the data defeats the encryption
> - Lose `AF_MASTER_KEY` and every past archive becomes undecryptable
> - Leave `AF_MASTER_KEY` empty and members' credentials are stored unencrypted in their homes, and go into the archive as they are. That is for `AUTH=dev` only ([Handle the deployment keys](../secure/deployment-keys.md#add-a-key-to-a-deployment-without-one))

## Take a backup

Run `deploy/compose/backup.sh`. In production, run it from cron.

```bash
deploy/compose/backup.sh              # -> deploy/compose/backups/agent-fleet-<ts>.tar.gz
OUT_DIR=/mnt/backups KEEP=14 deploy/compose/backup.sh
```

| Setting | Meaning |
|---|---|
| `OUT_DIR` | Where archives go. Point it at another volume or remote storage. The default is `deploy/compose/backups/` |
| `KEEP` | How many generations to keep. The default is 7; `0` keeps them all |
| `--no-stop` | Takes the snapshot without stopping the Control Plane. Use it only when the caller guarantees nothing is writing |

After each run, generations beyond `KEEP` are deleted automatically.

### When your own proxy fronts it

With your own proxy in front, the `caddy` service is dropped from compose. Run `backup.sh` as usual, in cron too: it stops the services that are in compose, so only `cp` here, and starts them again afterwards. Your proxy keeps running and answers with an error while the Control Plane is down.

`backup.sh` exits non-zero without writing an archive when the Control Plane is still running after the stop, and it still tries to start the services again; if that start fails, it exits non-zero too. It never archives a database that is being written, unless you pass `--no-stop`.

### Check a backup

- `backup.sh` exits with 0, and `tar tzf <archive>` lists the files
- Members can reach the Console again afterwards: `curl -s https://<PUBLIC_DOMAIN>/healthz` prints `ok`. `backup.sh` exits non-zero when it could not start the services again, but it does not check that they answer, and a check on `CP_ADDR` alone misses a Caddy that did not come back. Behind an authentication gateway (`AUTH=proxy`) that guards `/healthz` too, sign in the way members do and check that the Console opens
- Whether it can be restored is shown only by a restore. Rehearse one on another host ([Restore](#restore))

### Effect on members

- By default `backup.sh` **stops the Control Plane (and Caddy, when it is in compose) while it tars `${DATA_DIR}`**, so that the SQLite database is consistent, then starts them again. The larger the homes, the longer the stop
- **Members' workspaces (`af-ws-*`) keep running.** They are not compose services, so the agents' work inside them carries on
- While they are stopped, Console sign-in, API relaying, and the connections through the Console (terminals, previews) do not answer. An open terminal is cut and has to reconnect

## Restore

Do this on a clean host, or on a host that lost its data.

1. Prepare `.env` and put back **the same `AF_MASTER_KEY` as the source**, from your vault
2. Run `deploy/compose/restore.sh <archive>`
3. Bring up the Control Plane and Caddy with `docker compose up -d`
4. Members (or an administrator) press **Start** on each workspace in the Console

```bash
# 1) recreate .env with the SAME AF_MASTER_KEY (from your vault)
# 2) restore the archive:
deploy/compose/restore.sh /mnt/backups/agent-fleet-<ts>.tar.gz
# 3) bring it up; Start each workspace from the Console to rehydrate containers
docker compose up -d
```

Three things to watch:

| Watch | Why |
|---|---|
| `AF_MASTER_KEY` must be the same value | With a different key, or none, members' credentials cannot be decrypted. Check the vault restore first |
| Keep **the last directory name** of `DATA_DIR` the same | The parent path may differ (`/srv` → `/mnt`, say); the Control Plane re-roots it at start. The last name must match the archive's top-level directory, or `restore.sh` refuses |
| Right after a restore there are no workspace containers | They are not compose services, so the archive does not hold them. Start has the Control Plane recreate them with the restored database's ports and tokens, and the home's `secrets.enc` and `claude-config` bring back connections and the Claude login |

> [!TIP]
> Rehearse the restore once before you need it in production. That is usually when the `DATA_DIR` name rule bites.

## Other deployment types

| Type | Backup and restore |
|---|---|
| ECS (`ecs` / `ecs-ec2`) | [Back up and restore EFS](../aws-ecs/backup.md) |
| Kubernetes | [Back up and restore on Kubernetes](../kubernetes/backup.md) |

## Related

- [Upgrade](upgrade.md): always take a backup before an upgrade
- [Handle the deployment keys](../secure/deployment-keys.md): what losing `AF_MASTER_KEY` means
