---
audience: "deployment administrators standing up a new deployment on AWS ECS (`ecs` / `ecs-ec2`), and the people they ask to prepare parts of it (AWS, DNS and IdP administrators)"
search_keywords: "preparation, checklist, prerequisites, requirements, worksheet, parameter sheet"
source_of_truth: "the parameters and defaults in `deploy/aws/ecs/cfn/*.yaml`, and `deploy/aws/ecs/cfn/PARAMETERS.md` (a contradiction is a bug in this page)"
---

# Prepare an ECS deployment

English | [日本語](prepare.ja.md)

Before you start building on ECS, check on one page what to ask other people for, what cannot change later, and what to decide.
When everything is filled in, go on to the steps in [Build on ECS](install.md). The quickest is [one command in AWS CloudShell](install.md#build-from-aws-cloudshell), which asks for these values and builds.

## How it works

| What you do | What happens |
|---|---|
| Choose Fargate (`ecs`) or the EC2 slot pool (`ecs-ec2`) | The stacks you need, and the scope of what to decide, are settled |
| Decide the domain and ask other people to prepare their parts | The IdP client, the DNS zone and Cost Explorer access are ready by the day you build |
| Decide first what cannot change later | Nothing has to be rebuilt |
| Fill in the checklist | The parameters for each stack are ready |
| On the day you build, do what can only be done that day | Cost attribution and the alarm work from the start |

The numbers on the items (D-01 and so on) are those in [Deployment decisions](../../ref/deploy-decisions.md); how to choose is reached from there.

## Ask for these first

These need someone else's work and take time. Ask **after the domain (D-01) is decided**, because the redirect URI follows from it.

| What to ask for | From whom | What to tell them | Where it is used |
|---|---|---|---|
| An AWS account for this deployment alone | The AWS administrator | One account per deployment ([Understand the threat model and residual risks](../secure/threat-model.md)) | Every stack |
| IAM permissions for whoever (or whatever CI) deploys | The AWS administrator | [IAM permissions for deploying](iam.md) | Every stack |
| A Route 53 public hosted zone | The DNS administrator | Create the zone containing the Console's name (D-01) **in this account**, delegated from the parent domain | `30-ingress`'s `HostedZoneId` |
| A client at the sign-in IdP | The IdP administrator | The redirect URI `https://<Console name>/oauth2/callback`. What else to tell each IdP is in [Set up how people sign in](../signin/overview.md) | `30-ingress`'s sign-in parameters, and the client secret in SSM |
| Cost Explorer access (when you split spend per member) | The administrator of the management (payer) account | [Make Cost Explorer available](install.md#make-cost-explorer-available-optional) | The Control Plane reads spend |
| Allowing the outbound IP address (when the other side has an allowlist) | The administrator of the corporate firewall or the SaaS | One or two addresses, depending on the route (D-13). Allocate them beforehand and you can ask before the build ([Pin the outbound IP address](egress-ip.md)) | Before the build, or the day you build |
| Where alarms go | The operations team | The email address that receives them | `30-ingress`'s `CpAlarmEmail` |

## What cannot change later

| What | What changing it means |
|---|---|
| The AWS account and region | A different deployment. The data has to be moved |
| The stack names | Other stacks refer to them by name (`NetworkStackName` and the like). `30-ingress`'s is at most 29 characters (the ALB's name, `af-<stack name>`, has a limit). Under `Persistence=retain` the data stack's is at most 37 characters (the EFS backup vault's name limit). With `10-data`'s `EgressArchive=create`, it must also keep the bucket name `af-<stack name>-egress-archive-<account ID>-<region>` within 63 characters (17 characters in `ap-northeast-1`). As it goes into a bucket name, it cannot contain capitals either |
| The VPC range | `VpcCidr` defaults to `10.20.0.0/16`. There are six subnets: the four public and private ones are in `Mappings` → `Subnets` of `00-network.yaml`, the two workspace ones are `WorkspaceSubnet0Cidr` and `WorkspaceSubnet1Cidr`, and all are fixed in `10.20.x`. If that range overlaps your corporate ranges or something you will reach over VPN or peering, change `VpcCidr`, the template's four and the two parameters together before the first build (the six must not overlap and must fit inside the VPC). Once built, other stacks import the VPC and the public and private subnets, so an ordinary stack update cannot change them. The two workspace subnets can change, and `update.sh` passes the new subnets to `30-ingress` |
| `10-data`'s `DbName` and `DbUsername` | `30-ingress` connects with the defaults `agentfleet` and `afadmin`. Do not change them |
| `AF_MASTER_KEY` (D-09) | Lose it and the credentials stored encrypted under it are unreadable. A restore needs the same key |
| The day cost attribution starts | Spend from a period when the resources carried no tags cannot be attributed to a member. If you will split spend, start on the day you build ([Split spend per member](install.md#split-spend-per-member-optional)) |

## What to decide

### Shape and size

- [ ] **Fargate or the EC2 slot pool** (`30-ingress`'s `WsRuntime`; [Choose where to deploy](../choose.md#fargate-starts-are-billed-by-the-nat)). One value switches it back, but the home lives in a different place (on Fargate on EFS, on `ecs-ec2` on EBS) and its contents do not move in either direction ([Build the pool](slot-pool.md#build-the-pool))
- [ ] With Fargate, the default workspace size (`WsTaskCpu`, `WsTaskMemory`, `WsDiskGiB`; [Set the default workspace size](workspace-size.md))
- [ ] With `ecs-ec2`, pass `40-ec2-pool`'s output `SlotLaunchTemplateId` as `30-ingress`'s `Ec2SlotLaunchTemplate` (empty, the Control Plane does not start). Decide the slot types and their maximum number (`Ec2SlotTypes`, `Ec2MaxSlots`) and the home size (`Ec2HomeGiB`) too ([Start using the EC2 slot pool](slot-pool.md))
- [ ] With `ecs-ec2`, know that an EBS home cannot leave its AZ ([Before you use several AZs](slot-pool.md#before-you-use-several-azs))
- [ ] Whether to use read-aloud (`50-tts`) or self-hosted inference engines (`60-engines`) ([Add Japanese read-aloud](tts.md), [Add inference engines](engines.md))

### Names and the way in

- [ ] D-01 The Console's name (`Fqdn`) and the zone that contains it (`HostedZoneId`)
- [ ] D-12 Whether to use preview subdomains (`PreviewDomain`, and `PreviewHostedZoneId` when the zone differs; [Choose the domain and the zone](options.md#choose-the-domain-and-the-zone))
- [ ] Who may reach the ALB (`00-network`'s `AlbIngressCidr`, by default anyone) and whether to put WAF in front ([Put WAF in front](options.md#put-waf-in-front))

### Sign-in

- [ ] D-04 The IdPs. On ECS, Google (`GoogleClientId`), one OIDC IdP (`OidcProviderId`, `OidcIssuer`, `OidcClientId`, `OidcTrust`) and GitHub (`GithubAllowedOrgs`, `GithubClientId`, `GithubAllowedDomains`, with the secret in SSM at `<SsmPrefix>/github-client-secret`; [`GithubAllowedOrgs` in `cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#githuballowedorgs)) can be used side by side. The Control Plane does the sign-in itself (`AuthMode=oauth`)
- [ ] D-05 The addresses and domains allowed to sign in (`AllowedEmails`, `AllowedDomains`)
- [ ] D-06 The first deployment administrator (`SuperAdminEmails`)
- [ ] D-07 Whether people not on a roster get in (`AfProvision`, default `invite`)
- [ ] D-08 Whether to split tenants (after the build, in the Console's **Admin**)

### Data and keys

- [ ] D-10 Whether the data survives (`10-data`'s `Persistence`; `retain` for production; [Decide whether data survives](cost.md#decide-whether-data-survives)). Under `retain`, deleting the stack leaves EFS in place and a final RDS snapshot. The daily backups are also of EFS and RDS; an `ecs-ec2` home on EBS is not included (its spare copies are in [Set up home hibernation and spare copies](slot-homes.md))
- [ ] D-11 How many days EFS backups are kept (`EfsBackupRetentionDays`, default 7; [Back up and restore EFS](backup.md))
- [ ] D-09 Generate `AF_MASTER_KEY` and the cookie secret, and put them in SSM (with the default `SsmPrefix`, `/af-cp/master-key` and `/af-cp/cookie-secret`) and in the vault
- [ ] Whether to keep the keys at rest on KMS ([Put the keys at rest on AWS KMS](../keys/kms.md)). To encrypt the `AF_MASTER_KEY` parameter with your own key, set `20-platform`'s `MasterKeyKmsKeyArn` **first**

### Outbound traffic

- [ ] D-13 The workspaces' outbound route (`00-network`'s `EgressRoute`; [Choose the egress route on AWS](../choose.md#choose-the-egress-route-on-aws)). Through the gateway (`gateway`) the other side registers two addresses ([Register two addresses](egress-gateway.md#register-two-addresses))
- [ ] Whether the outbound address must stay the same across a rebuild (`NatEipAllocationId`, and `GatewayEipAllocationId` with `GatewayEipAddress` for the gateway; [Pin the outbound IP address](egress-ip.md))

### Images

- [ ] D-14 The version (`30-ingress`'s `ImageTag`, the same for the Control Plane and the workspaces). Push to ECR after `20-platform`

## On the day you build

1. Check that `https://<Console name>/readyz` answers 200, and that a `SuperAdminEmails` account can sign in
2. Record the parameters passed to each stack with `capture-env.sh` (the CloudShell installer runs it for you; the values exist only in the deployment, and rebuilding and tearing down need them; [Run `capture-env.sh` first](lifecycle.md#run-capture-envsh-first))
3. Confirm the subscription in the alarm's SNS confirmation mail ([Set up the alarm for an unreachable database](alarms.md))
4. If you split spend, start one workspace
5. Look up the outbound address and hand it to whoever keeps the allowlists ([Look up the address](egress-ip.md#look-up-the-address); with the gateway, [Register two addresses](egress-gateway.md#register-two-addresses))

## A filled-in example

An example filled in with fictional values. Write down what you decided in this shape.

The same decisions go into the parameter files of a first build: copy `deploy/aws/ecs/example/`, fill it in and hand it to `standup.sh` ([Build from a parameter file](install.md#build-from-a-parameter-file)). The table is the worksheet; the files are what the tool reads.

| No. / item | Stack | Parameter | Example value |
|---|---|---|---|
| Shape | `30-ingress` | `WsRuntime` | `ecs` |
| Workspace default | `30-ingress` | `WsTaskCpu` / `WsTaskMemory` / `WsDiskGiB` | `1024` / `2048` / `50` |
| Account and region | all | `--profile` / `--region` | `<AWS CLI profile>` / `ap-northeast-1` |
| Stack names | all | | `af-ecs-network` / `af-ecs-data` / `af-ecs-platform` / `af-ecs-ingress` |
| VPC range | `00-network` | `VpcCidr` | `10.20.0.0/16` (default) |
| D-13 Outbound route | `00-network` | `EgressRoute` | `nat-gateway` (default) |
| D-10 Keep the data | `10-data` | `Persistence` | `retain` |
| D-11 EFS backup days | `10-data` | `EfsBackupRetentionDays` | `7` |
| D-01 Console name | `30-ingress` | `Fqdn` / `HostedZoneId` | `af.example.com` / `<zone ID for af.example.com>` |
| D-12 Preview | `30-ingress` | `PreviewDomain` | empty (not used) |
| D-04 IdP | `30-ingress` | `OidcProviderId` / `OidcIssuer` / `OidcClientId` / `OidcTrust` | `ENTRA` / `https://login.microsoftonline.com/<tenant GUID>/v2.0` / `<application ID>` / `issuer` |
| D-05 Allowed | `30-ingress` | `AllowedDomains` | `example.co.jp` |
| D-06 Administrator | `30-ingress` | `SuperAdminEmails` | `admin@example.co.jp` |
| D-07 Admission | `30-ingress` | `AfProvision` | `invite` (default) |
| Alarm | `30-ingress` | `CpAlarmEmail` | `oncall@example.co.jp` |
| D-14 Version | `30-ingress` | `ImageTag` | `<release version>` |
| D-09 Secrets | SSM | `/af-cp/master-key` / `/af-cp/cookie-secret` / `/af-cp/oidc-client-secret` | The generated values (never written on this page). Vault holding the copy: `<vault name>` |

## Related

- [Build on ECS](install.md)
- [Understand the ECS layout](overview.md)
- [Turn on optional features with stack parameters](options.md)
- [Deployment decisions](../../ref/deploy-decisions.md)
- [Choose where to deploy](../choose.md)
