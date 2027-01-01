// Session domain types. A "session" is one tmux slot the Agent runs (a coding
// agent or a plain shell / an SSM login). `kind` is the discriminator the whole
// Console keys per-agent behavior on — presentation, availability, launch params,
// and capabilities all derive from it via the agent registry (src/agents/registry).
//
// NOTE: this session `kind` is a DIFFERENT axis from a *pane's* kind (which VIEW
// renders — terminal/file/scm/doc/diff, see layout/types PaneContent). Keep distinct.

// The session kinds and their display order are rows of agents/kindTable.ts, the one place a new
// kind is declared; SessionKind stays a literal union there. Re-exported so the many importers of
// this module keep one import site.
export { SESSION_KINDS } from "../agents/kindTable.ts";
export type { SessionKind } from "../agents/kindTable.ts";
import type { SessionKind } from "../agents/kindTable.ts";

// Live run state, reported by per-agent hooks/plugins. "" (empty) = idle. claude
// emits question/plan/permission; codex/opencode emit working/idle; agy emits
// question/permission only (conversation-DB probe — no working/idle hooks);
// shell/ssm emit nothing (their liveness is shown from `alive`).
export type SessionState = "" | "working" | "idle" | "question" | "plan" | "permission";

/** Where a session runs, decided once by the Agent when it was created (session.Place). `id` is the
 *  folder under ~/repos (repo, worktree) or ~/spaces (space), absent for home and other; `parent`
 *  is a worktree's main working copy under ~/repos. */
export interface SessionPlace {
  kind: "repo" | "worktree" | "space" | "home" | "other";
  id?: string;
  parent?: string;
}

/** Which machine an SSM session logs in to, and how. A title is no key (it can be renamed). */
export interface SessionSSMTarget {
  /** EC2 instance id (i-...). */
  target: string;
  /** Instance region; absent = the profile's default. */
  region?: string;
  /** SSO account id of the profile; absent for a profile that carries none. */
  accountId?: string;
  profile?: string;
  /** Run-as SSM document; absent = the default shell. */
  document?: string;
}

// A session as returned by GET /api/sessions and used across the left pane, the
// terminal header, and the chat mirror. Optional fields may be absent per kind.
export interface Session {
  /** The member inbox item this session was launched from and its sender (ADR 0111), from
   *  the Control Plane's own record of the create; never what the workspace reported. */
  inboxOrigin?: { sender: string; item: string };
  name: string; // auto-allocated unique slug ("s" + 6 base32 chars, e.g. "sukbq4s") — the session's immutable identity
  kind: SessionKind;
  // Control route (docs/log/27): "managed" = shared runtime + structured RPC (AF is the only
  // writer, no tmux pane). absent/"tui" = the classic TUI inside tmux. Whether a pane exists
  // is decided by this axis, not by kind — always branch through isManagedSession().
  driver?: "tui" | "managed" | string;
  title?: string; // user-supplied display title (optional, any kind); "" = auto
  // Who last set `title`: "user" = renamed here in the Console (the rename dialog, or accepting
  // a suggestion), "parent" = the session that spawned this one renamed it with
  // rename_child_session, absent = the title the create carried (ADR 0073 決定 4). The rename
  // dialog does not send it — the Agent reads a body without it as the user, so the Console
  // only ever writes this side of the pair (docs/log/89 §89.11).
  titleSetBy?: "user" | "parent" | string;
  // Which session reviewed each plan FILE this planner wrote (the Agent's Meta.PlanReviewers),
  // newest last. Only the reviewer's NAME is stored; the "Review again" shortcut labels it from
  // the live list (features/mirror/reviewAgain.ts).
  planReviewers?: { path: string; reviewer: string; auto?: PlanAutoState }[];
  color?: string; // terminal background hue (hex); SSM sessions carry their host color
  label?: string; // claude --name (with an "[AF] " tag); absent for shell
  repo?: string | null; // working-copy folder the (agent) session runs in
  /** The space folder (~/spaces/<folder>, ADR 0142) the session runs in. Decided by the Agent
   *  from the directory's root, so a space never passes for the repository that shares its folder
   *  name. A live Agent states it on every row it judged: "" means the directory is outside every
   *  space NOW (a link re-pointed since create), which is not the same as absent, where the Agent
   *  did not judge the row (an older Agent, the stopped mirror, a directory that no longer
   *  resolves, a pane with no meta) and the stored `place` is all there is. */
  space?: string;
  /** True when the Agent judged `space` on the root the session's process entered at launch (a
   *  live row without a subdir). `space` is then where the process is, "" included, and wins over
   *  the place stored at create; absent from an older Agent and on every other row. */
  spaceFromRoot?: boolean;
  /** Where the session runs, as the Agent stored it at create; absent for a session created
   *  before the Agent stored it, which only the folder-name fallbacks can place. A space and a
   *  repository that share a folder name differ here. */
  place?: SessionPlace;
  /** The non-secret target of an SSM session (the Agent's session.SSMTarget); absent for every
   *  other kind, and for a list the Control Plane served from its stopped-workspace mirror. The
   *  Terminal view groups SSM sessions by machine from it (ADR 0142 decision 10). */
  ssm?: SessionSSMTarget;
  // Active-pane facts reported for live shell and SSM sessions.
  termTitle?: string;
  currentCommand?: string;
  currentPath?: string;
  lastUsedAt?: string; // RFC3339: tmux session activity
  lastOutputAt?: string; // RFC3339: tmux window activity
  workingCopyId?: string;
  path?: string; // absolute working dir
  dir?: string; // working dir shown in the row tooltip
  // Folder BENEATH dir the agent actually runs in, slash-relative ("" / absent = dir
  // itself). Sessions stay grouped by `dir` (the working copy) — this is only the
  // extra "where inside it" detail.
  subdir?: string;
  // The explicit model route selection (ADR 0128), absent for a session with none: the route id and
  // a stable reference to the connection it runs on.
  route?: { route: string; connection?: string };
  // What the session was launched on (ADR 0138 D11): the route its create resolved to and a
  // non-secret binding of the credential. Absent for a session created before the record existed.
  launchRoute?: { route?: string; binding?: string };
  // claude.ai Remote Control URL, set only while RC is bridged (agents/claude: RemoteSessionURL).
  // NOT the working copy's clone URL — the repository a session runs in is identified through
  // its working copy (repos: remote + remotePath).
  remoteUrl?: string;
  state?: SessionState | string; // live hook/plugin state ("" = idle)
  alive?: boolean; // tmux session is running
  resumable?: boolean; // a stopped session whose dir still exists (false = archive only)
  backgroundBusy?: boolean; // idle by hook but a run_in_background task is still running
  backgroundBusyReason?: string;
  // A Terminal session that can still "fork from here" (opencode 2 on af's shared serve). Absent =
  // the Terminal route cannot; a managed session is judged by the kind alone (canBranchInSession).
  forkAtTerminal?: boolean;
  // RFC3339: the Agent's newest sign that a working row is still moving (state file, state
  // source, pane repaint, live tool process). Read by the Control Plane's reaper, not drawn.
  progressAt?: string;
  stateSince?: string; // RFC3339, approximate: when a working row's current state began (admin forecast)
  backgroundSince?: string; // RFC3339: when the current background-busy period began (admin forecast)
  backgroundAgeSec?: number; // the same as an age on the Workspace's clock; what the reaper reads (#2338)
  progressAgeSec?: number; // the same instant as an age on the Workspace's clock; what the reaper reads
  // The reserved auto-resume instant (RFC3339), which can survive a stop.
  rateLimitResumeAt?: string;
  // Confirmed usage limit on a stopped row, independent of its lifecycle state.
  stoppedLimit?: "limited" | "spend_limit";
  // When the agent's CURRENT login was written (RFC3339, claude only; empty when there is
  // nothing to judge on — an environment token, no credentials file). Never read as "the
  // login is fine now": it only means anything against a TURN'S timestamp. A turn that died
  // on the login and is OLDER than this has been re-authenticated since, which is what lets
  // the mirror's error block stop offering a fix the user already applied (docs/log/47 §4-11).
  authOkAt?: string;
  createdAt?: string; // ISO timestamp
  // RFC3339: when the Agent first saw the session stopped. Present only on a stopped row, and
  // absent for one stopped before the Agent stamped it (an older Agent): that is "unknown", never
  // "recent". The Active view lists a stopped session for 24 hours after it (ADR 0145 decision 8).
  stoppedAt?: string;
  // The session this one CAME FROM (ADR 0073) — the parent that spawned it with
  // create_session, the session a fork branched off, or the one whose handoff proposal
  // was launched into this session. Empty when nobody raised it.
  //
  // This is the ONLY reliable link between related working copies: a worktree's folder
  // ("<base>@wip-<slug>") and branch ("temp/<slug>") carry a random slug that has nothing
  // to do with any session name, and the branch is renamed afterwards while the folder
  // stays put. Read it through `dir` (see lib/project.ts), never through the names.
  //
  // NOT a "is this unattended" predicate — `origin` is a separate axis and a handoff
  // proposal keeps origin=user while carrying this (ADR 0073 決定 1 の 2026-09-10 補遺).
  originSession?: string;
  // Who raised this session (ADR 0073): "user" | "operator" | "schedule" | "handoff" |
  // "session" | "unknown". "session" is a child another session spawned with create_session —
  // the only reliable "child" test, since a fork or a launched handoff carries originSession too.
  origin?: string;
  // The schedule that started this session (origin "schedule" only); absent for any other session
  // and for one started before the field existed. The Schedules view groups by it.
  scheduleId?: string;
  // The message-queue category whose delivery started this session (origin "queue" only); absent
  // for any other session and for one started before the field existed. The Auto-run view groups
  // a run by it once its delivery has left the history window.
  queueCategoryId?: string;
  /** The project the member started it from (ADR 0158). */
  projectId?: string;
  /** Its first prompt while that has not arrived. `waiting`: never sent, its files were to follow. */
  projectPrompt?: {
    id: string;
    waiting?: boolean;
    /** Its arrival makes the session the project's coordinator, in place of this one ("" for none). */
    replaces?: string;
    /** An earlier delivery may have arrived, whatever the last one's state says. */
    mayHaveArrived?: boolean;
  };
  /** It is the project's current coordinator. */
  coordinator?: boolean;
  /** A coordinator started it into its project: it looks after a repository and may start workers. */
  repositorySession?: boolean;
  /** For a project's worker: the repository session it runs under, by title. */
  workerOf?: string;
  /** A repository session whose project lets it merge now. */
  mayMerge?: boolean;
  /** The projects whose last pause, now over, still holds back messages or watches of it. */
  /** claude's last change of conversation: "pending" while the Agent still tries to save it, "lost"
   *  when it was lost and the session shows the conversation from before it. */
  conversationUnsaved?: "pending" | "lost";
  heldByPause?: string[];
  /** On an archived row: it, or a session above it, belongs to a project. */
  underProject?: boolean;
  // The image studio this session is bound to (ADR 0100 decision 2); such a session opens in
  // the studio pane, not the mirror. Absent for an ordinary session.
  studio?: string;
  // How far the create's initial prompt got (ADR 0100 decision 2). The studio pane offers a
  // resend on failed / unknown, and never while it is pending.
  initialPromptState?: "pending" | "delivered" | "failed" | "unknown";
  // Why a failed initial prompt failed, when known: "auth_expired" = the Claude login has expired,
  // "copilot_sign_in" = Copilot could not sign in or load its models, "prompt_left_in_box" =
  // the CLI did not take it and it may still be in the terminal's input box.
  initialPromptReason?: string;
  // Narrows the reason: "model_load_failed" under "prompt_left_in_box" = Copilot's model load
  // failed after the hold. The reason alone is always a complete answer.
  initialPromptDetail?: string;
  // A move to another agent kind (ADR 0115 decision 11): `moving` names the target while the
  // move runs or waits for retry / cancel, `movedTo` once the target exists. Either closes the
  // session's input; only "resume here anyway" (POST …/move/reopen) clears movedTo.
  moving?: string;
  movedTo?: string;
  // The Agent's retire mark is set: nothing starts this session on its own (a schedule's start
  // is refused with `session_retired`) until a person starts it.
  retired?: boolean;
  queueReplaces?: string[];
  queueSuccessor?: string;
  model?: string; // claude model
  context?: SessionContextUsage; // context-window usage (the Agent's session.ContextUsage); absent for agy/shell/ssm
  branch?: string; // git branch the working copy was on when the session started
  currentBranch?: string; // working copy's branch now, set only when it differs from `branch`
  branchDrift?: boolean; // true = the working tree was switched off `branch` under the session
  worktree?: boolean; // session runs in a linked git worktree (offers branch rename)
  // Why a STOPPED session's agent process ended, when it ended abnormally: "oom"
  // (memory-killed), "killed" (SIGKILL, non-OOM) or "crashed" (fault / non-zero exit).
  // Absent for live sessions, clean quits, and deliberate stops. exitCode is the raw
  // pane wait status (137 = OOM SIGKILL); exitSignal the derived signal number.
  exitReason?: "oom" | "killed" | "crashed" | string;
  exitCode?: number;
  exitSignal?: number;
  // Which kind of interaction was still awaiting an answer when the session was stopped
  // (docs/log/75). Only set on stopped rows, where it turns the list badge into "stopped,
  // question pending". While the session is alive, `state` says the same thing.
  carried?: "question" | "plan" | "permission" | string;
  // The LAST successor's first prompt this session proposed (propose_session_handoff) has not
  // been launched; it clears on launch, on discard, or when a newer proposal is launched in its
  // place. Set on live AND stopped rows: the proposal is a card in the mirror and raises no
  // notification, so without this the row of a session that handed its next step on is the row
  // of one with nothing left to do.
  handoffPending?: boolean;
  // The Agent marked the session idle because the input of its last turn never reached the CLI
  // (agy / copilot / cursor / opencode Terminal, after a 30-45 s window). Not a turn end: the prompt may
  // still sit unsent in the composer. Cleared by the Agent on a resend or the next turn.
  inputNotDelivered?: boolean;
  // The opening line of the agent's newest utterance — one line, already whitespace-collapsed
  // and capped at 120 runes by the Agent (ADR 0078 decision 12). Absent until the session has
  // said something, and for agy, shell and ssm. Display only, on the overview card:
  // it is a fragment of an answer with no turn boundary and no timestamp, so nothing may
  // decide anything from it.
  lastSay?: string;
  // When the newest COMPLETED answer was recorded (RFC 3339) and the model that wrote it, read
  // off the CLI's own store by the Agent for the kinds that have a reader (muse; agy later).
  // They belong to the answer lastSay shows, survive a new prompt, a restart and a failed later
  // turn, and are absent when the store gives no trustworthy value. Display only.
  lastAnswerAt?: string;
  // When the newest turn ended (RFC 3339), empty while one runs.
  lastTurnEndAt?: string;
  lastAnswerModel?: string;
  // The model the session is set to run (launch choice or a later switch): the card's labelled
  // fallback until an answer records its own model. A switch alone never relabels an answer.
  selectedModel?: string;
  // Each recent REPLY's newly-consumed tokens (uncached input + newly-cached + output),
  // oldest first, capped at the newest two dozen by the Agent — the trend the overview card
  // draws beside its context gauge (ADR 0078 decision 13). One point per reply, folded the
  // same way the mirror's groupTurns folds one, so a session's card and its chat show the
  // same shape. Absent for agy, shell and ssm, and until a reply with usage is known.
  // Display only.
  tokenSpends?: number[];
  // The GitHub pull request whose head is the branch this session works on, newest first,
  // with its state and the CI rollup of its head commit (#1062). Absent for other providers,
  // without a GitHub connection, on the repository's default branch, and until the Agent's
  // background refresh has answered. Refreshed every couple of minutes while open.
  pr?: SessionPR;
  // TCP ports this session's own processes listen on, reachable on 127.0.0.1 — each one a
  // link into the browser pane (#1062). Live sessions only; another session's server never
  // appears here.
  ports?: number[];
  // Work items and PRs this session is linked to (#3134), the launch item first as "started".
  // Keys have the work-item inbox's shape: "owner/repo#45" on GitHub and Bitbucket, "PROJ-12"
  // on Jira. Read from the meta, so a stopped row has them too.
  links?: SessionWorkLink[];
  // Deletion lock (docs/log/45): while true, the Agent answers 403 to anything that deletes
  // (delete = forget the metadata, purge, the 7-day auto-prune of stopped sessions, and
  // removal as a side effect of deleting the working copy). Stop and archive are reversible
  // and still go through. The row's lock badge and the disabled delete items read this.
  locked?: boolean;
  // Keep-awake pin (docs/log/75): exempt from the idle auto-stop until this instant.
  // Past or empty = no pin is held.
  keepAwakeUntil?: string;
  // Stop-after-turn arm (docs/log/85): the session stops itself at the end of the turn it is
  // running, and this is when it was armed. Empty = not armed. Usually set from inside the
  // conversation (the af_stop_after_turn MCP tool), which is why the row shows it: otherwise
  // the only trace is a sentence in a transcript nobody is watching.
  stopAfterTurnAt?: string;
  // The session's spend budget in USD and when its estimated spend first reached it (#1054).
  // Set while crossed: the row reads "paused: budget" once the session has stopped.
  spendCapUsd?: number;
  spendCapHitAt?: string;
  // How many images this session has generated, and the folder they are in — browse-root
  // relative, the form the file API takes (ADR 0080 decision 8). Both absent when there are
  // none, and that absence IS the condition: the session menu offers "Generated images (N)"
  // only when there is something to open, so nothing here needs a capability check or a
  // version comparison. An older Agent sends neither, and the entry stays away.
  //
  // The path comes off the wire rather than being derived here: the folder is named by a
  // uuidV5 over the Agent's own inputs, and a copy of that rule on this side would drift
  // silently the day the Agent's changes.
  generatedImages?: number;
  generatedImagesPath?: string;
}

// A session's current context fill — the wire shape of the Agent's
// session.ContextUsage (internal/session/session.go). Field names deliberately match
// the ContextBar props so the terminal/chat heads can spread it straight in.
export interface SessionContextUsage {
  read: number; // cache_read_input_tokens (cache reuse)
  create: number; // cache_creation_input_tokens (new cache)
  fresh: number; // input_tokens (uncached)
  model?: string;
  // The window the Agent measured the fill against, when it knows it exactly (codex's
  // model_context_window, opencode's declared provider limit). Absent = it guessed from
  // the model name, which is also what ContextBar falls back to. Declared here because a
  // head that picks fields by hand instead of spreading the whole object drops it
  // otherwise, and then a 32k self-hosted engine renders against 200k.
  window?: number;
  windowSource?: "recorded" | "estimated";
  // Where the fill tops out below the model's window (claude's auto-compact point): what an
  // estimated window drops back to once a newer, smaller fill is read (agentWindow).
  compactAt?: number;
  // The window the model runs with when it is smaller than the name suggests (claude's
  // CLAUDE_CODE_DISABLE_1M_CONTEXT): the step after compactAt.
  modelWindow?: number;
}

// isManagedSession: a managed (paneless) session has no tmux pane — the chat
// mirror is its primary UI, no terminal view exists, and its inputs go through
// the semantic /turn and /respond ops instead of TUI key driving (docs/log/27 §10).
export const isManagedSession = (s?: { driver?: string } | null): boolean =>
  s?.driver === "managed";

// Provider connection status for one agent, from GET /api/connections.
export interface ProviderConn {
  connected?: boolean;
  // Grafana / lcpp (docs/log/107): the connection's own URL, non-secret and safe to echo.
  url?: string;
  envs?: string[]; // opencode: configured provider API-key env names (auth.go)
  // agy: host capability (docs/log/32 Track B — the RDRAND guard). false = this host
  // cannot run agy ("no_rdrand" / "not_installed"); absent = supported.
  supported?: boolean;
  reason?: string;
  // agy: true when it only runs here with the CPU's RDRAND masked out of OpenSSL's
  // detection, i.e. its randomness comes from the kernel rather than the FIPS build's
  // hardware source (docs/decisions/0008). The card says so.
  rdrand_masked?: boolean;
  // Chat integrations (discord / slack): the display form of the notification master switch
  // (the inverse of notifyOff). OFF only when false is explicit — unset (an older
  // connection) counts as ON.
  notify?: boolean;
  // claude (docs/log/47 §4-8): the OAuth credential's expiry. `claude auth status` never
  // reports an expiry, so the Agent reads refreshTokenExpiresAt out of the credential itself
  // and puts it here. expired = both the refresh and the access token are past (no turn can
  // start any more); days_left = an advance warning, present only within 3 days of expiry.
  // Their absence means there is nothing to judge from (API-key operation, not connected, a
  // changed format) — it does NOT mean expired.
  expires_at?: string;
  expired?: boolean;
  days_left?: number;
  // muse (ADR 0095 decision 9): which credential is stored, and what it costs.
  //
  // 🔴 `metered` is NOT derivable in the Console from anything else the card can see: muse's
  // device-code account login writes an `api_key` of its own alongside the access token, so a
  // surface that inferred "pay-as-you-go" from a key's presence would say it about every
  // subscription member. The Agent derives it from muse's `mechanism` field and this is the
  // answer — an account login rides the subscription, a pasted key bills per use.
  //
  // `env_key` is the contradiction case: META_API_KEY in the Workspace environment overrides
  // the stored sign-in, so `connected` can be true, `metered` false, and the member still
  // billed per use. AF reports it rather than acting on it (see auth.go's envKeySet).
  mechanism?: "oauth" | "api_key" | string;
  metered?: boolean;
  env_key?: boolean;
  // lcpp (docs/log/105 §106.2): the user's own display setting (ui-prefs lcppEnabled). No
  // sign-in exists for this kind (ADR 0093 決定 10), so this used to be the only field its
  // connection status carried. Missing/absent counts as ON, same as the server's opt-out
  // default.
  enabled?: boolean;
  // lcpp (docs/log/107): whether a member's own LAN llama-server connection is configured.
  // `connected`/`url` above double as this card's fields — `url` is never the API key, which
  // GET /connections never returns at all (see connections.go's lcppStatus doc comment).
  // `reachable` (docs/log/107 follow-up) is the last OBSERVED outcome of an actual dial — the
  // Agent never dials on this route itself. ABSENT means "never observed yet" and must be
  // drawn differently from `false` ("observed, and it did not answer") — collapsing the two
  // would read as unreachable for every member the moment their workspace starts.
  reachable?: boolean;
  // lcpp (ADR 0138 D5b): the endpoint's non-secret binding, the connection a default route on
  // member-llamacpp is saved with. Absent with no endpoint, or one the policy does not allow.
  binding?: string;
  // lcpp (docs/log/107, 2026-09-21 addendum): the model id from the last successful
  // /v1/models read against the member's own connection, and how many that read returned.
  // Exists because a member can swap the LAN box under the SAME saved URL — a live run
  // measured that a single-model llama-server does not read the request's own `model` field
  // at all, so without this a member who kept the OLD name selected would silently be served
  // by whatever is actually loaded now. `model` absent = no model observed yet (same
  // absence-not-a-lie rule as `reachable`); `model_count` absent = the last read found exactly
  // one (a router, docs/log/106 §axis 2, can answer with several).
  model?: string;
  model_count?: number;
  // opencode: the selected billing route (docs/log/54). "free" is a tier that launches with
  // no authentication at all, so the launch gate reads this and allows opencode even when
  // not connected. "off" is the opposite: an explicit disable that closes the launch gate
  // even when a key or OAuth exists (connected becomes false).
  usage?: "off" | "own" | "free" | "go" | "zen";
  // opencode: an opencode account connection, which coexists with API keys (envs) (docs/log/54).
  oauth?: boolean; // connected through the Console account
  oauth_label?: string; // organisation name of the connection (the label opencode returns)
  oauth_known?: boolean; // false = unverified because the serve daemon is not up (not necessarily disconnected)
  oauth_disabled?: boolean; // managed opencode is disabled, so no sign-in route can be offered
  // opencode: a link to the usage page (opencode.ai/workspace/{id}/go). There is no API for
  // the numbers, so this holds only the ID, the URL, and whatever quota information could be
  // observed when a limit was hit.
  workspace_id?: string;
  workspace_id_source?: "manual" | "learned";
  workspace_url?: string;
  last_limit?: { name?: string; reset_at?: string };
  // opencode: true on "own" while the approved custom endpoint is one of what makes it usable
  // (the approval is the Agent's judgement). Absent from an Agent that predates it.
  custom_servable?: boolean;
  // opencode: connected says the serve may start; launch_ready says whether the serve that is live
  // now offers a model on the launch menu of `usage`'s route. Absent = not known (no serve live,
  // or its listing not read yet): go by connected alone. launch_ready_pending = a serve is live and
  // its listing is being read, so asking again shortly gets the answer.
  launch_ready?: boolean;
  launch_ready_pending?: boolean;
  // launch_ready_busy = the Agent's serve supervisor is busy (a start, or a health check), so the
  // answer is not known yet either; asking again shortly gets it.
  launch_ready_busy?: boolean;
  // opencode: settings changed since the running serve daemon started (opencode PendingRestart).
  // Absent = what is stored is what serve is using.
  restart_required?: { reasons?: string[]; since?: string };
  // Account identity, where the Agent can read one (claude / codex / agy / cursor / kiro / muse).
  // `method` is codex's / agy's auth method ("apikey" for a pasted key); `name` is muse's full name.
  email?: string;
  username?: string; // git connections: the account's login name
  plan?: string;
  method?: string;
  name?: string;
}

// The full connections bag. Known agents are named; git providers (github /
// bitbucket) and any future entries ride the index signature.
export interface ConnectionsStatus {
  claude?: ProviderConn;
  codex?: ProviderConn;
  // cursor (docs/log/40): its own login flow. connected = ~/.config/cursor/auth.json exists;
  // supported=false = an older image without the CLI baked in.
  cursor?: ProviderConn;
  grok?: ProviderConn;
  opencode?: ProviderConn;
  agy?: ProviderConn;
  // copilot rides on the GitHub integration (docs/log/36): connected = a gh token exists;
  // supported=false = an older image without the CLI baked in.
  copilot?: ProviderConn;
  // kiro (docs/log/43): device-flow login. connected = credentials exist (whoami exit 0);
  // supported=false = the CLI is not installed (before on-demand install; ~855MB goes to the
  // per-user home).
  kiro?: ProviderConn;
  // muse (ADR 0095): device-code sign-in. connected = ~/.config/muse/auth.json carries a Meta
  // credential (a plain file read — muse has no whoami and no auth method on its wire);
  // supported=false = the proprietary CLI is not installed (before the on-demand install).
  // `mechanism` / `metered` / `env_key` are muse's own — see the fields on ProviderConn.
  muse?: ProviderConn;
  [provider: string]: ProviderConn | undefined;
}

// A registered SSM host bookmark, from GET /api/ssm/hosts.
export interface SsmHost {
  id: string;
  alias: string;
  profileId: string;
  region: string;
  instanceId: string;
  documentName: string;
}

/** The pull request a session row links to (#1062). */
export type SessionWorkLinkRole = "started" | "created" | "working" | "reviewing" | "watching";

export interface SessionWorkLink {
  provider: string;
  key: string;
  role: SessionWorkLinkRole;
  title?: string;
  url?: string;
  at?: string;
  /** What the launch knew the item to be (#5062); absent when not known, which is not "an issue". */
  kind?: "pull_request" | "issue";
  /** Last state seen for a pull request link (#3166); absent when never seen or not a PR. */
  state?: "open" | "draft" | "merged" | "closed";
  /** A PR link's merge conditions as last observed (#5052, ADR 0143 decision 4); absent when never observed, which is not ready. */
  facts?: SessionWorkLinkFacts;
}

export interface SessionWorkLinkFacts {
  /** CI rollup of the head commit; absent when nothing ran — which is not green. */
  checks?: "success" | "failure" | "pending";
  /** Every pending check is a workflow held for a maintainer's approval; only ever with `checks` "pending". */
  awaitingApproval?: boolean;
  changesRequested?: boolean;
  conflict?: boolean;
  /** The Agent's own ready-to-merge verdict; never rebuild it from the other facts. */
  ready?: boolean;
  /** When the facts were read (RFC3339). */
  observedAt: string;
}

export interface SessionPR {
  number: number;
  state: "open" | "merged" | "closed";
  draft?: boolean;
  url: string;
  /** Set for a connected forge's PR only: its URL is on a host the member connected, which the
   *  host alone does not tell. Absent for github.com and bitbucket.org. */
  provider?: string;
  /** CI rollup of the head commit; absent when nothing ran — which is not green. */
  checks?: "success" | "failure" | "pending";
  /** Every pending check is a workflow held for a maintainer's approval, as the detail panel's read
   *  said: nothing runs, so the chip must not word the wait as running. Absent otherwise. */
  awaitingApproval?: boolean;
  /** A reviewer asked for changes (#3129). */
  changesRequested?: boolean;
  /** The PR no longer merges cleanly into its base (#3129). */
  conflict?: boolean;
}

/** The automatic re-review loop of one plan-review link (the Agent's session.PlanAuto, relayed by
 *  the Control Plane). `stop` says why a loop that was switched on has ended; "" while it runs. */
export interface PlanAutoState {
  enabled: boolean;
  max: number;
  round: number;
  stop?: string;
}
