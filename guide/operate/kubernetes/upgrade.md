---
audience: "SREs upgrading the Kubernetes Control Plane with cluster and cloud administrator access"
source_of_truth: "Manifests in `deploy/kubernetes/` and the CP home layout implementation"
---

# Upgrade the CP

English | [日本語](upgrade.ja.md)

Upgrade the Control Plane (CP) on Kubernetes. To roll back, use the previous image and restore both the database and disk backups.

## Prerequisites

- Set the [GKE shell variables](gke.md#shell-variables) and verify that `kubectl` points to the target cluster.
- Review [Upgrade](../run/upgrade.md) for general guidance on release notes and backups.

The Deployment uses the `Recreate` strategy so that two CPs never run against the same database. Wait for the CP pod to stop writing and terminate before taking the backups.

> [!WARNING]
> The CP migrates its database on startup. Rolling back requires restoring the pre-upgrade backups.

## Upgrade

1. Stop the CP and **wait until its pod is gone** (scaling is asynchronous).
   ```bash
   kubectl -n "$PREFIX-cp" scale deployment/af-cp --replicas=0
   kubectl -n "$PREFIX-cp" wait --for=delete pod -l app.kubernetes.io/name=af-cp --timeout=300s
   ```
2. Back up both halves, and wait for each. Read `DISK` and `ZONE` with [Find the CP's disk](backup.md#find-the-cps-disk).
   ```bash
   gcloud sql backups create --instance "$PREFIX-pg" --project "$PROJECT" --description "before <version>"
   gcloud compute snapshots create "$PREFIX-cp-data-before-<version>" --project "$PROJECT" \
     --source-disk "$DISK" --source-disk-zone "$ZONE"
   ```
3. Set the new tag under `images:` in your overlay and apply; `kubectl apply` sets replicas back to 1.
   ```bash
   kubectl apply -k "$OVERLAY"
   kubectl -n "$PREFIX-cp" rollout status deployment/af-cp
   ```

The workspace image follows `workspaceImage` in `deployment.yaml`.

- A running workspace keeps the image it started with.
- The next start pins the tag's current digest.
- The Console marks the workspaces still on an older one as stale. A workspace whose Agent has no live pin check does not keep to definitions pinned from the MCP catalog: stop and start it before relying on them ([Before relying on definitions from the MCP catalog](../run/upgrade.md#before-relying-on-definitions-from-the-mcp-catalog)).

## Roll back from backups

Restore the previous image together with the backups from upgrade step 2. Running the previous image against the migrated database does not roll back the database.

1. Stop the CP and wait for the pod to terminate, as in upgrade step 1. Starting the restore before the pod is gone allows the CP to write to the database during replacement.
2. Restore the database.
   ```bash
   gcloud sql backups list --instance "$PREFIX-pg" --project "$PROJECT"
   gcloud sql backups restore <backup-id> --restore-instance "$PREFIX-pg" --project "$PROJECT"
   ```
   When you go back to a version later than v0.60.0: before the CP starts again in step 4, suspend the restored permissions to post to Microsoft Teams ([After restoring a database another way](../run/backup-restore.md#after-restoring-a-database-another-way)).
3. Restore the CP disk if the internal Git provider was used after the snapshot. Otherwise, leave the `af-cp-data` claim bound to the current disk and continue to step 4.

   Keep the current disk while following [Create a disk and volume from a snapshot](backup.md#create-a-disk-and-volume-from-a-snapshot). Rebind the claim only after the disk is created. If disk creation fails, the existing disk and claim are unchanged.
   ```bash
   OLD_PV="$PV" OLD_DISK="$DISK"                      # from "Find the CP's disk"
   NAME="$PREFIX-cp-data-restore-$(date +%Y%m%d%H%M)" CLAIM=af-cp-data SNAP="$PREFIX-cp-data-before-<version>"
   # ... the disk part of "Make a disk and a volume from a snapshot" ...
   kubectl patch pv "$OLD_PV" -p '{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}'   # keep the old disk
   kubectl -n "$PREFIX-cp" delete pvc af-cp-data
   # ... the volume part of "Make a disk and a volume from a snapshot" ...
   ```
   To stop before step 4, delete the new volume and rebind the claim to the old one. Run `kubectl patch pv "$OLD_PV" -p '{"spec":{"claimRef":null}}'`, then recreate the `af-cp-data` claim with `volumeName: $OLD_PV`.
4. Set the previous tag in the overlay and apply it with `kubectl apply -k`. If you ran step 3, the recreated claim binds to the restored volume. If you skipped step 3, the claim remains bound to the original volume.

   Check the claim's binding and confirm that the CP runs in the same zone as the disk.
   ```bash
   kubectl -n "$PREFIX-cp" get pvc af-cp-data          # Bound; VOLUME = $NAME if step 3 ran, else the volume it had
   kubectl -n "$PREFIX-cp" rollout status deployment/af-cp
   kubectl -n "$PREFIX-cp" get pods -o wide -l app.kubernetes.io/name=af-cp   # a node in $ZONE
   ```
5. **Only if you ran step 3**, verify the restored deployment by signing in and cloning a repository, then complete the disk cleanup.
   - Delete the old disk.
   - Restore the StorageClass reclaim policy (`Delete`) on the restored volume so that destruction and teardown remove it normally.
   - Move the snapshot schedule to the new disk.

   ```bash
   echo "old: $OLD_PV $OLD_DISK  new: $NAME"          # all three set by step 3 in this shell; if not, stop
   kubectl delete pv "$OLD_PV"
   gcloud compute disks delete "$OLD_DISK" --zone "$ZONE" --project "$PROJECT"
   kubectl patch pv "$NAME" -p '{"spec":{"persistentVolumeReclaimPolicy":"Delete"}}'
   # re-read PV, HANDLE, ZONE and DISK with the block of "Find the CP's disk", then:
   gcloud compute disks add-resource-policies "$DISK" --zone "$ZONE" --project "$PROJECT" \
     --resource-policies "$PREFIX-cp-data"
   ```

   If you skipped step 3, keep the original disk and its snapshot schedule.

## Roll back past the home layout

In the current layout, each workspace home directory is `.af-home` inside the home claim. The first start under this layout moves any previous home into that directory and records the migration on the state claim.

> [!WARNING]
> Earlier CP versions do not support the `.af-home` layout. Restore migrated home directories before operating those workspaces with the earlier CP.

| Action under the earlier CP | Impact |
|---|---|
| Start a workspace | The pod mounts the claim root as its home directory. The member sees an almost empty home, with files still in `.af-home`. |
| **Clean** (member) or **Clean home** (administrator) | This removes `.af-home`, including the migrated home directory and login state. |
| **Recreate** | This removes `repos` from the claim root only. The migrated `~/repos` remains hidden in `.af-home`. |

1. Stop all workspaces. Until the home directories are restored, do not start, recreate, or clean them from the earlier CP.
2. Restore one workspace at a time. Snapshot its home disk and, with the workspace stopped, run a pod from the workspace image.

   Use the same security context as the workspace pod (as `dev`) and mount the home claim at `/v` and the state claim at `/s`. Run the following script in the pod with `sh -s`.
   ```bash
   V=/v R=/s/wipe/layout
   set -eu
   cd "$V"
   # Stopped after the last move: only the record is left to remove.
   if [ "$(cat -- "$R" 2>/dev/null)" = reverting ] && [ ! -e .af-home ] && [ ! -L .af-home ]; then rm -f -- "$R"; exit 0; fi
   [ -d .af-home ] && [ ! -L .af-home ] || { echo ".af-home is missing or not a directory"; exit 1; }
   [ -f "$R" ] && [ ! -L "$R" ] || { echo "no layout record at $R"; exit 1; }
   st=$(cat -- "$R")
   case "$st" in
     done)
       for e in .[!.]* ..?* *; do
         [ -e "$e" ] || [ -L "$e" ] || continue
         case "$e" in .af-home|lost+found) ;; *) echo "the root holds $e besides the home: see step 3"; exit 1;; esac
       done ;;
     reverting) ;;  # a run stopped halfway: carry on
     *) echo "the layout record is not done or reverting"; exit 1 ;;
   esac
   for e in .af-home/.[!.]* .af-home/..?* .af-home/*; do
     [ -e "$e" ] || [ -L "$e" ] || continue
     n=${e#.af-home/}
     case "$n" in .af-home|lost+found) echo "the home holds $n, a name the root keeps"; exit 1;; esac
     if [ -e "$n" ] || [ -L "$n" ]; then echo "$n is both in the home and on the root"; exit 1; fi
   done
   # Only now, with every check passed, mark the move; replaced whole, never truncated.
   if [ "$st" = done ]; then
     if [ -e "$R.tmp" ] || [ -L "$R.tmp" ]; then echo "$R.tmp is in the way"; exit 1; fi
     { echo reverting > "$R.tmp" && mv -fT -- "$R.tmp" "$R"; } || { echo "cannot mark $R"; exit 1; }
   fi
   for e in .af-home/.[!.]* .af-home/..?* .af-home/*; do
     [ -e "$e" ] || [ -L "$e" ] || continue
     n=${e#.af-home/}; ro=
     # Moving a directory rewrites its "..", which needs write permission on it.
     if [ -d "$e" ] && [ ! -L "$e" ] && [ ! -w "$e" ]; then chmod u+w -- "$e"; ro=1; fi
     mv -T -- "$e" "$n"
     [ -z "$ro" ] || chmod u-w -- "$n"
   done
   rmdir .af-home
   rm -f -- "$R"
   ```
   - It checks everything before it marks or moves anything, and moves nothing onto an existing name.
   - If it stops halfway, the record says `reverting`: fix what it printed and run it again, and it carries on.
   - Until it has finished, start the workspace under neither CP: this version refuses a `reverting` record, an earlier one would mount the half-moved root.
   - A read-only directory it stopped on in the middle of its move may be left writable.
   - Once the record is gone, the next start under this version migrates the home again.
3. If a workspace has run under the earlier CP anyway, this version refuses to start it again: `kubectl logs <pod> -c home-layout` says the claim's root holds entries besides the home.
   - The root then holds what the earlier CP's session wrote, and `.af-home` the migrated home.
   - With the workspace stopped and its disk snapshotted, decide in the same kind of pod which copy of each entry to keep, and leave the root holding only `.af-home` and `lost+found` — or move the home back as in step 2.

## Related

- [Upgrade](../run/upgrade.md)
- [Back up and restore](backup.md)
- [Kubernetes deployment overview](overview.md)
