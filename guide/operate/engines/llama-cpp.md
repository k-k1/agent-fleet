---
audience: "Deployment administrators who want sessions on a compose / native / docker deployment to chat through a llama.cpp on their own network"
source_of_truth: "The environment the Control Plane reads at start. llama-server's own arguments: upstream `--help`"
---

# Chat on a llama.cpp on your LAN

English | [日本語](llama-cpp.ja.md)

A `compose` / `native` / `docker` deployment can use a llama.cpp (llama-server) on your own network as its chat engine (`llm`).
It works like the image ComfyUI: sessions reach it through the Control Plane.

## How it works

| User action | Behavior |
|---|---|
| Start llama-server on a machine with a GPU. | An OpenAI-compatible API listens on a port. |
| Set `AF_LLM_URL` (and the key) and restart the Control Plane. | The Control Plane creates one external `llm` item and relays the sessions' chat to it. |
| Register the models on the Inference engines screen. | Members can start sessions with those models. |

llama-server remains under your control. The Control Plane neither starts nor stops it, and attaches no cost to it.
Usage is recorded as before: the Control Plane's gateway reads the token counts in the response and writes them to the member's usage, streaming included.

## Start llama-server

Run these commands on the LAN machine, not inside a workspace.

| How to get it | Linux | Windows |
|---|---|---|
| Container | `ghcr.io/ggml-org/llama.cpp:server-cuda` (the same image this deployment uses) | — |
| Package | `winget install llama.cpp` | The same |
| Release archive | `llama-bNNNNN-bin-ubuntu-cuda-*.tar.gz` | `llama-bNNNNN-bin-win-cuda-*.zip` and `cudart-*.zip` (the CUDA runtime ships separately) |

CUDA builds for Linux exist only in newer releases (b11065 and later). With an NVIDIA GPU, the container is the safest choice.

The shape of the command:

```
llama-server -hf <repo>:<quant> --alias <model id> -c <window> -ngl 99 --jinja \
             --host 0.0.0.0 --port 8080 --api-key <key>
```

| Argument | Reason |
|---|---|
| `--alias` | Becomes the name in `/v1/models`. Without it, the `-hf` / `-m` path appears as is, and an unreadable name stays in the launch menu and the records. |
| `-c` | At least the `context_tokens` of the model you register. 8192 or more is a guide. |
| `--host 0.0.0.0` | Without it, the server answers on loopback only. |
| `--port` | Set it explicitly. llama.cpp has announced a change to its default port. |
| `--api-key` | **Without it, the server is open to the LAN with no authentication.** |
| `--jinja` | On by default, but set it for older builds. |

How `--alias` relates to the request's `model` depends on the server mode.

- When serving one model, the server answers even when the request's `model` does not match.
- In router mode, which serves several models, a request whose name does not match reaches no model.

Other notes:

- A gated Hugging Face repository needs `HF_TOKEN=...` (or `-hft <token>`).
- `--sleep-idle-seconds <N>` unloads the model when it is unused and gives the VRAM back.
- The families confirmed to work are Qwen3, GPT-OSS and Gemma. `llama-3.1` does not get tool calls through, so use it only for work without tools.

## Tell the Control Plane where it is

The Control Plane reads these variables once at start. Restart the Control Plane after changing them.

| Variable | Meaning |
|---|---|
| `AF_LLM_URL` | The full URL with the port, as the Control Plane sees it (for example `http://192.168.1.20:8080`). Setting it creates the `llm` item. |
| `AF_ENGINE_API_KEY_LLM` | Optional. Sent as `Authorization: Bearer`. Use the same value as llama-server's `--api-key`. |

Where the variables go depends on the deployment target.

| Target | Where it goes |
|---|---|
| compose / docker | `.env` next to the compose file |
| native | The environment of `af start`, or `Environment=` in the systemd unit ([Run it as a systemd service](../native/service.md)) |

- `AF_LLM_URL` is a shortcut. Writing an `llm` item with `lifecycle: "external"` directly in `AF_ENGINES_JSON` (on AWS, the engine stack's table) gives the same result.
- Either way, the key is read from `AF_ENGINE_API_KEY_LLM`. There is no `AF_LLM_API_KEY`.

## Register the models

> [!WARNING]
> While this deployment borrows another deployment's engines, `llm` models cannot be registered.

Follow this order:

1. Set `AF_LLM_URL` (and `AF_ENGINE_API_KEY_LLM`) and restart the Control Plane.
2. Under Admin → "**Inference engines**", register the models on the `llm` item. Make the **id** the name you gave `--alias`.

There is no mechanism for taking in files. Enter the id, `base_model` and window (`context_tokens`) so that they match llama-server's command. For the screen, see [Take models into the inference engines](models.md).

## Switching from a borrowed engine

When switching from [Borrow another deployment's engines](borrow.md), the following changes.

| | Borrowed | llama.cpp on the LAN |
|---|---|---|
| Authentication | A token per membership. Deleting the membership stops access. | One shared bearer key. There is no way to shut out one person, and rotating the key shuts out everyone. |
| When the engine is stopped | Waits for the cold start. Slow, but the call succeeds. | Does not wait. Fails at once with `503 engine_unavailable`. |

## Troubleshooting

### Chat fails at once

The Control Plane does not wait for an engine it does not own. When llama-server does not answer, the request is refused at once with `503 engine_unavailable`. The body carries the URL that was tried and the health path (`/health`).

Check the following:

1. Is llama-server running on that machine?
2. Can the Control Plane's machine reach that address and port?
3. Is `AF_ENGINE_API_KEY_LLM` the same as `--api-key`?

### What the panel shows and does not show

| Item | Shown |
|---|---|
| warm | A liveness check when the panel opens. It checks `/models` (`/health` answers ok even with no model loaded). |
| History | Not shown. An external item has no control loop to record it. |
| Cost | None. |

## When a member connects to their own llama-server

Everything above is a deployment-wide setting. Separately, a member can connect directly to their own llama-server under Settings → Model credentials → llama.cpp, "**Your own connection**" ([Use lcpp](../../user/agents/lcpp.md)).

- Once set, it takes precedence over the deployment's `llm` engine for that member's sessions.
- It does not go through the Control Plane, so it is not stopped even when a tenant administrator has turned chat inference off. This is intended: it is no different from a member pointing any other tool at a server on their own network.

## Related

- [Generate images on your own ComfyUI](comfyui.md)
- [Borrow another deployment's engines](borrow.md)
- [Take models into the inference engines](models.md)
- [Deployment targets](../../ref/deploy-targets.md)
