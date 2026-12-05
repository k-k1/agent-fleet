---
audience: "a deployment administrator who adds the VOICEVOX read-aloud engine (`50-tts`) to an AWS ECS deployment"
source_of_truth: "`deploy/aws/ecs/cfn/50-tts.yaml` and `cfn/PARAMETERS.md`, `deploy/aws/ecs/standup.sh`, and the Control Plane's read-aloud controller (`control-plane/tts_engine_control.go`)"
---

# Add Japanese read-aloud

English | [日本語](tts.ja.md)

Add the VOICEVOX (Zundamon) read-aloud engine to an ECS deployment.
The engine normally runs at zero: the Control Plane starts it when read-aloud demand builds up, and stops it when nobody is listening.

## Engine management

Place `params/50-tts` in the directory saved by `capture-env.sh` and run `standup.sh`. It copies the image into ECR, deploys `50-tts`, scales the service to zero, and passes the engine endpoint to `30-ingress`.

Select a mode under **Read aloud** in the admin area. The Control Plane starts or stops the engine by changing the ECS desired count. Amazon Polly handles requests while the engine is unreachable.

Read-aloud works on every deployment without this stack: the Control Plane's `auto` routing sends everything to Polly whenever no engine is reachable. What `50-tts` adds is the Zundamon voice.
The engine's mode and the reading dictionary are set in the admin screen ([Run the read-aloud engine](../engines/read-aloud.md)).

## Cost

The engine is an ECS **Fargate** service, **normally scaled to zero**.

- Left running at 2 vCPU / 4 GiB it is about $90 a month, against a standing cost of about $107 a month plus EFS for the rest of the deployment ([Keep costs down](cost.md#baseline-costs)).
- Most of the day nobody is listening, so it runs only when there is demand.

## Turn it on

`standup.sh` builds `50-tts` when, and only when, a `params/50-tts` file exists in the captured state.

```bash
# ~/.config/agent-fleet/deploy/<profile>.<region>/params/50-tts
# Every parameter has a default, so this file may hold nothing but the namespace name;
# standup.sh overrides NetworkStackName / PlatformStackName / ServiceConnectNamespace
# from what it already knows about the deployment.
ServiceConnectNamespace=af.internal
CpuArchitecture=X86_64
TaskCpu=2048
TaskMemory=4096
# UseSpot=on   # ~70% cheaper, an interruption just falls back to Polly (see below)
```

| Parameter | Default | What it is |
|---|---|---|
| `ServiceConnectNamespace` | `af.internal` | The Service Connect namespace |
| `CpuArchitecture` | `X86_64` | `X86_64` or `ARM64` |
| `TaskCpu` | `2048` | One of `1024`, `2048`, `4096` |
| `TaskMemory` | `4096` | MiB |
| `UseSpot` | `off` | `on` places it on Fargate Spot |

`standup.sh` then does this, in order:

1. Carries the pinned image into ECR with `crane` during its images step.
2. Deploys `50-tts` after the slot pool and before `30-ingress`.
3. Scales the new service to 0.
4. Hands `30-ingress` the stack's `TtsEcsService` / `VoicevoxUrl` outputs.

### Enable manually on an existing deployment

1. Deploy `20-platform` (it creates the repository).
2. `crane copy` the image into ECR.
3. Deploy `50-tts`.
4. Scale it to 0 with `ecs update-service --desired-count 0`.
5. Re-deploy `30-ingress` with the two parameters. This step replaces the Control Plane task.

> [!WARNING]
> **The image has to be in ECR before `50-tts` is created, not after.** CloudFormation blocks on ECS service stabilisation, so a service created against an empty repository repeats `CannotPullContainerError` and leaves the stack in `CREATE_IN_PROGRESS`; no later step can rescue it. That is why the repository is a `20-platform` resource.
> Creating the stack therefore always costs one cold start: CloudFormation waits for the first task to run, and only then is the service scaled back to 0.

The Control Plane side needs only `30-ingress`'s two parameters. `AF_TTS_ECS_CLUSTER` and `AF_TTS_ECS_REGION` follow the existing `AF_ECS_*`, and `CpTaskRole` already carries the `ecs:DescribeServices` / `ecs:UpdateService` this needs. The parameters are described in "Speech (the VOICEVOX engine)" in `deploy/aws/ecs/cfn/PARAMETERS.md`.

## Operational considerations

### Launch type and Spot

Keep an explicit placement setting in the template. It selects `LaunchType: FARGATE` for standard capacity or `CapacityProviderStrategy` when `UseSpot=on`. These properties are mutually exclusive. If neither is set, the ECS API defaults to EC2 and places the 2 vCPU engine in the workspace slot pool. This uses a workspace slot and violates the sweeper assumption that an instance with no ECS tasks is idle.

Fargate Spot is about 70% cheaper. An interruption falls back to Polly. The engine is stateless and the controller records a lost task as a replacement (`tts.engine.replaced`) rather than a failed start. Spot is off by default because idle stop already limits costs and insufficient Spot capacity can delay startup indefinitely.

Switching `UseSpot` changes the placement, which CloudFormation applies by **replacing the service**. A new service starts at desired 1, so expect a cold start, and scale it back to 0.

### Task count and readiness

**`DesiredCount` is deliberately absent from the template.** CloudFormation starts a new service at 1 and then leaves the count out of every later update, which is what lets the admin switch own it. Declaring `0` would reset the count on every stack update, stopping the engine while somebody is listening.

**The engine is addressed by a Cloud Map DNS name, not Service Connect.** At desired 0 the name has no A record, the engine counts as not ready, and Polly reads.

**Every start pulls the whole image (about 2 GB).** Fargate keeps no image cache. On this stack it took 70–77 s from desired 1 to a running engine (34 s of it the pull), plus another 67–73 s before the Cloud Map A record appeared. Polly reads throughout.

The engine stores no per-tenant state. Clients apply pronunciation dictionaries, so deleting the engine does not remove those dictionaries or other tenant data.

### Request size and concurrency

**One huge synthesis request kills the engine, so the Control Plane refuses one.** A single 684-character request OOM-killed the engine at 4 GiB (exit status 137) while the `/version` health check stayed healthy; until ECS replaced the task, Polly read for everybody for about 2.5 minutes.

The Control Plane caps one request at `AF_TTS_MAX_CHARS` characters (default 300, `0` = no cap) and answers `413 tts_text_too_long` above it. The Console splits at 60 characters, so this is a guard rail for scripts.

The engine processes concurrent requests sequentially. At 2 vCPU / 4 GiB, four concurrent 328-character requests completed after 40 s, 80 s, 119 s, and 159 s. With two listeners, the second waits about twice as long as the first.

## Tune the automatic start and stop

The admin switch stores one of three modes, `off`, `on` and `ondemand`; on a managed engine an unset value means `ondemand`.

- In `ondemand` the Control Plane starts the engine once read-aloud demand builds up, and stops it once nobody is listening.
- **Every automatic start and stop is in the audit log** (`tts.engine.auto`, actor `tts-controller`).
- The defaults need no configuration. Each is a Control Plane environment variable, and these templates set none of them.

| Variable | Default | What it does |
|---|---|---|
| `AF_TTS_ECS_CONTROL_INTERVAL_SEC` | 30 | How often the controller looks. **`0` switches the controller off entirely**: the mode is then only what routing reads, and nothing but the switch moves the desired count |
| `AF_TTS_ECS_START_CHARS` | 2000 | Characters of read-aloud demand inside the window that buy a start (about one agent answer) |
| `AF_TTS_ECS_WINDOW_SEC` | 300 | The rolling window those characters are counted in |
| `AF_TTS_ECS_IDLE_SEC` | 1800 | Stop after this long with nobody listening. **`0` never stops**. Clamped to no less than the start deadline |
| `AF_TTS_ECS_START_DEADLINE_SEC` | 300 | A start that has not become `running` by then is treated as failed, returned to 0, and reported with the reason ECS gives |
| `AF_TTS_ECS_FAIL_COOLDOWN_SEC` | 900 | How long a failed start blocks the next one, doubling per consecutive failure (capped at 16×). Without it a repeating failure pays a 2 GB pull per attempt |
| `AF_TTS_MAX_CHARS` | 300 | Ceiling on one synthesis request, in characters; `0` = no cap. Not a controller knob: it protects the engine from the single oversized request that kills it |
| `AF_TTS_ECS_OFF_GRACE_SEC` | 60 | How long an explicit "disable" waits before the desired count moves. Routing switches to Polly immediately; this only debounces the ECS write, so turning it off and straight back on costs no cold start |

## Related

- [Run the read-aloud engine](../engines/read-aloud.md): the mode and the reading dictionary
- [Use read-aloud](../../user/settings/read-aloud.md): members' settings
- [Add inference engines](engines.md)
- [Keep costs down](cost.md)
