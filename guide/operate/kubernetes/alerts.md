---
audience: "GKE deployment operators who can configure Google Cloud monitoring"
source_of_truth: "Manifests in `deploy/kubernetes/` and the CP audit log"
---

# Set up alerts

English | [日本語](alerts.ja.md)

Set up Cloud Monitoring alerts to detect Control Plane (CP) readiness failures, workspace startup failures, and low node disk space on GKE. The deployment sends logs to Cloud Logging.

## Alert configuration

| Alert | Configuration |
|---|---|
| CP or database readiness failure | Set up an uptime check on `https://<fqdn>/readyz`. |
| Certificate nearing expiration | Enable SSL certificate validation and the expiration alert on the same uptime check. |
| Workspace remains `Pending` | Create a log-based metric from `FailedScheduling` events in the workspace namespace and alert when the condition persists for 10 minutes. The startup dialog displays the same reason. |
| Workspace startup blocked by quota | Create a log-based metric from events containing `exceeded quota` in the workspace namespace. |
| Low disk space on a workspace node | Monitor the `DiskPressure` node condition or compare `kubernetes.io/node/ephemeral_storage/allocatable_bytes` with usage in the workspace pool. |

## Audit logs after workspace destruction

Workspace destruction records resources whose deletion could not be confirmed in the database audit log. Cloud Logging does not contain this audit log. Run the following query after removing members.

```sql
SELECT at, target, detail FROM audit_log WHERE action = 'workspace.destroy' AND detail LIKE '%NOT deleted:%'
```

For resources whose deletion could not be confirmed, see [Clean up remaining resources](nodes.md#clean-up-remaining-resources).

## Related

- [Replace nodes and recover workspaces](nodes.md): why a node runs short of disk
- [Kubernetes deployment overview](overview.md#disk-quota-gke): the disk quota on GKE
