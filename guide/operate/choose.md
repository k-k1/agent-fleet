---
audience: "someone deciding how and where to run a deployment"
source_of_truth: "ref/deploy-targets.md for what each target supports; this page for how to choose between them"
---

# Choose where to deploy

English | [日本語](choose.ja.md)

Select the deployment target for Agent Fleet. Changing deployment targets later requires migration effort, so evaluate your requirements before installing.

- **Target selection**: Use `compose` on a single Linux host unless you have specific constraints; otherwise select from the comparison table below.
- **AWS single-VM vs. ECS**: Choose between `ec2-single` and ECS based on container isolation and per-member fault isolation requirements rather than cost.
- **ECS (`ecs` vs. `ecs-ec2`) and egress**: Choose based on workspace start frequency and whether outbound traffic needs recording or filtering.

For a complete feature matrix by target, see [Deployment targets](../ref/deploy-targets.md).

## Start with compose

**For most deployments, choose `compose` on a single Linux host.** It is the default target, requires one host with Docker and a domain name (about an hour to set up), and serves as the baseline for all other targets.

## When to choose another target

| Condition | Target | Rationale and constraints |
|---|---|---|
| Docker cannot be installed on the host | **native** | Runs without containers. **Single user only**: without a container boundary, it refuses to start in shared mode. |
| Host is an Apple Silicon Mac | **compose** (macOS overlay) or **native** in a Linux VM | **Single user only**, bound to `127.0.0.1`. Verified with Colima, OrbStack, and Docker Desktop, and natively inside Lima and OrbStack VMs. Intel Macs are unsupported. See [Run on an Apple Silicon Mac](compose/macos.md). |
| AWS deployment, small team, cost-focused | **ec2-single** | Runs `compose` on a single EC2 VM rather than a separate container runtime. |
| Task-level isolation, per-member fault isolation, and rolling image updates required | **ecs** | Provides workload isolation rather than cost savings. |
| All `ecs` benefits plus fast workspace starts and persistent disk performance | **ecs-ec2** | Uses an EC2 instance pool with a persistent EBS volume per member. |
| Kubernetes or Google Cloud platform with scale-to-zero workspaces | **kubernetes** (preview) | Runs each workspace as a pod with a persistent volume per member. GKE Standard is the primary target. |

## Choose on AWS cost

ECS carries a higher baseline cost than a single EC2 instance. Approximate monthly estimates:

| Team size | `ec2-single` | ECS (weekdays, 8 hours/day) | Recommendation |
|---|---|---|---|
| Up to 5 | **$87** (`t3.large`, 30 GB disk, static IP) | $154 | **`ec2-single`**. ECS has a ~$110/month baseline floor that cannot be offset at this size. |
| Up to 15 | $283 (8 vCPU / 32 GB) | $240 | Roughly even; decide based on operational effort and isolation requirements. |
| 20 | $283–$368 | **$285** | Break-even point; decide on operational and isolation needs. |
| 20 (running 24/7) | $283 | $830 | A single VM is significantly cheaper when workloads do not go idle. |

- **ECS rarely reduces cost.** Choose ECS for task-level isolation, per-member fault isolation, rolling image replacement, and stricter instance-metadata and IAM role boundaries.
- Scale-to-zero offsets part of the ECS baseline premium rather than making ECS cheaper than a VM—reaching rough parity only around 20 weekday users.
- A single small team should use **`ec2-single`**, which operates identically to `compose` on a VM.
- Choose **ECS** when isolation or per-member availability is required, accounting for the ~$110/month baseline cost and assuming idle auto-stop is active so workspaces actually scale to zero.

### Fargate starts are billed by the NAT

NAT gateway data processing is not included in the monthly estimate table above.

- Fargate workspaces on AWS keep no local image cache, so **every workspace start pulls the full workspace image (about 918 MiB compressed) through the NAT gateway**.
- NAT gateways bill per GB processed. At $0.045–$0.062 per GB, each start costs roughly $0.04–$0.06 (about $120–$180/month at 100 starts per day).
- Rates vary by AWS region; check the NAT Gateway pricing section of [Amazon VPC pricing](https://aws.amazon.com/vpc/pricing/).
- Model downloads for self-hosted engines (`60-engines`) from Hugging Face or Civitai also traverse the NAT gateway.

If workspaces start frequently, choose **`ecs-ec2`**:

| Start condition | Image pull and NAT behavior |
|---|---|
| Existing slot with the same cached image | No layers pulled; roughly 65 MiB of NAT traffic in total. |
| New slot, recreated slot, cache miss, or updated image | Pulls the image again, but workspace subnets route S3 layer fetches through a free S3 VPC endpoint rather than the NAT gateway (verified in a test deployment only). |

- Golden snapshots are separate: they shorten CLI installation time, not NAT image-pull traffic.
- Workspaces can also route outbound traffic through an egress gateway instead of the NAT gateway (see below).
- Setup details are in [deploy/aws/ecs/README.md](../../deploy/aws/ecs/README.md).

### Choose the egress route on AWS

`EgressRoute` in `00-network` controls how **workspaces** reach the internet. The Control Plane and AWS host instances always use the NAT gateway.

| Aspect | NAT gateway (`nat-gateway`, default) | Egress gateway (`gateway`) |
|---|---|---|
| Recording | None. The **Admin → Egress** tab stays empty. | Records every workspace connection by hostname and IP, attributed to the workspace. **Egress** shows per-host counts; attributed events are available at `GET /api/admin/egress/events`. |
| Allowlist | Not enforced. | Supports `log-only` or `enforce` mode. |
| Hourly cost | NAT gateway only. | NAT gateway (still used by Control Plane and hosts), plus one small EC2 instance and its Elastic IP. |
| Per-GB cost | NAT data processing fee on all workspace traffic, including S3. | No NAT processing fee for workspace traffic; standard data transfer rates apply. |
| Operations | Managed by AWS. | Requires maintaining the gateway instance; workspaces lose outbound connectivity for a few minutes during instance replacement. |
| Availability | AWS-managed within one Availability Zone. | Single instance in one Availability Zone, replaced automatically. |
| Non-HTTP traffic (SSH Git, databases) | Allowed. | In `enforce` mode, only administrator-configured destination/port pairs (`tcp:` entries) pass. Recorded in both modes. |
| Addresses for external allowlists | NAT gateway IP only. | Two addresses: NAT gateway IP (Control Plane and hosts) and egress gateway IP (workspaces; can be allocated and registered before switching). |

- The egress gateway has been verified in a test deployment only and has not been validated in production.
- `pause.sh` stops the egress gateway as well and restores it with the same source IP address.
- Configuration and constraints are documented in [Control outbound traffic with a gateway](aws-ecs/egress-gateway.md).

## When to choose Kubernetes

> [!NOTE]
> The `kubernetes` runtime is a preview feature and is not supported for production workloads.
> Known limitations, terminal behavior during load-balancer connection drops, and cost estimates are listed in [Deployment targets](../ref/deploy-targets.md).

**When to choose it:**

- Your organization already operates workloads on Kubernetes.
- You run on Google Cloud and want pod-per-workspace isolation with compute billed only while workspaces run (similar to ECS on AWS).

**Requirements and overhead:**

- Requires learning Terraform and Kustomize if you do not use them yet.
- Carries baseline infrastructure costs similar to ECS (a node pool, managed database, and load balancer).
- Requires verifying every cluster isolation precondition listed in the Kubernetes runbook.

**When not to choose it:**

- Small teams optimizing for cost (a single VM is cheaper on any cloud).
- Clusters where you cannot dedicate a namespace and node pool.
- Clusters whose CNI plugin does not enforce `NetworkPolicy`.

Workspace home directories reside in a single zone and are not covered by backups.

## Settings with migration cost

| Setting | Impact |
|---|---|
| `AF_MASTER_KEY` | Losing this key makes all stored credentials permanently undecryptable. Store it in a secret vault separate from application data, never inside backups. |
| Absolute `DATA_DIR` path | Restores depend on its directory basename. Relocating it requires a migration procedure rather than a simple config edit. |
| Upgrades | Upgrades are one-way with no downgrade path; always take a backup before upgrading. |

Sign-in methods, limits, and sizing can be changed normally later. The domain name can also be changed, though doing so requires updating IdP redirect URIs, TLS certificates, and the URLs distributed to members ([Deployment decisions](../ref/deploy-decisions.md)).

## Related

- [Self-hosting at a glance](overview.md#where-the-commands-are): deployment procedures by target
- [Install Agent Fleet](install.md)
- [Deployment targets](../ref/deploy-targets.md)
- [Deployment decisions](../ref/deploy-decisions.md): post-selection configuration choices per target
