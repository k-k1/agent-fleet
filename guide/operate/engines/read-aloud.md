---
audience: "a deployment administrator (super_admin) who provides and runs the read-aloud speech engine"
source_of_truth: "the Admin modal's Read aloud (`console/src/features/settings/admin/adminTts.tsx`) and the Control Plane's speech code (`control-plane/internal/ttssrv`)"
---

# Run the read-aloud engine

English | [日本語](read-aloud.ja.md)

Provide and run the speech engine (VOICEVOX's Zundamon) that reads replies aloud to members.
The reading dictionary that applies to every member is managed on the same screen.

## Overview

| Administrator action | Behavior |
|---|---|
| Provide a VOICEVOX engine that the Control Plane can reach. | Japanese read-aloud speaks in Zundamon's voice. |
| Set up Amazon Polly. | Polly reads in its place while the engine is stopped or starting. |
| Choose the engine's mode under **Read aloud**. | The engine starts and stops. In on-demand mode, it starts and stops automatically based on demand. |
| Write readings into the **Tenant-wide reading dictionary**. | Every member's read-aloud uses that reading for that spelling. |

Each member decides whether to use read-aloud, and with which voice ([Use read-aloud](../../user/settings/read-aloud.md)).
A speech engine cannot be borrowed from another deployment.

## Provide the engine

The VOICEVOX engine is not included in the package. Provide it according to the deployment target.

| Target | What to provide |
|---|---|
| AWS ECS | The speech engine stack (`50-tts`). It normally runs at zero tasks and is started and stopped from this screen ([Add Japanese read-aloud](../aws-ecs/tts.md)). |
| native, WSL | Run VOICEVOX on Windows, or VOICEVOX ENGINE on Linux ([Provide it on native and WSL](#provide-it-on-native-and-wsl) below). |
| Others | Run a VOICEVOX ENGINE that the Control Plane can reach over HTTP. |

- The Control Plane's `AF_VOICEVOX_URL` specifies where the engine is. The default is `http://127.0.0.1:50021`.
- For Polly, set `AF_POLLY_REGION` and provide AWS credentials that the Control Plane's process can see.
- While the engine is down, only speech fails. When the engine is back, read-aloud resumes from the next sentence.

### Provide it on native and WSL

The WSL or Linux side needs no audio setup: **playback** happens in the browser (on the Windows side under WSL2).
The only requirement is that the Control Plane can reach a VOICEVOX engine over HTTP. Provide it in one of the following ways. Omitting it affects no other feature.

| Method | Steps |
|---|---|
| A. Run it on the Windows side (WSL2) | Launching the [VOICEVOX](https://voicevox.hiroshiba.jp/) Windows app exposes the same HTTP API at `127.0.0.1:50021` on the Windows side. |
| B. Run it directly inside WSL or Linux | Extract the Linux (CPU) build of [VOICEVOX ENGINE](https://github.com/VOICEVOX/voicevox_engine) and start it with `./run`. The default is `127.0.0.1:50021`; it takes about 1 GB resident and needs no Docker. The default URL matches, so `af start` works without changes. |

For method A, the steps depend on WSL2's networking mode:

- In **mirrored mode** (`networkingMode=mirrored` under `[wsl2]` in `%UserProfile%\.wslconfig`, Windows 11 22H2 or later), WSL reaches the engine at `localhost:50021`, so it works **as is with `af start`, with no configuration**.
- In the default **NAT mode**, WSL cannot reach the Windows loopback. Run the standalone engine (the Windows build of VOICEVOX ENGINE) with `run.exe --host 0.0.0.0`, and point to the Windows host IP as WSL sees it (`ip route | awk '/^default/{print $3}'`). Windows Firewall must allow inbound connections from the vEthernet (WSL) interface.

```bash
AF_VOICEVOX_URL=http://<windows-host-ip>:50021 af start
```

To change the URL or port, start with `AF_VOICEVOX_URL` (a full URL including the port). `af` passes the shell environment through to the Control Plane.

```bash
AF_VOICEVOX_URL=http://127.0.0.1:50022 af start
```

Under systemd, add `Environment=AF_VOICEVOX_URL=...` to the unit's `[Service]` section ([Run it as a systemd service](../native/service.md)).

## Choose the engine's mode

Open **Admin** from the account menu and choose **Read aloud** under **Deployment**. Only a deployment administrator (super_admin) can open this screen.

![The Read aloud screen. Of VOICEVOX engine (Zundamon)'s Disabled, On demand and Always on, On demand is selected, and it reads Engine: Running (ECS-managed) / Polly: Available. Below is the Tenant-wide reading dictionary field with three readings written as spelling=reading](../../assets/operate-gpu-tts-en-light.webp)

| Mode | Behavior |
|---|---|
| **Disabled** | Read-aloud switches to Polly immediately. On AWS, the ECS desired count goes to 0 about a minute later. |
| **On demand** | The engine starts automatically once demand accumulates (2,000 characters in 5 minutes), and stops automatically after 30 minutes with no read-aloud. |
| **Always on** | The engine is never stopped. |

- Starting takes 1–2 minutes. Until the engine is ready, Polly reads Japanese in its place. Without Polly, there is no sound in the meantime.
- Every automatic start and stop is written to the audit log.
- The **Engine:** line shows the engine's state, whether it is ECS-managed or externally managed, and whether Polly is available.

### Engines not managed by ECS

For an engine that ECS does not manage (a standalone VOICEVOX, for example), the screen changes as follows.

| Engine state | Screen |
|---|---|
| An externally managed engine is reachable | There is no On demand mode. The switch only opens and closes the route; the engine itself is never started or stopped. |
| There is no engine | There is nothing to route to, so the switch stays at Disabled. Once an engine is provided, the switch becomes operable. |

## Build the pronunciation dictionary

Write the readings of product names and in-house terms into the **Tenant-wide reading dictionary**, and press **Save**.

```
# Product names
agent-fleet=エージェントフリート
Webshop=ウェブショップ
```

- Write one `spelling=reading` entry per line. A line starting with `#` is a comment.
- The dictionary applies to every member's read-aloud. When a member's own dictionary has the same spelling, the member's entry takes precedence.
- Other members receive a saved change from their next Console load.

Tenant administrators and members may request additions for words that are repeatedly misread.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| The voice is Polly, not Zundamon. | The engine is starting or stopped. In on-demand mode, Polly reads until demand accumulates and the engine starts. |
| There is no sound at all. | The engine is stopped and Polly is not set up. Provide one of them. |
| The switch is stuck at Disabled. | No engine is reachable from the Control Plane. Run one at `AF_VOICEVOX_URL`. |
| A dictionary change does not change the reading. | Other members receive it from their next Console load. A member's own dictionary with the same spelling takes precedence. |

## Related

- [Use read-aloud](../../user/settings/read-aloud.md): the member's setting
- [Run inference engines on your own GPUs](gpu.md)
- [Read the audit log](../../admin/audit.md)
