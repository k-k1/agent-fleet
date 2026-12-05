---
audience: "SREs who manage Kubernetes (GKE) backups and have cluster and cloud administrator access"
source_of_truth: "Manifests in `deploy/kubernetes/` and Terraform in `deploy/gcp/gke/`"
---

# Back up and restore

English | [日本語](backup.ja.md)

Configure scheduled snapshots for the Control Plane (CP) disk on GKE. Rehearse database and disk restores without modifying the live resources.

## Prerequisites

Set the [GKE shell variables](gke.md#shell-variables) and verify that the `kubectl` context points to the target cluster.

## Backup scope

Protect the database and CP disk together.

| Resource | Backup contents |
|---|---|
| Database (Cloud SQL) | All rows |
| CP disk (claim `af-cp-data` at `WS_DATA`, `/var/lib/af-cp`) | Bare repositories and LFS objects for the internal Git provider, and the Git token key |

The repository list in the database is insufficient to recover missing repositories and LFS objects. Changing the Git token key invalidates all previously issued Git tokens.

Terraform enables Cloud SQL automated backups and point-in-time recovery. The default `sql_backup_retention_days` is 7 days. Keep `AF_MASTER_KEY` in a separate secret store (P14).

> [!WARNING]
> Stop the CP before taking a consistent backup of both the database and the disk. Scheduled backups run at different times, so a repository pushed between them may appear in only one backup.
> This version does not back up workspace home directories. Losing the disk means losing the home directory.

### Find the CP's disk

Repeat this lookup after a restore because the restore replaces the disk.

```bash
PV="$(kubectl -n "$PREFIX-cp" get pvc af-cp-data -o jsonpath='{.spec.volumeName}')"
HANDLE="$(kubectl get pv "$PV" -o jsonpath='{.spec.csi.volumeHandle}')"   # projects/<p>/zones/<z>/disks/<name>
ZONE="$(echo "$HANDLE" | cut -d/ -f4)"; DISK="${HANDLE##*/}"
```

## Schedule snapshots

Configure the schedule after the first CP startup and after each restore that replaces the disk. The schedule is attached to the disk, not the claim.

```bash
gcloud compute resource-policies create snapshot-schedule "$PREFIX-cp-data" --project "$PROJECT" \
  --region "$REGION" --daily-schedule --start-time 02:00 --max-retention-days 14   # once; UTC, on the hour
gcloud compute disks add-resource-policies "$DISK" --zone "$ZONE" --project "$PROJECT" \
  --resource-policies "$PREFIX-cp-data"
```

Daily snapshots expire after 14 days while the source disk exists. After a restore or teardown deletes the source disk, the default `--on-source-disk-delete` setting, `keep-auto-snapshots`, retains the snapshots for recovery until you delete them manually.

On-demand snapshots taken during rehearsals or upgrades also persist until you delete them. Use `gcloud compute snapshots delete <name> --project "$PROJECT"` when you no longer need them.

## Create a disk and volume from a snapshot

The disk restore rehearsal and [upgrade rollback](upgrade.md#roll-back-from-backups) create a disk from a snapshot and register it with Kubernetes as a pre-provisioned PersistentVolume.

- Unlike a volume provisioned dynamically by the StorageClass, this PersistentVolume needs an explicit zone.
- Without `nodeAffinity`, Kubernetes can schedule the pod on a system node in another zone. The disk cannot attach there, so the pod cannot start.

Use the `ZONE` from [Find the CP's disk](#find-the-cps-disk).

| Variable | Value |
|---|---|
| `NAME` | Enter a unique name for the new disk and volume for each restore to avoid colliding with a disk from a previous restore. |
| `CLAIM` | Enter the name of the claim that will use the volume. |
| `SNAP` | Enter the snapshot name. |

Create the disk with the first command before modifying existing resources.

```bash
gcloud compute disks create "$NAME" --zone "$ZONE" --project "$PROJECT" \
  --source-snapshot "$SNAP" --type pd-balanced
SIZE="$(gcloud compute disks describe "$NAME" --zone "$ZONE" --project "$PROJECT" --format='value(sizeGb)')"
```

Then create the PersistentVolume for claim `$CLAIM`.

```bash
kubectl apply -f - <<YAML
apiVersion: v1
kind: PersistentVolume
metadata:
  name: $NAME
spec:
  capacity: { storage: ${SIZE}Gi }
  accessModes: ["ReadWriteOnce"]
  persistentVolumeReclaimPolicy: Retain      # until it is confirmed; see each procedure
  storageClassName: $PREFIX-workspace
  claimRef: { namespace: $PREFIX-cp, name: $CLAIM }
  csi:
    driver: pd.csi.storage.gke.io
    volumeHandle: projects/$PROJECT/zones/$ZONE/disks/$NAME
    fsType: ext4
  nodeAffinity:
    required:
      nodeSelectorTerms:
        - matchExpressions:
            - { key: topology.gke.io/zone, operator: In, values: ["$ZONE"] }
YAML
```

## Rehearse a database restore

Rehearse after deployment and after changing database settings. This procedure leaves the live instance in place.

```bash
gcloud sql instances clone "$PREFIX-pg" "$PREFIX-pg-rehearsal" --project "$PROJECT" \
  --point-in-time "$(date -u -d '-15 min' +%Y-%m-%dT%H:%M:%SZ)"
# gcloud may stop waiting after about 10 minutes ("taking longer than expected") while the
# clone goes on. Wait for the operation it named, or until the clone's state is RUNNABLE:
#   gcloud beta sql operations wait --project "$PROJECT" --timeout unlimited <operation>
#   gcloud sql instances describe "$PREFIX-pg-rehearsal" --project "$PROJECT" --format='value(state)'
# connect to the clone as in "4. Grant the database (once)" and check that the data is there:
#   SELECT count(*) FROM identity;  SELECT max(at) FROM audit_log;
gcloud sql instances patch "$PREFIX-pg-rehearsal" --project "$PROJECT" --no-deletion-protection
gcloud sql instances delete "$PREFIX-pg-rehearsal" --project "$PROJECT"
```

- Connect to the clone using the same psql pod procedure as in [Configure GKE database permissions](gke.md#4-grant-database-permissions-one-time).
- The clone inherits deletion protection from the live instance. The delete command fails with "The instance is protected" until protection is disabled.
- Disable deletion protection **only on the clone (`$PREFIX-pg-rehearsal`)**. Keep the protection Terraform configured on the live `$PREFIX-pg` instance to prevent accidental deletion.

## Rehearse a disk restore

Restore the snapshot to a separate disk. Read and verify the data before deleting the disk. Successful disk creation alone does not verify its contents.

Prepare test data before taking the snapshot.

1. Push a verification commit to a test repository through the internal Git provider and record the commit ID.
2. If you use LFS, track one file with LFS in that commit and record its OID and size. Use `git lfs ls-files -l` for the OID and `wc -c` for the size.

Checking only the LFS objects that are present would also accept a snapshot that contains no LFS objects.

Run the following without modifying the live claim.

```bash
NAME="$PREFIX-cp-data-rehearsal-$(date +%Y%m%d%H%M)" CLAIM=af-cp-data-rehearsal SNAP=<snapshot>
SENT_REPO="git/<tenant slug>/<test repo>.git" SENT_REF=refs/heads/<branch> SENT_COMMIT=<commit id>
LFS_OID=<oid, or empty without LFS> LFS_SIZE=<bytes, or empty>
LFS_PATH=""; [ -n "$LFS_OID" ] && LFS_PATH="$SENT_REPO/lfs/objects/${LFS_OID:0:2}/${LFS_OID:2:2}/$LFS_OID"
# ... both parts of "Make a disk and a volume from a snapshot" ...
IMAGE="$(kubectl -n "$PREFIX-cp" get deployment af-cp -o jsonpath='{.spec.template.spec.containers[?(@.name=="cp")].image}')"
kubectl apply -f - <<YAML
apiVersion: v1
kind: PersistentVolumeClaim
metadata: { name: $CLAIM, namespace: $PREFIX-cp }
spec:
  accessModes: ["ReadWriteOnce"]
  storageClassName: $PREFIX-workspace
  volumeName: $NAME
  resources: { requests: { storage: ${SIZE}Gi } }
---
apiVersion: v1
kind: Pod
metadata: { name: af-cp-data-rehearsal, namespace: $PREFIX-cp }
spec:
  restartPolicy: Never
  nodeSelector: { agent-fleet.io/pool: system }
  securityContext:
    runAsNonRoot: true
    runAsUser: 1000
    runAsGroup: 1000
    seccompProfile: { type: RuntimeDefault }
  containers:
    - name: check
      image: $IMAGE
      command: ["sh", "-c"]
      args:
        - |
          set -e; cd /data; ls -la
          test -d git || { echo "FAIL: no git/"; exit 1; }
          for r in git/*/*.git; do git --git-dir="\$r" fsck --no-dangling >/dev/null; echo "fsck ok \$r"; done
          test "\$(git --git-dir="$SENT_REPO" rev-parse "$SENT_REF")" = "$SENT_COMMIT" \
            || { echo "FAIL: sentinel commit"; exit 1; }
          echo "sentinel commit ok"
          if [ -n "$LFS_PATH" ]; then
            test -f "$LFS_PATH" || { echo "FAIL: sentinel LFS object missing"; exit 1; }
            test "\$(wc -c < "$LFS_PATH")" -eq "$LFS_SIZE" || { echo "FAIL: sentinel LFS size"; exit 1; }
            test "\$(sha256sum "$LFS_PATH" | cut -c1-64)" = "$LFS_OID" || { echo "FAIL: sentinel LFS hash"; exit 1; }
            echo "sentinel lfs ok"
          fi
          find git -path '*/lfs/objects/*' -type f > /tmp/lfs; n=0
          while read -r f; do
            test "\$(sha256sum "\$f" | cut -c1-64)" = "\$(basename "\$f")" || { echo "FAIL: \$f"; exit 1; }
            n=\$((n + 1))
          done < /tmp/lfs
          echo "lfs objects present and intact: \$n"
      env: [{ name: HOME, value: /tmp }]
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: { drop: ["ALL"] }
      volumeMounts:
        - { name: data, mountPath: /data, readOnly: true }
        - { name: tmp, mountPath: /tmp }
  volumes:
    - name: data
      persistentVolumeClaim: { claimName: $CLAIM, readOnly: true }
    - name: tmp
      emptyDir: {}
YAML
kubectl -n "$PREFIX-cp" get pvc "$CLAIM"                 # Bound, to $NAME
kubectl -n "$PREFIX-cp" wait --for=jsonpath='{.status.phase}'=Succeeded pod/af-cp-data-rehearsal --timeout=600s
kubectl -n "$PREFIX-cp" logs af-cp-data-rehearsal       # "fsck ok" per repo, "sentinel commit ok", "sentinel lfs ok"
kubectl -n "$PREFIX-cp" get pod af-cp-data-rehearsal -o wide   # its node is in $ZONE
```

### Pass criteria

Verify all of the following.

- The claim binds.
- The pod runs in the disk's zone as UID 1000 and finishes in `Succeeded`.
- Every repository passes `fsck`.
- The verification commit matches the recorded ID.
- If you use LFS, the verification object exists at the expected path and matches the recorded size and hash. Verify that every other object's hash matches its filename.

On the first rehearsal, verify that the check detects failures. Try each of the following changes separately, deleting the pod before reapplying it each time. Each run must print a `FAIL:` line and end in `Failed`.

- Change one character in `SENT_COMMIT`.
- Change one character in `LFS_OID` so that the object is missing.
- Set `LFS_SIZE` to a different value.

### Cleanup

Delete all rehearsal resources. The volume uses the `Retain` reclaim policy, so the disk remains until explicitly deleted.

```bash
kubectl -n "$PREFIX-cp" delete pod af-cp-data-rehearsal
kubectl -n "$PREFIX-cp" delete pvc "$CLAIM"
kubectl delete pv "$NAME"
gcloud compute disks delete "$NAME" --zone "$ZONE" --project "$PROJECT"
```

## Record restore times

Record the date and duration of each rehearsal to estimate recovery time.

The following measurements are from an environment with almost no data. Each operation takes longer with production data.

| Step | Time taken |
|---|---|
| Database clone | about 10 minutes |
| Disk snapshot | 61 s |
| Disk from the snapshot | 26 s |
| Check pod | 48 s |

## Related

- [Upgrade the CP](upgrade.md): the backups before an upgrade, and going back
- [Back up and restore](../run/backup-restore.md): the other targets
- [Tear down a GKE deployment](teardown.md): the snapshots left after a teardown
