---
audience: "a deployment administrator of an AWS ECS deployment who sets the default CPU, memory and working disk of a workspace"
source_of_truth: "the parameters of `deploy/aws/ecs/cfn/30-ingress.yaml` and the Control Plane's ECS adapter (`control-plane/internal/runtime/runtime_ecs.go`)"
---

# Set the default workspace size

English | [日本語](workspace-size.ja.md)

Set the default CPU, memory, and working disk for ECS workspaces.
A tenant administrator changes the size per member in the Console ([Set the workspace size](../../admin/resources/workspace-size.md)); that value is clamped by the tenant cap.

## Parameters

| Parameter | Control Plane environment variable | Default | Description |
|---|---|---|---|
| `WsTaskCpu` | `AF_ECS_TASK_CPU` | `1024` | Fargate CPU units (1024 per vCPU) |
| `WsTaskMemory` | `AF_ECS_TASK_MEMORY` | `2048` | MiB |
| `WsDiskGiB` | `AF_ECS_WS_DISK_GB` | `50` | Working disk (ephemeral storage) in GiB, 21–200. A value of 0 uses Fargate’s free 20 GiB and disables cache relocation. |

## CPU and memory pairs

ECS accepts only specific CPU and memory pairs, and the steps are not uniform.

| CPU | Supported memory examples |
|---|---|
| 0.25 vCPU | 512, 1024 and 2048 MiB only |
| 8 vCPU | steps of 4096 MiB |
| 16 vCPU | steps of 8192 MiB |

- The Control Plane adjusts every request to a supported CPU and memory pair before it creates the task definition.
- The visible effect is that **raising CPU can also raise memory**: 4 vCPU cannot run below 8 GiB.

## Working disk

The working disk is **not persistent**: it is wiped when the workspace stops. Only the EFS home survives.

`WsDiskGiB` is also the switch for moving small-file trees off EFS onto that disk.

| Data | Component |
|---|---|
| The Go build cache, `uv`, Go modules | The workspace entrypoint |
| `node_modules`, `target`, `.venv`, `build` | Agent, on creation of each Git worktree |

- Both components relocate files only when the disk is **30 GiB or more**. A 20 GiB disk cannot hold both the image and the caches.
- On EFS these trees are 8–30× slower to write.
- The default is 50 GiB, so relocation is on.

### Cost

- Above the free 20 GiB you pay about $0.097 per GiB-month, **only while the task runs**.
- At the default size, a continuously running workspace costs roughly $2.9 per month for working storage. With idle stop, working storage costs less than $1 per month.
- Set `WsDiskGiB=0` to use the free disk and disable cache relocation.

### Existing stack settings

CloudFormation stores the parameter, so a stack created with `0` stays at `0` when you update it. To get 50 GiB, pass `WsDiskGiB=50` explicitly when you update.

## Disks above 200 GiB

Above 200 GiB the Control Plane switches the working disk to an ECS-managed EBS volume.

- Provide an ECS infrastructure role with the `AmazonECSInfrastructureRolePolicyForVolumes` policy via `AF_ECS_INFRA_ROLE`.
- The reference stacks do not create that role. Without it a request above 200 GiB silently falls back to the free default.
- Ephemeral storage covers everything up to 200 GiB.

## Related

- [Set the workspace size](../../admin/resources/workspace-size.md): the size per member (tenant administrator)
- [Keep costs down](cost.md)
- [Limits and defaults](../../ref/limits.md)
