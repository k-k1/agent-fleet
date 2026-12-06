---
audience: "SREs deploying Agent Fleet on GKE Standard with Google Cloud project and cluster administrator access"
source_of_truth: "Terraform in `deploy/gcp/gke/` and manifests in `deploy/kubernetes/`"
---

# Build on GKE

English | [日本語](gke.ja.md)

Provision a GKE cluster and its supporting resources with Terraform, then apply the Kubernetes manifests. Verify that the Console responds at `https://<fqdn>`.

## Prerequisites

- Complete the checklist in [Prepare a Kubernetes deployment](prepare.md).
- Terraform satisfies all [cluster prerequisites](overview.md#prerequisites) (P1–P15). You need administrative access to the Google Cloud project and the cluster.

## Shell variables

Set `LOCATION` to the region for a regional cluster or the zone (`node_zones[0]`) for a zonal cluster such as the small profile.

Run all commands from the repository root. Each `gcloud` command specifies the target project so it does not affect a different default project. Set the following variables once per shell.

```bash
PROJECT=<project>          # Terraform's project_id
REGION=<region>            # Terraform's region
LOCATION="$REGION"         # the cluster's location: node_zones[0] instead when zonal_cluster = true
PREFIX=<name_prefix>       # Terraform's name_prefix
TF="terraform -chdir=deploy/gcp/gke"
OVERLAY="deploy/kubernetes/overlays/$PREFIX"   # your overlay; point it at the copy once you move it
```

## 1. Prepare the project (once)

1. Sign in to `gcloud` for the commands below and obtain Application Default Credentials for the Terraform providers.
   ```bash
   gcloud auth login
   gcloud auth application-default login
   gcloud auth application-default set-quota-project "$PROJECT"
   ```
2. Enable the APIs Terraform uses.
   ```bash
   gcloud services enable container.googleapis.com compute.googleapis.com \
     sqladmin.googleapis.com servicenetworking.googleapis.com certificatemanager.googleapis.com \
     dns.googleapis.com cloudkms.googleapis.com artifactregistry.googleapis.com iam.googleapis.com \
     --project "$PROJECT"
   ```
3. Check the regional SSD quota against the planned deployment capacity and request an increase if needed. A new project has 500 GB, which is insufficient for a second workspace node with the default profile. See [Disk quota (GKE)](overview.md#disk-quota-gke).
4. Check that the Cloud DNS managed zone for your domain already exists in the project (P13).
5. Create the state bucket if you do not have one, with versioning on.
   ```bash
   gcloud storage buckets create gs://<state-bucket> --project "$PROJECT" --location "$REGION" \
     --uniform-bucket-level-access
   gcloud storage buckets update gs://<state-bucket> --versioning --project "$PROJECT"
   ```
6. Decide where the images come from.

| Source | Setting |
|---|---|
| Administrator-provided Artifact Registry repository | Push `control-plane` and `workspace`, then set `artifact_registry_repository` to grant the node pool and CP read access to the repository. |
| Public registry (`ghcr.io/k-k1/agent-fleet/…`) | Leave `artifact_registry_repository` set to `null`. |

## 2. Apply Terraform

```bash
cp deploy/gcp/gke/terraform.tfvars.example deploy/gcp/gke/terraform.tfvars   # fill it in; gitignored
$TF init -backend-config="bucket=<state-bucket>" -backend-config="prefix=$PREFIX"
$TF apply
```

Configure the following settings in `terraform.tfvars`.

| Variable | Configuration |
|---|---|
| `name_prefix` | Use a unique prefix per deployment in the project. Terraform applies it to resource names, including the two namespaces (`<prefix>-cp` and `<prefix>-ws`), as required by P8. |
| `preview_domain` | Set a sibling of `fqdn` within `dns_zone`. Set `AF_PREVIEW_DOMAIN` in `cp.env` to the same value. |
| `authorized_networks` | Specify the networks allowed to access the control-plane endpoint. The StorageClass provider connects to that endpoint, so run `apply` from an authorized network. When `enable_private_endpoint = true`, run it from inside the VPC. |
| `min_master_version` | Set the minimum Kubernetes version (P1). The cluster starts at the release channel's default version. Every plan fails if the control plane runs below the minimum. |

**Preview domain**

Use sibling domains such as `preview.example.com` and `agent-fleet.example.com`. If previews use a child of the Console domain, a member's preview app can set cookies for the Console domain.

Using a separate registered domain provides stronger isolation. The bundled Terraform creates preview records only in `dns_zone`. To use a separate domain, extend Terraform to manage the second DNS zone. See [Separate the preview domain](../secure/controls.md#put-the-preview-domain-on-a-separate-domain).

**Address ranges**

`node_cidr`, `pod_cidr`, `service_cidr`, `control_plane_cidr`, and `private_service_access_cidr` cannot change after cluster creation. The plan fails if any of the first four ranges lies outside RFC 1918 or `100.64.0.0/10` (P15).

The workspace egress policy permits addresses outside those private ranges and the link-local range `169.254.0.0/16`, which includes the metadata server. Keep Private Service Access within RFC 1918 or `100.64.0.0/10` as well. The policy cannot block the range otherwise, and the plan does not validate this setting.

Certificate issuance begins after the DNS authorization records resolve. The certificate usually becomes `ACTIVE` within an hour. Check its status with the following command.

```bash
gcloud certificate-manager certificates describe $PREFIX-cert --project "$PROJECT"
```

### IAM permissions granted by Terraform

Terraform grants each permission to a single principal on a single resource. No grant targets the workspace namespace.

| Principal | Permissions |
|---|---|
| The CP's service account | Cloud SQL client and instance user, conditioned to this instance, and Artifact Registry reader on the repository |
| The node service account | Artifact Registry reader and the minimum node role (`roles/container.defaultNodeServiceAccount`: logs, metrics, and from 1.33 the autoscaler's metrics) |
| GKE's service agent | Encrypt/decrypt on the Secrets key |
| The CP's Kubernetes service account `<prefix>-cp/af-cp` | May act as the CP's service account |

### Small trial profile

For a trial or a single team. The commented block at the end of `terraform.tfvars.example` sets all of it:

| Setting | Value | Default profile |
|---|---|---|
| `node_zones`, `zonal_cluster` | one zone, `true` | a regional cluster with nodes in two zones |
| `sql_availability_type`, `sql_tier` | `ZONAL`, `db-custom-1-3840` (the smallest dedicated-core tier Postgres offers) | `REGIONAL` |
| `system_machine_type`, `system_node_count` | `e2-standard-2`, 1 | e2-standard-2 in each of two zones |
| `workspace_machine_type` | `n2-standard-4` | n2-standard-8 |
| `managed_prometheus` | `false` | on |

**Availability limitations**

- The zonal cluster's API server is unavailable during upgrades. Running workspaces continue to run but cannot be managed during the upgrade.
- Cloud SQL `ZONAL` has no standby instance. A zone outage or maintenance restart takes the CP offline until Cloud SQL recovers. Backups and point-in-time recovery remain enabled.
- The CP, its disk, workspace volumes, and workspace nodes are all in one zone. Running workspaces stop during a zone outage.

Changing `zonal_cluster` replaces the cluster. Choose it before the first `apply`. Moving an existing deployment requires rebuilding it.

**Resource constraints**

- The resource limits of a workspace pod must fit on one `n2-standard-4` node (approximately 4 vCPU and 16 GiB).
- A single `e2-medium` system node has about 0.94 allocatable vCPU, so the CP remains `Pending` with "Insufficient cpu" and its claim remains `Pending` as well. This profile uses `e2-standard-2`.
- Changing `system_machine_type` on a running cluster updates the existing node pool in place. This took approximately 6 minutes in testing.

> [!NOTE]
> This profile was tested on one zonal cluster. The initial `apply` took about 18 minutes, and the CP became healthy about 14 minutes after applying the overlay. Other zones, a regional cluster variant, other regions, and shared-core Cloud SQL tiers such as `db-g1-small` have not been tested.

The cost estimate is in [Pause a GKE deployment](pause.md#small-profile-costs).

## 3. Configure the kubectl context

Terraform does not touch your kubeconfig. **Before any `kubectl` command**, fetch this cluster's credentials and check that the current context is it — otherwise the namespaces, RBAC and Secrets below land on whatever cluster your kubeconfig pointed at:

```bash
eval "$($TF output -raw get_credentials)"     # gcloud container clusters get-credentials …
kubectl config current-context                # gke_<project>_<region>_<prefix>-gke
kubectl get nodes -L agent-fleet.io/pool      # the system and workspace pools
```

Do the same in every new shell before the procedures on the operating pages.

## 4. Grant database permissions (one time)

The CP's database user is an IAM user with no password and, at first, no rights. Give it the database, as the built-in `postgres` user, from a temporary pod inside the cluster.

- The instance has a private IP only, a workspace is outside the VPC, and `cloud-sql-proxy` is not installed there, so the grant runs from a pod on the cluster's nodes (a short-lived `postgres:17-alpine` pod with a restricted security context).
- Keep the `postgres` password in your vault, not here.

### With a terminal

```bash
gcloud sql users set-password postgres --instance "$PREFIX-pg" --project "$PROJECT" --prompt-for-password
DBUSER="$($TF output -raw cp_database_user)"
DBHOST="$(gcloud sql instances describe "$PREFIX-pg" --project "$PROJECT" --format='value(ipAddresses[0].ipAddress)')"
# The statements to paste into psql below (the pod knows nothing of $DBUSER):
echo "GRANT \"$DBUSER\" TO postgres; ALTER DATABASE agentfleet OWNER TO \"$DBUSER\"; ALTER SCHEMA public OWNER TO \"$DBUSER\";"
# The CP namespace does not exist yet (step 6 creates it); `default` does.
kubectl -n default run psql-grant -it --rm --restart=Never --image=postgres:17-alpine \
  --override-type=strategic \
  --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":70,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"psql-grant","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}' \
  -- psql "host=$DBHOST user=postgres dbname=agentfleet sslmode=require" -W
```

1. At the `Password:` prompt type the `postgres` password.
2. Paste the printed statements at the `psql` prompt. Expect `GRANT ROLE`, `ALTER DATABASE` and `ALTER SCHEMA` back; any `ERROR` means the grant is not done.
3. Leave with `\q`.

- Interactive `psql` does not exit on a SQL error, so read the replies.
- The password goes to `psql` over the pod's terminal only: it is in no command line, pod spec or API object.
- The pod is removed on exit (`--rm`); if the session dropped, delete it with `kubectl -n default delete pod psql-grant`.

### Without a terminal (a script, CI, an agent's shell)

The `-it` and `-W` flags require a terminal. For non-interactive runs, store the password in a temporary Secret and expose it as `PGPASSWORD` in a non-interactive pod. Run the SQL statements with `-c`, then delete the pod and Secret. This keeps the password out of the pod specification and the command arguments in the pod.

The earlier `gcloud sql users set-password … --prompt-for-password` command also requires a terminal. Without one, use `--password` to set a temporary password and rotate it to a new random value after the procedure. The password is visible in the command arguments while that `gcloud` invocation runs.

If you generate and set the password as shown below, the next block uses `PGPW` without prompting.

```bash
PGPW="$(openssl rand -base64 24)"                   # kept only in this shell
gcloud sql users set-password postgres --instance "$PREFIX-pg" --project "$PROJECT" --password "$PGPW"
```

The grant itself defines `DBUSER` and `DBHOST` on its own and stops if either is empty:

```bash
DBUSER="$($TF output -raw cp_database_user)"
DBHOST="$(gcloud sql instances describe "$PREFIX-pg" --project "$PROJECT" --format='value(ipAddresses[0].ipAddress)')"
[ -n "$DBUSER" ] && [ -n "$DBHOST" ] || { echo "DBUSER or DBHOST is empty: stop"; exit 1; }
PWDIR="$(mktemp -d)"; chmod 700 "$PWDIR"
cleanup() {
  rm -rf "$PWDIR"                                   # the local copy first: it needs no API
  kubectl -n default delete pod psql-grant --ignore-not-found --wait=false --request-timeout=30s \
    || echo "could not delete pod psql-grant: delete it by hand"
  kubectl -n default delete secret psql-grant-pw --ignore-not-found --request-timeout=30s \
    || echo "WARNING: secret psql-grant-pw may remain (it holds the postgres password): delete it by hand"
}
trap cleanup EXIT                                   # runs under `set -e` too
[ -n "${PGPW:-}" ] || { read -rs -p 'postgres password: ' PGPW; echo; }   # or read it from your vault
printf '%s' "$PGPW" > "$PWDIR/PGPASSWORD"; unset PGPW   # printf is a builtin: not in any argv
kubectl -n default create secret generic psql-grant-pw --from-file=PGPASSWORD="$PWDIR/PGPASSWORD"
kubectl -n default run psql-grant --restart=Never --image=postgres:17-alpine \
  --override-type=strategic \
  --overrides='{"spec":{"securityContext":{"runAsNonRoot":true,"runAsUser":70,"seccompProfile":{"type":"RuntimeDefault"}},"containers":[{"name":"psql-grant","securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}},"env":[{"name":"PGPASSWORD","valueFrom":{"secretKeyRef":{"name":"psql-grant-pw","key":"PGPASSWORD"}}}]}]}}' \
  -- psql -v ON_ERROR_STOP=1 "host=$DBHOST user=postgres dbname=agentfleet sslmode=require" \
  -c "GRANT \"$DBUSER\" TO postgres; ALTER DATABASE agentfleet OWNER TO \"$DBUSER\"; ALTER SCHEMA public OWNER TO \"$DBUSER\";"
kubectl -n default wait --for=jsonpath='{.status.phase}'=Succeeded pod/psql-grant --timeout=120s \
  || echo "grant pod did not succeed"
kubectl -n default logs psql-grant        # expect GRANT ROLE, ALTER DATABASE, ALTER SCHEMA
```

- The `EXIT` trap removes the password file first, then tries each delete on its own, so one failing `kubectl delete` (expired login, no connection) does not skip the rest; if the Secret could not be deleted it says so and you delete it by hand.
- The trap runs even when `wait` times out or a command fails under `set -e`; the `|| echo` keeps `logs` reachable so the `ERROR` can be read before the trap fires.
- The password file sits in a mode-700 directory on your machine for the length of the run; use a FIFO or your vault's own file mechanism if that is not acceptable.
- If the pod ends `Failed`, `logs` shows the `ERROR` and the grant is not done.
- Afterwards set a new `postgres` password (`gcloud sql users set-password … --prompt-for-password`, or a random value you do not keep): the old one was in a Secret object for the length of the run.

Only the variant without a terminal has been run as written (with the `read` line replaced by a generated password). The interactive `-it … -W` form has not been run exactly as written.

## 5. Configure the overlay

```bash
cp -r deploy/kubernetes/overlays/gke "$OVERLAY"
$TF output -raw kustomize_deployment > "$OVERLAY/deployment.yaml"
```

Configure the copied overlay as follows.

| File | Configuration |
|---|---|
| `cp.env` | `PUBLIC_BASE_URL` and `PUBLIC_DOMAIN` (the `fqdn`), `AF_PREVIEW_DOMAIN` (Terraform's `preview_domain`, or empty), the sign-in settings, `SUPER_ADMIN_EMAILS`. Keep `AF_TRUSTED_PROXY_HOPS=2` ([7. Review load balancer connection limits](#7-review-load-balancer-connection-limits)) |
| `kustomization.yaml` | `images:` — the CP image and the release tag |
| `base/cp-data.yaml` | Asks 20 GiB for the CP's own disk; patch it in the copy if the internal Git provider will hold more |

### Store the overlay outside the repository

Keep the overlay in an administrator-managed repository or secret store outside the Agent Fleet clone.

- **Relative paths.** The `resources: ../../base` entry and the `components:` entries `../../components/gke` and `../../components/params` are relative to the bundled `deploy/kubernetes/overlays/<name>/` directory. Update them to paths from the relocated overlay to `deploy/kubernetes/base` and `deploy/kubernetes/components/…` in the clone.
- **`OVERLAY`.** Set `OVERLAY=<your overlay>` in each shell. The commands in these guides use `$OVERLAY` to read or apply the relocated copy.
- **`newName`.** The copied `images:` entry includes a placeholder Artifact Registry path. For public images (`ghcr.io/k-k1/agent-fleet/…`), remove `newName` and keep `newTag`. For Artifact Registry, set `newName` to the repository.

`kubectl kustomize` rejects absolute directory references with `new root '…' cannot be absolute`. Verify the paths with `kubectl kustomize <your overlay>` before applying the overlay.

### Archive egress events (optional)

The CP can write each past UTC day of raw egress events to Cloud Storage before it purges them (`AF_EGRESS_ARCHIVE_URL`; [Control outbound traffic](../secure/egress.md#log-retention-and-archiving)). It is off by default: with `egress_archive = false` the plan has no bucket, no grant and no new setting for the CP.

| Variable | Default | Meaning |
|---|---|---|
| `egress_archive` | `false` | `true` turns it on |
| `egress_archive_existing_bucket` | `""` | Name of a bucket you already have. The module then manages only the CP's grants on it. Empty: the module creates `<name_prefix>-egress-archive-<project_id>` |
| `egress_archive_prefix` | `""` | Object prefix inside the bucket (the CP already writes under `egress/`). Segments of `A-Za-z0-9._-` joined by single slashes (`team/prod`); no `.`/`..` segment, no `#?%`, no slash at either end |
| `egress_archive_location` | `""` | Location of a created bucket; empty is `region` |
| `egress_archive_retention_days` | `null` | Delete archived objects after this many days (created bucket only). `null` never deletes: the archive is the only copy once the events are purged |

- A created bucket has uniform bucket-level access and public access prevention enforced, and `force_destroy = false`: Destroy stops at a bucket that still holds archived days.
- The CP's existing Google service account (the Workload Identity one; no second identity) gets `roles/storage.objectCreator` and `roles/storage.objectViewer` **on that bucket only**.
- The viewer role is not optional: the next run reads back a day it already wrote to verify it, and without it that read is a 403 and the purge stops at that day.
- A bucket you name is not modified apart from those two members; keep its public access prevention on yourself.

`cp.env` is touched only after `terraform output` succeeded: drop the old key and add the current line only when there is one. An empty output means the archive is off, and a key left behind would keep the CP archiving to a bucket it no longer has grants on.

```bash
if line=$($TF output -raw egress_archive_env); then
  sed -i '/^AF_EGRESS_ARCHIVE_URL=/d' "$OVERLAY/cp.env"
  [ -z "$line" ] || printf '%s\n' "$line" >> "$OVERLAY/cp.env"
else
  echo "terraform output failed: cp.env left as it was" >&2; false
fi
```

- A failed read (backend error, wrong `-chdir`, output not created yet) is never taken for "archive off": that would delete the key and make the next apply purge events unarchived. The block exits non-zero on a failed read: do not re-apply then.
- Then re-apply the overlay. `kustomize` refuses a `cp.env` that repeats the key, so do not append twice.

## 6. Apply the overlay and create the Secret

The Control Plane (CP) reads `af-cp-secrets`. The manifests do not include this Secret. Create it after the namespace exists.

```bash
kubectl config current-context                # still this cluster (step 3)
kubectl apply -k "$OVERLAY"
kubectl -n "$PREFIX-cp" create secret generic af-cp-secrets \
  --from-literal=AF_MASTER_KEY="$(cat master-key)" \
  --from-literal=AF_COOKIE_SECRET="$(openssl rand -hex 32)" \
  --from-literal=GOOGLE_OAUTH_CLIENT_SECRET="$(cat google-client-secret)"
```

- The CP pod remains in `CreateContainerConfigError` until you create the Secret. It then starts automatically.
- Generate `AF_MASTER_KEY` with `head -c 32 /dev/urandom | base64`, as for compose, and keep it somewhere durable that outlives this cluster (Secret Manager or your vault), not only in the Kubernetes Secret or a file on your machine (P14).
- It is needed again whenever the CP is recreated — a new cluster, or `af-cp-secrets` deleted — and a different key cannot read what the old one encrypted.
- Other sign-in secrets (`AF_OIDC_<ID>_CLIENT_SECRET`, `GITHUB_OAUTH_CLIENT_SECRET`) go in the same Secret.
- Rotate one with `kubectl create secret … --dry-run=client -o yaml | kubectl apply -f -` and then `kubectl -n "$PREFIX-cp" rollout restart deployment/af-cp`.

What the keys must be is in [Handle the deployment keys](../secure/deployment-keys.md).

## 7. Review load balancer connection limits

The `af-cp` Gateway (`components/gke/gateway.yaml`) provisions a **global external** Application Load Balancer. The classic load balancer closes even active WebSockets at the backend timeout, so this deployment uses the global external variant.

Terminal, mirror, and browser pane connections use WebSockets.

| WebSocket state | Disconnection condition |
|---|---|
| Idle (a terminal with no input or an inactive session) | The connection closes after the backend service's `timeoutSec`. The service default is 30 seconds. The `af-cp` `GCPBackendPolicy` in the same file sets it to 3600 seconds. |
| Active | The connection closes after 24 hours regardless of `timeoutSec`. This limit cannot be disabled, so the Console reconnects. |

To change `timeoutSec`, edit the file and reapply the overlay with `kubectl apply -k`. GKE updates the backend service within a few minutes. Run `gcloud compute backend-services list --project "$PROJECT"` to verify the value.

The Console sends a round-trip ping every 5 seconds and a heartbeat every 15 seconds on the same socket. In testing, the pings kept a terminal with no input connected more than 67 minutes beyond the 3600-second `timeoutSec`.

Browsers may delay or stop timers when a tab is hidden, a page is frozen, or the machine is asleep. The observed connection duration applies to the active page used in testing.

> [!NOTE]
> The 24-hour cutoff has not been tested. After a forced disconnection from a CP restart, the terminal pane displayed `[disconnected]`. Clicking it reconnected within a few seconds without reloading the page, and the shell and its tmux session were preserved. The browser receives a load balancer disconnection as the same abnormal closure, so the same reconnection action applies.

### `AF_TRUSTED_PROXY_HOPS` stays 2

The load balancer appends `<client>, <load balancer>` to whatever `X-Forwarded-For` it receives, and the CP counts from the right. With nothing in front of the load balancer, 2 names the real client.

- Raising it for a CDN or proxy in front is only safe when the load balancer cannot be reached except through that proxy (for example a Cloud Armor policy admitting only the proxy's addresses) **and** you have checked which entries the proxy appends or replaces.
- Otherwise a client that sends its own `X-Forwarded-For` straight to the load balancer chooses the address the CP sees, and walks past a tenant's network restriction.
- This setup supports no proxy in front of the load balancer.

## 8. Verify the deployment

```bash
kubectl -n "$PREFIX-cp" rollout status deployment/af-cp
kubectl get ns "$PREFIX-ws" -o jsonpath='{.metadata.labels.pod-security\.kubernetes\.io/enforce}'   # restricted
kubectl -n "$PREFIX-cp" get pvc af-cp-data    # Bound
kubectl -n "$PREFIX-cp" get gateway af-cp     # PROGRAMMED True, ADDRESS = lb_address
curl -sS https://<fqdn>/readyz
```

**Poll `/readyz` itself; `PROGRAMMED True` is not enough.** The Control Plane rollout can finish before the load balancer is ready.

- It has taken about 5 to 6 more minutes after the CP was ready before `/readyz` returned 200, and `curl` printed `000` (no connection) in the meantime, although DNS already pointed at the new address.
- The Gateway has turned `PROGRAMMED True` and `/readyz` still answered `000` for about 4 minutes after that.

Retry the request until it answers:

```bash
until [ "$(curl -sS -m 10 -o /dev/null -w '%{http_code}' https://<fqdn>/readyz)" = 200 ]; do sleep 30; done
```

`kubectl -n "$PREFIX-cp" get gateway af-cp -w` shows the Gateway's own state. A `kubectl wait --for=condition=Programmed gateway/af-cp` would stop too early for the same reason (it has not been tried).

### CP service account permissions

Every line must answer as shown:

```bash
SA=system:serviceaccount:$PREFIX-cp:af-cp
kubectl auth can-i create statefulsets -n "$PREFIX-ws" --as $SA       # yes
kubectl auth can-i delete pods -n "$PREFIX-ws" --as $SA               # yes (the erase pod)
kubectl auth can-i patch namespaces --as $SA                          # no
kubectl auth can-i create networkpolicies -n "$PREFIX-ws" --as $SA    # no
kubectl auth can-i list storageclasses --as $SA                       # no
kubectl auth can-i get "storageclass/$PREFIX-workspace" --as $SA      # yes
kubectl auth can-i create pods -n "$PREFIX-cp" --as $SA               # no
```

### NodeLocal DNSCache status

That is P11; this prints nothing:

```bash
kubectl -n kube-system get pods -l k8s-app=node-local-dns
```

### Workspace placement and DNS resolution

Sign in, start a workspace, and check that its pod runs on the workspace pool and resolves names:

```bash
kubectl -n "$PREFIX-ws" get pods -o wide -l agent-fleet.io/workspace
kubectl -n "$PREFIX-ws" exec <pod> -- getent hosts github.com     # an address, not empty
```

### Node isolation from workspaces

A workspace must reach no node, its own node included (P15). The pod itself reports `open` or `closed`.

- Every node line must say `closed`, and the last line, the control, `open`.
- Treat the check as invalid if it reports `ERROR` or omits all node results.

```bash
nodes=$(kubectl get nodes -o jsonpath='{.items[*].status.addresses[?(@.type=="InternalIP")].address}') \
  && [ -n "$nodes" ] || echo "ERROR: could not list the nodes"
probe() {  # <ip> <port>
  kubectl -n "$PREFIX-ws" exec <pod> -- bash -c \
    "if timeout 3 bash -c 'exec 3<>/dev/tcp/$1/$2' 2>/dev/null; then echo '$1:$2 open'; else echo '$1:$2 closed'; fi" \
    || echo "$1:$2 ERROR: exec failed"
}
for ip in $nodes; do for port in 22 10250 10256; do probe "$ip" "$port"; done; done
probe 1.1.1.1 443
```

### Home directory ownership

In that workspace's terminal, the home has to be `dev`'s and writable by nobody else, or `af-gcloud-exec` and `af-aws-exec` refuse to keep their state under it:

```bash
stat -c '%U:%G %A' /home/dev    # dev:dev drwxr-sr-x — no w for group or other (the s, from fsGroup, is harmless)
```

- The home is the directory `.af-home` of the home claim, which an init container running as `dev` creates — and moves an earlier home's files into — before the agent starts.
- The claim's root stays `root:dev` with group write, as the kubelet leaves it.

## Troubleshooting

| Symptom | Cause and resolution |
|---|---|
| CP pod remains in `CreateContainerConfigError` | `af-cp-secrets` does not exist. Create it in [step 6](#6-apply-the-overlay-and-create-the-secret) to start the pod automatically. |
| `curl https://<fqdn>/readyz` returns `000` | The load balancer is still provisioning. This takes a few minutes. Poll with the loop in [step 8](#8-verify-the-deployment). |
| Certificate does not become `ACTIVE` | The DNS authorization records do not resolve yet. The certificate usually becomes `ACTIVE` within an hour. |
| Workspace pod remains in `Pending` and the scale-up reports `QUOTA_EXCEEDED` | The SSD quota is exhausted. See [Disk quota (GKE)](overview.md#disk-quota-gke). |
| Workspace pod remains in `Init` | Check the reason with `kubectl logs <pod> -c home-layout`. After a rollback, see [Roll back to the previous home directory layout](upgrade.md#roll-back-past-the-home-layout). |
| All DNS lookups fail from a workspace | NodeLocal DNSCache is enabled (P11). |
| `kubectl kustomize` returns `new root '…' cannot be absolute` | The overlay specifies an absolute path. See [Overlay path configuration](#store-the-overlay-outside-the-repository). |

## Related

- [Prepare a Kubernetes deployment](prepare.md)
- [Kubernetes deployment overview](overview.md)
- [Back up and restore](backup.md): give the CP's disk a snapshot schedule after the first start
- [Set up alerts](alerts.md)
- [Set up how people sign in](../signin/overview.md)
