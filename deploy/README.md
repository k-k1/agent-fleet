# Deployment targets and release tooling

This directory contains deployment templates, local development helpers, and release
tooling for Agent Fleet. For a published release, start with the installation guide
for your target. See [Choose where to deploy](../guide/operate/choose.md) for the
target comparison and [Develop from source](../README.md#develop-from-source) for local development.
Docker Compose, ECS, and Kubernetes all set CPU and memory limits per workspace.

| Path | Purpose |
|------|---------|
| [`compose/`](compose/README.md) | Docker Compose on one Linux host. [Install with Docker Compose](../guide/operate/compose/install.md). |
| [`aws/ec2-single/`](aws/ec2-single/README.md) | Docker Compose on one AWS EC2 instance. [Install from AWS CloudShell](../guide/operate/aws-ec2-single.md#build-from-aws-cloudshell) and select `ec2-single`. |
| [`aws/ecs/`](aws/ecs/README.md) | Amazon ECS with task-level workspace isolation. Includes CloudFormation templates and `release-ecr.sh` for publishing images to Amazon ECR. [Build on ECS](../guide/operate/aws-ecs/install.md). |
| [`native/`](native/README.md) | Single-user Linux or WSL2 without Docker. Workspaces use a bubblewrap sandbox without cgroup CPU or memory limits. [Install the native package](../guide/operate/native/install.md). |
| [`kubernetes/`](kubernetes/README.md) | Kustomize base and overlays for the Control Plane, RBAC, and NetworkPolicies. GKE Standard is the primary target for `AF_RUNTIME=kubernetes`. |
| [`gcp/gke/`](gcp/gke/README.md) | Terraform around a GKE cluster for the `kubernetes` profile (VPC, cluster, Cloud SQL, NAT, load balancer certificate, IAM). |
| [`release/`](release/) | Release build & publish tooling: `build.sh` (artifact orchestrator), `publish-dist.sh` (GitHub Releases publish), `dist-repo/` (seed of the public distribution repo incl. `install.sh`). |
| [`comfyui-lan/`](comfyui-lan/comfyui-lan.sh) | Runs the fleet's pinned ComfyUI image on a LAN GPU host under docker, for `AF_COMFY_URL` / the LAN ComfyUI panel ([guide](../guide/operate/engines/comfyui.md#run-the-fleets-image-on-a-gpu-machine), ADR 0076 P2). |
| [`local/`](local/) | Local development helpers (`run-dev.sh` etc.), the WSL personal-use preset ([guide/operate/wsl.md](../guide/operate/wsl.md)), and CI test scripts (stub tests, e2e smoke). |
| [`macos/`](macos/README.md) | The maintainers' macOS acceptance run (`acceptance.sh`) behind the Apple Silicon support claim. Not shipped. |

The target READMEs link to the [operator guide](../guide/operate/README.md), which contains the installation and maintenance procedures.
`release/stage-docs.sh` copies the runbook READMEs into the shipped docs
as `operate/runbooks/<name>.md` and rewrites their links to the staged guide.

Release engineering design and gates: [docs/log/35-packaging.md](../docs/log/35-packaging.md). Deployment architecture
and portability: [docs/build/09-deploy.md](../docs/build/09-deploy.md).
