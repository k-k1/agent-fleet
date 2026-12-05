---
audience: "SREs who manage Kubernetes nodes and have cluster and cloud administrator access"
source_of_truth: "Manifests in `deploy/kubernetes/` and the CP Kubernetes adapter"
---

# Replace nodes and recover workspaces

English | [日本語](nodes.ja.md)

Replace Kubernetes nodes with minimal disruption to workspaces. Follow the recovery procedure for unresponsive nodes and clean up resources left after workspace destruction.

## Prerequisites

Set the [GKE shell variables](gke.md#shell-variables) and verify that the `kubectl` context points to the target cluster.

The Control Plane (CP) has no permissions on Node objects. These procedures do not require granting Node permissions to it.

## Replace nodes during planned maintenance

Draining a node leaves the workspace at `replicas: 1`, so the StatefulSet immediately recreates the pod on another node. The member's session disconnects, the workspace restarts automatically, and compute charges continue. Stop the workspaces before draining the node.

1. **Cordon** the node, so nothing new is placed on it.
   ```bash
   kubectl cordon <node>
   ```
2. **Stop its workspaces through the CP**, those still starting included. List them.
   ```bash
   kubectl -n "$PREFIX-ws" get pods -l agent-fleet.io/workspace --field-selector spec.nodeName=<node> \
     -o custom-columns=POD:.metadata.name,WORKSPACE:.metadata.labels.agent-fleet\\.io/workspace
   ```
   Use **"Force-stop the workspace"** in each member's details ([Force-stop a workspace](../../admin/resources/idle-stop.md#force-stop-a-workspace)). Wait until the list is empty. The CP stop operation only completes after the pod is gone.
3. **Drain**.
   ```bash
   kubectl drain <node> --ignore-daemonsets --delete-emptydir-data
   ```
4. Upgrade or replace the node; **uncordon** it when it returns.
   ```bash
   kubectl uncordon <node>
   ```

- Members start their workspaces again on their next use.
- Workspace pods carry `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`, so the autoscaler never removes a node under a live session; the pool shrinks as workspaces stop.

### Defer automatic GKE upgrades

GKE upgrades nodes by itself inside the maintenance window (`maintenance_window`). To upgrade only by the procedure above, add a maintenance exclusion with the scope "no minor or node upgrades" for the period you want to control, and run the node upgrade yourself:

```bash
gcloud container clusters update "$PREFIX-gke" --location "$LOCATION" --project "$PROJECT" \
  --add-maintenance-exclusion-name hold-nodes \
  --add-maintenance-exclusion-start <start> --add-maintenance-exclusion-end <end> \
  --add-maintenance-exclusion-scope no_minor_or_node_upgrades
```

## Unplanned drain

Unplanned automatic upgrades, node auto-repair, and preemption can delete pods on the node.

- Running workspaces disconnect and automatically restart on another node, transitioning from starting to running without CP intervention.
- Members see their sessions end and need to reconnect.
- If a workspace remains in the starting state, inspect its pod events. Otherwise, no operator action is required.

## Recover from an unresponsive node

The Control Plane does not replace a workspace pod on an unresponsive node. This prevents two agents from writing to the same home directory.

- A workspace can remain in the starting state or show as stopped with a pod still present. A remaining pod blocks Start, Clean home, and Destroy.
- Stop, Recreate, and Clean home return errors.

> [!WARNING]
> Before recovering a workspace, the operator must verify that the old process can no longer run.

1. Identify the VM behind the node and use **Google Cloud** to confirm it is stopped or deleted. Kubernetes node status alone is insufficient.
   ```bash
   gcloud compute instances describe <node> --zone <zone> --project "$PROJECT" --format='value(status)'
   # TERMINATED, or "not found", is proof. RUNNING, or no answer, is not.
   ```
   If the VM is running but unreachable (a network partition), or its state cannot be read, **do nothing**: the agent may still be writing to the home
2. Only then, either delete the Node object (`kubectl delete node <node>`), or mark it out of service so the volumes detach.
   ```bash
   kubectl taint nodes <node> node.kubernetes.io/out-of-service=nodeshutdown:NoExecute
   ```
   Deleting a Node object does not stop its VM, and the taint detaches volumes — which is why step 1 comes first
3. The StatefulSet recreates the pod elsewhere (in the volume's zone). Remove the taint once the node is gone or repaired.

### GKE node auto-repair

When node auto-repair is enabled, let it handle the VM. Auto-repair is enabled by default and can be disabled on GKE Standard.

- GKE begins repair when a node reports NotReady for about 10 minutes. It waits up to an hour to drain the node and then recreates the VM with the same name. See the repair criteria and process in [Node auto-repair](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/node-auto-repair).
- Deleting the old node removes its pods and allows the workspace stop operation to finish. The member can start the workspace again normally.
- To expedite recovery, an operator can stop or delete the node's VM. A stopped VM cannot run the old agent. Running `instances.stop` on a managed instance group member triggers [instance group repair](https://docs.cloud.google.com/compute/docs/instance-groups/about-repair), which recreates the VM. GKE then deletes the old Node object and its pods.

If auto-repair is disabled or does not act, follow the recovery procedure above. Verify that the VM has stopped before applying the taint.

The following results are from one observation per case on GKE 1.35. Timings vary by environment.

| Operation | Observed result |
|---|---|
| Stop the VM | An ACPI shutdown took about 110 seconds and terminated the pods before the node was removed. |
| Power off the guest OS | The instance group recreated the VM about 6 seconds later. |
| Stop kubelet, then have the operator stop the running VM | Instance group repair started within seconds. The VM deletion and taint occurred in the same second, so the test could not establish which operation released the pod. |
| Stop kubelet and wait | Node auto-repair started 11m15s after NotReady and finished 2m44s later. The workspace pod was removed 14m37s after the disconnection. |

## Clean up remaining resources

Workspace destruction records resources whose deletion could not be confirmed as `workspace.destroy … NOT deleted: …` in the audit log. [Query the audit log](alerts.md#audit-logs-after-workspace-destruction), then follow the procedure for each reported resource.

### PersistentVolumeClaim

Inspect `pvc:<namespace>/<name>` with `kubectl -n <namespace> get pvc <name>`. If it remains in `Terminating`, a pod still uses it. Find the pod with `kubectl -n <namespace> get pods -l agent-fleet.io/workspace=<workspace>` and wait for it to terminate or follow the recovery procedure for its node.

### PersistentVolume

Inspect `pv:<name>` with `kubectl get pv <name>`. Its backing disk may still exist while the volume exists. Identify the disk with `kubectl get pv <name> -o jsonpath='{.spec.csi.volumeHandle}'`.

After the volume object is gone, confirm disk deletion with `gcloud compute disks list --project "$PROJECT" --filter="name~<pv name>"`.

### StatefulSet

The destruction process retains `statefulset:<namespace>/<name>` with an annotation listing the claims and volumes whose deletion it could not confirm. Clean up every listed resource before running `kubectl -n <namespace> delete statefulset <name>`.

### Periodic checks

Check for resources that may have been missed in the audit log.

- Unused disks (`gcloud compute disks list --project "$PROJECT" --filter="-users:*"`)
- Volumes in `Released` (`kubectl get pv | grep Released`)
- StatefulSets in the workspace namespace whose member no longer exists

## Node disk

Workspace nodes have a large boot disk (`workspace_boot_disk_gb`) because it holds the images, container logs, and every pod's `/tmp` and ephemeral storage.

- Container logs are capped (50 MiB, 3 files).
- The kubelet starts evicting below 15% free.
- A pod's ephemeral-storage limit is checked periodically, not enforced as it is written, so a fast writer can still fill the disk before it is evicted. The [disk alert](alerts.md#alert-configuration) is what tells you.

## Related

- [Set up alerts](alerts.md)
- [Kubernetes deployment overview](overview.md#manifest-change-restrictions): why a workspace pod is never force-deleted
- [Force-stop a workspace](../../admin/resources/idle-stop.md#force-stop-a-workspace)
