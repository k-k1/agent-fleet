---
audience: "a deployment administrator (super_admin) putting models on the deployment's own inference engines"
source_of_truth: "the Admin modal's Inference engines → Model catalogue and API tokens (`console/src/features/settings/admin/`), and the Control Plane's ingest (`control-plane/engine_*.go`)"
---

# Take models into the inference engines

English | [日本語](models.ja.md)

Search for models on Hugging Face and Civitai, and take them into the deployment's catalogue with one click.
Once a model is enabled, the engine uses it from its next start.

## Overview

| User action | System behavior |
|---|---|
| Register the Hugging Face and Civitai tokens under **API tokens**. | Gated repositories and assets that require an account can also be taken in. |
| Search in **Model catalogue** and press **Add** on a card. | A plan card opens, listing the files the model needs and what they cost. |
| Review the plan and press **Take it in**. | The ingest task puts the files in the S3 bucket, and the catalogue gains a row. |
| Enable the row. | The engine loads that model from its next start. |
| Allow a tenant to take models in. | That tenant's administrators also get a reduced model screen. |

An engine's mode and GPU size are decided in [Run inference engines on your own GPUs](gpu.md).

## Register the tokens

Open **Admin** from the account menu → **Deployment** → **API tokens**. The screen opens even before any engine is registered.

| Token | Without it |
|---|---|
| Hugging Face token | Only ungated repositories can be taken in. |
| Civitai token | Assets that require a logged-in account cannot be taken in. |

- Each is one token for the whole deployment. It is stored encrypted, read only by the ingest task, and never handed to an engine instance.
- Registering and removing a token is written to the audit log.
- The switch that adds **Civitai Red** as a search source is also on this screen. Civitai Red is the sister domain Civitai split off for NSFW browsing.

> [!NOTE]
> The Civitai Red switch appears only where the deployment has enabled it (the Control Plane's `AF_ENGINE_CIVITAI_RED`). A standard deployment does not have it.
> The switch controls what the deployment offers; it is not a content filter. The plain Civitai search also returns models that carry Civitai's NSFW level.

## Find a model

Press **Model catalogue** on a row of **Inference engines**. The catalogue opens in a separate pane.

![The catalogue's Browse face with the Text role selected: the Models and LoRAs switch, the search box, Browse and Sort. Below are three repository cards, each with its source, size, context and licence chips and an Add button; one carries the gated mark](../../assets/operate-gpu-catalog-en-light.webp)

| Switch | What it selects |
|---|---|
| **Text**, **Image** | Which role's catalogue to show. |
| **Browse**, **Registered** | Searching, or the models already taken in. |
| **Models**, **LoRAs** | Checkpoints or LoRAs. A LoRA is never mixed into the checkpoint list. |

- Chat models are searched on Hugging Face. Image models are searched on one source at a time, chosen with the source tabs (**Civitai**, **Hugging Face**, and **Civitai Red** where the deployment has it enabled).
- **Family** narrows the results to one family. The default is **Every family**. Repositories laid out for ComfyUI are found like any other.
- The results, the filters and the scroll position are kept while another tab is open.

Before anything is downloaded, each card marks what the source does not allow.

| Kind | Marks |
|---|---|
| Hugging Face gating | **gated (accept the terms)**, **gated (the author approves)** |
| Civitai account | **login required** (the Civitai token gets past it) |
| Licence and content | **non-commercial**, **credit required**, **no derivatives**, **same licence only**, **paid**, **early access (paid until a date)**, **not public**, **on-site generation only (no download)**, **NSFW** (with Civitai's level), **real person**, **minor**, **virus scan not clean**, **pickle warning** |

> [!NOTE]
> A card with no mark means the restrictions could not be determined. It does not mean anyone may use the model.

## Read the plan and take it in

1. Press **Add** on the card. The plan card opens.
2. Review the plan. Each file the model needs has its own line, with the cost of the press, the licence and the source's warnings.
3. Check **Family**. If the upstream name ("SDXL 1.0", "Illustrious" and the like) is a family the deployment knows, it is already selected. Otherwise the field stays at **choose one**, and nothing can be taken in until a family is selected.
4. Press **Take it in**.

The cost column shows one of the following.

| On screen | Meaning |
|---|---|
| A number of MiB | The file is downloaded from the source. |
| **no download (already held)** | The deployment already has the same bytes, so nothing is fetched. |
| **no download (moved inside the bucket)** | The file is only moved to another key in the S3 bucket. |

### Plan contents

- The Control Plane decides where each file goes and which parts the family needs (a text encoder, a VAE). The card asks for no role, key or file name, and a model split across several files goes in with the same single click.
- The author's published Steps, CFG and sampler appear under **Read out of the author's description (unverified):**, with the sentence they were read from. **Use these** keeps them. Values are never guessed.
- When another row already declares the destination of a part the family needs, or an unfinished ingest job has recorded it, a warning line says what to do first (complete that row, or dismiss that job).
- A chat model's plan shows whether it fits the selected GPU class. The **Context** field opens at the largest window that fits the class, not at the model's published ceiling.
- For an image family measured on this deployment, the measurement appears beside the field. The ingest never writes the measured field. Enter it with the row's **Edit** after the model is in.

## Enable a model

Rows that have been taken in are enabled under **Registered**.

- **Enable** makes the model loadable by the engine. When the model needs more VRAM than the selected class has, a confirmation is shown ([Check whether a model fits](gpu.md#check-whether-a-model-fits)).
- **Start with this** sets the model the engine loads when it starts.
- Every enabled row is synced onto the instance at every start. The more rows are enabled, the longer the cold start.

## Tidy the registered rows

**Registered** lists the rows taken in as cards.

- Image rows are grouped by family, and chips narrow them to one. Rows that declare no family come first, because they cannot be enabled.
- Chat rows are grouped by the repository they came from. The heading shows how many of that repository's sizes the deployment holds.
- A card is titled with the name and version the publisher gave the model, with the row's ID underneath. The publisher's example image is shown as well.

| Action | What it does |
|---|---|
| **Edit** | Changes the description, the family, the measured VRAM, a chat model's context window and max output, a LoRA's **trigger words**, and the generation **Parameters**. |
| **Files** | Shows where each file came from. **Source page** opens the publisher's page. |
| **Complete** | Supplies the missing parts. A file that is correct but sits under the wrong key is moved inside the S3 bucket rather than fetched again. |
| **Fetch names and example images** | Fills in rows that have neither from their source pages. **Read the source page** does the same for one card. |
| **Forget** | Removes the catalogue row only. The files stay in the S3 bucket and keep incurring storage costs. |

- The generation **Parameters** override the family's recipe field by field. An empty field keeps the recipe.
- A row whose source is a plain URL, and a row with no recorded source, cannot get a name or an image, because there is no model page behind either.
- Example images point at the publisher's own location; the deployment copies nothing. An image the publisher deletes leaves an empty frame, which the same action repairs.

### Look at the S3 bucket

**Bucket**, below the registered rows, lists every object the deployment holds in the S3 bucket. Each object is shown with the row that declares it, and objects still being taken in or that failed are listed too.

- Bytes that no row declares can be registered as a model there, or deleted.
- A row whose files are incomplete is repaired with the row's own **Complete**, never from a part.

## Switch to another size or version

| Button on the card | What it lists |
|---|---|
| **Show the other quantisations in this repository**, **Other sizes…** (a chat model from Hugging Face) | The repository's other sizes, each with its size, its KV cache and whether it fits the GPU class. |
| **Other versions…** (an image model from Civitai) | The model's other versions, with size, whether it fits and whether it is already held. |

The verdict is **Fits**, **Tight (n%)** or **Will not fit this class**. For a model that does not fit, the smallest class that would hold it is named.

- The verdict is an estimate of the weights plus the KV cache. It leaves out llama.cpp's compute buffers and the CUDA context.
- **Add** on any line opens the plan card, already filled in. Taking it in creates a new row.
- To swap, press **Start with this** on the new row, then **Forget** on the old one.
- A chat model's **Edit** shows the verdict too, and **Use the largest this class holds (n)** applies it in one click.
- Changing the chat engine's GPU class rewrites every row's context window for the new class. The rows that were changed and the ones that could not be fitted are listed with the reason. The change applies from the next start.

### Instruction-editing families

| Family | What it does | Reference pictures |
|---|---|---|
| Qwen-Image-Edit 2509 / 2511 | Edit and inpaint only. No plain generation, no strength, no size choice. | Up to 3 |
| Qwen-Image 2.1 | Generate and edit. | Up to 10 |

Qwen-Image 2.1 shares no file with the edit families. Its autoencoder is a different one, so its parts are taken in as files of its own even where the edit families' parts are already held.
The ComfyUI version a Qwen-Image 2.1 row needs is in [Generate images on your own ComfyUI](comfyui.md#register-the-models).

A request that names no size is drawn at the size its family decides: 1024×1024 for the megapixel-era families and 512×512 for SD 1.5. A row's own size list takes precedence.

## Troubleshooting

### Taking in is refused

When an action is refused because something already holds its destination, the card names what holds it and offers one next step as a button.

| | What is shown |
|---|---|
| What holds it | The registered row, the ingest job, the bucket object, or the running task. |
| The next step | **Register it**, **Complete it**, **Replace it**, **Forget the row**, or **Dismiss the job** (removes one finished line from the ingest history). |

## Allow a tenant to take models in

By default only a deployment administrator (super_admin) can start an ingest.
**Admin** → the tenant → **Limits & idle** → **Inference engine model ingest** grants it to a tenant. That tenant's administrators then get a reduced model screen.
What the grant lets a tenant administrator do is described in [Choose who may use the inference engines and which models](../../admin/resources/engines.md#take-models-in).

> [!WARNING]
> **The catalogue is one per deployment and is not split per tenant. The ID of a model taken in is visible from every tenant.**
> Do not treat this grant as isolation between tenants. The isolation boundary is the GPU instance, not the catalogue.

- The GPU instance is shared between tenants, and every enabled model is synced onto it at every start.
- A catalogue per tenant would push the cold start past ten minutes at about five tenants, even with one model each.

## Related

- [Run inference engines on your own GPUs](gpu.md)
- [Check the inference engines' state and history](status.md)
- [Choose who may use the inference engines and which models](../../admin/resources/engines.md): the tenant administrator's screen
