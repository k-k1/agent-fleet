---
audience: "Deployment administrators building a new deployment on AWS ECS (`ecs` / `ecs-ec2`)"
source_of_truth: "`deploy/aws/ecs/cfn/*.yaml` for the templates, `deploy/aws/ecs/release-ecr.sh` and `standup.sh` for the scripts, `deploy/aws/ecs/cfn/PARAMETERS.md` for the parameters in detail"
---

# Build on ECS

English | [日本語](install.ja.md)

Build Agent Fleet on AWS ECS, start the Control Plane, and get to the point where you can sign in with your IdP.
The stacks and their order are in [ECS deployment architecture](overview.md). What to decide and ask others for beforehand is in [Prepare an ECS deployment](prepare.md).

## Deployment sequence

1. Create the service-linked roles once per account so ECS can create clusters. For per-member cost attribution, also verify Cost Explorer access so the Control Plane can read spending data.
2. Deploy `00-network`, `10-data`, and `20-platform` to create the network, EFS and RDS, ECR, the ECS cluster, and IAM roles.
3. Push the images to ECR so ECS can pull them.
4. Deploy any required optional stacks for the EC2 slot pool (`40-ec2-pool`), speech (`50-tts`), and self-hosted inference (`60-engines`).
5. Store the Control Plane secrets in SSM and register the redirect URI with the IdP for sign-in callbacks.
6. Deploy `30-ingress` to create the certificate, ALB, DNS, and Control Plane service. Verify that you can sign in to the Console.
7. For per-member cost attribution, start one workspace on the day of deployment. The Control Plane applies the tags and activates them for cost allocation after AWS discovers the keys, which can take up to 24 hours.

Run the commands from `deploy/aws/ecs/` in the repository. `standup.sh` follows the sequence above. By default, it rebuilds an existing deployment using parameters saved by `capture-env.sh`, such as `params/30-ingress`. It exits immediately if no saved parameters exist.

For a first deployment, use [AWS CloudShell](#build-from-aws-cloudshell) to enter the parameters interactively, [supply a parameter directory](#build-from-a-parameter-file) to `standup.sh`, or deploy each stack manually using the sections below.

## Build from AWS CloudShell

Open CloudShell in the account and region to build in, and run:

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

Select `ecs` (the default) or `ec2-single`, which runs Docker Compose on one EC2 instance. See [Deploy on a single EC2 instance](../aws-ec2-single.md#build-from-aws-cloudshell) for the latter. The installer downloads the latest release, verifies it against the release's `SHA256SUMS`, and downloads `crane`. Set `AF_VERSION=<v>` to pin the release.

The installer prompts for the stack name prefix, Console DNS name, Route 53 zone, administrator, sign-in allowlist, IdP client, `Persistence`, and whether to deploy the EC2 slot pool. It offers the matching public zone when selecting Route 53.

It writes a [parameter directory](#build-from-a-parameter-file) under `~/agent-fleet-ecs/` and runs `standup.sh`. Review and confirm the plan to start deployment. Allow about 30 minutes.

| Operation | Behavior |
|---|---|
| SSM secrets | It generates `cookie-secret` and `master-key` and stores the IdP client secret, each only when SSM does not have it. It never overwrites the keys. It shows the generated master key once, on the terminal: keep it in your password vault. An unattended run prints the command that reads it instead. An IdP client secret already in SSM is kept. When you give one that differs, the run stops; `AF_INSTALL_REPLACE_SECRET=1` replaces it (an interactive run asks instead). |
| CloudShell session credentials | It writes a profile named `agent-fleet-cloudshell` that holds only the region, in a config file of its own under `~/agent-fleet-ecs/aws/`: a profile of yours in `~/.aws` is not read. Outside CloudShell, set `AF_PROFILE=<profile>`. |
| Resume after interruption | CloudShell ends idle sessions, but the stacks keep deploying. Run the same command again: it waits for a stack still in progress and continues from the directory it wrote. |
| Upgrades | With the ingress stack already built, a run with a newer `AF_VERSION` copies the images into ECR and runs `update.sh` after you confirm. An upgrade that stopped part way is finished by running the same command again. Otherwise the same version only prints the Console's address again. `AF_INSTALL_MCP_CATALOG=off` keeps the MCP catalog off ([The MCP catalog](../secure/mcp.md#the-mcp-catalog)). Add it to the command you run: at a terminal the run still asks before upgrading, and an unattended run needs `AF_INSTALL_YES=1` and its usual answers as before. An upgrade passes it as `update.sh --mcp-catalog off`, and a first build writes it to the parameters. When the build continues saved answers or uses `AF_INSTALL_PARAMS_DIR`, a value unlike `McpCatalog` in `params/30-ingress` stops the run, which names the file to change. A deployment that already runs the version is not upgraded, so the run stops and prints the `update.sh` command that switches it. |
| Deployment configuration capture | It runs `capture-env.sh` after the build, as in [step 4](#build-from-a-parameter-file). |
| Pause, resume and tear down | `bash -s -- pause`, `resume` or `teardown` runs the bundle's `pause.sh` and `teardown.sh` with the same profile. See [Pause, resume and tear down from AWS CloudShell](lifecycle.md#pause-resume-and-tear-down-from-aws-cloudshell). |

- Register the redirect URI `https://<fqdn>/oauth2/callback` with your IdP ([step 2](#2-register-the-redirect-uri-with-your-idp)). The script prints it at the end. Then [add your first members](#add-your-first-members).
- Each AWS account can host one deployment per Region because ECR repository names are fixed.
  - For a second deployment in the same account, use a different Region and stack name prefix. The default prefix is `af-ecs`, and stack names range from `<prefix>-network` to `<prefix>-ingress`. IAM role names include the stack name and omit the Region.
  - If another deployment owns the repositories or an IAM role with the same name, `standup.sh` exits before creating resources.
- To build without questions, give every answer as an `AF_INSTALL_*` variable, or in a file named by `AF_INSTALL_ANSWERS`, and add `AF_INSTALL_YES=1`. [The script's header](https://github.com/k-k1/agent-fleet/blob/main/deploy/release/dist-repo/install-ecs.sh) lists them.
- To set a parameter the questions do not cover, fill in a copy of `deploy/aws/ecs/example/` and pass it with `AF_INSTALL_PARAMS_DIR=<dir>`.

## Build from a parameter file

`deploy/aws/ecs/example/` holds the parameters of a first build, one file per stack, in the format `capture-env.sh` writes. Copy it, fill it in and hand it to `standup.sh`, and the stacks are built in the order of this page with the images copied into ECR in between. The values in the repository are fictional. An environment-specific value is marked `<fill-in: …>`, and `standup.sh` refuses to build while one is left.

| File | Contents |
|---|---|
| `env` | The network, data and platform stack names. All defaults. The ingress stack is named with `--stack` |
| `params/00-network`, `10-data`, `20-platform` | The parameters people change. The rest take the template's default |
| `params/30-ingress` | The Console's name and zone, who may sign in, the IdP. The `<fill-in: …>` lines are here |
| `optional/40-ec2-pool`, `50-tts`, `60-engines` | Copy one into `params/` to build that layer. Its presence is the request. For the pool also set `WsRuntime=ecs-ec2` in `params/30-ingress` |

1. Do [the service-linked roles](#account-prerequisites) and [put the secrets in SSM](#1-put-the-control-planes-secrets-in-ssm) (the preflight checks that they exist), and have `crane` installed. Register the redirect URI with your IdP ([step 2](#2-register-the-redirect-uri-with-your-idp)).
2. From the repository root, copy the directory out of the repository and fill it in. Keep your copy outside the repository, as it holds your zone and addresses.

   ```bash
   cp -r deploy/aws/ecs/example ~/af-first-build
   $EDITOR ~/af-first-build/params/30-ingress
   ```

3. Read the plan, then build (also from the repository root).

   ```bash
   deploy/aws/ecs/standup.sh --profile <p> --region <r> --params-dir ~/af-first-build --image-tag <v>
   deploy/aws/ecs/standup.sh --profile <p> --region <r> --params-dir ~/af-first-build --image-tag <v> --yes
   ```

4. [Check that it works](#4-verify-the-deployment), then record what was built so that teardown and rebuild have it: `deploy/aws/ecs/capture-env.sh --profile <p> --region <r>` (add the same `--stack <name>` if you named the ingress stack).

- `--image-tag` is required: a first build has no recorded tag. It is the same release version the images are published under.
- The tool reads the directory and writes nothing into it. A later `standup.sh` without `--params-dir` reads what `capture-env.sh` saved.
- To rename the network, data or platform stack, change its name in `env` only: `standup.sh` passes the names on to the stacks that import from them. Name the ingress stack with `--stack`. A second deployment in the same account goes in another region (the ECR repositories have fixed names) and needs stack names of its own (IAM role names carry the stack name and no region); `standup.sh` stops when another deployment holds either.
- `Persistence` is a parameter of `params/10-data`; decide it there before the first build.
- A parameter you leave out takes the template's default. Every parameter is in [`cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md) and the pages for each option.

## Account prerequisites

### Create the service-linked roles

A fresh account has no `AWSServiceRoleForECS`, and creating a cluster with a Service Connect default namespace fails with "ECS Service Linked Role is not ready".

If you run self-hosted inference engines (`60-engines`), also create `AWSServiceRoleForEC2Fleet`, which AWS asks for before `CreateFleet`. Calls have gone through in an account without it, but it is cheap insurance.

`standup.sh` creates both. By hand, as below. It is idempotent: ignore the "has been taken" error on a re-run.

```bash
aws iam create-service-linked-role --aws-service-name ecs.amazonaws.com || true
aws iam create-service-linked-role --aws-service-name ec2fleet.amazonaws.com || true
# and, for a deployment that declares a `spot` offer:
aws iam create-service-linked-role --aws-service-name spot.amazonaws.com || true
```

For a deployment that declares a `spot` offer, run the third line too.

### Make Cost Explorer available (optional)

If you will split spend per member, the Control Plane reads it through the Cost Explorer API (`ce:GetCostAndUsage`) as `CpTaskRole`. The templates grant that permission. Whether the call succeeds also depends on these, which the templates cannot set:

| Requirement | Who configures it | Notes |
|---|---|---|
| Cost Explorer is enabled | The management (payer) account, once: in the Billing and Cost Management console, open Cost Explorer and choose **Launch Cost Explorer**. AWS documents this step for the management account's root user | The API cannot enable it. Enabling it in the management account enables it for the member accounts too |
| Member accounts may use Cost Explorer | The management account, in the Cost Management preferences ("Linked account access") | Only when the deployment runs in a member account. It applies to all member accounts or none, and not to a member account in an AWS Billing Conductor billing group. A member account sees only its own spend |
| No service control policy or permissions boundary keeps `ce:` actions out | The organization's administrator, or whoever set a boundary on the role | A deny, or an allow-list that leaves `ce:` out, wins over `CpTaskRole`'s policy. Service control policies apply only in member accounts |

"IAM user and role access to Billing information" in the Billing console is not one of these. It decides whether IAM users and roles (SSO roles included) can open the Billing and Cost Management console pages; it does not apply to the Cost Explorer API. Turn it on only if people need those pages.

Activating the cost allocation tags comes after the build ([Split spend per member](#enable-per-member-cost-attribution)).

## Deploy the base stacks

### Required stack capabilities

| Stack | `--capabilities` | Why |
|---|---|---|
| `00-network` | `CAPABILITY_IAM` | It declares the egress gateway's instance role |
| `10-data` | `CAPABILITY_AUTO_EXPAND CAPABILITY_IAM` | It declares `Transform: AWS::LanguageExtensions`. Under `Persistence=retain` it also creates the unnamed IAM role AWS Backup uses for the EFS backups |
| `20-platform` | `CAPABILITY_NAMED_IAM` | It creates named IAM roles |
| `40-ec2-pool`, `60-engines`, `30-ingress` | `CAPABILITY_NAMED_IAM` | Each attaches a named managed policy to the Control Plane's task role |

Without them the change set is refused with `InsufficientCapabilitiesException … Requires capabilities : [CAPABILITY_IAM]` or similar.

### Deploy in order

1. Deploy `00-network`.

   ```bash
   aws cloudformation deploy --stack-name af-ecs-network --template-file cfn/00-network.yaml \
     --capabilities CAPABILITY_IAM \
     --profile af-sandbox --region ap-northeast-1
   ```

2. Deploy `10-data`. For a deployment whose data must survive, use `Persistence=retain`.

   ```bash
   aws cloudformation deploy --stack-name af-ecs-data \
     --template-file cfn/10-data.yaml --capabilities CAPABILITY_AUTO_EXPAND CAPABILITY_IAM \
     --parameter-overrides Persistence=retain \
     --profile af-sandbox --region ap-northeast-1
   ```

3. Deploy `20-platform`.

   ```bash
   aws cloudformation deploy --stack-name af-ecs-platform \
     --template-file cfn/20-platform.yaml --capabilities CAPABILITY_NAMED_IAM \
     --profile af-sandbox --region ap-northeast-1
   ```

`Persistence` defaults to `delete`: deleting the stack deletes EFS and RDS with it.

## Push the images to ECR

The ECR repositories belong to `20-platform`, so deploy it first. Creating the repositories out of band makes the later `20-platform` deploy fail with AlreadyExists.

`release-ecr.sh` only checks that the repositories exist; it does not create them.

```bash
# images already local (built by deploy/release/build.sh):
VERSION=<v> ./release-ecr.sh --profile af-sandbox --region <region>
# or from the air-gap images tar (B) when the build host is a different machine:
VERSION=<v> ./release-ecr.sh --profile af-sandbox --region <region> \
    --images-tar agent-fleet-images-<v>.tar.gz
```

- The first form is for images built on this machine by `deploy/release/build.sh`, the second for pushing from the images tar made on another machine.
- Published releases include `workspace:<tag>-ecs` for ECS. It omits Go and Rust, which members can install in Settings. Copy it to `af-workspace:<tag>` to keep the tag in step with the Control Plane. Set `PUBLISH_ECS_WORKSPACE=1` when running `deploy/compose/release.sh` to build it locally and include it in the optional `--save` archive.
- `release-ecr.sh` copies `af-engine-tools` into ECR only when a `60-engines` stack **already exists** (an upgrade). For the first `60-engines`, copy it yourself in [Deploy the optional stacks](#deploy-the-optional-stacks) below.
- `af-engine-tools` exists only in GHCR and is never built locally or shipped, so it is copied registry to registry with `crane copy` rather than tagged and pushed. If neither ECR nor GHCR has that tag, the script stops. Run `engine-tools-image.yml` with that tag first.

### Push images manually

The script is a transcription of these commands.

```bash
aws ecr get-login-password --region <region> | docker login --username AWS \
    --password-stdin <acct>.dkr.ecr.<region>.amazonaws.com
# tag + push the images already built for local (no heavy rebuild here):
docker tag agent-fleet/control-plane:<tag> <acct>.dkr.ecr.<region>.amazonaws.com/af-control-plane:<tag>
docker tag agent-fleet/workspace:<tag>     <acct>.dkr.ecr.<region>.amazonaws.com/af-workspace:<tag>
docker push <acct>.dkr.ecr.<region>.amazonaws.com/af-control-plane:<tag>
docker push <acct>.dkr.ecr.<region>.amazonaws.com/af-workspace:<tag>
```

## Deploy the optional stacks

After the images are pushed and before `30-ingress`, deploy only what you use, in this order: `40-ec2-pool` (`ecs-ec2`), `50-tts` (speech), `60-engines` (self-hosted inference).

- The `50-tts` and `60-engines` services cannot start without their engine images in ECR (`af-voicevox`; `af-engine-tools`, `af-llamacpp`, `af-comfyui`), and the stack then sits in `CREATE_IN_PROGRESS`. Put them in ECR **before** the stack.
- For the first `60-engines`, copy `af-engine-tools` from GHCR under `60-engines`' `EngineToolsImageTag`.

  ```bash
  crane copy ghcr.io/k-k1/agent-fleet/engine-tools:<EngineToolsImageTag> <acct>.dkr.ecr.<region>.amazonaws.com/af-engine-tools:<EngineToolsImageTag>
  ```

- `standup.sh` copies the images in this order before deploying, but only when rebuilding from saved parameters. For a first build, copy them by hand: `af-voicevox` for speech is under "Turn it on" in [Add Japanese read-aloud](tts.md#turn-it-on), and `af-llamacpp` / `af-comfyui` for the inference engines are step 4 under [Inference engine prerequisites](engines.md#prerequisites).
- Each stack's parameters and images are in [Start using the EC2 slot pool](slot-pool.md), [Add Japanese read-aloud](tts.md) and [Add inference engines](engines.md).

## Start the Control Plane (`30-ingress`)

The Control Plane does the sign-in itself (`AuthMode=oauth`): Google, one OIDC IdP (Entra ID, Okta, Keycloak, Auth0, Cognito, GitLab) and GitHub, alone or side by side. The ALB only terminates TLS.
The Control Plane keeps its state in RDS Postgres and workspace homes live on EFS. Both are wired from `10-data`'s exports, so `10-data` must already be up.

### 1. Put the Control Plane's secrets in SSM

The secrets live in SSM SecureString parameters and are read by the execution role. They never go into a plaintext environment variable.

```bash
RG=ap-northeast-1
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/cookie-secret       --value "$(openssl rand -hex 32)"
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/master-key          --value "$(openssl rand -hex 32)"
# only the IdPs you enable are wired in
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/google-client-secret --value "<GOOGLE_OAUTH_CLIENT_SECRET>"   # your terminal, not shared
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/oidc-client-secret   --value "<AF_OIDC_<ID>_CLIENT_SECRET>"
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/github-client-secret --value "<GITHUB_OAUTH_CLIENT_SECRET>"
```

- GitHub sign-in also takes `30-ingress`'s `GithubAllowedOrgs` (which turns the button on) and `GithubClientId`, and `GithubAllowedDomains` is recommended ([`GithubAllowedOrgs` in `cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#githuballowedorgs)). The secret above is for the default `GithubLoginSecret=off`; a separate sign-in app uses `github-login-client-secret` instead ([GitHub sign-in extras](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#github-sign-in-extras)).
- Put only the secrets of the IdPs you use. Type the values in your own terminal, never on a shared screen.
- To encrypt `master-key` with your own KMS key instead of `aws/ssm`, add `--key-id <key ARN>` to its `put-parameter` and set `20-platform`'s `MasterKeyKmsKeyArn` to the same ARN **first**: the execution role's `kms:Decrypt` must exist before the Control Plane task starts. Details are in [Put the keys at rest on AWS KMS](../keys/kms.md#encrypt-the-afmasterkey-parameter-with-your-own-key).

The GitHub and Bitbucket OAuth apps for integrations (cloning and pull requests) are not deployment configuration. There is no CloudFormation parameter and no SSM entry for them; a tenant administrator registers them in the Console ([Choose the OAuth apps for integrations](../../admin/access/oauth-apps.md)).

### 2. Register the redirect URI with your IdP

Add `https://<your-fqdn>/oauth2/callback` to your IdP client's authorized redirect URIs. That one URI serves every IdP you enable.
How to create the client for each IdP is in [Set up how people sign in](../signin/overview.md).

### 3. Deploy `30-ingress`

`30-ingress.yaml` sits just under the 51,200-byte limit and is allowed to cross it. So that a future release that does cross it does not stop, always hand it over through the S3 bucket `20-platform` created ([Keep templates under the size limit](template-size.md)).

For a deployment that signs in with Google:

```bash
CFN_BUCKET=$(aws cloudformation describe-stacks --stack-name <platform stack> --query "Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue" --output text --profile <p> --region <r>)
aws cloudformation deploy --stack-name af-ecs-ingress \
  --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn --capabilities CAPABILITY_NAMED_IAM \
  --parameter-overrides GoogleClientId=<id> \
    Fqdn=af.example.com HostedZoneId=<your-zone-id> \
    AllowedEmails=you@example.com SuperAdminEmails=you@example.com \
  --profile af-sandbox --region $RG
```

For a Microsoft Entra ID deployment (or Okta, Keycloak and the like), pass the `Oidc*` parameters instead of `GoogleClientId`. With `GoogleClientId` empty, Google is simply not offered.

```bash
  --parameter-overrides OidcProviderId=ENTRA \
    OidcIssuer=https://login.microsoftonline.com/<tenant-guid>/v2.0 \
    OidcClientId=<application-client-id> OidcTrust=issuer \
    OidcLabelJa="Microsoft でサインイン" OidcLabelEn="Sign in with Microsoft" \
    Fqdn=af.example.com HostedZoneId=<your-zone-id> \
    AllowedDomains=example.co.jp SuperAdminEmails=you@example.co.jp
```

| Parameter | Details |
|---|---|
| `Fqdn` / `HostedZoneId` | The Console's name and the Route 53 hosted zone that contains it. The zone must be in this account |
| `AllowedEmails` / `AllowedDomains` | The email addresses and domains allowed to sign in |
| `SuperAdminEmails` | Who becomes a deployment administrator (super_admin) |
| `OidcIssuer` | For Entra ID, pin it to your tenant GUID. With `/common/` or `/organizations/` every Microsoft account in the world reaches the sign-in, and personal accounts can rewrite their own email, so the Control Plane refuses to start unless `OidcAllowedTids` is set |
| `ImageTag` | For release images, add `ImageTag=<v>`. The default `dev` matches a `:dev` push for development |

ACM's DNS validation and the Route 53 alias are automated. Certificate issuance adds a few minutes to the first deploy.

### 4. Verify the deployment

1. Check that `https://<your-fqdn>/readyz` answers 200. `/healthz` answers 200 even with a dead database, so `/readyz` is the one to check.
2. Open the Console and sign in as one of the `SuperAdminEmails`.
3. [Add your first members](#add-your-first-members). If you split spend per member, have a member start a workspace to [check cost attribution](#enable-per-member-cost-attribution).

## Add your first members

Open the Console URL and sign in with an account listed in `SuperAdminEmails`. New installations use invite-only provisioning (`AfProvision=invite`) by default. Use the `default` tenant created at startup.

1. In the Console account menu, open **Tenant settings**. If there is a tenant picker, select **Default** (slug `default`).
2. Open **Members** under **Operations** and scroll to **Add member** below the roster.
3. Enter the address the person signs in with in the **email** field, make sure the role is `member`, and press **Add**.

Send the member the Console URL. With a deployment-wide sign-in method, they can sign in with that address without being on the deployment's or the provider's email or domain allowlist. The deployment's lists are `AllowedEmails` and `AllowedDomains`. Requirements such as GitHub organization membership and Entra tenant restrictions still apply.

See [Add a member](../../admin/members/add.md) for invite rules and troubleshooting.

## Enable per-member cost attribution

Optional. If you want it, start on the day you build: spend can be split only for days when the resources already carried the tags.

**Deploying the stacks does none of this.** The templates carry only the IAM permission (`ce:GetCostAndUsage` on `CpTaskRole`). The tags are written by the running Control Plane, and there is no CloudFormation resource that activates a cost allocation tag. The order is:

1. Before the build, make sure Cost Explorer is available ([Make Cost Explorer available](#make-cost-explorer-available-optional)).
2. Deploy the stacks and start the Control Plane (the steps above on this page).
3. **Start one workspace.** The Control Plane writes the tags onto resources. Start it on the day you build, even if nobody uses it yet.
4. Wait for AWS to discover the tag keys (up to 24 hours).
5. Activate the cost allocation tags. In a standalone account or the management account, **the Control Plane normally does this for you**. In a member account of AWS Organizations, **the management account activates them by hand** (see below).

| Point | Details |
|---|---|
| Only tagged days | Spend from days before the Control Plane wrote the tags can never be attributed to anyone. Activation counts from the moment it is made; the days between the first tag and activation, the wait included, come back only with a backfill (below). |
| Once per key per account | Activation is keyed on the tag key alone, with no value dimension. New tenants and members need nothing. |
| Payer account only | Under AWS Organizations only the management (payer) account can see or activate cost allocation tags. A deployment in a member account cannot: `ce:ListCostAllocationTags` there answers `Linked account doesn't have access to cost allocation tags`. |
| Tag key discovery | A key AWS has never seen on a real resource is refused with `ValidationException: Tag keys not found`. |
| Exclude `af-workspace` | Do not activate this key. Its value is derived from the member's email address, and activating it copies that into the billing data (CUR, Cost Explorer, invoice CSVs). The Control Plane joins on `af-membership`, an opaque random id. |

The Control Plane retries activation on every poller tick until AWS has discovered each key. It skips `af-workspace` and leaves alone any tag a person switched off.

Activate by hand if the deployment is in a member account of AWS Organizations, if you removed the `CostAllocationTagActivation` statement from `CpTaskRole`, or if the Console reports it could not. Under Organizations, run these in the management account.

```bash
aws ce update-cost-allocation-tags-status --region us-east-1 \
  --cost-allocation-tags-status '[{"TagKey":"af-membership","Status":"Active"},
    {"TagKey":"af-tenant","Status":"Active"},{"TagKey":"af-role","Status":"Active"},
    {"TagKey":"af-pool","Status":"Active"},{"TagKey":"af-slot-size","Status":"Active"}]'
```

**Provided Bedrock routes need a second pair of tags.** A call on a [provided route](options.md#use-provided-routes) is billed to a session of the route role that carries `af-membership` and `af-tenant` as session tags. In the management account's Billing and Cost Management console these are cost allocation tags of the type **IAM principal**, separate from the resource tags above. AWS shows a key only after a tagged Bedrock call, which can take up to 24 hours, so make one call, wait, then filter the Cost allocation tags page by that type and activate both keys. Activation is not retroactive ([AWS: IAM principal attribution](https://docs.aws.amazon.com/bedrock/latest/userguide/cost-mgmt-iam-principal-tracking.html)).

`list-cost-allocation-tags` shows what AWS has found. A key listed as `Inactive` can be made `Active` at once; a key missing from the list is one nothing has written yet. The wait applies only the first time a key appears.

To attribute the days between the first tag and activation, the management account can backfill. **A backfill applies the current status of every cost allocation tag in the account, not only the Control Plane's keys**: a key someone has since switched off loses its past months as well, from the backfill month on. Check `list-cost-allocation-tags` first. Replace `YYYY-MM` with the earliest month that holds the spend, at most twelve months back (the date is always the first of the month). AWS accepts one request every 24 hours, and none while one is in progress:

```bash
aws ce start-cost-allocation-tag-backfill --region us-east-1 --backfill-from "YYYY-MM-01T00:00:00Z"
aws ce list-cost-allocation-tag-backfill-history --region us-east-1
```

Cost Explorer shows the result at its first daily refresh after the backfill reaches `SUCCEEDED` in the history. The Console shows a backfilled day only if the Control Plane re-reads that day after that refresh: each run re-reads the last 7 days by default, today included (`AF_CLOUD_COST_WINDOW_DAYS`, [Limits](../../ref/limits.md)). A day that has left that window by then keeps what the Control Plane recorded, so backfill as soon as the keys are active.

## Related

- [Prepare an ECS deployment](prepare.md)
- [ECS deployment architecture](overview.md)
- [Set up the alarm for an unreachable database](alarms.md): set it right after building
- [Turn on optional features with stack parameters](options.md)
- [IAM permissions for deploying](iam.md)
- [Troubleshoot ECS](troubleshooting.md)
