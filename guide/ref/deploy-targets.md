---
audience: "operators comparing deployment targets"
source_of_truth: "this table; the rows are checked against the runtime profiles the Control Plane accepts"
---

# Deployment targets

English | [日本語](deploy-targets.ja.md)

Compare the workspace runtimes, storage, and supported capabilities by deployment target. All targets use the same Agent Fleet core with a target-specific runtime adapter.

## Runtime profiles

| Profile | Workspace runtime | Home storage | When to use |
|---|---|---|---|
| `docker` | Container on the host's Docker daemon | Bind-mounted host directory | This is the default for an on-premises team sharing one host. |
| `native` | Sandboxed host processes without Docker | Host directory | Use it for a single-user environment where Docker is unavailable, such as a plain WSL2 installation. This runtime rejects shared mode because it lacks container isolation. |
| `ecs` | AWS ECS task on Fargate | EFS | Use it for AWS deployments that require no instance management. |
| `ecs-ec2` | ECS task on a pooled EC2 slot | Per-user EBS volume | Use it on AWS when lower startup latency or higher disk performance justifies managing instances, or frequent starts make Fargate's NAT image pulls costly. See [Fargate starts are billed by the NAT](../operate/choose.md#fargate-starts-are-billed-by-the-nat). |
| `kubernetes` | Pod in a dedicated StatefulSet per workspace | Per-user persistent block volume and a separate volume for logins and Claude state | The preview supports existing Kubernetes operators and Google Cloud deployments with workspaces that scale to zero. GKE Standard is the first cluster type verified. |

The runtime also accepts `local` for `docker`, `wsl` for `native`, `aws` for `ecs`, and `k8s` for `kubernetes`. An unrecognized profile causes startup to fail. The runtime has no fallback profile.

Select `ecs-ec2` explicitly to use the six-resource EC2 pool workspace in place of the two-resource Fargate workspace. Restore `ecs` to return to Fargate. This rollback requires only a profile change.

### Kubernetes preview on GKE

> [!NOTE]
> The `kubernetes` runtime has been verified on GKE Standard and is in preview. Production use is unsupported.

- Browser features, including the browser pane and headless Chromium, are unavailable.
- Each home volume is zonal and excluded from backups. Before starting a GKE deployment, confirm the region has enough [SSD disk quota](../operate/kubernetes/overview.md#disk-quota-gke).
- The GKE load balancer closes active WebSockets after 24 hours regardless of the configured timeout. The terminal pane shows `[disconnected]` and reconnects when clicked or when the browser tab is revisited. The shell and its tmux session keep running, as verified with a forced disconnect. See [Load balancer connection limits](../operate/kubernetes/gke.md#7-review-load-balancer-connection-limits).

For trials or single teams, `deploy/gcp/gke` provides a small configuration with one zone and no database standby. Its estimated minimum cost is about half the default configuration's if GKE free credit is available on the billing account, or about two-thirds if another cluster uses that credit. The estimates use measured prices. See [Default configuration costs](../operate/kubernetes/pause.md#default-profile-costs) and [Small configuration costs](../operate/kubernetes/pause.md#small-profile-costs).

### Apple Silicon

For `docker`, use Docker Desktop, OrbStack, or Colima with `deploy/compose/docker-compose.macos.yml`. For `native`, use the `linux-arm64` package inside a Linux VM such as Lima or an OrbStack machine. Both runtimes require a Linux environment and support single-user access on `127.0.0.1`. See [Run on an Apple Silicon Mac](../operate/compose/macos.md).

## Capability differences

| Capability | docker | native | ecs | ecs-ec2 | kubernetes (preview) |
|---|:--:|:--:|:--:|:--:|:--:|
| Isolation between users | ✓ | — | ✓ | ✓ | ✓ |
| Per-user CPU / memory limits | ✓ | — | ✓ | ✓ | ✓ |
| Per-user disk sizing | — | — | ✓ | ✓ | ✓¹¹ |
| Idle auto-stop | ✓ | ✓ | ✓ | ✓ | ✓ |
| Stop and restart with home preserved | ✓ | ✓ | ✓ | ✓ | ✓ |
| User guide in the workspace | ✓¹ | ✓¹ | ✓² | ✓² | ✓² |
| Browser pane | ✓ | ✓³ | —¹² | ✓ | —¹² |
| Cost attribution per member | — | — | ✓ | ✓ | — |
| Deployment-provided image engine | ✓⁴ | ✓⁴ | — | ✓⁵ | ✓⁴ |
| Deployment-provided chat engine | ✓⁶ | ✓⁶ | — | ✓⁶ | ✓⁶ |
| Member Recreate and Clean home (Danger zone) | ✓ | ✓ | ✓⁷ | ✓¹⁰ | ✓¹³ |
| Clean home by an administrator (offboarding) | ✓ | ✓ | ✓⁷ | ✓⁸ | ✓¹³ |
| Member home backup deletion | — | — | — | ✓⁹ | — |
| AWS KMS protection for Control Plane secrets | — | — | ✓¹⁴ | ✓¹⁴ | — |

### Guide delivery and browser support

¹ The guide is staged on the host and bind-mounted at startup.

² The container fetches the same guide tree from an internal Control Plane endpoint because the runtime cannot mount a host path into the task.

³ The lightweight `native` image omits Chromium. The runtime downloads it on demand at first use.

¹² Kubernetes and Fargate disable the browser pane, Chromium attachments, and headless Chromium. Kubernetes Pod Security `restricted` prevents Chromium's sandbox from using the setuid helper or user namespaces. Fargate does not allow the `SYS_ADMIN` capability, so its default seccomp profile blocks user namespaces and its setuid helper lacks the required capability.

The deployment requires sandboxed Chromium. Both `docker` and `ecs-ec2` provide `SYS_ADMIN` and support the browser. The Console disables unsupported entry points and explains why. [Lightweight previews](browser-pane.md#deployment-support) remain available.

### Deployment-provided engines

⁴ Configure a running ComfyUI instance on your network with one environment variable, or register LAN ComfyUI instances, borrowed engines, and OpenAI-compatible servers as engine entries. See [Generate images on your own ComfyUI](../operate/engines/comfyui.md).

⁵ `ecs-ec2` provisions GPU capacity for the deployment on demand. Fargate has no equivalent. Members can use their own CLI plans (Codex or Antigravity) to generate images from sessions on every target.

⁶ `ecs-ec2` uses the deployment's own GPU capacity for chat. On `docker`, `native`, and `kubernetes`, configure a running llama.cpp instance on your network with one environment variable. See [Chat on a llama.cpp on your LAN](../operate/engines/llama-cpp.md).

### Workspace recreation and home cleanup

#### ECS home operations (⁷)

The Control Plane cannot mount the member's EFS home directly. It starts the task configured by `HomeOpsTaskDef` in `30-ingress` to mount the file system and delete files. Fargate task startup takes a few minutes, so deletion finishes after the Console operation responds. Stacks without `AF_ECS_HOME_TASK` omit the operation buttons.

- Member **Recreate** or **Clean home** displays "Removing what Recreate / Clean home deletes from your home…" until the workspace is running again. If deletion fails, the workspace stays stopped. The member and the administrator's member list show the reason until the next start, including after a Control Plane restart.
- Administrator **Clean home** or **Destroy workspace** responds immediately and records the result in the audit log after the task completes. **Destroy workspace** deletes the EFS directories. On `ecs-ec2`, the same task deletes the EFS-backed Claude state, logins, and connections, even though the home itself is on EBS.

The Control Plane records the operation in its database before starting the task. It rejects workspace starts and additional operations on that home while the task runs, including across Control Plane restarts. Within one or two minutes after restart, it resumes monitoring the task and completes the operation. It starts the member's workspace unless the member was deleted, displays any failure reason, records the audit result, and removes the workspace entry for a destroy operation. Task output is in the workspace log group under the `home-ops` stream prefix.

The Control Plane releases the home only after observing the task stopped. If ECS stops reporting the task or the start response is lost, the Control Plane retries with the same request token. Within 23 hours of the first request, ECS returns the existing task if it is still running. If it has finished, the removal can run again safely because it operates only on the original files and the home has remained unavailable for startup.

An operator intervenes when the Control Plane log reports a legacy refusal without a database record, or when the task has not been observed stopped after 23 hours and ECS no longer guarantees request deduplication. In either case, verify in ECS that no task started by `af-home/<membership>` is running, then delete the SSM parameter `/af-ws/<workspace>/home-task`. In the 23-hour case, the Control Plane then finishes the operation automatically.

#### ECS on EC2 (⁸–¹⁰)

- ⁸ Administrator **Clean home** deletes the home volume and its hibernation copies. The next start builds a fresh home. Logins, connections, and Claude state are stored separately on EFS and normally survive. If a tool replaced one of those files after the last start, the file stays on the home volume until the next start and is deleted with the volume.
  - The AWS, Google Cloud, agy, Grok, Kiro, and opencode Console sign-ins are copied to EFS at every start, and the next start restores them into the fresh home. The copy does not have a sign-in or sign-out made after the last start. The Kiro and opencode conversations are not copied, so this operation deletes them. A member's own **Clean home** keeps both.
- ⁹ Only `ecs-ec2` supports home backups, and the operator must enable them. **Clean home** retains backups. Delete them separately from the member details, or use **Destroy workspace** to delete them with the workspace.
- ¹⁰ Member **Recreate** or **Clean home** marks the home, responds, and initiates a start. The startup dialog shows the deletion step, which runs after mounting the home and before the workspace starts. Larger homes take longer. The operation also works with sleeping workspaces, detached homes, and hibernation copies.

For member operations, a deletion failure leaves the workspace stopped so the next start can retry. Both actions are rejected without interrupting a start that is already in progress. Retry after startup completes. **Clean home** retains login and connection files by name, including files replaced by a tool since the last start. The first start afterwards reinstalls the agent CLIs, as on `docker`.

#### Kubernetes (¹¹, ¹³)

- ¹¹ Per-user disk sizing applies to the home volume, which supports expansion only.
- ¹³ Member **Recreate** and **Clean home** mark the home for deletion of files during the next start, as on `ecs-ec2`. Administrator **Clean home** deletes files immediately while the workspace is stopped. Both retain the home volume and the logins, connections, and Claude state on the separate state volume.

### AWS KMS encryption (¹⁴)

The operator enables this option in the stack. It is off by default. See [Put the keys at rest on AWS KMS](../operate/keys/kms.md).

When enabled, AWS KMS protects secrets that the Control Plane encrypts after the switch, including MCP connection headers, sign-in client secrets, engine tokens, session handoffs, and shares. Disabling the KMS key makes those secrets unreadable.

KMS wraps a member credential key only on a workspace where the key is first stored after the switch. The key remains derived from `AF_MASTER_KEY` for compatibility with existing stores, which can still be opened with the master key. Every target requires `AF_MASTER_KEY`.

## Installation guides

See the target-specific procedures in [Operate Agent Fleet](../operate/README.md). Each directory under `deploy/` includes a README with links to the relevant procedures.

| Target | Procedure |
|---|---|
| docker (compose) | [Deploy with Docker Compose](../operate/compose/install.md) |
| native | [Install the native package](../operate/native/install.md), and [Run it for yourself on WSL](../operate/wsl.md) for a personal WSL2 machine |
| ecs / ecs-ec2 | [deploy/aws/ecs/README.md](../../deploy/aws/ecs/README.md) |
| a single EC2 VM running compose | [Deploy on a single EC2 instance](../operate/aws-ec2-single.md) |
| kubernetes (preview; GKE, and other clusters) | [deploy/kubernetes/README.md](../../deploy/kubernetes/README.md) |

`ec2-single` uses the `docker` profile on a self-managed EC2 instance. Use it to deploy on AWS while managing the VM directly.

## Shared components

All targets share the workspace image and the agent it contains. Isolation strength, storage performance, and available egress controls depend on the underlying platform.
