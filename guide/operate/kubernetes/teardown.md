---
audience: "SREs removing a GKE deployment with Google Cloud project and cluster administrator access"
source_of_truth: "Terraform in `deploy/gcp/gke/` and manifests in `deploy/kubernetes/`"
---

# Tear down a GKE deployment

English | [日本語](teardown.ja.md)

Remove a GKE deployment, including its database, cluster, and network, and clean up remaining resources.

## Prerequisites

Set the [GKE shell variables](gke.md#shell-variables) and verify that the `kubectl` context points to the target cluster.

> [!WARNING]
> Teardown deletes the workspace and Control Plane (CP) disks, the Cloud SQL instance, and the data it contains. Back up any data you need to retain first. Cloud SQL, the cluster, and the KMS key have deletion protection enabled.

## Teardown procedure

1. In the Console, use **Destroy workspace** for every member. The disks are deleted with their claims.
2. To retain data, follow [CP upgrade step 2](upgrade.md#upgrade) to take backups. Deleting the overlay removes claim `af-cp-data`. The `Delete` reclaim policy removes its disk.
3. Follow [Find the CP's disk](backup.md#find-the-cps-disk) and record the disk name before deleting the overlay. StorageClass-provisioned disks use their volume name rather than the `af-cp-data` claim name. Use the recorded name to verify disk deletion afterward.

   Delete the overlay to remove the namespaces, CP, and disk. Check for remaining volumes and disks. A `Retain` volume from an interrupted restore keeps its disk (`$PREFIX-cp-data-…`). Delete any remaining resources.
   ```bash
   # first, read PV, HANDLE, ZONE and DISK with the block of "Find the CP's disk"
   kubectl delete -k "$OVERLAY"
   kubectl get pv | grep "$PREFIX-cp"
   gcloud compute disks describe "$DISK" --zone "$ZONE" --project "$PROJECT"   # must answer "not found"
   gcloud compute disks list --project "$PROJECT" --filter="name~$PREFIX-cp-data"   # restored or rehearsal disks
   ```
4. Lift every protection Terraform set, then apply and destroy.

| Resource | Required change |
|---|---|
| The cluster | `deletion_protection = false` |
| The Cloud SQL instance | **Both** `deletion_protection = false` (Terraform's own guard) and `settings.deletion_protection_enabled = false` (the Cloud SQL API's, which refuses the delete on its own) |
| The KMS key | Remove `prevent_destroy` |

```bash
$TF apply
$TF destroy
```

## Terraform deletion settings

The Terraform configuration uses the following deletion policies.

| Resource | Setting | Effect |
|---|---|---|
| `google_sql_database.agentfleet`, `google_sql_user.cp` | `deletion_policy = "ABANDON"` | The CP's database user owns the database it creates on first startup. Terraform skips deleting both because it cannot drop them directly. Deleting the Cloud SQL instance also removes the database and user. |
| `google_service_networking_connection.private_service_access` | `deletion_policy = "REMOVE_PEERING"` | Service Networking can report the connection as in use long after the instance is removed. This setting removes VPC peering so Terraform can delete the VPC. `ABANDON` would leave the peering in place and block VPC deletion. |

`ABANDON` skips the API call whenever Terraform deletes the resource, not only in a full destroy.

- Removing the database or user from the configuration, destroying either alone, or renaming one (which replaces it) while the instance stays leaves the old database, its data and the old IAM database user in Cloud SQL, no longer managed by Terraform.
- To delete one on purpose, resolve its ownership and dependencies, set `deletion_policy = "DELETE"` and apply first, or clean up by hand (and `terraform import` if it should be managed again).

A deployment created before these settings needs the `$TF apply` above to record them in state before `$TF destroy`. If the VPC delete is still refused because of the peering, delete it by hand and destroy again:

```bash
gcloud compute networks peerings delete servicenetworking-googleapis-com --network "$PREFIX-vpc" --project "$PROJECT"
```

## Observed teardown behavior

The following behavior was observed on a zonal cluster using the small profile.

| Item | Observed behavior and resolution |
|---|---|
| Cloud SQL and networking | With the deletion policies above, Terraform skipped database and user deletion (0 seconds). Cloud SQL instance deletion took about 2.5 minutes. Terraform deleted the Service Networking connection, address range, subnet, and VPC without a long delay or a manual peering deletion. |
| Certificate map | The Gateway controller removes the target HTTPS proxy asynchronously after cluster deletion. If the first `$TF destroy` fails on `google_certificate_manager_certificate_map` with "already being used by", wait about a minute and retry. One of three test teardowns required a retry. |
| Provider download | If `terraform init` fails with "connection reset by peer" while downloading a provider, rerun it. |
| Deleted namespace | If the workspace namespace was already deleted, `kubectl delete -k` reports `NotFound` for its NetworkPolicies and exits with status 1. The affected resources are already gone. |

Cloud KMS does not delete key rings. Key versions are scheduled for destruction after 30 days by default because `kms.tf` does not set `destroy_scheduled_duration`.

Redeploying with the same `name_prefix` therefore fails in `kms.tf` with "already exists". Use a different prefix or import the key ring and key into the new Terraform state.

## Resources to delete manually

- KMS keys are not deleted by Google Cloud; only their versions are scheduled for destruction.
- The CP disk snapshots and snapshot schedule remain after teardown. Delete them with `gcloud compute snapshots delete` and `gcloud compute resource-policies delete` when you no longer need them.

Those are the only manual leftovers: the database and user go with the instance, and the reserved private-service-access address range is a Terraform resource that the destroy deletes.

## Related

- [Pause a GKE deployment](pause.md): lower costs while retaining data
- [Back up and restore](backup.md)
- [Use idle stop and force-stop](../run/idle-stop.md)
