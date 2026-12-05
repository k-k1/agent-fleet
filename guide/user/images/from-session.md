---
audience: "anyone who wants an agent to generate images during a conversation"
source_of_truth: "the Console's Settings > \"Image generation\", and the session's generate_image tool"
---

# Have a session make images

English | [日本語](from-session.ja.md)

Enable image generation in Settings to let a session generate images from prompts. Use this for assets that cannot be conveyed in text alone, such as rough architecture sketches, mock-up placeholders, or README illustrations.

## Overview

| User action | Agent action |
|---|---|
| Turn on "**Image generation**" in Settings. | Gains access to the `generate_image` tool in sessions started afterward. |
| Request an image in conversation. | Writes a prompt and generates the image using the first available provider in your priority order. |
| Specify a provider (optional). | Generates the image using only the specified provider. |
| Review the generated image. | Displays the result as a card in the conversation and notes any differences from the request. |

## Prerequisites

- This deployment has an image engine configured, or you are logged in to the Codex or Antigravity CLI.
- If no usable provider is available, this feature does not appear.

## Enable image generation

Open **⚙ Settings** → "**Image generation**" and turn on "**Image generation**". It is off by default.

![The Settings "Image generation" page. "Image generation" is on, and under it "Image provider order" lists 1 comfy (ComfyUI), 2 Antigravity, 3 Codex, each with up and down arrows](../../assets/images-settings-en-light.webp)

- The setting applies **starting with the next session launched**. Running sessions keep their previous behavior until restarted.
- When an administrator enables or disables a model or LoRA, running sessions pick up the change within about a minute without restarting.

### Provider order

When enabled, "**Image provider order**" appears, listing the providers available to this workspace. Use the arrows to reorder them.

| Item | Provider | Resource consumed |
|---|---|---|
| Engine name (ComfyUI or OpenAI-compatible) | An engine operated by this deployment | Deployment GPU (no user plan quota consumed) |
| Antigravity | Antigravity CLI | Your Gemini / Antigravity plan quota |
| Codex | Codex CLI | Your ChatGPT plan quota |

- Providers are tried from top to bottom. **If a call fails, it falls back to the next provider.**
- By default, deployment engines are placed first, followed by external services.
- When a new provider is added later, deployment engines are added to the front and external services to the back without altering your existing order.
- While the workspace is stopped, only the default order is displayed.

> [!IMPORTANT]
> Images generated through a CLI provider consume that plan's quota on every image, roughly three to five times faster than text interactions. Which plan is consumed follows the priority order; reorder the list if you want to avoid spending a specific plan's quota.

## Request an image

Ask in a prompt as usual:

> Make a rough sketch for this architecture diagram

> Make a wide illustration for the top of the README. Use Codex

> I want to compare the same prompt on the deployment's engine and on Antigravity

- **Specify a provider**: Naming a provider (such as "use Codex" or a name shown in the order) restricts generation to that provider.
- A specified provider does not fall back to the next one if it fails, preventing charges or quota usage on services you did not choose. If it is not ready, its own error is returned (for example, not logged in).
- Comparing multiple providers consumes one image worth of quota on each provider.
- Without a provider name, the configured priority order is used.

### Supported sessions

| Session | Available providers |
|---|---|
| `claude`, `opencode`, and other sessions | All providers in the configured order |
| `codex` sessions | All except Codex (use `codex`'s built-in image generation for Codex images) |
| `agy` sessions | All except Antigravity (use `agy`'s built-in image generation for Antigravity images) |
| Sessions attached to a studio | None (see [Finish an image in the studio](studio.md)) |

A session excludes its own CLI provider to avoid launching the same CLI again and double-counting quota. If no usable provider remains for a session, the tool is omitted.

## Supported parameters

| Parameter | Deployment engine | Codex | Antigravity |
|---|---|---|---|
| Size | Supported. | Passed as a hint; a different size may be returned. | Exact size cannot be selected. |
| Aspect ratio | Specified via size. | Not supported. | 1:1, 2:3, 3:2, 3:4, 4:3, 9:16, 16:9. |
| steps, cfg, sampler, scheduler, seed, negative, LoRA strength | Supported. | — | — |
| clip skip, guidance, shift | Supported on matching model families. | — | — |

- **Size, background, and count are treated as requests rather than guarantees.** The agent is informed of what was actually returned. Check the generated image directly when exact dimensions matter.
- **On a deployment engine**, omitted parameters use the model's published defaults. Settings ignored by the model family (such as `cfg` on FLUX.1) are not silently dropped; they are listed by name as not applied in the result.
- **When using a LoRA**, the tool supplies each adapter's trigger words to the agent and prompts it to include one. A LoRA used without its trigger word is noted in the result.

## View generated images

- Generated images appear as cards in the conversation. Click a card to enlarge it or open it in a pane.
- If any parameter differed from the request (such as actual size vs. requested size), a note appears above the card.
- Cards appear in `claude`, `opencode`, and GitHub Copilot sessions. In other sessions, the agent receives the file path and no image card is shown in the conversation.
- The provider used is recorded in the image metadata.

Generated images are stored in a per-session folder and automatically deleted after 30 days. Open them in the [image gallery](gallery.md#see-the-pictures-a-session-made) from "**Generated images (N)**" in the session's right-click menu.

## Security and quota notes

- **Prompts are sent to the provider** (OpenAI, Google, or the deployment's engine). Do not generate images from prompts containing confidential data.
- To preserve personal plan quotas, place the deployment's engine first in the priority order or instruct the agent not to select a CLI provider.

## Troubleshooting

### The session has no image generation tool

- The session started before **Image generation** was enabled. Restart the session.
- The session is attached to a studio. Use the studio pane buttons instead.
- The session has no usable provider because the deployment has no image engine and no other CLI is logged in.

### The generated image has a different size

On Codex and Antigravity, size is passed only as a preference. The card's note reports the actual dimensions. Use the deployment's engine when exact dimensions are required.

### Plan quota dropped faster than expected

A CLI provider was used. Place the deployment's engine at the top of the priority order, or specify the deployment's engine in your prompt.

## Related

- [Generate images](generate.md): generate images in bulk without an agent
- [Finish an image in the studio](studio.md): refine the draft by talking to an agent
- [Use the image gallery](gallery.md): browse generated images in one place
