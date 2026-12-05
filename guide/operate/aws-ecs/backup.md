---
audience: "a deployment administrator of an AWS ECS deployment who restores members' homes and Claude state from EFS backups"
source_of_truth: "`deploy/aws/ecs/cfn/10-data.yaml` (`EfsBackup*`), `deploy/aws/ecs/update.sh` and `efs-backup-check.sh`, and the AWS Backup documentation"
---

# Back up and restore EFS

English | [日本語](backup.ja.md)

Configure daily backups of ECS member data on EFS and restore deleted or corrupted files.
This applies to `Persistence=retain` deployments only.

## Backup and recovery

With `Persistence=retain`, `10-data` creates an EFS backup vault and a daily backup plan. On an existing deployment, use a change set to add the four `EfsBackup*` resources. Stacks that predate the Control Plane file system also gain the five `CpData*` resources.

An on-demand backup adds a recovery point, for example before an upgrade. For a single-member restore, AWS Backup writes to a new directory on the same file system. Move the restored files back to their original location separately.

## Backup scope

`Retain` only means the file system outlives a deleted stack. What it holds is lost the moment something inside a **running** file system is deleted or overwritten.

| Runtime | Data on EFS |
|---|---|
| `ecs` | Every member's home (`/home/<membership>`) and Claude state (`/claude-config/<membership>`) |
| `ecs-ec2` | The Claude state and the kept dotfiles (`/home-keep/<membership>`); the home itself is on EBS |
| Both | On a file system of its own (`CpDataFileSystem`), the Control Plane's data root: the internal git provider's repositories and their LFS objects. For anything a member pushed only there, this is the only copy |

So under `Persistence=retain`, `10-data` also declares:

| Resource | Purpose |
|---|---|
| `EfsBackupVault` | Vault `<data stack>-efs-<8 hex digits of the stack id>` (e.g. `af-ecs-data-efs-1a2b3c4d`; the stack output `EfsBackupVaultName`). `DeletionPolicy: Retain`; AWS refuses to delete a vault that still holds recovery points. Vault names stop at 50 characters, so under `retain` the data stack name is limited to 37 (`standup.sh` checks) |
| `EfsBackupPlan` | One rule, daily at 17:00 UTC (02:00 JST), each point kept `EfsBackupRetentionDays` (default **7**, the same as RDS) |
| `EfsBackupSelection` + `EfsBackupRole` | The members' file system and the Control Plane's (`CpDataFileSystem`), backed up with the AWS-managed backup and restore policies |

- `Persistence=delete` creates none of it.
- Backups are incremental after the first full copy, and crash-consistent (taken while workspaces are running).
- **Nothing is ever restored automatically.** A restore is always one of the steps below.

### Backup vault retention

- `teardown.sh` without `--purge-retained` keeps it, and so does switching a stack from `retain` to `delete`.
- The vault name includes the stack ID, so a later deployment with the same stack name avoids a naming conflict with it, and `teardown.sh` lists every `<data stack>-efs-*` vault in its plan and sweep, whatever the persistence.
- One case still collides: switching the **same** stack `retain` → `delete` → `retain` (the stack id is unchanged). Delete the kept vault first ([Tear a deployment down](teardown.md#9-delete-what-a-retain-deployment-kept)).

## Turn backups on for a running deployment

`update.sh` does not touch `10-data`, so backups arrive only when that stack is updated by hand. Without `--parameter-overrides`, every parameter keeps its current value. Create the change set without executing it, read it, then execute it.

```bash
aws cloudformation deploy --stack-name af-ecs-data --template-file cfn/10-data.yaml \
  --capabilities CAPABILITY_AUTO_EXPAND CAPABILITY_IAM --no-execute-changeset \
  --profile <p> --region <r>
# the command prints the change set's ARN
aws cloudformation describe-change-set --change-set-name <arn> \
  --query 'Changes[].ResourceChange.[Action,LogicalResourceId,Replacement]' --output table \
  --profile <p> --region <r>
aws cloudformation execute-change-set --change-set-name <arn> --profile <p> --region <r>
aws backup list-backup-plans --query "BackupPlansList[].BackupPlanName" \
  --profile <p> --region <r>   # af-ecs-data-efs-daily
```

> [!WARNING]
> Execute only if the change set is one of these shapes, and nothing else, in particular no `Modify` or `Replacement` of `FileSystem` or `Db`:
>
> - No vault yet (`no-vault`): *Add* of the four `EfsBackup*` resources
> - A plan that does not select every file system (`no-plan`): *Modify* of `EfsBackupSelection`, possibly as a replacement (the recovery points stay in the vault)
> - Either one, on a data stack older than the Control Plane's file system: also *Add* of the five `CpData*` resources. Copy the readable repositories out before that upgrade ([The Control Plane's data root](upgrade.md#the-control-planes-data-root))
>
> A stack update moves the live file system to whatever `EfsThroughputMode` says (see the warning in `10-data.yaml`), and any `Replacement` there is a new, empty file system.

### The notice in the admin screen

`update.sh` and `standup.sh` write the data stack's state into `30-ingress`'s `EfsBackup` parameter.

| Value | Meaning |
|---|---|
| `present` | Backups exist |
| `missing` | `retain` without backups. On `ecs` / `ecs-ec2` every section of the Admin screen shows a notice to super_admins |
| `off` | Not `retain` |
| empty | Never filled; nothing is shown |

- The Control Plane receives it as `AF_EFS_BACKUP`. It reads an environment variable, never CloudFormation or AWS Backup, so no permission is involved.
- The notice is only as fresh as the last `update.sh`. After executing the change set above, run `update.sh` once more to clear it.
- An unreadable data stack leaves the parameter as it was.

## Run an on-demand backup

Before an upgrade, or before touching someone's home by hand. For the Control Plane's repositories, run the same job with `CpDataEfsId` in place of `EfsId`.

```bash
EFS=$(aws cloudformation describe-stacks --stack-name af-ecs-data \
  --query "Stacks[0].Outputs[?OutputKey=='EfsId'].OutputValue" --output text)
ROLE=$(aws cloudformation describe-stack-resource --stack-name af-ecs-data \
  --logical-resource-id EfsBackupRole --query StackResourceDetail.PhysicalResourceId --output text)
VAULT=$(aws cloudformation describe-stacks --stack-name af-ecs-data \
  --query "Stacks[0].Outputs[?OutputKey=='EfsBackupVaultName'].OutputValue" --output text)
ACCT=$(aws sts get-caller-identity --query Account --output text)
aws backup start-backup-job --backup-vault-name "$VAULT" \
  --resource-arn "arn:aws:elasticfilesystem:<r>:$ACCT:file-system/$EFS" \
  --iam-role-arn "arn:aws:iam::$ACCT:role/$ROLE" --lifecycle DeleteAfterDays=7
```

## Pick a recovery point

Newest last.

```bash
aws backup list-recovery-points-by-backup-vault --backup-vault-name "$VAULT" \
  --query 'sort_by(RecoveryPoints,&CreationDate)[].[CreationDate,Status,RecoveryPointArn]' --output text
```

## Restore one member's directory

This section and the next are for the members' file system (`EfsId`). The Control Plane's repositories are restored differently: [Restore the Control Plane's repositories](#restore-the-control-planes-repositories).

AWS Backup never restores over live data. A restore into the same file system lands under a new top-level directory, `/aws-backup-restore_<timestamp>/`, beside the originals, keeping the paths below it. Up to five paths per job.

The paths depend on the runtime ([Backup scope](#backup-scope)): `/claude-config/<membership>` and `/home-keep/<membership>` on `ecs-ec2`, `/claude-config/<membership>` and `/home/<membership>` on `ecs`.

```bash
aws backup start-restore-job --recovery-point-arn <rp-arn> \
  --iam-role-arn "arn:aws:iam::$ACCT:role/$ROLE" --resource-type EFS \
  --metadata '{"file-system-id":"<efs-id>","newFileSystem":"false","Encrypted":"true",
    "PerformanceMode":"generalPurpose",
    "ItemsToRestore":"[\"/claude-config/<membership>\",\"/home-keep/<membership>\"]"}'
aws backup describe-restore-job --restore-job-id <id>    # wait for COMPLETED
```

The restored copy is outside every access point, so no workspace can see it. Putting it back needs a mount of the file system root. The template provides one role for that: the home task's (`HomeOpsEfsRoleArn`, an output of `10-data`), which the file system policy allows to mount the root with IAM authorization and TLS. A task role without an EFS client grant of its own fails to mount.

So the copy-back runs as a one-off Fargate task built from the home task's definition, `af-<ingress stack>-home-ops`, which already has that role and the volume (the root `/` at `/mnt/efs`, transit encryption and IAM authorization on). It needs a definition of its own: the image's entrypoint is the Control Plane, and `--overrides` replaces the command but never the entrypoint. The image's `sh` is dash, so the scripts must be plain POSIX `sh` (no `<(…)`, no arrays). `TD` keeps the exact revision registered here, so `runops` and the cleanup never pick up another deployment's or another run's definition.

```bash
INGRESS=<ingress stack>
aws ecs describe-task-definition --task-definition "af-$INGRESS-home-ops" --query taskDefinition \
  | jq --arg f "af-$INGRESS-restore" '{family: $f, taskRoleArn, executionRoleArn, networkMode,
         requiresCompatibilities, cpu, memory, runtimePlatform, volumes,
         containerDefinitions: [.containerDefinitions[0]
           | {name: "ops", image, essential, user, mountPoints, logConfiguration,
              entryPoint: ["sh", "-c"]}]}' > restore-td.json
TD=$(aws ecs register-task-definition --cli-input-json file://restore-td.json \
  --query 'taskDefinition.taskDefinitionArn' --output text); echo "$TD"
```

Set the restore's inputs once, in the same shell. `runops` checks them and hands them to the task as environment variables, never as shell code, so the scripts below are used as they are on both runtimes.

```bash
M=<membership>; TS=<ts>                  # the restore lands in /aws-backup-restore_<ts>
DIRS="claude-config home-keep"           # ecs: DIRS="claude-config home"
```

`runops <script> <label>` runs a script file in the task as root and waits until the task has stopped. The label names one attempt (`swap-1`, `rollback-1`, …) and makes the request's client token: running the same command again after an unclear answer returns the task that attempt already started instead of starting a second one, and a new attempt takes a new label. The label is also the task's `startedBy`. ECS keeps the token only until 24 hours after the first request or 1 hour after that task stopped, whichever comes first, so note when you first ran each label. The task runs in the private subnets (the `PrivateSubnets` output of `00-network`) with the home task's security group (the `HomeOpsSgId` output of `10-data`; the workspace security group no longer reaches the file system once `EfsWorkspaceIngress=deny`). The cluster is the `ClusterName` output of `20-platform`. The script's output goes to the log group `/af/<ingress stack>/ws`, stream `home-ops/ops/<task id>`.

```bash
runops() {
  case "$2" in ""|*[!A-Za-z0-9_-]*) echo "usage: runops <script> <label>"; return 2 ;; esac
  [ -r "$1" ] && s=$(cat "$1") && [ -n "$s" ] || { echo "cannot read $1: no task started"; return 2; }
  case "$M" in ''|[!A-Za-z0-9]*|*[!A-Za-z0-9_-]*) echo "bad M: no task started"; return 2 ;; esac
  case "$TS" in ''|*[!A-Za-z0-9-]*) echo "bad TS: no task started"; return 2 ;; esac
  case "$DIRS" in "claude-config home-keep"|"claude-config home") ;; *) echo "bad DIRS: no task started"; return 2 ;; esac
  tok=$(printf '%s\n' "$TD" "$M" "$TS" "$2" | sha256sum | cut -c1-64)
  T=$(aws ecs run-task --cluster <cluster> --launch-type FARGATE --task-definition "$TD" \
    --client-token "$tok" --started-by "$2" \
    --network-configuration 'awsvpcConfiguration={subnets=[<subnet-a>,<subnet-b>],securityGroups=[<home-ops sg>],assignPublicIp=DISABLED}' \
    --overrides "$(jq -n --arg s "$s" --arg m "$M" --arg ts "$TS" --arg d "$DIRS" \
      '{containerOverrides: [{name: "ops", command: [$s], environment: [
         {name: "M", value: $m}, {name: "TS", value: $ts}, {name: "DIRS", value: $d}]}]}')" \
    --query 'tasks[0].taskArn' --output text) && [ -n "$T" ] && [ "$T" != None ] \
    || { echo "not known whether a task started ($2, first tried $(date -u +%FT%TZ))"; return 5; }
  echo "task ${T##*/}, log stream home-ops/ops/${T##*/}"
  opswait
}
# opswait: find out how the task in $T ended. It never starts anything; run it again after a 3.
opswait() {
  aws ecs wait tasks-stopped --cluster <cluster> --tasks "$T" \
    || { echo "task ${T##*/}: not known to have stopped: run opswait again"; return 3; }
  st=$(aws ecs describe-tasks --cluster <cluster> --tasks "$T" \
    --query 'tasks[0].[lastStatus, containers[0].exitCode]' --output text) \
    || { echo "task ${T##*/}: could not read its result: run opswait again"; return 3; }
  set -- $st
  [ "$1" = STOPPED ] || { echo "task ${T##*/}: $1: run opswait again"; return 3; }
  echo "task ${T##*/} exit $2"
  case "$2" in 0) return 0 ;; 4) return 4 ;; None) return 2 ;; *) return 1 ;; esac
}
```

**Anything other than 0 means stop.** Run nothing else on these directories, do not start the workspace, and find out what happened first:

| Exit status | Meaning | Diagnostic action |
|---|---|---|
| 1 | The script failed part way. | Read the log. For `swap.sh`, roll back (step 3). |
| 2 | Nothing ran: `runops` refused before `run-task`, or the container never started. | Read the message, or the task's `stoppedReason`. |
| 3 | Not known yet: the waiter gave up after 10 minutes, or the task's result could not be read. | Run `opswait` until it returns another exit status. |
| 4 | `swap.sh` refused before changing anything. | See step 2. |
| 5 | Not known whether `run-task` started a task (its answer was lost). | Within the token's validity period, rerun the same `runops` command with the same label. Past it, or when you are not sure, do not run it again: look for the task with `aws ecs list-tasks --cluster <cluster> --started-by <label>` (a stopped one is listed only for a while), set `T` to it and run `opswait`. If it is not listed, inspect the directories before anything else. |

For each directory, `swap.sh` writes a record beside it, `<membership>.restore-state`, before it changes anything: `had` when the member had the directory, `none` when they did not. `rollback.sh` reads it, so it returns every directory to how it was from any point that swap reached: it puts a moved-aside original back, and removes a directory the swap created.

1. Stop that member's workspace and ask them not to start it, so nothing writes to the directory while it is replaced.
2. Swap the directories. The script validates every directory before making changes and copies all directories before moving any live data. It preserves the backed-up ownership, which uses the access point's UID and GID.

   - For **exit status 1**, roll back using step 3, address the cause, and retry with a new label.
   - For **exit status 4**, the script made no changes. The restored copy is missing, or an earlier restore left a state file or a `.before-restore` directory. The state file belongs to the earlier restore, and the member may have written to the directories since then. Wait until you inspect the directories before rolling back.

   After exit status 4, inspect the directories. Either roll back the earlier restore using step 3, or use `discard.sh` to remove the earlier restore's leftover files and keep the current directories. Then retry the swap with a new label.

   ```bash
   cat > swap.sh <<'EOF'
   set -eu
   R="/mnt/efs/aws-backup-restore_$TS"
   cd /mnt/efs
   for d in $DIRS; do
     [ -d "$R/$d/$M" ] || { echo "no restored copy at $R/$d/$M"; exit 4; }
     if [ -e "$d/$M.restore-state" ] || [ -e "$d/$M.before-restore" ]; then
       echo "$d/$M: an earlier restore is not rolled back or discarded"; exit 4
     fi
   done
   for d in $DIRS; do
     if [ -e "$d/$M" ]; then echo had > "$d/$M.restore-state"; else echo none > "$d/$M.restore-state"; fi
   done
   for d in $DIRS; do rm -rf "$d/$M.restoring"; cp -a "$R/$d/$M" "$d/$M.restoring"; done
   for d in $DIRS; do
     if [ -e "$d/$M" ]; then mv "$d/$M" "$d/$M.before-restore"; fi
     mv "$d/$M.restoring" "$d/$M"
   done
   for d in $DIRS; do echo "$d/$M: $(cat "$d/$M.restore-state")"; ls -lnd "$d/$M"; done
   EOF
   runops swap.sh swap-1
   ```

   `discard.sh` touches only an earlier restore's leftovers beside the member's directories. It keeps the restored copy and the task definition this restore uses

   ```bash
   cat > discard.sh <<'EOF'
   set -eu
   cd /mnt/efs
   for d in $DIRS; do rm -rf "$d/$M.before-restore" "$d/$M.restoring" "$d/$M.restore-state"; done
   for d in $DIRS; do ls -lnd "$d/$M"* 2>/dev/null || echo "$d/$M: absent"; done
   EOF
   runops discard.sh discard-1
   ```

3. Start the workspace and have the member confirm. If something is wrong, stop the workspace again, wait until it shows as stopped, and roll back. Start it only after `runops` has returned 0.

   ```bash
   cat > rollback.sh <<'EOF'
   set -eu
   cd /mnt/efs
   for d in $DIRS; do
     [ -e "$d/$M.restore-state" ] || continue
     rm -rf "$d/$M.restoring"
     case "$(cat "$d/$M.restore-state")" in
       had)  if [ -e "$d/$M.before-restore" ]; then rm -rf "$d/$M"; mv "$d/$M.before-restore" "$d/$M"; fi ;;
       none) rm -rf "$d/$M" ;;
       *)    echo "$d/$M.restore-state: unknown"; exit 1 ;;
     esac
     rm -f "$d/$M.restore-state"
     if [ -e "$d/$M" ]; then ls -lnd "$d/$M"; else echo "$d/$M: absent, as before"; fi
   done
   EOF
   runops rollback.sh rollback-1
   ```

4. Clean up once the member has confirmed: the moved-aside directories, the records and the restored copy. EFS bills them until they are deleted.

   ```bash
   cat > clean.sh <<'EOF'
   set -eu
   cd /mnt/efs
   for d in $DIRS; do rm -rf "$d/$M.before-restore" "$d/$M.restoring" "$d/$M.restore-state"; done
   rm -rf "aws-backup-restore_$TS"
   EOF
   runops clean.sh clean-1
   ```

5. Only after `runops clean.sh` returned 0, delete the task definition. Until then it is what `opswait` and a repeated `clean.sh` need.

   ```bash
   aws ecs deregister-task-definition --task-definition "$TD"
   aws ecs delete-task-definitions --task-definitions "$TD"
   ```

Measured on an `ecs-ec2` deployment: the restore job for one member took about 90 seconds, and the swapped-in directories matched the originals in type, owner, mode, size and path.

## Restore the whole file system

- The same command without `ItemsToRestore` restores everything into `/aws-backup-restore_<timestamp>/` on the live file system. Put back what is needed with the same one-off task, workspaces stopped.
- Restore into a new file system (`"newFileSystem":"true"`, no `file-system-id`) only when the live one itself is gone.
- Moving the deployment onto a new file system is not a template change: `EfsId` is exported to the stacks above, and the Control Plane has created access points on the old ID. Even then, copy the directories onto the file system the stacks name.

## Restore the Control Plane's repositories

The internal git repositories are on `CpDataFileSystem`, under `/cp-data/git/<tenant slug>/<repo>.git`, with each repository's LFS objects inside it (`lfs/objects/`). The member restore above does not reach them: that file system's mount targets accept NFS only from the Control Plane's security group, every mount must go through an access point, and the Control Plane's own grant covers only its access point (`/cp-data`). A restore lands under `/aws-backup-restore_<timestamp>/`, outside that access point, so the Control Plane cannot see it either.

**Never copy restored files into the Control Plane's path.** Part of every repository is in RDS: its row, its default branch, and the LFS ledger that counts its objects toward the tenant's limit. Rows can be gone even when the repository is still listed (git GC deletes the ledger row of an LFS object it removes), so a raw copy can put objects on disk that are never counted again. A restored repository always goes back by a push through the Control Plane, which writes the ledger.

1. **Restore into the same file system**, with `"file-system-id"` the data stack's `CpDataEfsId` output and `ItemsToRestore` the repositories you need, such as `["/cp-data/git/<slug>/<repo>.git"]` (or `["/cp-data/git"]`). Wait until `aws backup describe-restore-job --restore-job-id <id> --query Status --profile <p> --region <r>` says `COMPLETED`. The Control Plane keeps running: nothing touches its path.
2. **Make the copy reachable.** Create a temporary access point on `CpDataFileSystem` with root directory `/aws-backup-restore_<ts>/cp-data` and POSIX user `0:0`, and a temporary task role whose policy allows `elasticfilesystem:ClientMount` and `ClientRootAccess` on that file system, and `s3:PutObject` on an S3 location you choose.
3. **Export it with a one-off Fargate task** that has that role, the Control Plane's security group (`CpSgId`), the private subnets, an image with `tar` and the AWS CLI, and one EFS volume with transit encryption and IAM authorization: the temporary access point, at `/restore`. Per repository it writes `tar -C /restore/git/<slug> -czf - <repo>.git` to the S3 location.
4. **Get each tar into a workspace of a tenant administrator** of that tenant and unpack it under the home, in a directory of its own (`rescue` and `putback` below use `<repo>.git` and `<repo>.refs` in the current directory, so the restored copy and a rescue copy must not share one). git there already authenticates to the internal git.
5. **Put it back through the Control Plane.** If the repository is still listed and answers, copy it out first with `rescue` from [Upgrade on ECS](upgrade.md#upgrade-from-v045x-or-earlier) (step 3): the restore replaces whatever it holds now. Then delete it in the Console, create it again under the same name, and push the restored copy. A repository created in the Console starts on `main`; if the old default branch was another one, tell its members.

   ```bash
   cd <the directory the tar was unpacked in>
   git -C <repo>.git for-each-ref --format='%(objectname)%09%(refname)' | sort > <repo>.refs
   putback <repo> <clone URL>    # the function from the upgrade page, step 7
   ```

   `putback` pushes the LFS objects first, then the refs, and stops unless the Control Plane lists exactly the restored refs afterwards. The LFS objects are where `git-lfs` expects them in a bare repository (`lfs/objects/`), so each one is uploaded and counted

6. **Clean up**: the restored files under the temporary access point, the access point, the task definition, the role and the S3 objects. EFS bills the restored copy until then.

- A restore into a new file system (`"newFileSystem":"true"`) is for losing `CpDataFileSystem` itself. Export from it the same way, with the temporary access point on the new file system; the stack's export cannot be pointed at another file system.

## Cost

| Item | Price (ap-northeast-1) |
|---|---|
| Warm backup storage | $0.06 per GB-month |
| Restore | $0.024 per GB, plus $0.60 per item-level restore job |

- Seven daily points of a file system that changes little cost roughly one full copy plus the week's changes: about $1.2–2 a month for 20 GB.
- After the stack is deleted, the points already taken keep expiring on their own schedule. `teardown.sh --purge-retained` deletes them and the vault at once.

## Related

- [Back up and restore](../run/backup-restore.md): backups on the other runtimes
- [Keep costs down](cost.md#data-retention): choosing `Persistence`
- [Tear a deployment down](teardown.md)
