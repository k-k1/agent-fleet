---
audience: "a deployment administrator (super_admin) running inference engines on the deployment's own GPUs"
source_of_truth: "the Admin modal's Inference engines item (`console/src/features/settings/admin/`) and the Control Plane's engine control (`control-plane/engine_*.go`)"
---

# Run inference engines on your own GPUs

English | [日本語](gpu.ja.md)

A deployment can run a chat engine (llm) and an image engine (image) on its own GPUs.
The **Inference engines** item in the Admin modal controls when a GPU instance is provisioned, when it stops, and how large it is.

## Overview

| User action | Behavior |
|---|---|
| Choose a mode for each role. | The Control Plane provisions and stops the GPU instance. |
| Set **Stop after**. | The instance stops once that much time has passed since the last use. |
| Choose an instance class. | The GPU size changes from the next instance provisioned. |
| Allow Spot. | Cheaper offers that can be interrupted also become candidates. |
| Fill in **excluded from every image**. | The words apply to every image the image engine generates. |

- For the models an engine loads, see [Take models into the inference engines](models.md).
- For whether an engine is running, and its history, see [Check the inference engines' state and history](status.md).
- Which members of which tenant may use the engines is set by the tenant administrator in [Choose who may use the inference engines and which models](../../admin/resources/engines.md).

## Prerequisites

A GPU instance can be provisioned on an AWS ECS deployment that has the engine stack (`60-engines`).
For how to create the stack and its parameters, see [Add inference engines](../aws-ecs/engines.md).

A deployment without GPUs can list other engines on the same screen.

| Engine | Page |
|---|---|
| A ComfyUI on your own network | [Generate images on your own ComfyUI](comfyui.md) |
| Another deployment's engines | [Borrow another deployment's engines](borrow.md) |
| A llama.cpp on your own network | [Chat on a llama.cpp on your LAN](llama-cpp.md) |

## Open the inference engines screen

Open **Admin** from the account menu and choose **Inference engines** under **Deployment**. Only a deployment administrator (super_admin) can open it.

![The chat engine's item under Inference engines. Of Disabled, On demand and Always on, On demand is selected, with the Model catalogue button beside it. Below are the Running badge, when the instance started and when it stops by itself, the requests in the last 15 minutes, the Stop after field, the instance class selector with the not the default badge and Back to the default, and History (14 days)](../../assets/operate-gpu-engine-en-light.webp)

Each engine has one item.

| Part of the item | Purpose |
|---|---|
| **Disabled**, **On demand**, **Always on** | Choose the mode. |
| **Model catalogue** | Find, take in and enable that engine's models ([Take models into the inference engines](models.md)). |
| The state badge and the lines below it | Show what is running now ([Check the inference engines' state and history](status.md)). |
| **Stop after** | Sets how long an on-demand engine stays up. |
| **Instance class:** | Selects the GPU size to provision next. |
| **History (14 days)** | Shows when the engine was running. |

- The item appears even on a deployment that runs no engine yet. It is then a screen for browsing Hugging Face and Civitai models only.
- **API tokens** beside it opens without an engine too ([Register the tokens](models.md#register-the-tokens)).
- An item that names an images provider this build cannot serve is kept and marked. `generate_image` does not work on that item until it is pointed at `comfy` or `openai-compat`.

## Choose a mode

Choose one of three modes for each role.

| Mode | Behavior |
|---|---|
| **Disabled** | The engine disappears from the launch menu and from `generate_image`, and requests are refused with 503. The instance stops right away. |
| **On demand** | A GPU instance is provisioned only when a request arrives, and it stops by itself after a period of no use. This is the default. |
| **Always on** | The instance is never stopped. Responses are faster, but the instance is billed while nothing is using it. |

> [!NOTE]
> The state badge shows what is actually running, not the selected mode. Right after you choose Disabled, it shows **Stopping**. The instance does not disappear at once, so a badge that differs from the mode is not a fault.

- The first request to a stopped engine is answered after about three minutes, the time needed to provision an instance and load the model. The call completes in one go, and no retry is needed.
- Before time-critical work, you can warm the engine up with Always on. Switch back to On demand afterwards; until you do, the hourly rate keeps being billed.

An externally managed engine (a ComfyUI or llama.cpp on your own network) offers only Disabled and Always on. Disabled closes the route; it does not stop the engine on the other side.

## Set the idle stop

An engine running on demand has a **Stop after** field (minutes). Once that much time has passed since its last use, the instance stops by itself.

- The minimum is shown under the field. It cannot be shorter than the start deadline, so an engine is never stopped while it is still starting.
- The maximum is 24 hours.
- A saved value applies from the controller's next pass. The change is written to the audit log.
- An externally managed engine has no such field, because this deployment never stops it.

## Choose the GPU instance class

The **Instance class:** selector appears under the modes only where the deployment declares instance classes or offers.
On a deployment that declares neither, the instance is the one fixed at deployment time.

The selector is for temporarily moving to a larger GPU to try a model that needs more VRAM.

- **Choosing does not change the running instance.** It applies to the next instance provisioned. While an instance is running, the screen shows "What is running is a … instance" with **Replace it now** beside it.
- **A replacement costs one cold start**: about 9 minutes for chat and about 3 minutes for images. The new instance fetches the models again, and it does not start until the old instance has left the cluster.
- **For a stopped engine, choosing costs nothing.** It applies from the next start, whenever someone next uses the engine.
- **Changing the chat engine's class also rewrites each model's context window.** See [Switch to another size or version](models.md#switch-to-another-size-or-version).
- **Two VRAM figures are shown under the selector.** They are the VRAM the largest enabled model needs and the VRAM of the selected class ([Check whether a model fits](#check-whether-a-model-fits)).

> [!WARNING]
> A class other than the default keeps the higher hourly rate running. The **not the default** badge and **Back to the default** stay on screen while it does. Switch back when you are done.

### Provision in the order of the offers

Where the deployment declares offers, each GPU rung carries a purchase option: **On-demand** or **Spot**. The Control Plane tries the offers from the top in the declared order and moves to the next when one cannot be provisioned.

| On screen | Meaning |
|---|---|
| **Offers, tried from the top in the order they were declared** | The declared offers. |
| **Current offer:** | The offer of the running instance. |
| **Tried, in order:** | The offers the last start tried, and how each answered. |

Each answer is one of **got it**, **no capacity**, **quota**, **budget spent**, **taken away** and **cannot be bought as declared**.

The selector starts at **Automatic (the default)**. Choosing a rung pins it, with the **pinned, not automatic** badge. A pinned offer does not move to the next when it cannot be provisioned. **Back to automatic** releases it.

### Allow Spot

A Spot offer in the list is not provisioned on that basis alone. Only a role with **Accept interruption (this role may buy Spot instances)** ticked below the list considers it.
Until then, the item is marked **needs interruption accepted** and cannot be chosen in the selector.

Ticking the box accepts the following two conditions.

- When a Spot instance is taken away, the answer it was processing is lost. A chat stops in mid-conversation.
- The next request waits for a cold start (about 9 minutes for chat, about 3 minutes for images).

An offer taken away twice in a row is skipped for that start, which ends on an on-demand offer with enough VRAM.
Unticking the box leaves a running Spot instance running. It applies from the next instance provisioned.

## Check whether a model fits

When you enable a model and the VRAM it needs exceeds what the selected class has, a confirmation is shown.
Enabling is not forbidden. Quantization or offloading can make the model fit, so if you accept the risk, **Enable it anyway** proceeds.
However, when VRAM runs short, CUDA does not slow down; it crashes.

The source of the VRAM figure is shown on screen.

| On screen | Meaning |
|---|---|
| measured | The value the operator measured with that model |
| a weights-only floor | A lower bound computed from the files' size. It excludes the context |
| a floor of the weights plus the KV cache | A lower bound: the weights plus the KV cache that the item's context window needs |
| unknown | Nobody measured it. It does not mean "fits" |

The measured figure is entered with **Edit** on the catalogue item ([Tidy the registered rows](models.md#tidy-the-registered-rows)).

## Set the words kept out of every picture

The image engine's item has an **excluded from every image** field. The words in it apply to every request, whoever made it and whichever checkpoint answers.
Three places say what should not be drawn. They are added together rather than overriding one another.

| Where | Who sets it |
|---|---|
| **never draw** on the catalogue item | The deployment administrator: what the checkpoint's publisher recommends keeping out |
| `negative_prompt` on the image tool | The requester, per request |
| **excluded from every image** | The deployment administrator, for the whole engine |

- When all three are empty, a fixed default is used (`blurry, lowres, deformed, watermark, text`). An item that declares its own words replaces that default rather than adding to it.
- The field takes comma-separated keywords. A value that is too long is refused.

> [!WARNING]
> This is a negative prompt, not a content filter. The words are handed to the sampler as something to steer away from, and a determined prompt outweighs them.

How well the words work depends on the model family.

- The distilled families ignore the words completely. Z-Image and FLUX.2 klein sample at cfg 1, where the negative branch cancels out, and FLUX.1 has no negative input at all.
- The words reach the guided families (SD 1.5, SDXL, SD3.5, Anima, Krea 2, Qwen-Image-Edit 2509 / 2511). Even there, an item at cfg 1 cancels them.
- A Turbo checkpoint, Krea 2 and Qwen-Image 2.1 start at cfg 1, so their words are cancelled unless the item raises it.
- A request answered by a model that ignores the words says so in its warnings, naming the family.

If the deployment needs a guarantee about what can be generated, this field does not provide one.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| The first request takes about three minutes. | A cold start of a stopped engine. Before urgent work, warm it up with Always on. |
| A new class makes no difference, or a large model crashes. | The class applies from the next instance. Press Replace it now, or wait for the next start. |
| After a class change, the start never finishes. | The class exceeds the account's GPU quota. ECS's reason (`VcpuLimitExceeded`) is shown under the state. Ask AWS to raise the GPU quota. |
| **not the default** stays on screen. | The larger class is still being billed. Press Back to the default. |
| A Spot offer is never provisioned. | Accept interruption is not ticked. |
| The image item carries a provider mark and `generate_image` does not work. | The item names a provider this build cannot serve. Point it at `comfy` or `openai-compat`. |

## Related

- [Take models into the inference engines](models.md)
- [Check the inference engines' state and history](status.md)
- [Run the read-aloud engine](read-aloud.md)
- [Choose who may use the inference engines and which models](../../admin/resources/engines.md): the tenant administrator's screen
- [Read the audit log](../../admin/audit.md): the record of mode, idle stop, class, Spot and exclusion changes
