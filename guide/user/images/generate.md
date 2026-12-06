---
audience: "anyone who wants to generate images in bulk on the deployment's image engine"
source_of_truth: "the Console's image generation pane"
---

# Generate images

English | [日本語](generate.ja.md)

Use the image generation pane to generate images directly on this deployment's image engine without an agent in between. It is suited for batch runs such as generating 40 images from a single prompt while varying `cfg`.

- Images are rendered by an engine operated by this deployment (ComfyUI or OpenAI-compatible). Usage is billed as organization GPU runtime rather than per image.
- To refine a draft in conversation with an agent, use [Finish an image in the studio](studio.md).
- To generate a single image inside a conversation, use [Have a session make images](from-session.md).

## Prerequisites

- An administrator has configured an image engine for this deployment and enabled models on it.
- If no engine is available, the "**Images**" icon does not appear on the activity bar.

## Open the pane

Open the image generation pane using either method:

- "**Images**" on the activity bar
- The leader key `g i` ("**Open image generation**" in the command palette)

- Invoking either action again focuses the existing pane.
- The pane always opens one **studio**: the studio last opened in this browser, or otherwise the most recently modified studio. A new empty studio is created only when none exist.
- Form contents (the draft) are saved in the workspace, so you can resume a draft on mobile that you started on desktop.

![The image generation form. Top to bottom: the family card (Family: sdxl, how to write, recommended steps and cfg, usual prefix), the prompt, trigger words, the negative with the administrator's negative chips, size, pictures, LoRAs, Details, and the "Trial run", "Full steps" and "Enqueue 40" buttons](../../assets/images-form-en-light.webp)

## Pick a model

Select a model under "**Model**" in the header. Models enabled by the administrator are grouped by publisher name.

The right side of the header displays the current engine state:

| Status | Meaning |
|---|---|
| "**Ready**" | The selected model is loaded in the engine. |
| "**The engine is asleep**" | The first image waits for the engine to start; an estimated wait time in minutes is shown. |
| "**The engine is starting**" | The engine is starting up. |
| "**No engine available**" | Generation is currently unavailable. |

- A dot next to a model name indicates that the model is already loaded in the engine.
- When two or more engines are available, an "**Engine**" field also appears.

### Read the family card

Selecting a model displays a card for its family (model type) at the top of the form.

| Field | Description |
|---|---|
| How to write | Expected prompt format (comma-separated tags, natural-language sentences, or both). |
| Usual prefix | Common prompt openings for this family, shown as chips without being inserted automatically. |
| Recommended values | Recommended `steps`, `cfg` (`guidance` and `shift` for some families), and trial `steps`. |
| Negative | Displays "**The negative prompt reaches this family.**" or notes that the family ignores negative prompts. |

Supported families are SD 1.5, SDXL, SD3.5, FLUX.1, FLUX.2 klein, Z-Image, Anima, Krea 2, Qwen-Image-Edit (2509 and 2511), and Qwen-Image 2.1.

- **Default dimensions**: Depend on the selected family. Only SD 1.5 starts at 512, as larger sizes tend to duplicate subjects.
- **Unsupported fields**: Fields ignored by the selected family are disabled with the reason, "**… does not read this**" (for example, `cfg` on FLUX.1 and FLUX.2 klein).
- **Family-specific fields**: Fields read by only one family appear under "**Details**" only when that family is selected.

| Field | Family | Guidance |
|---|---|---|
| `clip skip` | SD 1.5, SDXL | SDXL defaults to the equivalent of 2, so visual differences appear only at 3 or higher. |
| `guidance` | FLUX.1 | Corresponds to what the model card refers to as CFG (typical range: 3.5–5). |
| `shift` | Anima | Default is 3; values from 14 to 24 stabilize the composition of larger images. |

## Write the prompt

- Enter your **prompt** and **negative** prompt.
- **Administrator negatives**: Non-removable chips ("declared by the administrator for this model", "declared by the administrator for the whole deployment") are layered on top of your prompt without modifying your text.
- **LoRAs**: Only LoRAs compatible with the selected model family are listed, along with their trigger words.
- **Trigger words**: Selecting a LoRA displays its trigger words as chips above the prompt field; click a chip to append it to the prompt.
- **LoRA weight**: Starts at the publisher's recommended strength (or 1 if unspecified).

> [!TIP]
> The most common cause of a LoRA having no effect is an omitted trigger word. If you generate without it, the result flags the omission.

## Run a trial and enqueue

| Button | Shortcut | Behavior |
|---|---|---|
| "**Trial run**" | `Ctrl+Enter` | Generates one image at the front of the queue with fewer steps. |
| "**Enqueue N**" | `Ctrl+Shift+Enter` | Appends the number of jobs set in "**Pictures**" (one image per job) to the end of the queue as one group. |

1. Click "**Trial run**" to generate one preview image. It appears in "**Latest trial**" beside the form with its seed and elapsed time.
2. If you want to keep the composition, click "**Use this seed**" to lock the seed.
3. Click "**Enqueue N**" to submit the full batch.

- Tick "**Full steps**" to run the trial at full step count.
- Choose the seed policy under "**Details**": "**Random each time**", "**Fixed**" (useful when varying only `cfg` on the same image), or "**Sequence**".
- Up to 200 pictures can be submitted per batch, and up to 200 jobs can wait in the queue. Up to 3 trial runs can be queued.

### Details

"**Details**" is collapsed by default, with a summary of its current values displayed inline beside the heading.

| Field | Description |
|---|---|
| `steps`, `cfg`, `sampler`, `scheduler` | Blank values use the model's defaults. |
| Seed policy and seed | One of the three seed policies above, plus the value when fixed. |
| `batch_size` | Number of images drawn concurrently within one job (maximum 4). |
| Operation | "**Generate**", "**Edit**", or "**Inpaint**". |
| Output folder | Destination folder for generated images. Blank defaults to `generated/console/`. |
| Label | An optional note displayed in the queue list. |

> [!WARNING]
> Increasing `batch_size` speeds up generation on GPUs with spare VRAM, but on constrained GPUs it can stall for five minutes and fail with an OOM error, and individual images cannot be canceled. Keep it at `1` until you know the GPU's capacity.

## Edit a picture you have

Under "**Details**", set "**Operation**" to "**Edit**" or "**Inpaint**".

| Operation | Inputs |
|---|---|
| Edit | "**Reference images**" (required) and, on supported models, the 0–1 slider "**How much of the input to change**" |
| Inpaint | Same as Edit, plus "**Mask (white is repainted)**" (required) |

- Specify a reference image by workspace path or by dropping a file onto the field. Dropped files are saved in `generated/console/inputs/`.
- During edits, the input image's dimensions take precedence: on families with size candidates (such as SDXL), the size selector is disabled with the reason that the input's dimensions are used; on families without size candidates (such as Qwen-Image-Edit 2509), the size field is hidden.
- For **Inpaint**, a "**Mask**" row appears above the action buttons. Trial runs and enqueueing remain disabled with "**Inpaint needs a mask image**" until a mask is provided.
- On a ComfyUI engine with an inpaint-capable model, "**Paint mask**" lets you draw a mask directly in the UI. Saved masks are stored as new PNG files in `generated/console/masks/`.
- A mask with different dimensions from the image is stretched to fit so it covers the same region.

### Reference image limits

The field heading shows the current count (for example, `2 of 2`), and the input slot hides once the limit is reached.

| Model | Reference image limit | Supported operations |
|---|---|---|
| Instruction-edit models (such as Qwen-Image-Edit, controlled by natural-language prompts like "change the sign to CLOSED") | Up to 3 (the first is the image being edited; the rest are subjects brought into it). | Edit, inpaint |
| Qwen-Image 2.1 | Up to 10. | Generate, edit |
| Other models | 1. | Depends on model family |

- Instruction-edit models omit "**How much of the input to change**"; the prompt controls the degree of change.
- Switching to a model that does not support the current operation switches the operation automatically with a notice such as "**… does not support the previous operation — switched to Edit**".

## Manage the running queue

Each submission forms one group entry in the queue showing progress (`12 / 40`), a progress bar, and an estimated time remaining.

| Control | Scope |
|---|---|
| "**Pause**", "**Resume**", "**Skip the current picture**", "**Abort**" | The entire group. |
| ✕ on an item ("**Cancel this job**") | A single image job. |
| "**Pause the whole workspace**" | The entire queue, including jobs from other studios and sessions. |

- Trial runs continue to execute even while the whole queue is paused.
- Active jobs show their stage ("**starting the engine**", "**uploading**", "**sampling**", "**fetching**") and elapsed seconds.
- While left paused, the engine goes to sleep and the entry reflects that state.
- One queue is shared across the workspace. Jobs from other studios and sessions are grouped under "**{n} jobs from other studios and sessions**".

## Output location and metadata

| Image type | Location | Retention |
|---|---|---|
| Enqueued images | `generated/console/` (or the configured "**Output folder**") | Never automatically deleted. |
| Trial images | `generated/console/trial/` | Deleted after 7 days. |

- Browse output folders as normal directories in the [image gallery](gallery.md).
- Enlarge any image and press "**Properties**" to inspect the model, seed, size, steps, cfg, sampler, scheduler, LoRAs and weights, prompt, and negative prompt, each with a copy button.
- Press "**Copy all as JSON**" to copy all metadata, or "**Open in image generation**" to launch a new studio with those settings.
- Images generated by an agent with the image tool also carry embedded ComfyUI PNG metadata. Images generated by external services (Codex, Antigravity) store no generation parameters and display "This picture carries no record of how it was made, so it cannot be recovered."

## Troubleshooting

### The first image takes a long time to start

The engine is asleep and starting up. "**The engine is asleep**" in the header shows the estimated wait time, and the job stage shows "**starting the engine**".

### "The queue is full"

200 jobs are already waiting in the queue. Wait for existing jobs to finish or "**Abort**" unneeded groups.

### Your jobs remain queued behind others

Jobs from other studios or sessions are ahead in the queue. Expand "**{n} jobs from other studios and sessions**" to inspect what is running.

### A LoRA has no effect

Its trigger word is missing from the prompt. Click the trigger word chip above the prompt box to insert it.

## Related

- [Finish an image in the studio](studio.md): refine the draft in conversation with an agent
- [Have a session make images](from-session.md): generate images during a conversation
- [Use the image gallery](gallery.md): browse generated images in one place
