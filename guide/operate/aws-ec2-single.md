---
audience: "someone standing up the Docker Compose deployment on a single AWS EC2 instance"
source_of_truth: "`deploy/aws/ec2-single/cfn.yaml`, `deploy/release/dist-repo/install-ecs.sh` and `deploy/compose/release.sh` (authoritative if the guide differs)"
---

# Deploy on a single EC2 instance

English | [日本語](aws-ec2-single.ja.md)

Deploy Agent Fleet with Docker Compose on one EC2 instance using CloudFormation and the AWS CLI. Use the [AWS CloudShell installer](#build-from-aws-cloudshell) for interactive setup and later upgrades, or [deploy the template manually](#1-create-the-stack) with a bundle you build and upload.

## Architecture

The stack creates an Ubuntu 24.04 instance with Docker installed by cloud-init, a separate data volume mounted at `/srv/agent-fleet`, an Elastic IP, a Route 53 A record, and an instance role for Systems Manager. With the installer, the first boot also installs the release.

For manual deployments, the release bundle and images provide all installation files. Copy them to the instance, configure `.env`, and run `docker compose up -d`. A Git clone on the instance is unnecessary. At first startup, Caddy obtains a Let’s Encrypt certificate and the Console becomes available at `https://<Fqdn>`.

Use the AWS CLI to create or delete the stack. Terraform is unnecessary. The teardown section explains which resources can be retained. See [EC2 preparation](compose/prepare.md#requirements-for-a-single-ec2-instance) for planning and [Choose where to deploy](choose.md) for a comparison with ECS.

## Prerequisites

| What you need | Notes |
|---|---|
| The AWS CLI and IAM rights to deploy | EC2, Route 53, CloudFormation and IAM: the stack creates the instance role (`CAPABILITY_IAM`) and uses the `AWS::LanguageExtensions` transform (`CAPABILITY_AUTO_EXPAND`), and `ssm:GetParameters` on Canonical's public `/aws/service/canonical/*` parameters (CloudFormation reads both the x86_64 and the arm64 AMI parameter for every stack). The installer also writes the secrets to SSM Parameter Store (`ssm:PutParameter` and `ssm:GetParameter` on `/agent-fleet/*`) and sends Run Command (`ssm:SendCommand`, `ssm:GetCommandInvocation`, `ssm:DescribeInstanceInformation`). CloudShell already has the AWS CLI. |
| A Route 53 public hosted zone | If the domain is not delegated to that zone, see [The DNS caveat](#dns-delegation) below. |
| The region's default VPC | The instance and its security group go into the region's default VPC. The installer checks for it with `ec2:DescribeVpcs` before asking about the Console name, sign-in or instance. If the region has no default VPC, as can happen with AWS Control Tower, create one with `aws ec2 create-default-vpc --region <region>`, choose a region that has one, or deploy [ECS](aws-ecs/install.md), which creates its own VPC. |
| By hand only: Docker on a machine of the instance's architecture | Builds the release bundle and images: x86_64 (amd64) for `t3`, arm64 (an Apple Silicon Mac, for example) for `t4g`. The installer downloads a release instead. |
| An IdP client for sign-in | [Set up how people sign in](signin/overview.md) |

## Build from AWS CloudShell

Open CloudShell in the account and region to build in, and run the ECS installer; its first question is what to build. Answer `ec2-single`:

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

The installer downloads the latest release or the release pinned by `AF_VERSION=<v>` and verifies it against the release’s `SHA256SUMS`. Both the installer and `update.sh` accept only `x.y.z` release versions.

| Input | Value |
|---|---|
| Stack name | `af-single` by default |
| Console | DNS name and Route 53 hosted zone (matching public zone offered) |
| Sign-in | Administrator, allowed users, and IdP client |
| EC2 | `Persistence` and instance type: `t3` (x86_64) or `t4g` ([Graviton](#graviton-instances)) |

Before writing anything, the installer applies the same validation as `install-compose.sh` on the instance. Secrets cannot contain spaces, quotes, or `$`. Include the administrator in the sign-in allowlist. Review and confirm the plan to start the deployment.

Stack creation takes a few minutes. At first boot, the instance installs Docker, pulls the images, and gets a certificate. The installer waits for `https://<fqdn>/healthz` to return `ok`. The full procedure takes 5 to 15 minutes.

When the installer prints the Console URL, [add your first members](#add-your-first-members).

### Secret storage

Systems Manager Parameter Store holds `master-key`, `cookie-secret`, and the IdP client secret (`google-client-secret` or `oidc-client-secret`) under `/agent-fleet/<stack>/`. The installer generates the master key and cookie secret only if SSM does not have them. It prints a generated master key to the terminal once. Store it in a secret vault.

For a replacement IdP client secret, the installer writes a build-specific parameter such as `google-client-secret.b<time>` before stack creation. The stack references that parameter. A run interrupted after stack creation can continue using the value. If another run creates the stack first, the existing stack’s secret is unaffected.

The instance role can read only this prefix. It does not receive `AmazonSSMManagedInstanceCore`, which can read all parameters. Stack parameters and user data contain no secrets.

### Instance startup

User data creates and starts `agent-fleet-boot.service`. The service formats a blank data volume, mounts it at `/srv/agent-fleet`, installs Docker, reads the secrets, and runs `install-compose.sh` non-interactively.

The Compose directory is `/srv/agent-fleet/agent-fleet-<version>`, linked as `/srv/agent-fleet/current`. `DATA_DIR` is `/srv/agent-fleet/data`. Read the service log with `sudo journalctl -u agent-fleet-boot`. Docker requires the data volume to be mounted before it starts.

`current` is a link. Before you run `docker compose` on the instance, change to the directory it points at with `cd -P /srv/agent-fleet/current`. Compose names the project after the directory, so through the link `docker compose` can address a second project, `current`: it does not see the running Control Plane, and `docker compose up -d` there tries to create a second set of containers beside it. `backup.sh`, `restore.sh` and `update.sh` handle the link themselves; copies from a release without that fix need the same `cd -P`. If a `current` project is already running beside the real one, remove it with `docker compose -p current down`.

The service runs on every boot. If a package download or SSM read fails, reboot or rerun the installer to retry. The service starts the deployment on the volume using the Compose files used to start the Control Plane. Set `COMPOSE_FILE` in `.env` to persist a custom overlay.

### Name conflicts and stack policy

The installer accepts the hosted zone's own name, such as `example.com`, as the Console name. It stops on an existing A or CNAME record for the name or an NS record delegating that subdomain elsewhere. The zone's own NS and SOA records can coexist with the new A record, as can TXT, MX and AAAA records.

The installer also stops if another run creates the stack first. The data volume is a separate resource, and [`stack-policy.json`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ec2-single/stack-policy.json) blocks updates that would replace the instance or data volume.

### Upgrade with the installer

With the CloudFormation stack in place, rerun the installer with a newer `AF_VERSION` to update the Agent Fleet release. It reads the installed version and, after confirmation, invokes the new release’s `update.sh` on the instance through Systems Manager Run Command. SSH is unnecessary. The script runs a dry run before the upgrade and takes a backup before applying changes. See [Upgrade](run/upgrade.md).

If the release changes `docker-compose.yml` or `Caddyfile`, or adds a key to `.env.example`, the installer stops before making changes and prints differences between the releases. For differences against the instance’s files, it prints only the filenames to avoid exposing secrets. Full output is available on the instance at `/var/lib/agent-fleet/logs/` to root only. After reviewing the differences, rerun with `AF_INSTALL_BUNDLE_REVIEWED=1` or confirm when prompted in an interactive run.

When adopting the Compose bundle with the Caddy profile, use Session Manager to apply the Compose file changes and copy the new `backup.sh` to `/srv/agent-fleet/current` before continuing. If Caddy handles TLS, include `caddy` in `COMPOSE_PROFILES` and keep Caddy running. The installer runs the new `update.sh`. See [Release bundle changes](run/upgrade.md#release-bundle-changes).

If the installed version, instance Compose files, or release changes between the dry run and the upgrade, the installer stops before applying changes. Downgrades are unsupported. Only one command runs on the instance at a time.

> [!WARNING]
> Use the installer for release upgrades. CloudFormation resolves the AMI again on each stack update. A newer AMI would require instance replacement, which the stack policy blocks.

### Resume an interrupted run

For the same version, the installer prints the Console URL again if the Control Plane runs that version and the Console responds on the host and public name. Otherwise, it retries an incomplete first boot or starts the Control Plane or proxy if an upgrade left it stopped. It retains the upgrade backup.

If the CloudShell session ends, rerun the same command. The installer prints each Run Command ID when it sends the command and stores the ID in `~/agent-fleet-ecs/state/`. If you supply `AF_INSTALL_FQDN` when rerunning, it must match the existing stack. A mismatch stops the run to avoid upgrading a different deployment.

### Pause, resume and tear down from AWS CloudShell

The installer that builds the stack also pauses, resumes and tears it down (since the release that ships `ec2-single/pause.sh`; earlier releases refuse). It downloads the same release, runs the bundle's `ec2-single/pause.sh` and `ec2-single/teardown.sh`, and prints the account and Region before it changes anything. Name the deployment with `AF_INSTALL_TARGET=ec2-single` and `AF_INSTALL_STACK_PREFIX=<stack>` (`af-single` by default):

```bash
export AF_INSTALL_TARGET=ec2-single
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- pause --yes
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- resume
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- teardown --yes
```

Without `--yes`, `pause` and `teardown` print the plan and change nothing.

| Command | What it does |
|---|---|
| `pause` | Stops Docker Compose on the instance through Run Command, then stops the instance and waits until it is `stopped`. The stack is not changed. |
| `resume` | Starts the instance and waits for `https://<fqdn>/healthz` to answer `ok`. The boot service starts the deployment on the data volume. |
| `teardown` | Stops the instance, snapshots the data volume and waits for the snapshot, then deletes the stack. It prints the snapshot ID and the command that rebuilds from it. |

- **A pause saves only the instance's compute.** The root volume, the data volume and the Elastic IP (public IPv4) still bill. The Console returns on the same address. For none of those, tear down.
- **A teardown deletes the stack's Elastic IP.** A rebuild is served from a new address and its DNS record is written again. The snapshot is the rebuild source: build with `AF_INSTALL_DATA_SNAPSHOT=snap-…` ([Restore from a snapshot](#restore-from-a-snapshot-of-the-data-volume)). `--no-snapshot` skips it; with `Persistence=delete` the data is then lost, and the plan says so.
- `--purge-retained` also deletes the data volume that `Persistence=retain` kept. The snapshot stays, and the run prints the command that deletes it. It is refused together with `--no-snapshot`, which would delete the only copy. `--purge-secrets` deletes the SSM parameters that were under `/agent-fleet/<stack>/` when the teardown began, and refuses a stack whose `SsmPrefix` is anything else; without it they stay, so a rebuild in the same account reuses the master key.
- A teardown with a terminal asks for the FQDN to be typed; without one, `--yes` alone confirms. It deletes the stack it was shown (by its stack ID) and only a stack made from this template; a stack of the same name built meanwhile, or an ECS stack named by mistake, stops it. Besides the rights of the build, the AWS identity needs `ssm:SendCommand` and `ssm:GetCommandInvocation`, `ec2:StopInstances`, `ec2:StartInstances`, `ec2:DescribeVolumes`, `ec2:CreateSnapshot` and `ec2:DescribeSnapshots` (with `ec2:CreateTags` on the snapshot), `ec2:DeleteVolume` for `--purge-retained`, `ssm:GetParametersByPath` and `ssm:DeleteParameters` for `--purge-secrets`, and `cloudformation:DeleteStack`.
- If CloudShell ends the session, run the same command again. Both scripts read what AWS holds now and carry on. A teardown keeps a record (stack ID, volume, snapshot, parameter names) under `~/.config/agent-fleet/deploy/` until it finishes, and the installer keeps a marker beside its other state in `~/agent-fleet-ecs/state/`; a record of another deployment of the same name stops the run, and a snapshot taken before the stack's deletion began is taken afresh. If CloudShell reclaimed the home directory after the stack was gone, only `--purge-retained` and `--purge-secrets` are left to do by hand ([Remove retained data and secrets](#remove-retained-data-and-secrets)).
- Run one lifecycle command at a time. Do not upgrade while pausing, and do not build a stack of the same name until a teardown has finished: its `--purge-secrets` would delete the new build's parameters.
- With `--purge-retained`, do not attach the data volume to another instance, or write to it, from the moment the snapshot starts until the volume is deleted. The script checks the volume and the snapshot again just before it deletes the volume, but it cannot see a short attach and detach in between.
- `pause --fast`, `--keep-db`, `--keep-nat` and the NAT Elastic IP options belong to the ECS deployment and are refused here.

### Access and non-interactive installation

- Register `https://<fqdn>/oauth2/callback` with the IdP. The installer prints it at completion.
- To open a shell without an SSH key, use `aws ssm start-session --target <instance-id>` from the `SessionCommand` output. Leave `PublicKey` empty to keep port 22 closed.
- For unattended setup, supply all answers, including `AF_INSTALL_TARGET=ec2-single`, `AF_INSTALL_FQDN`, `AF_INSTALL_ADMIN`, and the IdP client, as variables or in the file specified by `AF_INSTALL_ANSWERS`. Set `AF_INSTALL_YES=1`.
- Supplying any answer disables prompts. The installer stops when a required answer is missing. See the [script header](https://github.com/k-k1/agent-fleet/blob/main/deploy/release/dist-repo/install-ecs.sh) for available variables.

### Restore from a snapshot of the data volume

1. Snapshot the data volume (the `DataVolumeId` output): `aws ec2 create-snapshot --volume-id <id>`, and wait until it is `completed`. Note the old stack's `InstanceType` too, while the stack still exists.
2. Delete the old stack, or choose another stack name and FQDN: the DNS name has to be free.
3. Build with `AF_INSTALL_DATA_SNAPSHOT=snap-…` (by hand: `DataSnapshotId`, with `DataVolumeSizeGb` at least the snapshot's size, and `Version` empty; the installer sets both). Name the instance type you noted as well (`AF_INSTALL_INSTANCE_TYPE`, by hand `InstanceType`): the default is `t3.large`, which puts a `t4g` deployment's data on the other architecture. No secrets are written, and nothing is installed afresh: the deployment keeps its own `.env`.
4. The first boot starts the deployment at `/srv/agent-fleet/current` as it is, whatever version it is; run the installer again with a newer `AF_VERSION` to upgrade it. A volume without `current` (a manual install that never made the link) starts nothing, and the installer stops: open a shell, `sudo ln -sfn /srv/agent-fleet/agent-fleet-<version> /srv/agent-fleet/current`, `sudo systemctl restart agent-fleet-boot`, and run the installer again.
5. Under another FQDN, the restored `.env` still names the old one, and the installer stops on it. In a shell, set `PUBLIC_DOMAIN=<new fqdn>` and `PUBLIC_BASE_URL=https://<new fqdn>` in `/srv/agent-fleet/current/.env` (`sudo`), run `sudo systemctl restart agent-fleet-boot`, register `https://<new fqdn>/oauth2/callback` with the IdP client, and run the installer again.

## 1. Create the stack

The steps from here to [3. Start it on the instance](#3-start-agent-fleet-on-the-instance) are the manual way. Leave `Version` empty, and the first boot only installs Docker and mounts the data volume. Apply the stack policy right after the first deploy: `cloudformation deploy` cannot set it.

Generate the SSH key locally. The private key never leaves your machine; only the public key is imported.

```bash
ssh-keygen -t ed25519 -N '' -f agent-fleet-test-key      # -> agent-fleet-test-key(.pub)

aws cloudformation deploy \
  --stack-name agent-fleet-test \
  --template-file cfn.yaml \
  --capabilities CAPABILITY_IAM CAPABILITY_AUTO_EXPAND \
  --parameter-overrides \
      HostedZoneName=example.com. \
      Fqdn=af.example.com \
      SSHLocation=<your-ip>/32 \
      PublicKey="$(cat agent-fleet-test-key.pub)"
aws cloudformation set-stack-policy --stack-name agent-fleet-test --stack-policy-body file://stack-policy.json

# read the outputs (public IP, FQDN, ssh command)
aws cloudformation describe-stacks --stack-name agent-fleet-test \
  --query 'Stacks[0].Outputs' --output table
```

Run the commands in `deploy/aws/ec2-single/`.

| Parameter | Default | Meaning |
|---|---|---|
| `HostedZoneName` | empty | An existing Route 53 public hosted zone, with the trailing dot (`example.com.`). Give it or `HostedZoneId`. |
| `HostedZoneId` | empty | The zone's ID. Wins over the name; needed when a private zone has the same name. |
| `Fqdn` | (required) | The Console's host name. Used for TLS and the OAuth redirect. |
| `SSHLocation` | `0.0.0.0/0` | The CIDR allowed to SSH. Pass your `<ip>/32` to lock it down. |
| `PublicKey` | empty | The SSH public key to import (the contents of your `*.pub`). Empty: no key pair and no port 22; reach the instance with Session Manager. |
| `InstanceType` | `t3.large` | `medium`, `large`, `xlarge` or `2xlarge`, of `t3` (x86_64) or `t4g` ([Graviton](#graviton-instances), arm64). For a `medium` one (4 GB), see [A small instance](#low-memory-instances) below. |
| `VolumeSizeGb` | `30` | The size of the root volume (the OS, Docker and its images). Deleted with the instance. |
| `AvailabilityZone` | the region's first | The zone of the instance and the data volume, fixed so the volume never has to move. |
| `DataVolumeSizeGb` | `50` | The encrypted data volume mounted at `/srv/agent-fleet`. Put `DATA_DIR` and the compose directory there. |
| `Persistence` | `retain` | `retain`: the data volume outlives the stack. `delete`: it goes with it. |
| `DataSnapshotId` | empty | Create the data volume from this snapshot ([Restore from a snapshot](#restore-from-a-snapshot-of-the-data-volume)). |
| `Version`, `SsmPrefix`, `AdminEmails`, … | empty | What the installer sets for the first-boot install. Leave them empty by hand |
| `LatestUbuntuAmi`, `LatestUbuntuArm64Ami` | Canonical's SSM parameters | The latest Ubuntu 24.04 AMI for x86_64 and for arm64; the instance type decides which is used. Leave them as they are; they work in any region. |

The outputs are `PublicIp`, `InstanceId`, `DataVolumeId`, `Fqdn`, `ConsoleUrl`, `OAuthRedirectUri`, `SessionCommand` and, with a key, `SshCommand`. The security group opens ports 80 and 443 to everyone, and port 22 to `SSHLocation` when `PublicKey` is given.

### DNS delegation

The Route 53 A record only works if the domain is delegated to that hosted zone (the registrar's NS are the zone's `awsdns-*` servers).
If the domain lives at another DNS provider, do one of these:

- Add the A record there instead.
- Skip DNS and use **sslip.io** on the Elastic IP. Set `Fqdn` and `PUBLIC_DOMAIN` to `<dash-separated IP>.sslip.io` (e.g. `203-0-113-7.sslip.io`): it resolves to the IP with no setup and still gets a real Let's Encrypt certificate.

## 2. Transfer the bundle to the instance

Build the images and the bundle on your machine, then copy them over. Nothing is cloned with git on the instance.

```bash
cd ../../..                                  # repo root
VERSION=0.1.0 deploy/compose/release.sh --save
scp -i deploy/aws/ec2-single/agent-fleet-test-key \
    deploy/compose/dist/agent-fleet-images-0.1.0.tar.gz \
    deploy/compose/dist/agent-fleet-0.1.0.tar.gz \
    ubuntu@<public-ip>:~
```

`0.1.0` is an example; use the version you build. `--save` writes, besides the bundle (`agent-fleet-<version>.tar.gz`), a tar of the images saved with `docker save` (`agent-fleet-images-<version>.tar.gz`).

> [!IMPORTANT]
> **Run this on a machine of the instance's architecture** (x86_64 for `t3`, arm64 for `t4g`). `--save` writes the images for the architecture of the machine it runs on only (it refuses several architectures), and images of the other one do not run on the instance.

## 3. Start Agent Fleet on the instance

```bash
ssh -i deploy/aws/ec2-single/agent-fleet-test-key ubuntu@<public-ip>
# on the VM: the compose directory goes on the data volume, beside DATA_DIR
sudo chown ubuntu: /srv/agent-fleet
tar xzf ~/agent-fleet-0.1.0.tar.gz -C /srv/agent-fleet && cd /srv/agent-fleet/agent-fleet-0.1.0
./load-images.sh ~/agent-fleet-images-0.1.0.tar.gz    # or: gunzip|docker load
cp .env.example .env
#   set DATA_DIR=/srv/agent-fleet/data, DOCKER_GID=$(getent group docker|cut -d: -f3),
#   PUBLIC_DOMAIN / PUBLIC_BASE_URL=https://<Fqdn>, the login IdP (GOOGLE_OAUTH_*,
#   AF_OIDC_PROVIDERS + AF_OIDC_<ID>_*, and/or AF_GITHUB_ALLOWED_ORGS +
#   GITHUB_OAUTH_CLIENT_ID/_SECRET), AF_COOKIE_SECRET,
#   AF_MASTER_KEY (generate!), AF_OAUTH_ALLOWED_DOMAINS, SUPER_ADMIN_EMAILS
# Keep COMPOSE_PROFILES=caddy for the bundled TLS proxy.
sudo mkdir -p /srv/agent-fleet/data && sudo chown 1000:1000 /srv/agent-fleet/data
# agent-fleet-boot.service starts what current points at on every boot
sudo ln -sfn /srv/agent-fleet/agent-fleet-0.1.0 /srv/agent-fleet/current
docker compose up -d
docker compose logs -f caddy cp
```

- Use the same `.env` variables and secret generation steps as in [Deploy with Docker Compose](compose/install.md#manual-installation).
- Ports 80 and 443 are open, so Caddy obtains a real Let's Encrypt certificate for `<Fqdn>`.
- Register `https://<Fqdn>/oauth2/callback` in the IdP's client. That one URI serves every IdP you enable.
- Open `https://<Fqdn>` and sign in.

About the first administrator:

- Make sure the first administrator is covered by the deployment's sign-in allowlist.
- Each tenant's sign-in page is `https://<Fqdn>/login/<slug>`.
- `SUPER_ADMIN_EMAILS` is read once at startup and is the only source of truth. Removing an address and restarting also revokes the role in the database.

### Low-memory instances

On `t3.medium` or `t4g.medium` (4 GB), lower `WS_MEMORY` in `.env` (e.g. `2g`) before starting a workspace. Otherwise the instance runs out of memory during the Claude install.

### Graviton instances

Choose a `t4g` type to run the deployment on Graviton (arm64): answer it at the instance type question, or set `AF_INSTALL_INSTANCE_TYPE=t4g.large`. The template picks the arm64 Ubuntu AMI for it. A release's images are published for both architectures unless the publisher turns arm64 off; a mirror or a fork that holds amd64 images only does not start on `t4g`.

- It needs a release whose template lists `t4g`. With an earlier `AF_VERSION` the installer stops before it writes a secret or creates the stack.
- The architecture is chosen when the stack is built. Changing an existing stack between `t3` and `t4g` replaces the instance, which the stack policy refuses. Tear the deployment down and build it again.
- The type has to be offered in the Region's first Availability Zone, where the installer builds; by hand, set `AvailabilityZone`.
- A teardown prints the instance type among the rebuild settings. Keep it: without it the rebuild is a `t3.large`.
- A rebuild from a data snapshot keeps the data and starts with the saved `.env`, so the images it names have to exist for the new architecture. A workspace reinstalls the npm, pip and uv packages it can at its next start; other programs that members installed have to be installed again.

## Add your first members

Open the Console URL and sign in with an account listed in `SUPER_ADMIN_EMAILS`. New installations use invite-only provisioning (`AF_PROVISION=invite`) by default. Use the `default` tenant created at startup.

1. In the Console account menu, open **Tenant settings**. If there is a tenant picker, select **Default** (slug `default`).
2. Open **Members** under **Operations** and scroll to **Add member** below the roster.
3. Enter the address the person signs in with in the **email** field, make sure the role is `member`, and press **Add**.

Send the member the Console URL. With a deployment-wide sign-in method, they can sign in with that address without being on the deployment's or the provider's email or domain allowlist. Requirements such as GitHub organization membership and Entra tenant restrictions still apply.

See [Add a member](../admin/members/add.md) for invite rules and troubleshooting.

## Protect the instance metadata

The instance requires IMDSv2 with a hop limit of 1 (`MetadataOptions` in `cfn.yaml`).

- The instance profile (Systems Manager, and reading the stack's secrets in SSM) is reachable from the host and the host-network Control Plane (one hop), not from the workspaces on docker bridges (two hops).
- Workspaces are started with `AWS_EC2_METADATA_DISABLED=true`. With `AF_WS_WORKLOAD_AWS=1` on the Control Plane they are not, but the hop limit stays, so the instance profile is out of reach either way.
- This template does not offer the Bedrock routes the deployment pays for (provided routes): the Control Plane would need an AWS identity of its own to assume the route role. Use the ECS stack's `ProvidedRoutes=on`.

For a stack created before this setting, apply it to the running instance rather than by updating the stack: `LatestUbuntuAmi` resolves again on every update, and a newer AMI replaces the instance. A stack from a template before the separate data volume keeps its data on the instance's own volume: do not update it with this template (that replaces the instance); build a new stack and restore a backup into it.

```bash
aws ec2 modify-instance-metadata-options --instance-id <id> \
  --http-tokens required --http-put-response-hop-limit 1 --http-endpoint enabled
```

Workspaces that were already running keep their old container and environment until they are stopped and started in the Console (`docker compose up -d` does not recreate them). After that, check from a workspace shell:

| What to check | `AF_WS_WORKLOAD_AWS` off (the default) | `AF_WS_WORKLOAD_AWS=1` |
|---|---|---|
| `echo ${AWS_EC2_METADATA_DISABLED:-unset}` | Prints `true`. | `unset`, by design |
| `aws sts get-caller-identity` with no profile | Fails with "Unable to locate credentials". | — |
| The token request below | Does not print `200`. | Does not print `200`. |

```bash
curl -s -o /dev/null -m 3 -w '%{http_code}' -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token
```

The other targets are in [Other operational controls](secure/controls.md#restrict-access-to-host-cloud-credentials).

## 4. Delete the stack

Delete the CloudFormation stack, then remove any retained resources as needed.

```bash
aws cloudformation delete-stack --stack-name agent-fleet-test
aws cloudformation wait stack-delete-complete --stack-name agent-fleet-test
```

The Elastic IP, security group, instance, instance role, Route 53 record and key pair are all deleted with the stack.

### Remove retained data and secrets

With `Persistence=retain` (the default), the data volume remains detached and continues to incur charges. Find it by the `Name` tag `agent-fleet-<stack>-data`. Take a snapshot if you need the data, then delete the volume.

```bash
aws ec2 delete-volume --volume-id <id>
```

Installer secrets are stored outside the stack. Delete them if you do not intend to recreate the stack. This requires `ssm:GetParametersByPath` and `ssm:DeleteParameters`. Each deletion call accepts at most 10 parameter names.

```bash
aws ssm get-parameters-by-path --path /agent-fleet/<stack> --query 'Parameters[].Name' --output text | tr '\t' '\n' | xargs -n 10 aws ssm delete-parameters --names
```

A deployment restored from the volume keeps the secrets in its own `.env`. Keep a separate copy of the master key in a secret vault.

Delete the IdP client used for testing, such as a Google Cloud Console OAuth client or an Entra or Okta app registration. Its client secret was used during the test.

### Resolve `DELETE_FAILED` for an imported key pair

The `AWS::EC2::KeyPair` handler touches SSM Parameter Store even for imported keys. If the deploying user lacks `ssm:*` (e.g. only `AmazonSSMReadOnlyAccess`), the key pair fails to delete with `InternalFailure` and the stack goes `DELETE_FAILED`.
Delete the stack retaining that one resource, then delete the key pair directly.

```bash
aws cloudformation delete-stack --stack-name agent-fleet-test --retain-resources KeyPair
aws cloudformation wait stack-delete-complete --stack-name agent-fleet-test
aws ec2 delete-key-pair --key-name agent-fleet-test-key
```

Granting the deploying user `ssm:PutParameter` and `ssm:DeleteParameter` on `/ec2/keypair/*` avoids it entirely.

## Related

- [Prepare a Docker Compose deployment](compose/prepare.md)
- [Build on ECS](aws-ecs/install.md) (the same installer, `AF_INSTALL_TARGET=ecs`).
- [Deploy with Docker Compose](compose/install.md)
- [Install Agent Fleet](install.md)
- [Back up and restore](run/backup-restore.md), [Upgrade](run/upgrade.md).
