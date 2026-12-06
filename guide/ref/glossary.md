---
audience: "All readers, including support staff and developers"
source_of_truth: "the Console's own strings for the screen column; the code for the implementation column"
---

# Glossary

English | [日本語](glossary.ja.md)

This glossary maps Console terminology to implementation terms. Use the Screen column in user-facing guides and the Implementation column in developer build documentation.

## Workspaces and sessions

| Screen | Implementation | Description |
|---|---|---|
| Workspace | container / task | One person's private environment: their repositories, work in progress and sessions. Runs as a dedicated container, or as sandboxed host processes on the Docker-less target. The Japanese UI always writes it in katakana (ワークスペース), never Latin "Workspace" |
| Workspace action bar | — | Controls for workspace startup and shutdown, Start, Preview, and pane splitting |
| Activity bar | — | The column of icons at the left edge. The upper icons choose the view the left pane shows; the others open a pane |
| Session | session | One task's conversation, working location and execution state. **It does not imply a terminal** |
| Execution method | driver | How Agent Fleet runs an agent and delivers instructions to it |
| Managed | paneless / managed driver | Runs on a shared runtime, operated from the chat view. No terminal |
| Terminal (CLI) | tmux pane / PTY | You drive the agent's own interactive screen in a terminal |
| Agent | kind | A CLI coding AI: claude, codex, opencode and the rest. See [agents.md](agents.md) |
| Agent memory | AF memory (`memoryx`, `af/` in the memory repo) | Agent Fleet's own memory, shared by every kind through af's `memory_*` tools. Running text says "Agent Fleet memory"; "Agent memory" is the settings tab |
| Agent's own memory | native memory (`claude`/`codex` roots, `?native=1`) | The memory an agent kind keeps by itself: Claude Code's auto-memory, Codex's `memories`, Muse Code's memory. Not Agent Fleet memory; Memory snapshots version it. Headings may shorten it to "Claude Code's own memory". Never "native memory" on screen; "auto-memory" only where the sentence names Claude's feature |
| Harness | kind | The program that runs the agent loop: Claude Code, opencode, codex, `lcpp`. This is the session kind, unchanged; "Agent" above is the screen word for it today. Not on screen as "harness" yet |
| Route | route (`usagex.Record.Route`) | Where a model call went and with which credential: OpenCode Zen, the OpenCode Go subscription, the deployment's engine (`af-engine-llm`), a member's llama.cpp (`member-llamacpp`). Recorded per call in the usage ledger from the call's own evidence, never from the session's current settings; empty means not recorded. The ledger value is not on screen yet. The Japanese UI uses 経路 for a route and ルート for a filesystem or URL root. The labels "Model route" and "Continue on the API route" use モデル経路 and API 経路で続ける |
| Maker | maker / "provider" in `model_provider.go` | Who built the model: Anthropic, OpenAI, Zhipu. Not the route: one maker's model can be reached over several routes. The code's word "provider" means the maker here. Not on screen yet |
| Billing | billing (`usagex.Record.Billing`) | How one call was charged: `subscription-included`, `subscription-extra` (usage credits past a window), `metered`, `self-hosted`, `free`, or `unknown`. A call whose billing cannot be told from evidence is `unknown` (also what an empty value reads as), never "included". Not on screen yet, and not the "opencode.ai billing" choice on the opencode card, which picks a route |
| Assistant | assistant chat | A purpose-specific chat that uses no repository. Not a session |
| Mirror | transcript / mirror | The rendered view of a running or stopped conversation |
| Working directory / working copy | working copy / dir | The folder used to work inside a workspace (作業ディレクトリ). A Subversion checkout is a working copy (作業コピー) |
| Worktree | git worktree | A separate directory for checking out a branch from the same Git repository (ワークツリー) |
| Parent | parent clone | The working copy a worktree was made from, and what status displays compare against |
| Pane | pane | One subdivision of the main area |
| Working set | working set | A named grouping of repositories, conversations, sessions and schedules that narrows the left pane. **It moves and copies nothing** |
| Shared session | session share | Showing a conversation read-only to another member of the same tenant |
| Handoff | handoff | Passing a conversation to a new session, or to another member |
| Fork | fork at message | Starting a new session from a past point in an existing conversation |
| Child session | spawn / origin `session` | A session another session started and handed a task to. The parent can list, watch, stop, resume, and rename only the children it started. Only the user can delete them. See [Start child sessions from a session](../user/fleet/child-sessions.md) |
| Work item | work item | An issue, ticket or pull request pulled in from a provider. See [repos.md](repos.md) |

## Memos and auto-run

| Screen | Implementation | Description |
|---|---|---|
| Memo queue | memo | Instructions saved for later batch delivery to a session |
| Auto-run | — | A memo category feature that runs pending memos with the configured instruction. Runs start automatically or through "Run now". Not a schedule, which runs a fixed prompt at set times, and not a session's "Waiting to send" list ([Hold what you send, stop a turn](../user/sessions/queue.md)). See [Run memos automatically](../user/chat/memo-auto-run.md) |
| Waits for approval · Waiting to run · Starting · Sent · Needs a look | memo state | The state of a memo in an auto-run category. A memo a session adds waits for approval until you approve it. Starting means a session is being started for it |
| Starting · Running · Done · Stopped · Needs a look · Not sent | run state | The state of one run of an auto-run category in its run history. Not the same as a session's own state ([Read a session's state](../user/sessions/status.md)) |
| Overdue | — | A run of an auto-run category still open after the hours set in its settings |
| Paused | — | An auto-run category that stopped starting runs by itself after two failed runs. "Resume" lifts it, and "Run now" works while it is paused |

## Cleanup and previews

| Screen | Implementation | Description |
|---|---|---|
| Cleanup / trash | cleanup / shelf | Cleanup of stopped sessions, stale worktrees, and merged branches. Removed items can be restored from the trash. |
| Browser pane | browser pane | The workspace's own Chromium rendering `127.0.0.1:{port}` into a pane. See [browser-pane.md](browser-pane.md) |
| Lightweight preview | preview proxy | The same service opened in a new tab under a `/preview/{port}/` sub-path. WebSocket and SSE pass through, but apps that use absolute asset paths may render incorrectly |
| Preview subdomain | preview subdomain | A `https://<random>-<port>.<domain>/` URL issued every time the workspace starts. The app is served at the root and several ports are open at once. Not issued on every deployment |
| Shared preview | shared preview | A preview a member of your tenant turned "Show it to your tenant" on for. It opens after you sign in, and not while their workspace is stopped |

## Deployment, access, and settings

| Screen | Implementation | Description |
|---|---|---|
| Connection | connection / secrets | A credential you attached from the Console: an agent, a git provider, a tracker |
| Tenant | tenant | One team or department. Members of different tenants are invisible to each other |
| Slot | slot | On the EC2 target, one pooled instance a workspace can be placed on |
| Deployment | deployment | One installation of Agent Fleet. One company runs one |
| Start | start / spawn | Starting a session or workspace, whether a person starts it or a session starts a child session. Japanese writes 起動 for both, never 起こす |
| Sign in | sign-in (IdP) | Authenticating to Agent Fleet itself. Authenticating to an external CLI or service (claude, Civitai, gcloud) is "log in" (ログイン) in the Japanese UI |
| Log in | login | Authenticating to an external CLI or service (claude, Civitai, gcloud). Authenticating to Agent Fleet itself is "sign in" (サインイン) |
| Kind | kind | The kind of an agent or session (claude, codex, shell and the rest). Japanese writes 種類, never 種別 |
| Credentials | credentials | Tokens, keys and logins that let you into a service. The Japanese term is 認証情報. The settings label is 認証情報の扱い |
| Secret | secret | A sensitive value such as a token, password or API key. It is hidden once entered; one shown at creation is shown that once and never again. Japanese writes シークレット, never 秘密; 秘密鍵, 公開鍵 and 暗号鍵 stay |
| Sign-in method | sign-in method | An entry point a tenant registers: its own IdP or a GitHub organisation. The Japanese term and tab label are both サインイン方法 |
| Watch | watch | A session waiting on changes to a pull request or an outside system. Japanese writes ウォッチ, never 見張り |
| Restore point | restore point | A point you can go back to. Japanese writes 復旧ポイント, never 復元ポイント |
| Home directory | home directory / `~` | The workspace's persistent home directory. Japanese writes ホームディレクトリ; ホーム alone means the Home screen |
| Deploy | deploy | Used only as a verb (デプロイする). The noun is "deployment" (デプロイメント): "deployment default", "deployment-wide" |
| This browser | browser-local | The scope of settings stored in the browser you are using (Japanese: このブラウザ, never この端末). Japanese writes ターミナル for the terminal emulator and デバイス for the reader's device, never 端末 |
| Usage allowance | usage allowance | An allocation that gets used up, such as a subscription's five-hour window (利用枠). A cap you set is a "usage cap" (利用上限); "quota" (クォータ) is only a cloud or Kubernetes quota (Service Quotas, ResourceQuota). The cap on the number of child sessions is "child cap" (子の上限); "slot" is only the EC2 sense |
| Usage cap | usage cap | A limit an administrator or member sets on how much may be used (利用上限) |
| Child cap | child session cap | The most child sessions one session may start (子の上限) |
| Collapse / fold | collapse / fold | Folding something away on screen only (折りたたむ). Ending a session is written "stop" or "end" (停止 / 終了) |
| On / Off | on / off | Switches in prose are "オン／オフ", never Latin ON / OFF. When the control's own name is "有効" / "無効" (enabled / disabled), follow it |
| Default | default | A setting's initial value is called デフォルト in Japanese |

## Inference and image generation

| Screen | Implementation | Description |
|---|---|---|
| Inference engine | engine / role (`llm`, `image`) | A model server the deployment runs, points at, or borrows (one for chat, one for images). The top-bar pills report the status of these engines. |
| Engine row | engine row / `lifecycle` | One declared engine: the deployment's own GPU, a ComfyUI on your network (external), one borrowed from another deployment (remote), or any OpenAI-compatible image server. The configured engine entry determines which server generates images. |
| Borrowed engine | remote engine | An engine another deployment runs and lends through its gateway. Its catalogue is a read-only copy here; starting, stopping and editing happen over there |
| Model catalogue | catalog | The checkpoints, LoRAs and VAEs the engines can load, one row per model, one catalogue per deployment |
| Family | family / `base_model` | The checkpoint's lineage: SD 1.5, SDXL, SD 3.5, FLUX.1, FLUX.2 klein, Z-Image, Anima, Krea 2. It decides the workflow, the default size and which settings are read. The image-generation pane's card for it |
| Plan card | ingest plan / `plan_token` | Estimate before model import, listing all required files and their transfer costs (a download in MiB, or nothing when the bytes are already held), the licence and the warnings. Not the chat plan card a session asks you to approve |
| S3 Bucket | ledger / object store | The tab ("Bucket") that lists what the deployment's storage actually holds (including objects no catalogue row declares) and lets you register, move or delete them |
| Image generation (pane) | imagegen pane | The pane that makes pictures on the deployment's ComfyUI without an agent: trial run, batches, seeds, LoRAs |
| Studio | image studio / `ImageStudio` / `studios/<id>.json` | One image-generation draft and the zero or one session bound to it. It has an id of its own, so switching agents keeps the draft, the edit history and the versions. A person presses generate; the agent refines the draft and may trial one picture |
| Draft | draft | Contents of a studio form (prompt, negative, tuning parameters, size, LoRAs, operation, reference images, model). The agent and user can both edit it. A field lock blocks agent edits to that field. |
| Edit history | draft log / `studios/<id>.log.jsonl` | One entry per change to the draft (time, writer, each changed field before and after). "Restore this point" deletes nothing; the restore is itself an entry |
| Version | version / `press` line | A copy of the draft at the moment trial, enqueue or the agent's trial was pressed. A picture remembers the version it came from, and "Restore these settings" returns to that version's draft |
| Input set (not on screen) | input set / `~/.cache/agent-fleet/generated/console/inputs/<set>/` | The fixed copy of the reference and mask images taken at enqueue. The renderer reads the copy, never the original, so swapping the original afterwards changes nothing. It goes when its group finishes |
| Image gallery | gallery pane | A folder's pictures as cards, with folders, covers, counts and an enlarged view |
| Fleet graph | fleetgraph pane | One lane per session, time running left to right: which session started which, what passed between them, and when each was working, waiting or idle. The elapsed counterpart of the sessions overview |
| LoRA | LoRA adapter | A small add-on trained against one family that steers a checkpoint's style or subject. Listed only for the family it matches |
| Trigger words | trigger words | Words a prompt must contain to activate a LoRA. The LoRA entry shows them before selection. Selecting the LoRA adds them as chips. |
