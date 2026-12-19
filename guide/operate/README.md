---
audience: "whoever installs, upgrades and protects a deployment — IT / SRE with shell access to the host and deployment-administrator rights"
source_of_truth: "the runbooks under `deploy/` for commands; this shelf for what each step decides"
---

# Operate an Agent Fleet deployment

English | [日本語](README.ja.md)

Use this guide to deploy, maintain, secure, and troubleshoot a self-hosted Agent Fleet installation.

## Getting started

- [Self-hosting at a glance](overview.md): Review self-hosting capabilities, requirements, and operator responsibilities before adoption.
- [Choose where to deploy](choose.md): Choose between compose, native, AWS and Kubernetes, and compare AWS cost and egress routes.

## Install

- [Install Agent Fleet](install.md): Generate the secrets, configure sign-in, start it, sign in as the first administrator and welcome members.
- [Deployment decisions](../ref/deploy-decisions.md): Review installation decisions, which settings can change later, and where to configure each deployment target.
- [Choose the tenant and provisioning model](install-decisions.md): Configure TLS, invitation or automatic provisioning, tenant separation, and sign-in per tenant.

## Day-to-day operations

- [Back up and restore](run/backup-restore.md): Run `backup.sh` on a schedule and restore on another host.
- [Upgrade](run/upgrade.md): Move to a new release and move workspaces onto the new image.
- [Install into a closed network](run/air-gapped.md): Provide images, TLS, CLIs and diagram icons on a host that cannot reach the outside.
- [Give every agent instructions](run/fleet-policy.md): Have every agent read operating rules through the fleet policy.
- [Run opencode's shared server](run/opencode-server.md): Manage the server behind Terminal sessions and the opencode release.
- [Serve and update the SSH helper](run/ssh-helper.md): Give members the install command, set the helper versions Agent Fleet accepts, and mirror the files.
- [Expose it to the internet](run/public-internet.md): Identify publicly reachable endpoints and restrict access.
- [Tell deployments apart](run/deployment-label.md): Give each deployment a colour and a label.
- [Use idle stop and force-stop](run/idle-stop.md): Set the auto-stop times, stop workspaces that will not stop, pause the deployment.
- [Switch on Web Push](run/web-push.md): Configure environment variables and allowed hosts for push notifications to members’ mobile devices.

## Sign-in

- [Set up how people sign in](signin/overview.md): Review the shared IdP prerequisites, register the redirect URI, configure sign-in, and verify that it works.
- [Sign in with Google](signin/google.md): Create a client in Google Cloud Console and put it in `.env`.
- [Sign in with Microsoft Entra ID](signin/entra.md): Register an app in Entra and pin the issuer to your directory.
- [Sign in with GitHub](signin/github.md): Let in only members of your GitHub organisations.
- [Sign in with another OIDC IdP](signin/oidc.md): Connect Okta, Keycloak, Auth0, Cognito, GitLab and others.
- [Approve a tenant's own sign-in](signin/tenant-idp.md): Check, approve and stop an IdP a tenant registered.

## Troubleshooting

- [Diagnose deployment problems](diagnose/checklist.md): Review logs, health checks, and symptoms. See Docker host requirements, TLS troubleshooting, and frequently asked questions.
- [Troubleshoot sign-in](diagnose/cannot-login.md): Diagnose rejected sign-ins, missing sign-in buttons, and continued access after revocation.

## Security

- [Understand the threat model and residual risks](secure/threat-model.md): Learn where the isolation boundary is, prepare for the remaining risks, report a vulnerability.
- [Handle the deployment keys](secure/deployment-keys.md): Meet what `AF_MASTER_KEY` and `AF_COOKIE_SECRET` must be, add a key to a deployment without one, seal old values.
- [Control outbound traffic](secure/egress.md): Observe workspaces' outbound traffic and narrow it with an allowlist.
- [Turn on Workspace SSH](secure/workspace-ssh.md): Turn on the preview for the deployment, know what an SSH session is allowed to reach, and how connections stop and roll back.
- [Operate MCP and external-connection sign-in](secure/mcp.md): Open `/mcp` with OAuth, decide which client hosts to trust, read what arrived in the log.
- [Use development sign-in](secure/dev-signin.md): Know where `AUTH=dev` may be used, turn the development OIDC IdP on or off.
- [Other operational controls](secure/controls.md): Keep the preview domain, the sign-in allowlist, the audit log and the host's cloud identity right.
- [Revoke access and hand over super_admin](secure/offboarding.md): Remove people, end everybody's sessions, change the deployment administrator.

## Keys

- [Put the keys at rest on AWS KMS](keys/kms.md): On AWS, protect what the Control Plane seals with KMS and re-seal values stored before the switch.
- [Give each home its own key](keys/home-keys.md): On AWS, seal each member's credential store under its home's own key.
- [Rotate the bridge tokens](keys/bridge-tokens.md): Invalidate workspace tokens for one member or for everyone at once.

## ECS

- [Understand the ECS layout](aws-ecs/overview.md): Review what each stack creates and the order in which to deploy the stacks.
- [Prepare an ECS deployment](aws-ecs/prepare.md): Check what to ask others for, what cannot change later and what to decide, before you build.
- [Build on ECS](aws-ecs/install.md): Prepare the account, deploy the stacks, push the images and get to the first sign-in.
- [Turn on optional features with stack parameters](aws-ecs/options.md): Turn on preview subdomains, KMS, remote MCP, provided routes, timers and outside engines, and WAF.
- [Set up the alarm for an unreachable database](aws-ecs/alarms.md): Get an email when the Control Plane can no longer reach its database.
- [Upgrade on ECS](aws-ecs/upgrade.md): Move to a new release with `update.sh`, roll back, and clear a parameter.
- [Keep templates under the size limit](aws-ecs/template-size.md): Deploy `30-ingress`, which is over 51,200 bytes, through S3.
- [IAM permissions for deploying](aws-ecs/iam.md): Give the people or CI who deploy the least permissions, service by service.
- [Set the default workspace size](aws-ecs/workspace-size.md): Set the CPU, memory and working disk every workspace gets, and when caches move off EFS.
- [Turn on timed wakes](aws-ecs/schedules.md): Switch the scheduler off, or give a slow-booting deployment more time to wake a workspace.
- [Pin the outbound IP address](aws-ecs/egress-ip.md): Find the address to allow-list and keep it across a rebuild.
- [Control outbound traffic with a gateway](aws-ecs/egress-gateway.md): Route workspace egress through the egress gateway, register its address, pause it and go back.
- [Add Japanese read-aloud](aws-ecs/tts.md): Build the VOICEVOX engine stack and tune its automatic start and stop.
- [Add inference engines](aws-ecs/engines.md): Build the GPU engine stack, stage models into S3 by hand and tune the controller.
- [Keep costs down](aws-ecs/cost.md): Review baseline costs and cost controls, and migrate a running stack to an S3 gateway endpoint.
- [Back up and restore EFS](aws-ecs/backup.md): Turn on daily EFS backups and restore one member or the whole file system.
- [Stand up, pause and tear down with the scripts](aws-ecs/lifecycle.md): Record a deployment, pause and resume it, and know what each script does in which order.
- [Tear a deployment down](aws-ecs/teardown.md): Delete resources in dependency order and identify resources that remain.
- [Start using the EC2 slot pool](aws-ecs/slot-pool.md): Move workspaces onto EC2 slots with EBS homes (`ecs-ec2`), and know what changes and what it costs.
- [Choose the slots' machine types](aws-ecs/slot-types.md): Offer slot classes such as a cheaper or a Graviton one, and set the default.
- [Set up home hibernation and spare copies](aws-ecs/slot-homes.md): Hibernate unused homes, keep copies outside the AZ, restore from one, and destroy a workspace.
- [Replace and stop slots](aws-ecs/slot-maintenance.md): On `ecs-ec2`, replace outdated slots and notice and stop a slot that does not answer.
- [Troubleshoot the slot pool](aws-ecs/slot-troubleshooting.md): Find slot and home problems from the symptom, and remove a quarantined slot.
- [Troubleshoot ECS](aws-ecs/troubleshooting.md): Find build, upgrade and start problems from the symptom.

## Inference engines

- [Run inference engines on your own GPUs](engines/gpu.md): Configure each role’s mode, idle timeout, and GPU instance class, and set terms to exclude from every generated image.
- [Take models into the inference engines](engines/models.md): Import and enable models from Hugging Face and Civitai, and allow tenants to import models.
- [Check the inference engines' state and history](engines/status.md): Inspect running instances and requests, and review 14 days of uptime.
- [Run the read-aloud engine](engines/read-aloud.md): Provide and run the VOICEVOX engine, and keep the shared pronunciation dictionary.
- [Generate images on your own ComfyUI](engines/comfyui.md): Connect the image engine to a network-local ComfyUI instance, register models, and restrict access routes.
- [Borrow another deployment's engines](engines/borrow.md): Use chat and image engines from an AWS deployment on a self-hosted installation, and issue a token from the lending deployment.
- [Chat on a llama.cpp on your LAN](engines/llama-cpp.md): Point the chat engine at a llama-server on your network.

## Docker Compose

- [Prepare a Docker Compose deployment](compose/prepare.md): Review prerequisites, settings that require migration, and configuration choices for a single Linux host or EC2 instance.
- [Deploy with Docker Compose](compose/install.md): Write `.env`, start from source or from the published release images, and sign in as the first administrator.
- [Run on an Apple Silicon Mac](compose/macos.md): Run it for one person on a Mac's Docker engine or in a Linux VM.
- [Reach a one-person deployment over Tailscale](compose/remote-access.md): Open a home server's Console from your other devices with Tailscale Serve or Funnel and a Personal mode Google client.
- [Restore workspace access to the Control Plane](compose/workspace-listener.md): Configure a dedicated listener so workspaces can reach the Control Plane through the host.

## Native package

- [Install the native package](native/install.md): Install it on a single-user Linux host or WSL2 without Docker, and start with `af start`.
- [Update the native package](native/update.md): Stage a new version and switch with a restart, pin a version, carry it into a closed network.
- [Run Agent Fleet as a systemd service](native/service.md): Run `af start` as a systemd user service that continues after the terminal closes.
- [Reset or uninstall](native/uninstall.md): Wipe the data and start over, or remove it from the host.

## Other setups

- [Run Agent Fleet on WSL2](wsl.md): Try it alone, with no sign-in, on Docker inside WSL2.
- [Deploy on a single EC2 instance](aws-ec2-single.md): Stand up one EC2 instance with CloudFormation and run the Docker Compose deployment from the release bundle.

## Kubernetes

- [The Kubernetes deployment at a glance](kubernetes/overview.md): Review resource placement, cluster prerequisites, and GKE disk allocation.
- [Prepare a Kubernetes deployment](kubernetes/prepare.md): Check what to ask others for, what cannot change later and what to decide, before you build.
- [Build on GKE](kubernetes/gke.md): Stand it up with Terraform and the manifests, from the project to checking the load balancer.
- [Build on another cluster](kubernetes/other-clusters.md): Stand it up on a cluster other than GKE from the generic overlay.
- [Upgrade the CP](kubernetes/upgrade.md): Back up, move to a new version, and go back if you must.
- [Back up and restore](kubernetes/backup.md): Schedule snapshots of the CP's disk and rehearse restoring the database and the disk.
- [Set up alerts](kubernetes/alerts.md): Watch the CP, the certificate, pending workspaces and node disk in Cloud Monitoring.
- [Replace nodes and recover from a stopped node](kubernetes/nodes.md): Replace nodes without cutting sessions, recover from a node that stopped answering, clean up what Destroy left.
- [Pause and see the bill](kubernetes/pause.md): Put the deployment to sleep with `pause.sh`, and know what it costs.
- [Tear down](kubernetes/teardown.md): Remove the deployment and the leftovers.

See [Deployment targets](../ref/deploy-targets.md) for supported features and [Roles](../ref/roles.md) for permissions.
