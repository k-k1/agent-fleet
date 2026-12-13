---
audience: "a deployment administrator who records, pauses, tears down and rebuilds an AWS ECS deployment with the scripts"
source_of_truth: "`deploy/aws/ecs/capture-env.sh`, `pause.sh`, `teardown.sh` and `standup.sh`, and their `--help`"
---

# Stand up, pause and tear down with the scripts

English | [日本語](lifecycle.ja.md)

Use four scripts to capture an ECS deployment configuration, pause and resume the deployment, tear it down, and rebuild it.
Specify the deployment by **AWS profile**, as with `update.sh`. The scripts discover the remaining settings from the running deployment because stack names can vary even with the same templates, for example `af-ecs-pool` and `af-ecs-ec2-pool`.

## Lifecycle scripts

| Script | Operation |
|---|---|
| `capture-env.sh` | Saves the parameters for each deployed stack in a file outside the repository. |
| `pause.sh` | Stops or deletes hourly billed compute and egress resources in dependency order and retains the data. |
| `pause.sh --up` | Restores the NAT gateway, database, and Control Plane. Members start their workspaces individually. |
| `teardown.sh --yes` | Deletes the deployment resources in dependency order, subject to the data retention settings. |
| `standup.sh --yes` | Rebuilds the deployment from the recorded parameters. |

```bash
./capture-env.sh --profile <p> --region <r>            # record a live deployment
./pause.sh       --profile <p> --region <r> [--up]     # stop / resume (data stays)
./teardown.sh    --profile <p> --region <r> [--yes]    # delete everything
./standup.sh     --profile <p> --region <r> [--yes]    # build it back
```

## Operations that require `--yes`

| Script | Without `--yes` | With `--yes` |
|---|---|---|
| `capture-env.sh` | Takes no `--yes`: it writes the capture straight away. It refuses to overwrite an existing capture without `--force` | — |
| `pause.sh` (pausing) | Prints the plan and exits; nothing is stopped | Pauses |
| `pause.sh --up` | Resumes straight away: `--up` asks for no confirmation | — |
| `pause.sh --status` | Only reads | — |
| `teardown.sh` | Prints an inventory of what would go and the plan, and exits | Deletes |
| `standup.sh` | Prints the plan and exits | Builds |

- Where `--yes` applies, running it on a terminal also makes you type the FQDN.

## Pause, resume and tear down from AWS CloudShell

The installer that [builds from CloudShell](install.md#build-from-aws-cloudshell) also runs the rest of the lifecycle. It downloads the same release (the latest one, unless `AF_VERSION=<v>` pins it), verifies it against `SHA256SUMS`, uses the same `agent-fleet-cloudshell` profile, and runs the bundle's `pause.sh` and `teardown.sh` for you, so there is no extracted bundle to find or AWS config to load by hand.

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- pause
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- teardown
```

These print the plan and change nothing. Add `--yes` after the subcommand to do it, for example `bash -s -- pause --yes`. Resuming has no plan step: this starts the deployment, and the database, the NAT gateway and the Control Plane bill again from then on.

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- resume
```

| Command | Runs | Options |
|---|---|---|
| `pause` | `pause.sh` | `--yes`, `--fast`, `--keep-db`, `--keep-nat`, as the script's own. |
| `resume` | `pause.sh --up` | None: it resumes straight away, as `--up` does. |
| `teardown` | `teardown.sh` | `--yes`; `--purge-retained` and `--purge-secrets` stay separate, explicit options. `--keep-nat-eip` and `--release-nat-eip` decide what happens to the NAT gateway's Elastic IP. |

- The installer prints the account ID and Region (`==> account <id>, region <r>`) and the deployment it will act on before anything changes. Check them: in CloudShell they are those of the console session, unless you name a profile with `AF_PROFILE`.
- `pause` and `teardown` change nothing without `--yes`, as above. `AF_INSTALL_YES=1`, the build's answer, is not read.
- A teardown with `--yes` shows the plan, then asks you to type the FQDN when there is a terminal, which CloudShell has. Without a terminal, `--yes` alone confirms. It then asks whether to keep the NAT gateway's Elastic IP (an empty answer keeps it, so a rebuild egresses from the same address); `--keep-nat-eip` or `--release-nat-eip` answers it in advance, and without a terminal the address is kept. It waits for a deletion still going on AWS, and stops while a deploy is. If the stack changes while the plan is on the screen, it deletes nothing.
- The stack name prefix and the Region default to `af-ecs` and the CloudShell session's Region (you are asked when no `AF_INSTALL_*` answer names them); set `AF_INSTALL_STACK_PREFIX` and `AF_INSTALL_REGION` for another deployment. Set `AF_INSTALL_TARGET=ec2-single` for a single-instance deployment: it runs its own, smaller scripts ([Pause, resume and tear down from AWS CloudShell](../aws-ec2-single.md#pause-resume-and-tear-down-from-aws-cloudshell)), and the NAT and capture notes on this page do not apply to it.
- When the [capture](#run-capture-envsh-first) is missing, as it is once CloudShell reclaims the home directory, the installer makes it again from the live stacks. A teardown refreshes it first and deletes nothing if it cannot; a pause that cannot record only warns.
- A pause waits up to about 35 minutes for the slots and engines to fall asleep, and CloudShell can end the session meanwhile. Run the same command again: both scripts read what AWS holds now and carry on. `pause --yes --fast` skips the wait by stopping the slots and ending the GPU instances directly, which suits a session that may not last.
- What a run does with the ingress stack's state:
  - A deploy or update still going (`*_IN_PROGRESS`) stops any of the three before anything changes.
  - A teardown waits for a deletion still going, then goes on with what is left.
  - A failed deletion (`DELETE_FAILED`) is carried on by a teardown from the earlier record, which is not made again; `pause` and `resume` refuse it.
  - With the ingress stack gone, only a teardown this installer began and could not finish is carried on, by running the same command again. A rebuild record alone is not a reason to delete.

## Run `capture-env.sh` first

It writes the parameters each stack was deployed with to `~/.config/agent-fleet/deploy/<profile>.<region>/`. The values are account-specific, so they live outside the repository.

- The templates live in the repository, but **what was passed to them lives only inside the deployment**, and `delete-stack` takes it away.
- `teardown.sh` refuses to run without the capture, and `standup.sh` has nothing to deploy with. A first build has no capture yet: it reads a filled-in copy of `deploy/aws/ecs/example/` through `--params-dir` ([Build from a parameter file](install.md#build-from-a-parameter-file)).
- **Secrets are neither captured nor restored.** The SSM SecureStrings are not CloudFormation parameters; `standup.sh` only checks that they exist. A teardown keeps `/af-cp/*` by default, so the same account can be built into again.
- A parameter captured **empty** takes its value from the stack output of the same name, if there is one. An empty parameter often means "the stack made this itself", and the id of what it made then exists only as an output (`NatEipAllocationId`, for example: [Pin the outbound IP address](egress-ip.md)).

### Image availability after capture

A capture records parameters; whether the image it names still exists is another matter. Three things together leave a capture intact that points at a workspace image which exists nowhere:

| Condition | Behavior |
|---|---|
| `dev-deploy.sh` | On runs that do not re-bake, it re-tags the workspace image inside ECR, so that tag's workspace never reaches GHCR |
| `capture-env.sh` | Refuses to refresh without `--force`, so the recorded `AF_IMAGE_TAG` stays at whatever was live the day you captured |
| `20-platform`'s ECR | `EmptyOnDelete: true`, so a teardown deletes the images |

So the freshness is kept where it would rot:

- `dev-deploy.sh` writes the new tag into the capture as its last step.
- `capture-env.sh` records `AF_IMAGE_RECOVERABLE=yes|no|unknown` (is this tag still pullable from GHCR?). `unknown` means `crane` was not installed; it is not rounded down to "gone".
- `teardown.sh` displays whether the captured tag is recoverable, unavailable, or unknown **before** asking for confirmation. At that point, you can still use `crane copy` to save the images from ECR.
- `standup.sh`'s preflight names it too, but by then there is nothing left to copy back.

Which deployment is the development one is not in this repository. `dev-deploy.sh` only touches a deployment whose local capture says `AF_DEV_DEPLOY=1`.

## Pause with `pause.sh`

It stops or deletes everything billed by the hour, in the one order that strands nothing.

| Order | Pause | Resume (`--up`) |
|---|---|---|
| 1 | Workspaces | Members start their own |
| 2 | The slots and the inference engines' GPU instances, waited for; `--fast` stops the slots and terminates the GPU instances directly | — |
| 3 | The egress gateway (with `EgressRoute=gateway`) | Started with the NAT gateway, and waited for before and after the Control Plane |
| 4 | The Control Plane | After the database |
| 5 | A sweep that terminates any inference engine instance still alive | — |
| 6 | The RDS instance (`--keep-db` leaves it) | Started before the Control Plane |
| 7 | The NAT gateway (`--keep-nat` leaves it) | First back, because the Control Plane's own image pull and logs go through it |

- Once the Control Plane is gone nothing else ever ends an engine instance, and a g6.xlarge left up is about $28 a day, so the sweep ends them.
- Once the Control Plane has stopped, `pause.sh` reads the workspace services and the slots again. A Control Plane that was baking a golden image while it stopped can have started a workspace again; any workspace found back up is scaled to 0 and any running slot is stopped directly, and the output says which. A read that fails here fails the run, so run `pause.sh` again.
- `--status` shows the current state. Its `golden bake` line lists a golden image bake still holding a seed or probe workspace (a service with a running task, or a task still alive without its service); `(none)` when there is none, and `(cannot tell: …)` when it could not be read.
- How the egress gateway is stopped and waited for is in [Control outbound traffic with a gateway](egress-gateway.md#pause-the-gateway). Its interface and Elastic IP are never touched.

### The NAT gateway is deleted and recreated

A NAT gateway has no "stop", so it is deleted, **through `00-network`'s `NatEnabled` parameter, never with `delete-nat-gateway`**: the stack would keep a dead physical id and the next update would fail.

- `pause.sh` runs `cloudformation deploy` of `cfn/00-network.yaml` with `NatEnabled=false` / `true`; every other parameter keeps its live value.
- Deleting and recreating it take 1–2 minutes each, and the egress IP is unchanged because `NatEip` is retained.
- Nothing in a private subnet reaches ECR, logs or the internet while the gateway is gone.
- A capture taken while paused records `NatEnabled=false`; `standup.sh` overrides it to `true`.
- `pause.sh` deploys the template of **this checkout**, so a network stack older than it gains the workspace subnets on a pause or a resume. It gains the S3 endpoint only switched off (`S3EndpointEnabled=false`, passed when the stack has never had the switch).
- `--up` warns, before any workspace can start, when the Control Plane is not using the network's workspace subnets. Run `update.sh`, then follow [Turn on the S3 gateway endpoint](cost.md#turn-on-the-s3-gateway-endpoint).

### Automatic RDS restart after 7 days

> [!CAUTION]
> **AWS starts a stopped RDS instance again after 7 days** (event `RDS-EVENT-0154`) and cannot be told not to.

`10-data` (`RdsRestopOnForcedStart`, default `true`) carries what stops it again.

- An EventBridge rule (`RDS-EVENT-0154`, the forced start, and `RDS-EVENT-0088`, started, which covers a start longer than the Lambda's ~46 minutes of waiting and retries) and a small Lambda. Stopping it again restarts the 7-day clock.
- They act only on an instance tagged `af-paused=true`. The tag means "paused": remove it (or run `--up`) to keep the database up on purpose.
- `pause.sh` sets the tag before it stops the database and removes it at the start of `--up` (also with `--keep-db`). A tag it cannot write fails the run (the database is still stopped).
- An older deployment gets them with one `10-data` deploy. `--status` names the Lambda when it exists, and warns about a running database under a paused Control Plane.
- The database is a plain RDS PostgreSQL instance. An Aurora cluster would need `RDS-EVENT-0153` and the cluster calls, which nothing here has.

The race with `--up` is bounded, not excluded, because RDS has no compare-and-stop.

- The Lambda's last tag read and its stop call use 3 s connect / 5 s read timeouts and no SDK retries.
- `--up` waits 20 s (`AF_TAG_GRACE_SEC`) after clearing the tag before it reads the database status (a database found stopping is started again), and reads it once more after the Control Plane is up, failing when it is not available.
- A timeout limits how long the caller waits, not whether a request already sent takes effect. A stop whose response was lost can still land after `--up`; that shows up as the failure above, and running `--up` again starts the database.

## Tear down and rebuild

- The teardown steps, and what survives a teardown, are in [Tear a deployment down](teardown.md). `teardown.sh` runs exactly those steps.
- `standup.sh` builds the stacks from the recorded parameters. It builds read-aloud (`params/50-tts`) and the inference engines (`params/60-engines`) only when their file exists ([Add Japanese read-aloud](tts.md), [Add inference engines](engines.md)).

### Rebuild from the record in CloudShell

Running the installer again without a subcommand is a new build: it asks its questions, or continues the answers saved under `~/agent-fleet-ecs/`. It reads one thing from the capture, and only for the answers it saved itself (not a directory brought with `AF_INSTALL_PARAMS_DIR`): the NAT gateway's Elastic IP. When the capture names a `NatEipAllocationId` that is still allocated and not attached to anything, the installer hands it to `00-network`, so the rebuild egresses from the same address and no second one is allocated; it says so in its output. With no capture, or with an address that was released or is in use, it builds with a new address and says that instead. To rebuild from the capture a teardown kept, run the bundle's `standup.sh` with the installer's own settings, in the same Region and for the same stack as the teardown.

This example uses the installer's default CloudShell profile and directories.

```bash
export AWS_CONFIG_FILE=~/agent-fleet-ecs/aws/config AWS_SHARED_CREDENTIALS_FILE=~/agent-fleet-ecs/aws/credentials
export PATH=~/agent-fleet-ecs/bin:$PATH   # crane, fetched by the first build; install it if the directory is gone
~/agent-fleet-ecs/agent-fleet-<version>/aws/ecs/standup.sh --profile agent-fleet-cloudshell --region <r> --stack <prefix>-ingress
```

The capture is read from `~/.config/agent-fleet/deploy/agent-fleet-cloudshell.<r>[.<prefix>-ingress]` (the stack name is part of the directory name unless it is the default `af-ecs-ingress`).

Reuse any overrides from the teardown. If you selected a profile with `AF_PROFILE` or `AWS_PROFILE`, pass the same profile to `--profile` and use the AWS config and credentials files from the teardown. `AF_PROFILE` takes precedence when both are set. If you set `AF_INSTALL_HOME`, use that directory for the bundle path and the `bin` entry in `PATH`, and for the `aws` files shown above when using the default profile. If you set `AF_DEPLOY_STATE_DIR`, export the same value so `standup.sh` reads the capture from that root.

Add `--yes` to build. If the home directory was reclaimed after the teardown, the capture is gone with it: start from a new build.

## Related

- [Tear a deployment down](teardown.md)
- [Keep costs down](cost.md)
- [Use idle stop and force-stop](../run/idle-stop.md): pausing and deleting, in short
- [Pin the outbound IP address](egress-ip.md)
