---
audience: "a deployment administrator who deletes a whole AWS ECS deployment"
source_of_truth: "`deploy/aws/ecs/teardown.sh` (the script that runs these steps)"
---

# Tear a deployment down

English | [日本語](teardown.ja.md)

Remove an ECS deployment with `./teardown.sh --profile <p> --region <r>`. If the script fails, refer to the manual steps below to continue in dependency order.

## Removal options

Record the deployment parameters with `capture-env.sh` if you may need to rebuild. Run `teardown.sh` to list the affected resources and preview the plan. With `--yes`, the script performs steps 1–11 in order.

From AWS CloudShell, `curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- teardown` shows the plan, and `... | bash -s -- teardown --yes` deletes, running the script from the release bundle with the FQDN confirmation and the capture handled for you ([Pause, resume and tear down from AWS CloudShell](lifecycle.md#pause-resume-and-tear-down-from-aws-cloudshell)).

Use `--purge-retained` to remove retained data resources and `--purge-secrets` to remove Control Plane secrets (under `/af-cp/*` by default). The NAT gateway's Elastic IP is kept unless you release it: with a terminal, `--yes` asks whether to keep it (answer `n` to release it), and `--keep-nat-eip` or `--release-nat-eip` decide without asking. With no terminal, `--yes` keeps it. After the script finishes, release the other retained Elastic IP addresses and delete retained S3 buckets manually to complete the removal.

## Deletion order and dependencies

The Control Plane creates resources at runtime outside CloudFormation, including:

- Workspace services, EFS access points, SSM parameters
- Under `WsRuntime=ecs-ec2`, slot instances, home EBS volumes and golden snapshots

Delete these resources before deleting the stacks. Their dependencies can block stack deletion. This order was tested on two `ecs-ec2` deployments, one with `Persistence=delete` and one with `Persistence=retain`. The final inventory found no remaining deployment resources in either account.

## Steps

### 1. Stop the Control Plane first

Everything in steps 2–7 is the Control Plane's bookkeeping, and it launches slots on demand: a running Control Plane can recreate what you just deleted.

```bash
CL=af-af-ecs-platform      # cluster = af-<platform stack name>
CP=af-af-ecs-ingress-cp
# A task that is already stopping is listed under STOPPED, not RUNNING
TASKS=$(for st in RUNNING STOPPED; do
  aws ecs list-tasks --cluster $CL --service-name $CP --desired-status $st --query 'taskArns' --output text
done | tr '\t' '\n' | grep '^arn:' | tr '\n' ' ')
aws ecs update-service --cluster $CL --service $CP --desired-count 0
[ -z "$TASKS" ] || aws ecs wait tasks-stopped --cluster $CL --tasks $TASKS
```

Wait for the tasks to stop before you go on. If `aws ecs wait tasks-stopped` gives up (after about 10 minutes), run the block again. The service's running count drops to 0 as soon as the task starts stopping, but the Control Plane keeps working until its container exits, and in that time it can still launch a slot or start a workspace service. A slot launched after you counted the slots keeps the pool stack from being deleted. `teardown.sh` waits until every task of the service has stopped; if it cannot confirm that, it carries on and exits with an error, and running it again cleans up what the Control Plane launched.

`teardown.sh` also scales the read-aloud engine and the inference engine services to 0 here.

### 2. Delete the workspace services

`af-ws-*`, one per member that ever started a workspace. `delete-service --force` also removes the service's Cloud Map entry, so do not delete that manually (you get `ServiceNotFound`).

```bash
for s in $(aws ecs list-services --cluster $CL --query 'serviceArns[]' --output text | tr '\t' '\n' | grep /af-ws-); do
  aws ecs update-service --cluster $CL --service "$s" --desired-count 0 >/dev/null
  aws ecs delete-service --cluster $CL --service "$s" --force >/dev/null
done
```

### 3. Delete pool instances and home volumes

Terminating a slot takes its root volume but **not the home volume**. Homes are detached and kept on purpose, so they survive and keep billing.

```bash
F="Name=tag:af-pool,Values=$CL"     # this deployment's pool only: its slots and engine instances
aws ec2 describe-instances --filters "$F" Name=instance-state-name,Values=pending,running,stopping,stopped \
  --query 'Reservations[].Instances[].[InstanceId,State.Name,Tags[?Key==`af-role`]|[0].Value]' --output table
IDS=$(aws ec2 describe-instances --filters "$F" Name=instance-state-name,Values=pending,running,stopping,stopped \
  --query 'Reservations[].Instances[].InstanceId' --output text)
# check the table lists only this deployment's instances, then:
[ -n "$IDS" ] && aws ec2 terminate-instances --instance-ids $IDS && aws ec2 wait instance-terminated --instance-ids $IDS
aws ec2 describe-volumes --filters "$F" --query 'Volumes[].[VolumeId,State,Size]' --output table
# check the home volumes listed, then:
for v in $(aws ec2 describe-volumes --filters "$F" --query 'Volumes[].VolumeId' --output text); do
  aws ec2 delete-volume --volume-id "$v"
done
```

The filter is the `af-pool` tag, whose value is this deployment's cluster (`$CL` from step 1), so nothing of another deployment in the same region is listed. It covers the slots (`ecs-ec2`) and the inference engine instances the Control Plane bought, as `teardown.sh` does. A filter on the `Name` tag alone (`af-slot-*`) would also catch every other deployment's slots.

### 4. Deregister container instances that stay registered

After the EC2 instances are gone, the cluster can still list them (3 of 4 did, in one account), and the platform stack's cluster delete fails on that. Run `aws ecs deregister-container-instance --cluster $CL --container-instance <arn> --force` for each one.

### 5. Delete the EFS access points

List them with `describe-access-points --file-system-id <efs>` and delete each.

- **Miss these and `delete-stack af-ecs-data` stalls**
- The file system id is `af-ecs-data`'s `EfsId` output, not `FileSystemId`. A sweep script keyed on the wrong name silently deletes nothing.

### 6. Delete SSM `/af-ws/*`

The per-workspace DEK and token. `/af-cp/*` are the out-of-band Control Plane secrets you created before `30-ingress`: keep them to redeploy into the same account, delete them to rehearse the prerequisites from scratch.

The secrets live under `30-ingress`'s `SsmPrefix` (`/af-cp` by default). When it lies inside `/af-ws/`, leave that subtree out of this step unless you mean to delete the secrets: `teardown.sh` skips it without `--purge-secrets`. With `SsmPrefix=/af-ws` itself that keeps every `/af-ws/*` parameter, the engine active sets included.

### 7. Delete the golden snapshots

List them with `describe-snapshots --owner-ids self` and delete each: 50 GiB per baked home, one per image tag. `teardown.sh` also deletes the hibernation and backup snapshots.

### 8. Delete the stacks in reverse order, one at a time

Under `Persistence=retain`, remove the database's deletion protection **before** this loop. Otherwise the data stack's delete fails and the loop stops there. `teardown.sh` does the same right before it deletes the stacks.

```bash
aws rds modify-db-instance --db-instance-identifier <db> --no-deletion-protection --apply-immediately
```

Empty the template staging bucket of `20-platform` (`CfnTemplatesBucket`) before the loop too. CloudFormation cannot delete a bucket that still holds objects, so `20-platform` stops at `DELETE_FAILED` and the loop stops there. The bucket is not versioned, so `s3 rm --recursive` is enough.

```bash
CFN_BUCKET=$(aws cloudformation describe-stacks --stack-name af-ecs-platform \
  --query "Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue" --output text)
aws s3 rm "s3://$CFN_BUCKET" --recursive
```

If `20-platform` still ends at `DELETE_FAILED`, read the stack's events for the reason, empty the bucket again, and run the loop again: it skips the stacks already gone.

```bash
for s in af-ecs-ingress af-ecs-engines af-ecs-tts af-ecs-pool af-ecs-platform af-ecs-data af-ecs-network; do
  if ! err=$(aws cloudformation describe-stacks --stack-name $s 2>&1 >/dev/null); then
    case "$err" in *"does not exist"*) echo "skip $s (not deployed)"; continue ;; esac
    echo "$err" >&2; break                     # credentials, permission or network: stop here
  fi
  aws cloudformation delete-stack --stack-name $s
  aws cloudformation wait stack-delete-complete --stack-name $s || break   # stop on the first failure
done
```

> [!WARNING]
> **Issue them one at a time, and wait.** CloudFormation **cancels** the delete of an exporting stack while an importer still exists (`Cannot delete export … as it is in use by …`). Fire them all together and the last ones silently do nothing, while your wait loop spins on a delete that was already cancelled.

- The order is `teardown.sh`'s: ingress → inference engines (`60-engines`) → read-aloud (`50-tts`) → slot pool (`40-ec2-pool`) → platform → data → network.
- The engines, read-aloud and pool stacks are optional: `af-ecs-engines` exists only where inference engines were added, `af-ecs-tts` only where read-aloud was enabled, `af-ecs-pool` only under `ecs-ec2`. The loop skips only a stack CloudFormation reports as not existing (`does not exist`). Any other `describe-stacks` error (expired credentials, missing permission, network) is printed and stops the loop, so nothing is reported as skipped that was not checked.
- The names above are the default examples. Replace them with your actual stack names (whatever you deployed `60-engines.yaml` / `50-tts.yaml` / `40-ec2-pool.yaml` and the rest as); `teardown.sh` reads them from the deployment.
- Scale the engine service to 0 before deleting `50-tts`: its Cloud Map service cannot be deleted while a task is still registered, and a task on its way down is exactly that.
- Wall clock: about 10 minutes (`delete`) to about 16 minutes (`retain`, RDS snapshotting).

### 9. Delete what a `retain` deployment kept

Under `Persistence=retain` the data stack's delete leaves three things behind. Delete them once `af-ecs-data` is gone (the deletion protection was already removed in step 8).

```bash
# after af-ecs-data is deleted:
aws rds delete-db-snapshot --db-snapshot-identifier af-ecs-data-snapshot-db-<suffix>  # DeletionPolicy: Snapshot leaves one
aws efs delete-file-system --file-system-id <efs>                                     # DeletionPolicy: Retain keeps it
# file systems kept by an earlier teardown of the same data stack name are not in its outputs; find them by tag:
aws efs describe-file-systems --query "FileSystems[?Tags[?Key=='aws:cloudformation:stack-name'&&Value=='af-ecs-data']&&Tags[?Key=='aws:cloudformation:logical-id'&&(Value=='FileSystem'||Value=='CpDataFileSystem')]].FileSystemId"
# each EFS backup vault (DeletionPolicy: Retain) cannot be deleted until its recovery points are:
aws backup list-backup-vaults --query "BackupVaultList[?starts_with(BackupVaultName,'af-ecs-data-efs-')].BackupVaultName"
for rp in $(aws backup list-recovery-points-by-backup-vault --backup-vault-name <vault> \
    --query 'RecoveryPoints[].RecoveryPointArn' --output text); do
  aws backup delete-recovery-point --backup-vault-name <vault> --recovery-point-arn "$rp"
done
aws backup delete-backup-vault --backup-vault-name <vault>                            # once the points are gone
```

`teardown.sh` removes the deletion protection before step 8, but deletes the final snapshot, the EFS and the backup vault only with `--purge-retained`. The EFS it deletes is the live stack's own plus every file system whose `aws:cloudformation:stack-name` tag is exactly this data stack's name and whose `aws:cloudformation:logical-id` tag is `FileSystem` or `CpDataFileSystem`, including those an earlier teardown of the same name kept. A file system with that stack name but another logical ID (an unrelated app that once used the same stack name) is left alone. The sweep counts the same set. A `Name` tag is never used to pick a file system for deletion. When the file system list cannot be read, `--purge-retained` stops before it deletes anything, and the sweep shows its count as `unknown` instead of printing 0. When the deployment is on `Persistence=delete` now, `--purge-retained` does not apply: the plan names the file systems an earlier `retain` period left, and you delete them by hand after checking each ID with the command above. Without it, the vault's recovery points expire on their own after `EfsBackupRetentionDays`.

### 10. Delete the task definitions

They cost nothing, but they outlive every stack.

- `list-task-definitions --family-prefix af-ws` once reported 0 while 9 ACTIVE revisions existed. Enumerate without the prefix and count.
- Deregister every ACTIVE revision, then `delete-task-definitions` the INACTIVE ones in batches of 10.
- `--max-items` with `--output text` appends the pagination token (`None`) as a line of its own. Pass that to `delete-task-definitions` and the whole batch fails. Filter with `grep '^arn:'`.

### 11. Delete the ACM validation CNAME

`30-ingress` deletes the certificate and the ALB alias record, but `_<hash>.<fqdn>` stays in the hosted zone forever.

- Harmless, but leave it and the next deployment's certificate validates off a record you never created, so an issuance bug goes unnoticed.
- Delete it with `change-resource-record-sets`. The DELETE needs the **exact** TTL and value; the TTL is 300.

## Retained resources

The following resources are retained by default.

| Resource | Reason for retention |
|---|---|
| The hosted zone | It is not the deployment's |
| The `/af-cp/*` secrets, if you kept them | To redeploy into the same account. `--purge-secrets` deletes them |
| **The NAT gateway's Elastic IP** | So a rebuild egresses from the same address, provided you kept it at the teardown and the capture is still there ([Pin the outbound IP address](egress-ip.md)). `--release-nat-eip` (or `n` at the question) releases it after the network stack, so nothing is left unattached and billed, and a rebuild then takes a new address. Only an address `00-network` allocated itself is ever released. |
| **The egress gateway's Elastic IP** (`GatewayEip`, when the stack allocated it for `EgressRoute=gateway`) | Preserves the gateway’s outbound IP across rebuilds ([Control outbound traffic with a gateway](egress-gateway.md#elastic-ip-retention)) |
| **The egress record bucket** (`EgressArchiveBucket`, with `EgressArchive=create`) | Retains recorded traffic after stack deletion |
| The `60-engines` models bucket | Preserves downloaded models after stack deletion. Download times for large models from Hugging Face can vary. |

- The retained stack resources use `Retain`. The script leaves them and the hosted zone in place; the one exception is the NAT gateway's Elastic IP, which it releases only when asked and only if `00-network` allocated it. Control Plane secrets are deleted only with `--purge-secrets`.
- An unattached EIP is billed (about $3.6 a month each) until you release it, and the buckets bill for what they hold. The summary names the NAT gateway's address and whether it was kept or released, and so does the capture (`NatEipAllocationId` in `params/00-network`, and `AF_NAT_EIP_FATE` in `env`).
- To remove the deployment permanently, run the applicable command for each retained address and bucket.

  ```bash
  aws ec2 release-address --allocation-id eipalloc-...   # each EIP
  aws s3 rb s3://<bucket> --force                        # empty then delete each bucket
  ```

- Verify that no deployment resources remain across these services: EC2 instances, volumes, snapshots, AMIs and EIPs; ECS clusters and task definitions; EFS; RDS instances and manual snapshots; ALB; ACM; NAT; ECR; Cloud Map namespaces; `/af` log groups; `af-*` IAM roles and instance profiles; non-default VPCs.

> [!WARNING]
> **ECR cannot be preserved.** `af-control-plane` and `af-workspace` are resources of `20-platform` with `EmptyOnDelete: true`: the stack delete takes the repositories **and every image in them**. A redeploy starts from `release-ecr.sh` or `crane copy` again.

## Related

- [Stand up, pause and tear down with the scripts](lifecycle.md)
- [Back up and restore EFS](backup.md)
- [Use idle stop and force-stop](../run/idle-stop.md): pausing compared with deleting
