---
audience: "deployment administrators standing up a new deployment on AWS ECS (`ecs` / `ecs-ec2`), and the people they ask to prepare parts of it (AWS, DNS and IdP administrators)"
source_of_truth: "the parameters and defaults in `deploy/aws/ecs/cfn/*.yaml`, and `deploy/aws/ecs/cfn/PARAMETERS.md` (a contradiction is a bug in this page)"
---

# Prepare an ECS deployment

English | [日本語](prepare.ja.md)

Before you start building on ECS, check on one page what to ask other people for, what cannot change later, and what to decide.
When everything is filled in, go on to the steps in [Build on ECS](install.md).

## How it works

| What you do | What happens |
|---|---|
| Choose Fargate (`ecs`) or the EC2 slot pool (`ecs-ec2`) | The stacks you need, and the scope of what to decide, are settled |
| Decide the domain and ask other people to prepare their parts | The IdP client, the DNS zone and billing access are ready by the day you build |
| Decide first what cannot change later | Nothing has to be rebuilt |
| Fill in the checklist | The parameters for each stack are ready |
| On the day you build, do what can only be done that day | Cost attribution and the alarm work from the start |

The numbers on the items (D-01 and so on) are those in [Deployment decisions](../../ref/deploy-decisions.md); how to choose is reached from there.

## Ask for these first

These need someone else's work and take time. Ask **after the domain (D-01) is decided**, because the redirect URI follows from it.

| What to ask for | From whom | What to tell them | Where it is used |
|---|---|---|---|
| An AWS account for this deployment alone | The AWS administrator | One account per deployment. Separation between companies holds only when the accounts are separate ([Understand the threat model and residual risks](../secure/threat-model.md)) | Every stack |
| IAM permissions for whoever (or whatever CI) deploys | The AWS administrator | [IAM permissions for deploying](iam.md) | Every stack |
| A Route 53 public hosted zone | The DNS administrator | Create the zone containing the Console's name (D-01) **in this account**, delegated from the parent domain with `NS` | `30-ingress`'s `HostedZoneId` |
| A client at the sign-in IdP | The IdP administrator | The redirect URI `https://<Console name>/oauth2/callback`. For Entra ID, pin the issuer to your own tenant GUID ([Set up how people sign in](../signin/overview.md)) | `30-ingress`'s `GoogleClientId` or `Oidc*`, and the client secret in SSM |
| Billing access (when you split spend per member) | The administrator of the payer account | Turn on "IAM user and role access to Billing information" in the Billing console ([Turn on billing access](install.md#turn-on-billing-access-optional)) | The Control Plane reads spend |
| Allowing the outbound IP address (when the other side has an allowlist) | The administrator of the corporate firewall or the SaaS | The NAT gateway's address, known once the deployment is built. Two addresses through the gateway (`EgressRoute=gateway`) ([Pin the outbound IP address](egress-ip.md)) | The day you build |
| Where alarms go | The operations team | The email address that receives them | `30-ingress`'s `CpAlarmEmail` |

## What cannot change later

| What | What changing it means |
|---|---|
| The AWS account and region | A different deployment. The data has to be moved |
| The stack names | Other stacks refer to them by name (`NetworkStackName` and the like). Under `Persistence=retain` the data stack's name is at most 37 characters (the EFS backup vault's name limit) |
| `00-network`'s `VpcCidr` and subnet ranges | The VPC is rebuilt. If you will connect a LAN inference engine or the like over VPN or peering, choose ranges that do not overlap your corporate ones |
| `10-data`'s `DbName` and `DbUsername` | The database is rebuilt. Leave the defaults |
| `AF_MASTER_KEY` (D-09) | Lose it and the stored credentials and backups are permanently undecryptable. Record it in a vault separate from the data as soon as you generate it |
| The day cost attribution starts | It cannot be backfilled. If you will split spend, start on the day you build ([Split spend per member](install.md#split-spend-per-member-optional)) |

## What to decide

### Shape and size

- [ ] **Fargate or the EC2 slot pool** (`30-ingress`'s `WsRuntime`). Choose on start frequency, disk performance and the image pulls through the NAT ([Choose where to deploy](../choose.md#fargate-starts-are-billed-by-the-nat)). Changing `WsRuntime` back is possible later
- [ ] The default workspace size (`WsTaskCpu`, `WsTaskMemory`, `WsDiskGiB`; [Set the default workspace size](workspace-size.md))
- [ ] With `ecs-ec2`, the slot types, their maximum number and the AZs used (`Ec2SlotTypes`, `Ec2MaxSlots`. An EBS home cannot leave its AZ; [Before you use several AZs](slot-pool.md#before-you-use-several-azs))
- [ ] Whether to use read-aloud (`50-tts`) or self-hosted inference engines (`60-engines`) ([Add Japanese read-aloud](tts.md), [Add inference engines](engines.md))

### Names and the way in

- [ ] D-01 The Console's name (`Fqdn`) and the zone that contains it (`HostedZoneId`)
- [ ] D-12 Whether to use preview subdomains (`PreviewDomain`, and `PreviewHostedZoneId` when the zone differs; [Choose the domain and the zone](options.md#choose-the-domain-and-the-zone))
- [ ] Who may reach the ALB (`00-network`'s `AlbIngressCidr`, by default anyone) and whether to put WAF in front ([Put WAF in front](options.md#put-waf-in-front))

### Sign-in

- [ ] D-04 The IdP (`GoogleClientId`, or `OidcProviderId`, `OidcIssuer`, `OidcClientId`, `OidcTrust`). On ECS the Control Plane does the sign-in itself (`AuthMode=oauth`)
- [ ] D-05 The addresses and domains allowed to sign in (`AllowedEmails`, `AllowedDomains`)
- [ ] D-06 The first deployment administrator (`SuperAdminEmails`)
- [ ] D-07 Whether people not on a roster get in (`AfProvision`, default `invite`)
- [ ] D-08 Whether to split tenants (after the build, in the Console's **Admin**)

### Data and keys

- [ ] D-10 Whether the data survives (`10-data`'s `Persistence`). **`retain` for production**. With the default `delete`, deleting the stack deletes EFS and RDS, and there are no backups ([Decide whether data survives](cost.md#decide-whether-data-survives))
- [ ] D-11 How many days backups are kept (`EfsBackupRetentionDays`, default 7; [Back up and restore EFS](backup.md))
- [ ] D-09 Generate `AF_MASTER_KEY` and the cookie secret, and put them in SSM (`/af-cp/master-key`, `/af-cp/cookie-secret`) and in the vault
- [ ] Whether to keep the keys at rest on KMS (`10-data`'s `CustodianKmsKey`, `30-ingress`'s `CustodianKmsKeyArn`; [Put the keys at rest on AWS KMS](../keys/kms.md)). To encrypt the `AF_MASTER_KEY` parameter with your own key, set `20-platform`'s `MasterKeyKmsKeyArn` **first**

### Outbound traffic

- [ ] D-13 The workspaces' outbound route (`00-network`'s `EgressRoute`: the NAT gateway, or the gateway that records and restricts; [Choose the egress route on AWS](../choose.md#choose-the-egress-route-on-aws))
- [ ] Whether the outbound IP address must stay the same across a rebuild (`NatEipAllocationId`; [Pin the outbound IP address](egress-ip.md))

### Images

- [ ] D-14 The version (`30-ingress`'s `ImageTag`). Push to ECR after `20-platform`

## On the day you build

1. Check that `https://<Console name>/readyz` answers 200, and that a `SuperAdminEmails` account can sign in
2. Record the parameters passed to each stack with `capture-env.sh` (the values exist only in the deployment, and rebuilding and tearing down need them; [Run `capture-env.sh` first](lifecycle.md#run-capture-envsh-first))
3. Confirm the subscription in the alarm's SNS confirmation mail ([Set up the alarm for an unreachable database](alarms.md))
4. If you split spend, start one workspace
5. Look up the NAT gateway's address and hand it to whoever keeps the allowlists ([Look up the address](egress-ip.md#look-up-the-address))

## A filled-in example

An example filled in with fictional values. Write down what you decided in this shape.

| No. / item | Stack | Parameter | Example value |
|---|---|---|---|
| Shape | `30-ingress` | `WsRuntime` | `ecs` |
| Workspace default | `30-ingress` | `WsTaskCpu` / `WsTaskMemory` / `WsDiskGiB` | `1024` / `2048` / `50` |
| Account and region | all | `--profile` / `--region` | `af-prod` / `ap-northeast-1` |
| Stack names | all | | `af-ecs-network` / `af-ecs-data` / `af-ecs-platform` / `af-ecs-ingress` |
| VPC range | `00-network` | `VpcCidr` | `10.20.0.0/16` (default) |
| D-13 Outbound route | `00-network` | `EgressRoute` | `nat-gateway` (default) |
| D-10 Keep the data | `10-data` | `Persistence` | `retain` |
| D-11 Backup days | `10-data` | `EfsBackupRetentionDays` | `7` |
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
