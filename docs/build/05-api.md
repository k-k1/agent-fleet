---
audience: "someone touching an API boundary"
source_of_truth: "the code (this is the map and the invariants; individual request and response shapes are code-as-contract)"
---

# 05. API boundaries and relaying — the code is the contract

English | [日本語](05-api.ja.md)

There are two boundaries: the **public** one (Console ↔ CP) and the **internal** one
(CP ↔ workspace agent). Around them sit the calls a workspace makes into the CP (§5.2).
The CP registers about 550 routes and the agent about 320, spread over many files. The
complete list is `testdata/routes.golden` in each module. `TestRouteTableGolden`
regenerates it, and a diff there is the review signal for a route change. The CP's list
is taken with every env-conditional registration switched on (MCP, the native self-update
and the engine gateway), so it includes the routes that exist only on some deployments;
`TestRouteTableConditionalRoutesAreKnown` pins which lines those are. Enumerating every route
here would be unmaintainable, so this chapter is strictly a **map**: group → representative
paths → who handles it → where the detail is.

Changing a path, a JSON key or an error-code string is a wire change. The shapes are pinned
by the goldens next to the route lists: `testdata/wire.golden` (the key sets of the DTOs the
Console reads) and `testdata/wiremap.golden` (the JSON write sites that still return a map).

## 5.1 The public surface

Reached after the L1 gate ([07 §7.3](07-security.md)). Authorisation is "your own resources
only", plus the membership check (§5.4). "Relayed" means the CP forwards the call to the
agent unchanged (§5.3). "CP" means the CP answers it itself, usually from its database.

| Group | Representative paths | Handled | Detail |
|---|---|---|---|
| identity / tenant | `GET /api/whoami`, `GET /api/tenants`, `GET /api/version`, `GET/DELETE /api/me/login-methods`, `GET/PATCH /api/me/ui-state` (`?if_absent=1` fills only keys not stored yet; [ADR 0114](../decisions/0114-member-ui-state-in-the-cp.md)) | CP | [03](03-control-plane.md) |
| events | `GET /api/events` (SSE; see below) | CP | [ADR 0084](../decisions/0084-engine-indicator-and-tenant-gate.md) |
| workspace | `GET /api/workspace`, `POST /api/workspace/{start,stop,recreate,clean-home,attention}`, `GET /api/workspace/{stats,machine}` | CP (Runtime). `stats` asks the agent where the CP cannot read the host's cgroup; `machine` merges the agent's measurement with what the configuration declares | [03](03-control-plane.md) |
| sessions | `GET/POST /api/sessions`; `DELETE /api/sessions/{name}` (to the trash; `?stop=1` stops it first; `POST …/stop` is its old name); lifecycle `POST …/{halt,recreate,archive,restore,fork,start,lock}`; semantic `POST …/{turn,respond,settings,driver,plan-respond,carried-answer}`; terminal `POST …/{input,paste-image}`; `GET …/{status,output,messages,settings,skills,plan-file}`; `POST …/{keep-awake,stop-after-turn,spend-cap}`; `GET …/spend` (the spend budget, #1054); title, branch, marks, translation, handoff proposal; `POST …/plan-reviewer` (`{path, reviewer}`: which session reviewed a plan file, returned as `planReviewers` on the list row); `GET /api/sessions/archived` | create, fork, start and carried-answer are CP handlers (the session quota, auto-start), which then relay. The rest is relayed. Create takes `kind` exactly: an empty one is claude, an unregistered one (`Codex`, ` codex`, `kiro-cli`) is `400 bad_kind` listing the accepted kinds, from the CP and from the Agent alike | [04](04-agent.md) / [ADR 0101](../decisions/0101-session-delete-via-trash.md) |
| ↳ the optional fork body | `POST …/fork` with `{"at": <anchorId>, "include": bool}` **branches from a past message** ([ADR 0039](../decisions/0039-fork-at-message.md)). Omitting it copies the whole conversation, the backward-compatible behaviour. **Malformed JSON is `400 bad_request`; it never silently falls back to copying everything.** An unusable anchor is `400 fork_bad_anchor`; a kind or execution method without point forks is `400 fork_at_unsupported` | the CP passes the body through | [04](04-agent.md) |
| sharing and handoff | `/api/session-shares*`, `/api/shared-sessions*` (messages, marks, proposals), `/api/session-share-proposals*`, `/api/session-handoff-offers*`, `GET /api/sessions/{name}/handoff-recipients` (`?context=skip` leaves the push gate's verdict out), `GET /api/sessions/{name}/handoff-context` (the verdict alone, from the owner's Agent) | CP. The ACL lives in its database, and the CP reads the owner's agent itself (§5.2) | [ADR 0050](../decisions/0050-transcript-marks.md) / [ADR 0057](../decisions/0057-member-handoff.md) |
| repos (SCM) | `GET/POST /api/repos`; `POST /api/repos/svn`; the import jobs `GET /api/repo-jobs`, `DELETE /api/repo-jobs/{id}`; a working copy with no upstream, `POST /api/repos/init` (`{name}` → `201 {repo}`; just mkdir plus `git init`, so it is **synchronous** and skips the import job); `/api/repos/{name}/{status,branches,checkout,fetch,ff,parent-ff,changes,diff,log,graph,show,stage,unstage,discard,commit,identity,prompt-templates,skills,recreate,lock}`; `/api/repos/{name}/{svn-update,svn-cleanup,svn-auth,svn-log,svn-show,svn-changes,svn-diff}`; project MCP `/api/repos/{name}/mcp*`; `GET/PUT /api/git/identity` | relayed | [04](04-agent.md) / [ADR 0059](../decisions/0059-repo-import-jobs.md) |
| spaces | `GET /api/spaces` (`{root, spaces: [{folder, name, dir, createdAt}]}`, newest first; `root` is the absolute `~/spaces`), `POST /api/spaces` (`{name}` → `201 {space}`, an empty space), `PATCH /api/spaces/{folder}` (`{name}` → `200 {space}`: the display name only, the folder never changes; `400 bad_name` (also a body without `name`), `404 space_not_found` (also a symlink or a marker that is no regular file), `409 space_changed` (the space was replaced while the name was written); an empty name is allowed and shows the folder), `DELETE /api/spaces/{folder}` (moves the folder to the trash as the entry `<id>.space` and the stopped sessions in it with it: shell / ssm to the trash, AI sessions to the archive; `200 {deleted, archive}`; `404 space_not_found`, `409 space_sessions_running` (a running session in it; the body names them in `error.sessions`, by session name, when it can), `403 space_locked_sessions`, `409 delete_in_progress`, `500 space_sessions_trash_failed` / `space_trash_failed` / `space_trash_other_filesystem`, each refusing before anything is removed except that shell / ssm sessions trashed before a later step failed stay in the trash. Restoring the trash entry puts the folder back, `409 space_restore_exists` while something sits at its name and `409 space_restore_missing` when its folder left the trash). A session starts in one through `POST /api/sessions`' `space`: `{"folder": "<f>"}` for an existing space (`404 space_not_found`), `{"name": "…"}` for a new one; it is `400 bad_space` with `dir`, `worktree` or `remote_url`, or for an SSM session. A create another session raised may add `new_subdir` to `folder`: a new folder of that name inside the space its parent runs in, where the child works (`409 space_subdir_exists` / `space_subdir_not_own`; a later start without the folder is `409 space_subdir_gone`). The session list row carries `space` (the folder) for a session whose directory is a space, and `ssm` (`{target, region?, accountId?, profile?, document?}`, the non-secret part of `session.SSMMeta`) for an SSM session; the Terminal view groups by them (ADR 0142 decision 10). A list served from the stopped-workspace mirror carries neither. `POST /api/sessions/{name}/paste-image` for a session in a space also copies the file into `<space>/attachments/` under its own name and answers `spaceCopy` (the copy's path) next to `path`; a copy that fails is `500 space_copy_failed` and the upload is removed | relayed; `POST` is audited as `space.create`, `PATCH` as `space.rename` and `DELETE` as `space.delete` (target: the folder) | [ADR 0142](../decisions/0142-spaces-start-hub-terminal-view.md) |
| projects | `GET /api/projects` (`{projects: [{id, name, instructions, repos: [{folder, state}], revision, createdAt, updatedAt, pause?: {at, lifted, stopping, stopped}}]}`, in the order they were made; `state` is `ok`, `missing`, `replaced` or `unconfirmed`, and only `ok` can be launched from; one request asks git for at most 20 s, and what it could not find out is `unconfirmed`), `POST /api/projects/create` (`{name, instructions, repos: [{folder}]}` → `201 {id, revision}`), `POST /api/projects/update` (the same with `id` and `revision`, every part required because it replaces all of them, → `200 {id, revision}`; an entry the project has keeps its link unless it says `relink: true`), `POST /api/projects/delete` (`{id, revision}` → `200 {id, revision: 0}`; touches no session and no working copy), `POST /api/projects/launch` (the body of `POST /api/sessions` with `project_id` and `project_repo`, a listed folder, in place of `dir`; worktree options work, another place or origin is refused; the answer is that of a create. A first task gets the project's block in front of it, a slash command does not. With `project_files: true` nothing is sent yet: the session row carries `projectPrompt: {id, waiting}`), `POST /api/projects/deliver` (`{session, prompt, files?, again?, mayDuplicate?}` → `{session, state, mayDuplicate?, held?}`: sends that stored first prompt once with the uploaded paths; a repeat answers the state of the first, and one that may already have arrived is sent again only with `again: true`, and with `mayDuplicate: true` too unless it is known to have failed; a Managed input counts as such, as `unknown`, until the runtime is known to have it, since a stop can drop it and the runtime can refuse it; `held` says that it waits behind a running turn), `POST /api/projects/pause` and `POST /api/projects/lift` (`{id}` → `200 {id, revision, pause}`: a pause stops every session of the project and every child of one, resumably; `stopping` says that some may still run, and the stop goes on after the answer; `lifted` is empty while the project is paused; lifting starts nothing; `stopped` names what the pause stopped and stays after it), `POST /api/projects/resume` (`{session}` → `200 {ok, session}`, refusals as for `POST /api/sessions/{name}/start`; the one way to start a session of a paused project), `POST /api/projects/take-up` (`{session}` → `200 {ok, session}`: after the pause, lets go the messages and watches it still holds back for that session, and starts the session if it is stopped; `409 nothing_held` when nothing waits, `409 project_paused` while a pause is in force). While a project is paused every other start or launch of a session of it answers `409 project_paused`, and so does any input or answer to one that is not the member's own, and a message or a start from one to another session. After the pause, `POST /api/sessions/{name}/start` for a message (`peer_from`) answers `409 held_back` while older messages wait there to be taken up; the message then queues behind them. Launch: `409 project_repo_not_listed` / `project_repo_not_usable`, `400 project_kind_refused` (shell, SSM); `POST /api/sessions` answers `403 project_launch_only` to a `project_id`. Deliver: `404 project_prompt_not_found`, `409 project_prompt_sent` / `project_prompt_busy`, `400 project_prompt_bad_file`. `404 project_not_found`, `409 project_changed` (another revision is stored), `400 project_bad_name` / `project_bad_instructions` / `project_instructions_too_large` / `project_too_many_repos`, `409 too_many_projects`, `422 project_repo_bad_folder` / `_twice` / `_missing` / `_worktree` / `_no_answer` / `_no_id` (`error.folder` names the entry), `503 projects_busy` (the save did not get its turn within 25 s; nothing was stored), `500 projects_unavailable` (the store cannot be read; it is never taken for empty) | relayed; the writes carry the member-origin mark (§7.5.1), so a session cannot use them, and are audited as `project.create` / `.update` / `.delete` (target: the id in the Agent's answer); a launch goes through the start and quota checks of `POST /api/sessions` and is audited as `session.create`, a delivery as `session.project.deliver`, a pause and its end as `project.pause` / `.lift`, a resume as `session.start`, a take-up as `session.project.take_up` | [ADR 0158](../decisions/0158-projects.md) |
| branch naming | `GET /api/repos/{name}/branch-rule` (the effective rule; `?refresh=1` reads Bitbucket again), `POST /api/repos/{name}/branch-name` (`{item?, session?, kind?, slug?}` → `{name, name_empty, base, base_branch, kind, provisional, warnings, sources}`), `POST /api/repos/{name}/branch-name/check` (`{name}` → `{warnings}`; never refuses), `GET/PUT /api/branch-rules/user` (the user layer, a store of its own, not ui-prefs), `POST /api/branch-rules/preview` (`{template, items}` → `{names}`; the work-items settings' preview over the user, tenant and built-in layers only), `GET /api/repos/{name}/gitflow` (Initialize Git Flow's opening state: `{current, prefill, local, origin, native, committed}`), `POST /api/repos/{name}/gitflow/init` (`{expected, values}` → `{written, created, state}`; `created` lists the local branches made to track an origin-only production / development branch; 409 `gitflow_changed` when the keys differ from `expected`, 400 `branch_missing` / `invalid_value` with `field`, 500 `branch_failed` / `write_failed` with `created` and `written`, and `untracked` for a created branch left without its upstream). `branch-name` also answers `gitflow` (`suggest` offers the dialog), and `provisional` while an English slug for a non-ASCII title is still being made by the branch-name AI assist (asking again later may answer it; `sources.slug` is then `ai`). A field from the tenant layer reads `tenant: <match>` in `sources`, and `sources.tenant_fetched_at` is when the CP last confirmed that layer (it can be older after a CP outage: the Agent keeps its last copy). A work-item launch sends `work_item` on `POST /api/sessions` for the session meta, and `POST /api/sessions/{name}/suggest-branch` also answers `kind` and `slug` | relayed | [ADR 0103](../decisions/0103-branch-naming-rules.md) |
| fs | `GET /api/fs/{tree,search,file,download,changes,linemarks}`, `PUT /api/fs/file`, `POST /api/fs/{upload,mkdir,newfile,rename,resolve,suggest-edit}`, `DELETE /api/fs/delete` | relayed. The CP checks `PUT /api/fs/file`'s envelope and the running state first | [04](04-agent.md) / [ADR 0027](../decisions/0027-markdown-code-editor.md) |
| connections | `GET /api/connections`; per-host git `PUT/DELETE /api/connections/git/{host}`; the agent-CLI logins (`/api/connections/{claude,codex,opencode,agy,cursor,kiro,muse}/…`); the ops, chat-bridge, SVN, Jira and llama.cpp credentials; `GET /api/git-oauth` (which OAuth buttons this tenant can offer) | relayed. **Except:** the git-provider OAuth flows (GitHub's device flow, Bitbucket's code grant and callback) and Jira's OAuth start and callback are handled by the CP itself ([ADR 0052](../decisions/0052-tenant-git-oauth.md)). A login's start and poll legs answer `409 workspace_starting` until the workspace has settled, because their state lives only in the agent process | [08](08-integrations.md) |
| work items | `GET /api/work-items`, `POST /api/work-items/{refresh,search,detail,comment,merge}`, `/api/work-item-queries*`, `/api/work-item-sessions*` | CP. Saved queries and the ledger are its rows; fetching is the CP calling the agent (§5.2); detail and comment are relayed only on a person's press (comment: a JSON same-origin request, relayed under a member-origin mark, ADR 0113) | [ADR 0061](../decisions/0061-work-item-inbox.md) |
| Assistant facts | `GET /api/assistant/facts` | CP. What waits for the member among the CP's own rows: cached work items that are not done, schedules that failed, were skipped or await approval, and message queues that need a person (a wait that ends by itself is not told). Each fact has a `key` and a `version` of its occurrence, and each of the three `sources` names what could not be read (`unreadable`, `never_measured`, `stale`, `partial`). An older observation of an item never replaces a newer one: the item is then a `stale` gap. Reading writes nothing but the ledger of versions. Read from the database alone, so a stopped workspace is neither started nor asked. The Console reads it through the row below; the Agent's half is `GET /assistant/facts` ([04 §4.5](04-agent.md#the-facts-of-the-renewed-assistant)) | [ADR 0159](../decisions/0159-assistant-renewal.md) |
| Assistant's main conversation | `POST /api/assistant/main`, `POST /api/assistant/read`, `POST /api/assistant/screen`, `GET /api/assistant/messages/{id}`, `GET`·`POST /api/assistant/voice`, `POST /api/assistant/start`, `POST /api/assistant/answer`, `POST /api/assistant/hide` | `main`: the CP collects its facts and hands them to a running Agent, which answers the conversation and everything that waits ([04 §4.5](04-agent.md#the-main-conversation)). `workspace` tells what was read: `read`, `stopped` (the Agent was not asked, and nothing is started) or `failed` (the workspace or its state could not be read, or it gave no usable answer, such as from an older image). An answer that lost or changed a fact or a source handed down, or lacks one of the Agent's sources, is not usable. In the last two only the CP's facts are answered, without messages. A body `{"refresh": id}` is a press on "New summary": one id writes one summary. `{"refresh": "look"}` is a view that reads again by itself, for which none is written. `messages/{id}` is one message, to follow a summary a model is writing. `voice` is when the Assistant writes, what it may read, and the destination the member was shown; its `POST` (`seen`, `terms`, `off`, `extracts`, `limit`, `quiet`, `source`, each optional) is signed. `hide` is "Later", "Not needed" or "Show again" on one occurrence of a fact (`key`, `version`, `until`: `day`, `change` or empty): signed, answered with all that are hidden. `terms` is the version of the first message that was shown, without `seen` for one that named no destination. `read`, `messages`, `voice` and `hide` are relays that do not count as activity, and answer 409 unless the workspace is running, 404 when there is none. `start` is the member's press on a proposed session: signed, audited as `session.create`, refused with 409 `assistant_start_stale` when the launch or who else will see the session (the share rules of its repository or worktree) differs from what was shown, and it never starts a workspace. `answer` is the press on an option of a session's question: signed, audited as `session.answer` without its words, refused with 409 `assistant_answer_stale` when that asking no longer waits as shown, `assistant_answer_refused` when the session took no answer, `assistant_answer_given` when it was pressed here before, and `assistant_answer_stopped` unless the workspace is running | [ADR 0159](../decisions/0159-assistant-renewal.md) |
| Start of a stopped workspace for the daily summary | `GET`·`POST /api/assistant/wake` | `{available, held, wake, paused}`; the `POST` takes one of `wake` and `paused` and works while the workspace is stopped once `held`. The first permission needs a running workspace whose first message was shown. The scheduler starts the workspace at the booked hour and posts `{date, version}` to the Agent (`POST /assistant/summary-run`) | [ADR 0159](../decisions/0159-assistant-renewal.md) |
| skills | `GET /api/skills/catalog`, `GET /api/skills/file` (`?path=`; with `?repo=&subdir=` the catalog and file are a working copy's own skills and `path` is relative to it) | Agent relay (`relays_settings.go`), read-only. Without `repo` it lists the personal skill roots of each agent kind; a file must sit inside a listed root, both as written and after symlinks (so credentials stay unreachable) | #2792 |
| chat / assistants | `/api/chat/conversations*` (streaming is SSE; deletion lock `POST …/{id}/lock`), `POST /api/chat/ask`, `/api/assistants*` | relayed | [04](04-agent.md) |
| image generation | `GET /api/imagegen/{status,jobs,props,history,knowledge}`, `POST /api/imagegen/{jobs,queue,groups/{id}}`, `DELETE /api/imagegen/jobs/{id}`, `POST/PUT /api/imagegen/knowledge`; the studios `/api/imagegen/studios*` (`bind`, `press`, `rewind`, `draft-log`, `persona`; a studio `PUT` carries `If-Match`) | relayed, all plain REST: enqueueing answers at once and the pane polls. The agent's blocking `POST /imagegen/generate` is the MCP tool's door and has no CP route | [ADR 0081](../decisions/0081-image-generation-pane.md) / [ADR 0100](../decisions/0100-image-generation-studio.md) |
| engines (member) | `GET /api/engines/status` | CP; the REST fallback of the `engines` event stream | [ADR 0084](../decisions/0084-engine-indicator-and-tenant-gate.md) |
| AWS login | `GET /api/aws-login`, `POST /api/aws-login/{id}/{start,cancel}`, `GET /api/aws-login/{id}/attempts/{attempt}`, `GET /api/aws-login/profiles`, `POST /api/aws-login/profiles/{name}/start` and its attempt poll | relayed. Start and the attempt polls answer `409 workspace_starting` like the connection logins | [ADR 0102](../decisions/0102-aws-login-through-the-console.md) |
| env / settings | `POST /api/env/ui-prefs/edit` (`{changes:[{path,was?,now?}]}` → the whole preferences, or 409 `prefs_conflict` and nothing written; the Agent answers `PUT /api/env/ui-prefs`, the save of the whole object, with 410 `reload_required`; it is still relayed because the Console uses it for an Agent that has no edit yet), `/api/env/{toolchains,ui-prefs,databases,jdk-install,node-install,tool-versions}`, `GET/PUT /api/env/ws-settings`, `POST /api/env/ws-settings/preview/reissue`, `/api/{claude,codex}/settings`, `GET /api/{claude,codex,copilot,muse}/usage` (agy's is `GET /api/connections/agy/usage`), `/api/agents/rtk`, `GET /api/agents/rtk/gain`, `GET /api/agents/{kind}/models`, `GET /api/agents/kinds`, `/api/user-notes*`, `GET /api/ai-assist/resolution` | `ws-settings` is the CP's (editable while stopped, applied at start); the rest is relayed | [04](04-agent.md) |
| memo | `GET/POST/PATCH/DELETE /api/memos*`, `/api/memo-categories*`, `POST /api/memos/flush`, `POST /api/memos/paste-image`, `GET /api/memos/images/{file}`, `GET/POST /api/memos/images/gc`, `POST /api/memos/images/hold` | CP; flush and the image attachments reach the agent | [03](03-control-plane.md) |
| notifications | `GET /api/notifications`, `POST /api/notifications/{seen,usage-observations}` | CP; it drains the agent's outbox (§5.2) | [03](03-control-plane.md) |
| schedules | `GET /api/schedules`, `GET …/{id}/runs`, `PATCH/DELETE …/{id}`, `POST …/{id}/{pause,resume,run-now}`. **The Console lists and edits only; creation goes through the MCP tool** | CP (database and scheduler) | [ADR 0021](../decisions/0021-scheduled-execution.md) |
| cleanup and the trash | `GET /api/sessions/{usage,cleanup}`; the trash `GET /api/cleanup/archives`, `POST …/archives/{id}/restore`, `DELETE …/archives/{id}`, `DELETE /api/cleanup/archives?older_than_days=N`; `GET /api/cleanup/usage`, `DELETE /api/cleanup/cache/{feature}`, `/api/cleanup/{tool-caches,leftovers}*`; the home breakdown `GET /api/cleanup/home`, `POST /api/cleanup/home/measure`; dropping regenerable build output from a dormant worktree `GET /api/cleanup/worktree-output`, `POST /api/cleanup/worktree-output?worktree=NAME&dry_run=1&dormant_days=N` (audited, not reversible; rules in `workspace/agent/internal/wtoutput`, #3202). Everything inside a dropped directory goes, including files you put there yourself (an ignored `.env` copy, notes): only the four names are touched, but the whole directory is removed. Audited only when something was removed | relayed | [ADR 0101](../decisions/0101-session-delete-via-trash.md) |
| fleet graph | `GET /api/fleet-graph` | relayed | [ADR 0096](../decisions/0096-fleet-session-graph.md) |
| agent memory | `GET /api/agents/memory/{roots,snapshots,diff,tree,export}`, `POST …/{snapshots,restore,import,import/apply}`, `PUT …/settings` | relayed | [ADR 0022](../decisions/0022-agent-memory-management.md) |
| MCP registry | `GET/POST /api/mcp-servers`, `PUT/DELETE …/{id}`, `POST …/{test,tenant-refresh}`, `POST …/{id}/enabled`, `PUT …/{id}/secrets` | relayed (the agent composes the effective registry). The tenant's distributed set is the admin API's `/api/admin/mcp-servers*` | [ADR 0031](../decisions/0031-mcp-registry.md) |
| usage and cost | `GET /api/usage/series`, `GET /api/usage/me/hourly`, `GET /api/cost/{profile,me}`; the member's own MCP tool calls `GET /api/usage/mcp-calls` (counts per date and definition, newest first) and `GET /api/usage/mcp-calls/{date}?limit=&before=` (that date by tool, caller and outcome, and its log rows in the reverse of the order the log holds them, the last written first; `next` is the `before` of the older page) | the series and the MCP tool calls are relayed (the MCP view only to the workspace's owner, never stored or shown to an admin); the hourly occupancy and the cloud cost are CP | [ADR 0029](../decisions/0029-usage-accounting.md) / [ADR 0066](../decisions/0066-uptime-heatmap.md) / [ADR 0048](../decisions/0048-member-cloud-cost.md) / [ADR 0149](../decisions/0149-mcp-call-metering.md) |
| pat | `GET/POST /api/pat`, `DELETE /api/pat/{id}` | CP | [07 §7.6](07-security.md) |
| ssm | `GET/POST/PUT/DELETE /api/ssm/{profiles,hosts}*`, `POST /api/ssm/instances`, `GET /api/sessions/{name}/ssm-login` | profiles and hosts are CP; the instance lookup resolves the profile on the CP and then relays; the login status is relayed | [08](08-integrations.md) |
| egress (member) | `GET /api/egress/check`, `POST /api/egress/propose` | CP. A proposal only creates a *proposed* allowlist entry; approval is the super_admin's | [07 §7.8](07-security.md) |
| TTS | `POST /api/tts/{synthesize,wake}`, `GET /api/tts/{status,speakers,dict}` | CP (it calls the voice engine) | [ADR 0070](../decisions/0070-tts-ondemand-engine.md) |
| internal git | `/api/internal-git/repos*` (management and read-only browsing), `/git/{slug}/{repo...}` (smart HTTP), `/git/{slug}/{repo}/info/lfs/*` | CP, **not through the agent** | [91](91-internal-git.md) |
| admin | tenants (members, limits, login rules, network, slot class, sign-in providers, git OAuth apps, branch naming rules: `GET/PUT /api/admin/tenants/{slug}/branch-rules`, the whole list `{rules}`, tenant_admin; a missing or null `rules`, trailing data or an unknown field is 400 `invalid_rule` and changes nothing, so only an explicit `[]` removes every rule; 400 `invalid_rule` names the rule; member defaults: `GET/PUT /api/admin/tenants/{slug}/member-defaults`, `{agent, launch, repos, ops}` (a group left out of the PUT keeps its stored value; clear with `{}` / `[]`; in a member PATCH a null `launch`/`ops` is left alone and `{}` clears) (launch defaults, team repositories offered first in Start, non-secret ops settings), tenant_admin; an unknown field, an agent outside the list or an ops value that could carry a secret is 400 `invalid_defaults`; members read them as `defaults`, and the CP's merge with their own `launch`/`ops` keys as `effective`, on `GET /api/me/ui-state`, [ADR 0114](../decisions/0114-member-ui-state-in-the-cp.md) decision 8), memberships and workspaces (clean home, destroy, and a member's home backups: `GET/DELETE /api/admin/tenants/{slug}/members/{key}/home-backups`), user limits and roles, host, EC2 pool, workspace sizing, usage and cloud cost, sessions, audit, egress, MCP distribution, branding, TTS, engines (`/api/admin/engines*`) | CP, role-gated (§5.4) | [03](03-control-plane.md) |
| MCP | `/mcp` (Streamable HTTP JSON-RPC, bearer PAT, outside the session gate). Registered only with `AF_MCP_ENABLED=true` | CP | [03 §3.5](03-control-plane.md) / [ADR 0006](../decisions/0006-mcp-unified.md) |
| preview | `/preview/{port}/{rest...}` (`/preview/{port}` answers 301 to add the slash); host mode `{slug}-{port}.<AF_PREVIEW_DOMAIN>` with `/preview-auth` and `/preview-open`; `GET /api/preview/shared` | CP → agent `/proxy/{port}/…` | §5.3 / [ADR 0062](../decisions/0062-preview-subdomain.md) |
| browser | `POST /api/browser/pages`, `GET/DELETE /api/browser/pages/{id}`, `GET /api/browser/attach-targets`, `/api/browser/attachments*`, `GET /ws/browser`, `GET /ws/browser-attachments`; `GET /open/browser-attachment/{id}` serves the Console shell | CP → agent | §5.3 / [ADR 0018](../decisions/0018-container-browser-pane.md) / [ADR 0038](../decisions/0038-chromium-attach-view.md) |
| dev-idp | `/dev-idp/{.well-known/openid-configuration,jwks,authorize,token,userinfo}`, Console origin only, on by default (a super admin can turn it off under Settings › Deployment, `AF_DEV_IDP=0` locks it off); every route is 404 while off; after that a workspace that has not opted in gets 400 at `authorize` and 401 at `token`/`userinfo`, while discovery and `jwks` are public; `authorize` is inside the session gate, `token` takes the client secret and `userinfo` a bearer token | CP (no Agent) | [ADR 0116](../decisions/0116-dev-oidc-idp.md) |
| terminal | `GET /ws/terminal?session=&tenant=` | CP → agent `/ws/pty` | §5.3 |
| the rest | `GET /api/drawio/stencils*` (a CP-side cache; [ADR 0046](../decisions/0046-drawio-viewer.md)); `GET /api/update/status`, `POST /api/update/apply` (native only; [ADR 0025](../decisions/0025-native-auto-update.md)); login and OAuth (`/login`, `/login/{slug}`, `/oauth2/{login,callback,logout,link}`); `GET /healthz` and `GET /readyz` ([09 §9.9](09-deploy.md)); `/manifest.webmanifest` and `/brand/*`; `/agent-fleet*` (a 302 to the same path at the root, for old bookmarks); `/` (the Console) | CP | [07](07-security.md) |

- **`GET /api/events`** is one SSE connection per tab. It replaces the Console's permanent
  polls. Every 4 s it frames only the streams whose JSON changed:
  `data: {"stream": <name>, "data": <the matching REST body>}`, except `provided_routes`, whose data is only `{"rev": <opaque digest>}` for the subscriber's own tenant, sent to that tenant's admins alone (and `provided_routes_admin`, a digest over every tenant and the deployment source, sent to super_admins alone): a changed digest tells the Console to read the REST view again ([ADR 0129](../decisions/0129-provided-model-routes.md) D3). The streams are `workspace`,
  `stats`, `sessions`, `notifications`, `workitems`, `engines`, `provided_routes` and `provided_routes_admin`, and a comment ping goes
  out after 20 s of silence. A CP without the route answers 404, and the Console falls back
  to polling the REST equivalents. The stream never counts as activity for idle-stop.
- **Long operations answer at once and are polled.** Workspace start returns and the
  Console watches its state. Clone and svn checkout are import jobs (`202 {job}`, polled on
  `GET /api/repo-jobs`). Image generation enqueues, and the pane polls the queue. There is
  no general job queue.
- **Auto-start.** When `AF_AUTOSTART` is on (the default), session create, fork, start,
  carried-answer and `POST /api/ssm/instances` start a stopped workspace first. Nothing else
  wakes one: not a terminal attach, not `attention`, not the event stream.
- **Held routes.** A model can take longer to answer than the ingress idle timeout (60 s), so
  `POST /api/chat/conversations/{id}/{compact,plan/refresh}`, `POST /api/chat/ask` and
  `POST /api/fs/suggest-edit` answer a request carrying `Accept: text/event-stream` with 200,
  a `: keepalive` comment every 20 s, and one final frame
  `data: {"status": <the status>, "body": <the JSON body>}`. Without that header they answer
  plain JSON (the MCP `ask_assistant` tool relies on this). The CP relays them
  through its flushing stream proxy (`httpx.HeldOpen` on the agent side). The agent reads the request
  body (at most 2 MiB, else a 413 final frame) before the stream starts, because its HTTP/1 server
  drops an unread body once the headers are written.
- `GET /api/workspace/stats` answers `{running: true, mem_used, mem_max?, cpu_pct?,
  oom_kill_total?, oom_recent?}` while the workspace runs. On `docker` the CP reads the
  container's cgroup from the host. Elsewhere it asks the agent's `GET /workspace/stats`.
  `oom_recent` is derived on the CP from a rise in the kill counter, on both paths. A
  stopped workspace answers `{running: false}`. Only on `docker` can the CP inspect the
  stopped container, so only there does it add `oom_killed` and `exit_code`
  ([ADR 0014](../decisions/0014-agent-exit-recording.md)). Per-session exit reasons
  (`exitReason`, `exitCode`, `exitSignal`) ride on each element of `GET /api/sessions`.
- `GET /api/sessions` is served from the agent while the workspace runs, and from the CP's
  mirror of the last list while it is stopped, so stopped sessions stay visible and
  resumable.

## 5.2 The internal surface

- **Reachability.** The agent listens on `AGENT_ADDR` (`:7700` by default). On `docker` that
  port is published on the host's loopback only, `native` binds loopback, and the AWS
  targets restrict it with security groups ([07 §7.2](07-security.md)). Processes inside the
  workspace call it on loopback too: the af MCP server and the hooks use the same
  `AGENT_TOKEN`.
- Every request carries a per-container bearer token that the CP injects at start. The
  agent checks it on everything except `/healthz`, **in constant time**, and answers
  `401 unauthorized` otherwise ([07 §7.5](07-security.md)).
- **Path convention: the CP strips `/api` and forwards the rest unchanged**
  (`/api/sessions/x/halt` → `<agent>/sessions/x/halt`). **The CP's route table is an explicit
  allowlist**: an agent route with no row in the CP's relay table (`control-plane/relays_*.go`, or
  a wrapper registered in `routes.go`) cannot be reached
  from the Console. `TestConsoleAPIPathsHaveCPRoutes` (`control-plane/console_routes_test.go`)
  fails when an `api/...` path written in `console/src` has no CP route that could serve it;
  a `${…}` segment matches a route parameter, or any literal segment where there is none.
  The relay rejects `.`, `..` and empty interior path segments with 400. It does not follow
  the agent's redirects. It adds `X-AF-Relay: cp`, a hint for the agent's log that the agent
  never decides anything on.
- The agent-specific surfaces are `/ws/pty`, `/ws/browser`, `/ws/browser-attachments`,
  `/browser/*` and `/proxy/{port}/{rest...}`.

The session API separates **semantic** operations from **terminal** ones. Turn, respond and
settings are driver-independent: the agent sends them to a managed driver's structured API,
or as keystrokes to a TUI. `/input` takes a prompt on either driver, but raw `keys` and `seq`
only on a TUI, and a text step (`t`) of `seq` that holds a line break is refused (`400 bad_seq`):
a TUI can read it as Enter. `/output` needs a kind that has a transcript, and the PTY socket exists only
for a session that has a pane. `/driver` moves one conversation between execution methods by
stopping and resuming it. It refuses a kind that lacks the target method
(`400 driver_unsupported`) and a session mid-turn (`409 busy_switch`). codex goes from managed
to Terminal only once stopped (`409 codex_stop_first`), and a Terminal launch of a codex thread
the shared app-server still has loaded, by `/driver` or `/start`, is refused with
`409 codex_releasing`.

**Calls the CP makes itself.** No Console route leads to these:

- `GET /sessions` — the list the CP mirrors into its database.
- `GET /workspace/{stats,machine}`.
- `GET /notifications` and `POST /notifications/ack` — the notification outbox, drained by
  the CP.
- `POST /work-items/fetch` — the timer-driven fetch of the saved queries the CP owns.
- `GET /sessions/catalog`, `GET /share-operations/{key}`,
  `GET /sessions/{name}/handoff-context` and `POST /sessions/{name}/handoff-push` — sharing
  and handoff. `GET /sessions/catalog?since=<cursor>` answers only the rows changed after the
  cursor plus the deleted names (`delta: true`), and returns a new `cursor`
  (`<epoch>.<revision>`; the epoch is random per Agent process, so a restart never matches an
  old cursor). An empty or unknown cursor, and an Agent from before this, give the whole
  catalog; without `since` the body is unchanged. The CP re-reads the whole catalog at least
  every 10 minutes and whenever the working-copy inventory it stores columns from changes.
- `POST /engine/usage` and `POST /engine/catalog-changed` — the engine gateway's token count,
  and the model catalogue's change notice.
- `POST /assistant-turns` — scheduled assistant runs.

The af MCP server inside the workspace has doors of its own that the CP does not route
(`POST /imagegen/generate`, `GET /sessions-idempotency/{key}`, `POST /chat/report`, …).

**Calls from the workspace into the CP.** All of them sit outside the session gate and
authenticate themselves. Where a token is per membership, it is signed for one membership,
and the CP resolves that membership on each call.

| Path | Credential | Purpose |
|---|---|---|
| `/internal/memos*`, `/internal/memo-categories*` | `AF_MEMO_TOKEN` | the operator's memo tools |
| `/internal/schedules*` | `AF_SCHEDULE_TOKEN` | the operator's schedule tools, including create |
| `GET /internal/mcp-servers` | `AF_MCP_TOKEN` | the poll for the tenant's distributed MCP servers |
| `GET /internal/docs` | `AF_DOCS_TOKEN` | the user guide as a tar.gz ([04 §4.9](04-agent.md)) |
| `GET /internal/aws-profiles` | `AF_AWS_PROFILES_TOKEN` | the member's profiles, written into `~/.aws/config` |
| `GET /internal/branch-rules` | `AF_BRANCH_RULES_TOKEN` | the tenant's branch naming rules, polled every five minutes and kept when the CP is unreachable ([ADR 0103](../decisions/0103-branch-naming-rules.md) decision 10) |
| `GET /internal/session-limit` | `AF_SESSION_LIMIT_TOKEN` | the member's concurrent-session limit (0 for none), pulled every minute and kept when the CP is unreachable; the Agent judges with it the starts sessions make ([ADR 0073](../decisions/0073-session-spawned-sessions.md)) |
| `GET /internal/assistant-facts` | `AF_ASSISTANT_TOKEN` | what waits for the member in the CP, the answer of `GET /api/assistant/facts`; the Agent asks when it writes the morning summary without an open view ([ADR 0159](../decisions/0159-assistant-renewal.md) decision 5) |
| `POST /internal/assistant-switches` | `AF_ASSISTANT_TOKEN` | the pause switch, the permission to start, the hour, the version and the time zone of the booking, for the member whose Agent asks; the Agent reports the time zone it uses, which is all it can change ([ADR 0159](../decisions/0159-assistant-renewal.md) decisions 5 and 12) |
| `POST /internal/watch-reads` | `AF_WATCH_TOKEN` | the Agent's GitHub watch source sends a changed view of a watched pull request (state, checks, mergeability, head, age of the read); the CP writes it into that member's cached rail rows of the PR with a panel live read's rules, and adds no row (#5503, [ADR 0061](../decisions/0061-work-item-inbox.md) decision 24) |
| `PUT /internal/watch-subjects`, `/internal/watch-hooks*` | `AF_WATCH_TOKEN` | the Agent replaces the set of subjects it wants poked about (at most 200, expires after an hour unless renewed) and creates, lists and deletes tenant webhook hooks; create returns the hook URL and its derived secret once ([ADR 0133](../decisions/0133-external-watch-engine.md) §4) |
| `POST /webhooks/github`, `POST /webhooks/hooks/{id}` | the provider's HMAC-SHA-256 signature (`X-Hub-Signature-256`, Bitbucket `X-Hub-Signature`), session-exempt | **public** webhook ingress for the watch engine. The signature is checked over the raw body, in constant time, before anything is parsed; the body is capped at 1 MiB. A delivery is reduced to pull request subjects (and, for a completed `workflow_run`, workflow run keys such as `github:o/r/actions/runs/<id>` and `github:o/r/actions/workflows/<file>[/branch/<b>]`) and never forwarded: a running workspace that registered the subject gets `POST /watch/poke` with `(source, subject)` only and polls with the member's own token. `/webhooks/github` uses the deployment App's secret (`AF_GITHUB_WEBHOOK_SECRET`) and ignores private repositories. A hook's secret is derived from the signing root and the hook id (nothing stored), and its pokes reach only the hook's tenant. Stopped workspaces are never woken |
| `PUT /internal/watch-teams`, `PUT`/`DELETE /internal/watch-teams/{id}/subscription` | `AF_WATCH_TOKEN` | the Teams channels a member watches ([ADR 0155](../decisions/0155-teams-mention-sessions.md) decision 2): the Agent replaces the set (at most 20, expires after 15 minutes unless renewed). For a channel without a live subscription one member becomes the maker and gets the address and the secret; it extends its lease (at most 70 minutes ahead) before it asks Microsoft, records the subscription, or gives up once Microsoft has none of its. `409` without a public https address or a Teams app |
| `POST /webhooks/teams/{id}` | the secret in each entry's `clientState`, derived from the signing root, the id and the maker's generation; session-exempt | **public** ingress for Microsoft Graph. It returns the `validationToken` as plain text, for a known id only. A notification raises the channel's stored count before it is answered, and running workspaces that watch the channel get `POST /teams/channel-news` with message ids and the count, never text. Stopped workspaces are never woken |
| `POST /internal/git-oauth/{bitbucket,jira}/refresh` | `AF_GIT_OAUTH_TOKEN` | the refresh grant runs on the CP, so the tenant's client secret stays there ([ADR 0052](../decisions/0052-tenant-git-oauth.md)) |
| `POST /internal/engine/token`, `GET /internal/engine/catalog` | `AF_ENGINE_ISSUE_TOKEN` | a session-scoped engine token, and the engine catalogue the launch menu reads |
| `/engine/{key}/v1/{path...}`, `GET /engine/{key}/props` | the session-scoped engine token (`AF_ENGINE_TOKEN` in the session) | **the engine gateway**, the only way a workspace reaches a self-hosted engine. Registered only on a deployment with engines. A streaming request gets 200 at once and a comment line every 10 s while the engine starts. A non-streaming one is held below the ingress idle timeout, then gets `503 engine_waking` with `Retry-After` ([ADR 0071](../decisions/0071-self-hosted-inference-engines.md)) |
| `/mcp` | a PAT | the MCP endpoint (§5.1) |
| `/git/{slug}/{repo...}` | a git token, basic auth | the internal git provider ([91](91-internal-git.md)) |

The egress proxy, not a workspace, posts to `POST /internal/egress` and reads
`GET /internal/egress/policy` with the deployment-wide `AF_EGRESS_TOKEN`
([07 §7.8](07-security.md)). An event body may carry `id`, `at` (unix milliseconds),
`source` and `dest`; an event with an `id` is stored once however often it is resent, and
one with an `id` but no valid `source` or `at` is skipped. `GET /api/admin/egress/events?minutes=&limit=`
(`super_admin`) returns those raw events, each with `attribution` and the address rows it matched
([03](03-control-plane.md)).

## 5.3 The five relay paths

| Path | In → out | Character |
|---|---|---|
| **REST** | `/api/*` → the agent's same path | Only mutating calls count as activity; GET polling never keeps a workspace warm. Mutating calls are audited on a 2xx (§5.5). The relay itself does not check the state: a workspace that is not running answers `502` ("workspace agent unreachable"). A write while the workspace is stopping is `409 workspace_stopping`. A delete of a session or repository that a schedule still uses is `409 schedule_in_use` |
| **SSE** | the chat stream and the held routes → the agent | Flushed per chunk |
| **WS** | `/ws/terminal` → the agent's `/ws/pty` | Checks the state first (**it never auto-starts**): `409 workspace_starting` or `409 workspace_stopped`. Then it relays both ways: binary is PTY output, text is input, paste and resize (frames below). A close frame from either side is passed through. Only keystroke and paste frames count as presence for idle-stop; pings, resizes and an open socket do not |
| **browser** | the page and attachment API and their sockets → the agent's | After the membership and running checks it adds only the bearer. **It does not interpret the bodies or the text frames**, and binary JPEG frames are relayed latest-only. Only a *visible* viewer keeps the workspace warm |
| **preview** | `/preview/{port}/…` or `{slug}-{port}.<AF_PREVIEW_DOMAIN>` → the agent's `/proxy/{port}/…` → `127.0.0.1:{port}` in the container | One reverse proxy for both URL shapes, so WebSocket and streaming responses pass through. It sets `X-Forwarded-{Host,Proto}`, and `X-Forwarded-Prefix` on the path route, where the app must honour the prefix. The agent strips `Authorization`, and the CP's own login cookies never reach the app. On the path route a new tab cannot carry a header, so the tenant comes from `?tenant=`, then from a per-port cookie. The host route has a handshake and cookie of its own (`/preview-auth`), outside the Console's session gate. Vite's HMR through it is not yet confirmed (#968; [ADR 0062](../decisions/0062-preview-subdomain.md)) |

**The control-mode terminal attach.** The Console adds `tty=control` to `/ws/terminal`. The agent then
attaches through tmux's control mode (`workspace/agent/internal/tmuxx/control.go`) instead of running
`tmux attach` in a PTY: an ordinary attach repaints the screen, and lines that scroll by between two
repaints never reach the browser, so the browser cannot keep a scrollback of its own. An agent that
does not know the parameter ignores it and sends no `control` frame, and the Console keeps the
ordinary attach.

| Direction | Text frame | Meaning |
|---|---|---|
| agent → Console | `{"type":"control"}` | First frame. tmux answers the program's terminal queries, so xterm.js must not |
| agent → Console | `{"type":"size","cols","rows"}` | The pane's real size, sent before the output laid out for it. The Console changes its grid only with this frame; another client may decide the size |
| agent → Console | `{"type":"pane","n"}` | Follows the first screen of another pane. The Console puts the number in `input` and `paste` frames as `pane`; the agent drops one made for an earlier pane |
| Console → agent | `{"type":"resize","cols","rows"}` | The size that fits. The first one starts the output; without one the agent starts after 2 seconds |
| Console → agent | `{"type":"input","b64"}` | Input that is not text: mouse reports in the old encoding |
| Console → agent | `{"type":"paste","data"}` | Pasted text. tmux adds the bracketed-paste markers when the program asked for them |
| Console → agent | `{"type":"ack","n"}` | Bytes the Console has parsed. At 1 MiB unacknowledged the agent holds the output back for up to 3 seconds, then drops it until the Console catches up, so a sleeping browser never stalls the program |
| Console → agent | `{"type":"colors","fg","bg"}` | The theme colours, for the program's OSC 10 / 11 queries |

Every first screen starts with CAN and RIS (`\x18\x1bc`), then the history, the screen, the cursor and
the modes. The agent sends a new one whenever output was dropped for a client that
fell behind, and when another client changes the session's active pane. When the session ends, tmux drops
what it has not sent yet, so the agent completes the output from the recorded terminal history.
That end (512 KiB at most) does not wait for acknowledgements.

## 5.4 Cross-cutting rules

- **Choosing a tenant**: the `X-AF-Tenant` header, falling back to `?tenant=` for WebSockets,
  preview and new tabs. One membership resolves automatically. Several with none specified
  is `409 tenant_selection_required`. One you do not belong to is `403 forbidden_tenant`.
  A tenant whose network rule refuses the caller's address answers `403 ip_not_allowed`.
- **Naming the user of a write**: the Console sends `X-AF-User` on every request that is not a
  GET, HEAD or OPTIONS: the email `/api/whoami` gave the page, percent-encoded. When the login
  is another user's by then (tabs share one cookie, and another tab signed in), the Control Plane
  answers `403 signed_in_as_other` and stores nothing. The header only narrows: no identity is
  ever taken from it. **A write without the header is accepted** as the signed-in user, as before:
  scripts, a Console loaded before an upgrade, and a page whose user is not known (before
  whoami answers, `AUTH=dev`) send none. Requests that cannot carry a header (WebSockets) are not checked.
- **Inviting** (`POST /api/admin/memberships`): the invite never writes the email of an
  existing identity (emails come from the person's own login). A new identity takes the address;
  an existing one with an empty address that belongs to another tenant answers
  `409 identity_in_other_tenant` when an email is sent. Re-activating a removed membership
  restores `member`; only a super_admin passing `role: tenant_admin` re-grants that role.
- **Error shape**: `{"error": {"code": <string>, "message": <string>}}` from both the CP and
  the agent. The **code is the contract**: the Console localises it as `err.<code>`
  (`console/src/lib/i18n/locales/*/errors.ts`), so renaming one is a wire change on both
  sides. Many are declared in each module's `errcodes.go`. The usual statuses: 401
  `unauthenticated`; 403 (membership, network, role); 409 (tenant selection, workspace
  state, a busy session); 429 (`quota_sessions` and the other quotas, unlimited by default;
  a few rate limits); 502 when the relay cannot reach the agent; 503 `engine_waking` or
  `engine_off` from the engine gateway.
- **Authorisation**: your own workspace, repositories and sessions only. Admin APIs are
  role-gated. A super_admin sees the whole deployment. A tenant_admin sees only their own
  tenant, checked inside the handler for per-tenant routes. The engine list and ingest
  routes also admit a tenant_admin whose tenant the operator allowed to ingest.
- **Caching**: an ordinary `200` JSON `GET` gets a weak `ETag`, and an unchanged body answers
  `304` (`etagJSON`). A response marked `no-store`, a body over 4 MiB, a handler that flushes
  mid-response, SSE and file downloads pass through untouched. The Console's unhashed entry
  points (`index.html` and the like) are served `no-store`, so a deployment is live at the
  next load. The content-hashed files under `/assets/` are cached for a year as immutable.

## 5.5 Where audit is written

The REST relay records **mutating** operations on a 2xx: the `audit` of the route's row in the relay table
(`control-plane/relays_*.go`), read by `auditActionTarget`. The target
comes from the URL path or query. The one exception is `PUT /api/fs/file`: the CP has already
checked its JSON body, and uses the body's `path`. File contents are never stored in the audit
log:

- filesystem writes (`fs.*`);
- repository clone, svn checkout and delete, and import-job cancel (`repo.*`);
- git commit, discard, checkout, fetch, ff and parent-ff (`git.*`);
- memory snapshot, import and restore (`memory.*`);
- AWS login start and cancel (`aws.login.*`);
- session create, fork and delete (`session.*`; `POST …/stop` is recorded as the delete it is).

It also records two special cases:

- `GET /api/agents/memory/export` — the one audited read, since it carries personal memory
  out of the environment;
- a `PUT /api/fs/file` that failed with `write_state_unknown`.

On top of that, the admin API, the MCP write tools and system actions such as the reaper
record from inside their own handlers. The schema is [06](06-data.md); the operational view
is [07 §7.7](07-security.md).
