package main

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/afdb"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistmain"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistsrc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudruns"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpuprof"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memconsol"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memorelay"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memotidy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memreview"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionsearch"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/settingsbackup"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/skillcurator"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/skillsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sshx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/svnx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/teamsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagesvc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/workitems"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/wtoutput"
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/agy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/copilot"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/cursor"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/grok"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/kiro"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/muse"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/pi"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/awsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/browserx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/imagegen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitlabels"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mempressure"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usageall"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watchhook"
)

// buildMux returns a mux with every Agent route registered (docs/log/23 P0-2). Keeping it
// out of main() is what lets a test drive the real route table through httptest. Wrapping
// it in httpx.RequireToken / httpx.LogRequests is the caller's job (main / the test).
func buildMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	// The Workspace's own measured resources (docs/log/63 §63.9). Where the CP cannot read
	// the host's cgroup (ECS in general), this is the only source of memory / CPU / disk.
	mux.HandleFunc("GET /workspace/stats", handleWorkspaceStats)
	// What the workspace RUNS ON (arch / vCPU / memory / EC2 instance type). Its own route
	// rather than a part of the stats above: this does not change while the container lives.
	mux.HandleFunc("GET /workspace/machine", handleWorkspaceMachine)
	// The mem-pressure series' one-minute windows after a cursor, for the CP's per-member usage
	// history (ADR 0139 decision 3). CP-only, like the two above.
	mux.HandleFunc("GET /workspace/usage-windows", mempressure.HandleWindows)
	// Tenant definitions' MCP tool-call totals per date, for the CP's collection (ADR 0149
	// decision 4). CP-only, like the three above.
	mux.HandleFunc("GET /workspace/mcp-calls", mcpreg.HandleMeterReport)
	// The CP's stored totals a report came in below: the counter's store went back (ADR 0149
	// decision 5). CP-only, like the pull above.
	mux.HandleFunc("PUT /workspace/mcp-calls/collected", mcpreg.HandleMeterCollected)
	mux.HandleFunc("GET /sessions", sessionx.HandleListSessions)
	mux.HandleFunc("GET /sessions/catalog", sessionx.HandleSessionCatalog)
	// Fleet session graph (ADR 0096 decision 7): lanes = sessions, x = time. CP allowlist
	// entry is control-plane/routes.go's registerSessionRoutes.
	mux.HandleFunc("GET /fleet-graph", fleetgraph.HandleFleetGraph)
	mux.HandleFunc("GET /notifications", handleNotifications)
	mux.HandleFunc("POST /notifications/ack", handleNotificationsAck)
	// Work items (docs/log/80): the CP posts the saved queries it owns and gets non-secret
	// rows back. Called by the CP itself (like /notifications), never by the Console,
	// so it needs no entry in the CP's agent-proxy allowlist.
	mux.HandleFunc("POST /work-items/fetch", workitems.HandleWorkItemsFetch)
	// The only write-back (docs/log/80 §80.10). It arrives via the CP only once a human has
	// read the draft and pressed the button. There is no MCP tool, so an agent cannot reach it.
	mux.Handle("POST /work-items/comment", memberorigin.Require(workitems.WorkItemCommentMaxRequest, http.HandlerFunc(workitems.HandleWorkItemsComment)))
	// One pull request, read live because a member opened its panel (docs/log/80 §80.24).
	// Relayed by the CP like the comment above, and like it, only ever on a human's action —
	// the timer-driven job is /work-items/fetch. A pull request read here also pokes the watches
	// on it (#5501).
	mux.HandleFunc("POST /work-items/detail", workitems.WorkItemsDetailHandler(sessionx.ApplyPullRequestRead))
	// The second write-back (ADR 0061, 2026-10-25 note on #2632): merge a GitHub pull request.
	// AGENT_TOKEN is in every session's shell, so "no MCP tool" does not keep an agent out: the
	// route takes only a request the CP marked as the workspace's own member's confirm press
	// (ADR 0113), and refuses AGENT_TOKEN alone.
	mux.Handle("POST /work-items/merge", memberorigin.Require(workitems.WorkItemMergeMaxRequest, http.HandlerFunc(workitems.HandleWorkItemsMerge)))
	// The Jira project keys the member can browse, for the mirror's ticket links (docs/log/80 §80.25).
	mux.HandleFunc("POST /work-items/jira-projects", workitems.HandleWorkItemsJiraProjects)
	// The fleet's own inference engines (ADR 0071 decision 9): the CP is the only party
	// that sees an engine's response, so it counts the tokens and posts the row here, where
	// every other feature's consumption already lives. CP-called like the two above, so it
	// needs no entry in the CP's agent-proxy allowlist either.
	mux.HandleFunc("POST /engine/usage", handleEngineUsage)
	// The same reverse direction, for the model catalogue (ADR 0072 decision 7): the CP tells
	// this workspace an administrator changed what the engines offer, so the launch menu and
	// generate_image do not wait out the catalogue's 10-minute TTL.
	mux.HandleFunc("POST /engine/catalog-changed", handleEngineCatalogChanged)
	mux.HandleFunc("POST /sessions", sessionx.HandleCreateSession)
	// create_session from the CP's /mcp, with its origin (#3027). Absent from the CP's
	// agent-proxy allowlist for the same reason as /mcp-input: the Console only reaches /sessions.
	mux.HandleFunc("POST /sessions-mcp", sessionx.HandleMCPCreateSession)
	// Idempotency reconcile (session_idempotency.go): resolve a create whose POST
	// response was lost to a client timeout, so the caller need not retry into a dup.
	// Top-level path (not under /sessions/{name}/…) to avoid a mux wildcard collision.
	mux.HandleFunc("GET /sessions-idempotency/{key}", sessionx.HandleIdempotencyLookup)
	mux.HandleFunc("POST /sessions-idempotency/{key}/abandon", sessionx.HandleIdempotencyAbandon)
	mux.HandleFunc("POST /sessions-idempotency/{key}/reserve", sessionx.HandleIdempotencyReserve)
	mux.HandleFunc("GET /share-operations/{key}", handleShareOperationLookup)
	mux.HandleFunc("POST /sessions/{name}/fork", sessionx.HandleForkSession)
	// Move to another agent kind (ADR 0115): the move, its dialog's preview, and the pending
	// move's retry / cancel, plus "resume here anyway" on a moved source. control-plane/routes.go
	// needs the same paths registered (the CP proxies by allowlist).
	mux.HandleFunc("POST /sessions/{name}/move", sessionx.HandleSessionMove)
	mux.HandleFunc("GET /sessions/{name}/move/preview", sessionx.HandleSessionMovePreview)
	mux.HandleFunc("POST /sessions/{name}/move/retry", sessionx.HandleSessionMoveRetry)
	mux.HandleFunc("POST /sessions/{name}/move/cancel", sessionx.HandleSessionMoveCancel)
	mux.HandleFunc("POST /sessions/{name}/move/reopen", sessionx.HandleSessionMoveReopen)
	mux.HandleFunc("POST /sessions/{name}/move/deliver", sessionx.HandleSessionMoveDeliver)
	mux.HandleFunc("GET /sessions/{name}/route-switch", sessionx.HandleSessionRouteSwitchPreview)
	mux.HandleFunc("POST /sessions/{name}/route-switch", sessionx.HandleSessionRouteSwitch)
	mux.HandleFunc("POST /sessions/{name}/stop", sessionx.HandleStopSession)
	mux.HandleFunc("POST /sessions/{name}/halt", sessionx.HandleHaltSession)
	// Asked by the Control Plane's scheduler alone, so it is absent from the Control Plane's
	// agent-proxy allowlist.
	mux.HandleFunc("GET /sessions/{name}/scheduled-run", sessionx.HandleScheduledRun)
	// Retire (ADR 0137 §6): end what would start the session again and everything it started, then
	// stop them all. Called by the Control Plane, which needs the same path registered; there is
	// no MCP tool, so a session cannot retire another.
	mux.HandleFunc("POST /sessions/{name}/retire", sessionx.HandleSessionRetire)
	mux.HandleFunc("POST /sessions/{name}/recreate", sessionx.HandleRecreateSession)
	mux.HandleFunc("GET /sessions/archived", sessionx.HandleListArchived)
	mux.HandleFunc("GET /sessions/usage", sessionx.HandleSessionsUsage)
	// Past-session search (ADR 0110). Top-level rather than under /sessions/ so no session name
	// can collide with it.
	mux.HandleFunc("GET /session-search", sessionsearch.HandleSearch)
	mux.HandleFunc("GET /session-search/turns", sessionsearch.HandleWindow)
	// Per-feature usage time series (docs/log/46 P3 / ADR0029), aggregated server-side.
	// control-plane/routes.go needs the same path registered: the CP is an explicit allowlist.
	mux.HandleFunc("GET /usage/series", usagesvc.HandleSeries)
	// The member's own MCP tool-call counts and detail log, every definition (ADR 0149 decision 3).
	// The CP relays them verbatim to the owner only (relays_sessions.go), never to an admin.
	// no-store: the CP passes the Agent's headers on, and one /api URL answers each member and
	// tenant with their own counts.
	mux.Handle("GET /usage/mcp-calls", noStoreHandler(http.HandlerFunc(mcpreg.HandleMeterView)))
	mux.Handle("GET /usage/mcp-calls/{date}", noStoreHandler(http.HandlerFunc(mcpreg.HandleMeterViewDate)))
	// The masked account names of the subscription limit history (ADR 0148 decision 2). They name
	// accounts, so only the CP's own route may ask, after its owner, membership and board checks.
	// no-store is set outside the signature check so a refused call is not cacheable either.
	mux.Handle("GET /usage/account-labels", noStoreHandler(memberorigin.Require(1<<10, http.HandlerFunc(limitlabels.Handle))))
	mux.HandleFunc("GET /sessions/cleanup", sessionx.HandleSessionsCleanup)
	mux.HandleFunc("DELETE /sessions/{name}", handleDeleteSession)
	// Cleanup archive (docs/log/32): the gz safety net for destructive tidy-up.
	mux.HandleFunc("GET /cleanup/archives", handleListCleanupArchives)
	mux.HandleFunc("POST /cleanup/archives/{id}/restore", handleRestoreCleanupArchive)
	mux.HandleFunc("DELETE /cleanup/archives/{id}", handlePurgeCleanupArchive)
	mux.HandleFunc("DELETE /cleanup/archives", handlePurgeOldCleanupArchives) // "older ones" (ADR 0101 decision 6)
	mux.HandleFunc("GET /cleanup/usage", handleCleanupUsage)
	mux.HandleFunc("DELETE /cleanup/cache/{feature}", handleDeleteCacheOrphans)
	// Package-manager caches in home (go-build, npm, uv, pip): measure and empty on request (docs/log/116).
	mux.HandleFunc("GET /cleanup/tool-caches", handleToolCacheUsage)
	mux.HandleFunc("DELETE /cleanup/tool-caches/{name}", handleDeleteToolCache)
	mux.HandleFunc("GET /cleanup/home", handleHomeUsage)
	mux.HandleFunc("POST /cleanup/home/measure", handleMeasureHomeUsage)
	mux.HandleFunc("GET /cleanup/worktree-output", wtoutput.HandleSurvey)
	mux.HandleFunc("POST /cleanup/worktree-output", wtoutput.HandleApply)
	mux.HandleFunc("GET /cleanup/leftovers", handleLeftoverUsage)
	mux.HandleFunc("DELETE /cleanup/leftovers/{kind}", handleDeleteLeftovers)
	mux.HandleFunc("GET /cleanup/af-work", handleAfWorkOldList)
	mux.HandleFunc("POST /cleanup/af-work", handleAfWorkOldRemove)
	// Deletion lock (docs/log/45): pin a session to delete-protected, or release it. It bites
	// on deletion (DELETE and its old name /stop, and the shell / ssm a deleted working copy
	// sends to the trash) and, though the stopped-TTL sweep only archives, on that too — a pinned row is one
	// the user wants to keep seeing (ADR 0097). Manual halt / archive still go through.
	mux.HandleFunc("POST /sessions/{name}/lock", sessionx.HandleSessionLock)
	// Keep-awake pin (docs/log/75): shields the session and the Workspace from idle auto-stop
	// for a bounded time. The answer to af being unable to tell whether a shell / ssm job is
	// still running.
	mux.HandleFunc("POST /sessions/{name}/keep-awake", sessionx.HandleSessionKeepAwake)
	// Stop-after-turn arm (docs/log/85): the mirror image of the pin above — fold this session
	// away at the end of the turn it is running. control-plane/routes.go needs the same path
	// registered (the CP proxies by allowlist).
	mux.HandleFunc("POST /sessions/{name}/stop-after-turn", sessionx.HandleSessionStopAfterTurn)
	// Stop one background shell claude left running (#3279), from the mirror's background panel.
	mux.HandleFunc("POST /sessions/{name}/background-stop", sessionx.HandleSessionBackgroundStop)
	// Work items and PRs a session is linked to (#3134): the link_work_item tool and branch_name.
	mux.HandleFunc("POST /sessions/{name}/links", sessionx.HandleSessionLink)
	// The watch engine (ADR 0133): a session subscribes to a PR and is told when it changes.
	mux.HandleFunc("POST /watch/poke", sessionx.HandleWatchPoke)
	mux.HandleFunc("POST /teams/channel-news", sessionx.HandleTeamsNews)
	// af-watch-hook: tenant webhook hooks for private repositories, created at the Control Plane
	// and installed at the forge with the member's own token (the Control Plane token stays here).
	mux.HandleFunc("GET /watch/hooks", func(w http.ResponseWriter, r *http.Request) { watchhook.Default().List(w, r) })
	mux.HandleFunc("POST /watch/hooks", func(w http.ResponseWriter, r *http.Request) { watchhook.Default().Add(w, r) })
	mux.HandleFunc("DELETE /watch/hooks/{id}", func(w http.ResponseWriter, r *http.Request) { watchhook.Default().Remove(w, r) })
	mux.HandleFunc("POST /sessions/{name}/watches", sessionx.HandleWatchCreate)
	mux.HandleFunc("GET /sessions/{name}/watches", sessionx.HandleWatchList)
	mux.HandleFunc("DELETE /sessions/{name}/watches/{id}", sessionx.HandleWatchDelete)
	mux.HandleFunc("POST /sessions/{name}/spend-cap", sessionx.HandleSessionSpendCap)
	mux.HandleFunc("GET /sessions/{name}/spend", sessionx.HandleSessionSpend)
	mux.HandleFunc("POST /sessions/{name}/archive", sessionx.HandleArchiveSession)
	// Bulk archive that never stops a session: each one is archived only while still stopped (#5354).
	mux.HandleFunc("POST /sessions/archive-stopped", sessionx.HandleArchiveStopped)
	mux.HandleFunc("POST /sessions/{name}/archive-child", sessionx.HandleArchiveChild)
	mux.HandleFunc("POST /sessions/{name}/restore", sessionx.HandleRestoreSession)
	// Programmatic drive I/O for the MCP tools (docs/0006 P3-6 E).
	mux.HandleFunc("POST /sessions/{name}/input", sessionx.HandleSessionInput)
	// The same delivery for a prompt that arrived over the CP's /mcp, with the origin envelope
	// (#2542). Deliberately absent from the CP's agent-proxy allowlist: the Console can only
	// reach /input, which never badges or envelopes anything as MCP.
	mux.HandleFunc("POST /sessions/{name}/mcp-input", sessionx.HandleSessionMCPInput)
	// Drop one peer message queued behind the user's answer (#1031).
	mux.HandleFunc("DELETE /sessions/{name}/pending-peer/{id}", sessionx.HandleDropPendingPeer)
	// Semantic turn ops + Interaction reply (docs/log/27 P1.5/P2) — the entry point of the
	// driver abstraction. tui delegates to the tmux path, managed to a ThreadHandle
	// (P2: opencode / P3: codex).
	mux.Handle("POST /sessions/{name}/turn", withShareOperationIdempotency(http.HandlerFunc(sessionx.HandleSessionTurn)))
	mux.Handle("POST /sessions/{name}/respond", withShareOperationIdempotency(http.HandlerFunc(sessionx.HandleSessionRespond)))
	// The operator's AUQ answer (docs/log/30): answers a whole question form at once as
	// choices (1-based). TUI claude is key-driven, managed falls through to an Interaction
	// reply.
	mux.Handle("POST /sessions/{name}/answer-question", withShareOperationIdempotency(http.HandlerFunc(sessionx.HandleSessionAnswerQuestion)))
	// Answer to a carried-over interaction (docs/log/75): a question, plan or permission left
	// unanswered at stop time is delivered as text after resuming. Not one key sequence is sent.
	mux.HandleFunc("POST /sessions/{name}/carried-answer", sessionx.HandleSessionCarriedAnswer)
	// The operator's plan approval / rejection (docs/log/30): approve = Enter, reject =
	// interrupt plus sending feedback.
	mux.Handle("POST /sessions/{name}/plan-respond", withShareOperationIdempotency(http.HandlerFunc(sessionx.HandleSessionPlanRespond)))
	// The mirror's tool-permission card (#3354): allow / always / deny, each pressed as the digit
	// of the row that carries it on screen, because the menu's rows differ per prompt.
	// control-plane/relays_sessions.go needs the same path registered.
	mux.HandleFunc("POST /sessions/{name}/permission-respond", sessionx.HandleSessionPermissionRespond)
	// Where the pending plan lives on disk, so the plan card's review launch can put a path
	// in the reviewing session's first prompt (the Console holds only the plan text).
	// control-plane/routes.go needs the same path registered: the CP is an explicit allowlist.
	mux.HandleFunc("GET /sessions/{name}/plan-file", sessionx.HandleSessionPlanFile)
	// Live ThreadSettings update (docs/log/27 §9.4-3, managed only — model / effort / mode
	// changes on a running session). tui does it with key input on /input.
	mux.HandleFunc("GET /sessions/{name}/settings", sessionx.HandleSessionSettingsGet)
	mux.HandleFunc("POST /sessions/{name}/settings", sessionx.HandleSessionSettings)
	// Exclusive driver switch (docs/log/27 P3 §2: tui ⇄ managed, via stop -> drain -> resume).
	mux.HandleFunc("POST /sessions/{name}/driver", sessionx.HandleSessionDriver)
	mux.HandleFunc("POST /sessions/{name}/paste-image", sessionx.HandlePasteImage)
	mux.HandleFunc("GET /sessions/{name}/pasted/{file}", sessionx.HandlePastedImage)
	// Image generation (ADR 0069). /generate is called only by the session-side af MCP server
	// over the loopback and blocks for the whole generation, which is why it is deliberately
	// absent from the CP's agent-proxy allowlist: a browser call that sat through a cold start
	// would be cut at the ingress's 60 seconds.
	mux.HandleFunc("GET /imagegen/status", imagegen.HandleStatus)
	mux.HandleFunc("POST /imagegen/generate", imagegen.HandleGenerate)
	// The job queue the Console's image-generation pane drives (ADR 0081). These six ARE proxied
	// — enqueue and poll is the shape that survives the relay — and /status is widened into the
	// member-facing catalogue the pane's form reads (decision 5).
	mux.HandleFunc("POST /imagegen/jobs", imagegen.HandleJobs)
	mux.HandleFunc("GET /imagegen/jobs", imagegen.HandleJobs)
	mux.HandleFunc("DELETE /imagegen/jobs/{id}", imagegen.HandleJobCancel)
	mux.HandleFunc("POST /imagegen/groups/{id}", imagegen.HandleGroupOp)
	mux.HandleFunc("POST /imagegen/queue", imagegen.HandleQueueOp)
	// What a picture was made from: the sidecar, else the PNG's own prompt chunk (decision 3).
	mux.HandleFunc("GET /imagegen/props", imagegen.HandleProps)
	// The image studio (ADR 0100): the draft, its edit log and presses, the persona, the picture
	// history and the knowledge documents. All proxied by the CP, like the queue above.
	mux.HandleFunc("GET /imagegen/studios", imagegen.HandleStudios)
	mux.HandleFunc("POST /imagegen/studios", imagegen.HandleStudios)
	mux.HandleFunc("GET /imagegen/studios/{id}", imagegen.HandleStudio)
	mux.HandleFunc("PUT /imagegen/studios/{id}", imagegen.HandleStudio)
	mux.HandleFunc("DELETE /imagegen/studios/{id}", imagegen.HandleStudio)
	mux.HandleFunc("POST /imagegen/studios/{id}/bind", imagegen.HandleStudioBind)
	mux.HandleFunc("POST /imagegen/studios/{id}/press", imagegen.HandleStudioPress)
	mux.HandleFunc("POST /imagegen/studios/{id}/rewind", imagegen.HandleStudioRewind)
	mux.HandleFunc("GET /imagegen/studios/{id}/draft-log", imagegen.HandleStudioDraftLog)
	mux.HandleFunc("GET /imagegen/studios/{id}/persona", imagegen.HandleStudioPersona)
	mux.HandleFunc("GET /imagegen/history", imagegen.HandleHistory)
	mux.HandleFunc("GET /imagegen/knowledge", imagegen.HandleKnowledge)
	mux.HandleFunc("POST /imagegen/knowledge", imagegen.HandleKnowledge)
	mux.HandleFunc("PUT /imagegen/knowledge", imagegen.HandleKnowledge)
	// Memo image attachments (docs/log/21 image attachments) — membership-scoped, so keyed to the
	// container rather than a session (memo_paste.go). CP proxies /api/memos/* here.
	mux.HandleFunc("POST /memos/paste-image", handleMemoPasteImage)
	mux.HandleFunc("GET /memos/images/{file}", handleMemoPastedImage)
	mux.HandleFunc("GET /memos/images/gc", handleMemoImageGCClock)
	mux.HandleFunc("POST /memos/images/gc", handleMemoImageGC)
	mux.HandleFunc("POST /memos/images/hold", handleMemoImageHold)
	// The memo tools' relay (ADR 0137 §3): list_memos, add_memo and update_memo call these, and
	// the Agent stamps the calling session on a create. Called from inside the workspace only;
	// the CP relays none of them.
	mux.HandleFunc("GET /memos", memorelay.HandleList)
	mux.HandleFunc("POST /memos", memorelay.HandleCreate)
	mux.HandleFunc("PATCH /memos/{id}", memorelay.HandleUpdate)
	// defer_queue_item's relay: the queue run of the calling session hands its message back.
	mux.HandleFunc("POST /memos/defer", memorelay.HandleDefer)
	// A queue's tidy run (ADR 0137 §8): the one deny-all model call over the pending notes. The
	// Control Plane's dispatcher calls it directly; no browser relay exists for it.
	mux.HandleFunc("POST /memos/tidy", memotidy.HandleTidy)
	// A queue delivery's PR snapshot (ADR 0137, addendum 2026-11-19, part A step 2): the dispatcher
	// asks it, after the delivery closed, before it fires a message that waits for that delivery.
	mux.HandleFunc("POST /memos/pr-snapshot", sessionx.HandleQueuePRSnapshot)
	mux.HandleFunc("GET /sessions/{name}/status", sessionx.HandleSessionStatus)
	mux.HandleFunc("GET /sessions/{name}/output", sessionx.HandleSessionOutput)
	mux.HandleFunc("GET /sessions/{name}/ssm-login", sessionx.HandleSSMLoginStatus)
	// af-aws-exec's Console login (ADR 0102): the pending requests, and the device-code
	// attempt the member starts with "Log in". CP allowlist: registerSessionRoutes.
	mux.HandleFunc("GET /aws-runs", cloudruns.HandleRecent)
	mux.HandleFunc("GET /aws-confirm", awsx.HandleConfirmList)
	mux.HandleFunc("POST /aws-confirm/{id}/approve", awsx.HandleConfirmApprove)
	mux.HandleFunc("POST /aws-confirm/{id}/deny", awsx.HandleConfirmDeny)
	mux.HandleFunc("GET /aws-login", awsx.HandleLoginList)
	mux.HandleFunc("POST /aws-login/{id}/start", awsx.HandleLoginStart)
	mux.HandleFunc("GET /aws-login/{id}/attempts/{attempt}", awsx.HandleLoginAttempt)
	mux.HandleFunc("POST /aws-login/{id}/cancel", awsx.HandleLoginCancel)
	// The Settings row's "Log in" (#1028): the same attempts, without a request.
	mux.HandleFunc("GET /aws-login/profiles", awsx.HandleProfileLoginStates)
	mux.HandleFunc("POST /aws-login/profiles/{name}/start", awsx.HandleProfileLoginStart)
	mux.HandleFunc("POST /aws-login/profiles/{name}/logout", awsx.HandleProfileLogout)
	mux.HandleFunc("GET /aws-login/profiles/{name}/attempts/{attempt}", awsx.HandleProfileLoginAttempt)
	// af-gcloud-exec's Console login (ADR 0107 decision 3): the same lifecycle; every attempt
	// is read and given its code through its profile's routes. CP allowlist:
	// registerSessionRoutes.
	mux.HandleFunc("GET /gcp-login", gcpx.HandleLoginList)
	mux.HandleFunc("POST /gcp-login/{id}/start", gcpx.HandleLoginStart)
	mux.HandleFunc("POST /gcp-login/{id}/cancel", gcpx.HandleLoginCancel)
	mux.HandleFunc("GET /gcp-login/profiles", gcpx.HandleProfileLoginStates)
	mux.HandleFunc("POST /gcp-login/profiles/{name}/start", gcpx.HandleProfileLoginStart)
	mux.HandleFunc("POST /gcp-login/profiles/{name}/logout", gcpx.HandleProfileLogout)
	mux.HandleFunc("GET /gcp-login/profiles/{name}/attempts/{attempt}", gcpx.HandleProfileLoginAttempt)
	mux.HandleFunc("POST /gcp-login/profiles/{name}/attempts/{attempt}/code", gcpx.HandleProfileLoginCode)
	mux.HandleFunc("POST /ssm/instances", handleSSMInstances)
	mux.HandleFunc("POST /sessions/{name}/start", sessionx.HandleStartSession)
	// Structured transcript (role + text + timestamp) for the Console chat view.
	mux.HandleFunc("GET /sessions/{name}/messages", sessionx.HandleSessionMessages)
	// The same window slimmed to what a memo delivery's last-answer read uses (no tool bodies).
	mux.HandleFunc("GET /sessions/{name}/answer-turns", sessionx.HandleSessionAnswerTurns)
	// The whole conversation as one Markdown file, for download (#2183).
	mux.HandleFunc("GET /sessions/{name}/export", sessionx.HandleSessionExport)
	// Session-side MCP may propose the prompt for a follow-up session. Creation itself
	// remains a user action in the Console launch dialog.
	mux.HandleFunc("GET /sessions/{name}/handoff-proposal", sessionx.HandleSessionHandoffProposal)
	mux.HandleFunc("POST /sessions/{name}/handoff-proposal", sessionx.HandleSessionHandoffProposal)
	mux.HandleFunc("DELETE /sessions/{name}/handoff-proposal", sessionx.HandleSessionHandoffProposal)
	// Coordinates for a handoff to another member (docs/log/77). The CP asks here before it
	// creates the offer: the recipient's Workspace cannot see the owner's disk, so remote /
	// branch / HEAD and "is it pushed" carry only facts read from git — never anything the
	// model or the Console wrote.
	mux.HandleFunc("GET /sessions/{name}/handoff-context", sessionx.HandleSessionHandoffContext)
	// "Push, then send" (#2072): the CP pushes the current branch through here, on the owner's
	// own click inside the offer request, then asks handoff-context again. Only a request the
	// CP marked gets in: AGENT_TOKEN alone is what every session's shell holds (ADR 0113).
	mux.Handle("POST /sessions/{name}/handoff-push", memberorigin.Require(sessionx.HandoffPushMaxRequest, http.HandlerFunc(sessionx.HandleSessionHandoffPush)))
	// Transcript marks (docs/log/69 / ADR 0050). Read and written by the owner's Console and,
	// through the CP, by a share recipient.
	mux.HandleFunc("GET /sessions/{name}/marks", sessionx.HandleSessionMarks)
	mux.HandleFunc("POST /sessions/{name}/marks", sessionx.HandleSessionMarks)
	mux.HandleFunc("DELETE /sessions/{name}/marks", sessionx.HandleSessionMarks)
	// Auto session-title suggestion (session_title.go): accept promotes it to Title,
	// dismiss discards it — either way it's never offered again for this session.
	mux.HandleFunc("POST /sessions/{name}/title/accept", sessionx.HandleAcceptSuggestedTitle)
	mux.HandleFunc("POST /sessions/{name}/title/dismiss", sessionx.HandleDismissSuggestedTitle)
	mux.HandleFunc("POST /sessions/{name}/title/suggest", sessionx.HandleSuggestTitle)
	mux.HandleFunc("POST /sessions/{name}/title/set", sessionx.HandleSetTitle)
	mux.HandleFunc("POST /sessions/{name}/plan-reviewer", sessionx.HandleSetPlanReviewer)
	mux.HandleFunc("POST /sessions/{name}/plan-presented", sessionx.HandlePlanPresented)
	mux.HandleFunc("POST /sessions/{name}/suggest-branch", sessionx.HandleSessionSuggestBranch)
	mux.HandleFunc("POST /sessions/{name}/suggest-replies", sessionx.HandleSuggestReplies) // LLM reply suggestion v2 (preview only)
	// Per-answer translation (session_translate.go, docs/log/97). The reader's own button, so
	// POST is what spends; GET only reports what this session already has, and is NOT folded
	// into the /messages poll (a map of whole answers on every tick is exactly the cost this
	// feature must not have).
	// control-plane/routes.go needs the same paths registered: the CP is an explicit allowlist.
	mux.HandleFunc("POST /sessions/{name}/translate", handleSessionTranslate)
	mux.HandleFunc("GET /sessions/{name}/translations", handleSessionTranslations)
	// Mirror skill picker (docs/log/50 / ADR0034): lists the session's worktree plus the
	// user-level .claude/skills and commands.
	// control-plane/routes.go needs the same path registered: the CP is an explicit allowlist.
	mux.HandleFunc("GET /sessions/{name}/skills", skillsx.HandleSessionSkills)
	// Settings "Skills" view (#2792): every kind's personal skill roots, and one file from them.
	// The file route serves only what lies inside those roots; registered in control-plane too.
	mux.HandleFunc("GET /skills/catalog", skillsx.HandleSkillCatalog)
	mux.HandleFunc("GET /skills/file", skillsx.HandleSkillFile)
	// The "committed" verdict for the changed-files bar (docs/log/68 P2). Separate from the
	// transcript's own list: it returns only paths that appeared in a commit made since the
	// session started.
	// control-plane/routes.go needs the same path registered: the CP is an explicit allowlist.
	mux.HandleFunc("GET /sessions/{name}/committed", sessionx.HandleSessionCommittedFiles)
	mux.HandleFunc("POST /sessions/{name}/rename-branch", sessionx.HandleSessionRenameBranch)
	mux.HandleFunc("GET /ws/pty", handlePTY)
	// Workspace SSH preview (ADR 0152): one stream per SSH connection, wired to a private
	// `sshd -i`. Answers 404 ssh_disabled unless AF_WS_SSH=1. Internal (Agent REST) only: the CP
	// relays it from its own stream route, which is where the member is authorized, and signs
	// each stream because AGENT_TOKEN alone does not tell it from a session.
	mux.HandleFunc("GET /ws/ssh", sshx.Handle)
	mux.HandleFunc("GET /ssh/identity", sshx.HandleIdentity)
	// Browser pane plus attaching an externally owned Chromium. The table lives in exactly one
	// place, browserx (internal/browserx/mux.go): a copy here would let an addition to one
	// side leave the other side's test green. testdata/routes.golden watches that nothing
	// falls out of the registration.
	browserx.RegisterRoutes(mux)

	// Assistant chat — headless-CLI LLM chat/translation, separate from tmux
	// sessions (docs/log/19). Non-streaming; the CP proxies these verbatim.
	mux.HandleFunc("GET /chat/conversations", chatx.HandleChatList)
	mux.HandleFunc("POST /chat/conversations", chatx.HandleChatCreate)
	mux.HandleFunc("GET /chat/conversations/{id}", chatx.HandleChatGet)
	mux.HandleFunc("PATCH /chat/conversations/{id}", chatx.HandleChatPatch) // rename / switch agent
	mux.HandleFunc("POST /chat/conversations/{id}/title/suggest", chatx.HandleChatSuggestTitle)
	mux.HandleFunc("POST /chat/conversations/{id}/suggest-replies", chatx.HandleChatSuggestReplies) // LLM reply suggestion v2 (preview only)
	mux.HandleFunc("DELETE /chat/conversations/{id}", chatx.HandleChatDelete)
	mux.HandleFunc("POST /chat/conversations/{id}/lock", sessionx.HandleChatLock) // deletion lock (docs/log/45)
	// Not held open (httpx.HeldOpen): the Console sends turns through /stream below, and nothing
	// else in the tree calls this route through the ingress.
	mux.HandleFunc("POST /chat/conversations/{id}/messages", chatx.HandleChatSend)
	mux.HandleFunc("POST /chat/conversations/{id}/stream", chatx.HandleChatStream) // SSE (Phase B)
	mux.HandleFunc("POST /chat/conversations/{id}/stop", chatx.HandleChatStop)     // cancel a detached in-flight turn
	// Compaction, plan refresh, ask and the edit suggestion wait on a model for longer than the
	// ingress idle timeout, so the Console reaches them held open with a heartbeat (#1151).
	mux.HandleFunc("POST /chat/conversations/{id}/compact", httpx.HeldOpen(chatx.HandleChatCompact))          // summary carry-forward (docs/log/33 stage 2)
	mux.HandleFunc("GET /chat/conversations/{id}/plan", chatx.HandleChatPlanGet)                              // read the work plan (docs/log/33 stage 5; the light face for MCP)
	mux.HandleFunc("PUT /chat/conversations/{id}/plan", chatx.HandleChatPlanSet)                              // hand-edit the work plan (docs/log/33 stage 5)
	mux.HandleFunc("POST /chat/conversations/{id}/plan/refresh", httpx.HeldOpen(chatx.HandleChatPlanRefresh)) // explicit work-plan refresh (same)
	mux.HandleFunc("POST /chat/conversations/{id}/paste-image", sessionx.HandleChatPasteImage)
	mux.HandleFunc("GET /chat/conversations/{id}/pasted/{file}", sessionx.HandleChatPastedImage)
	// Stateless advisory turn: af_write orchestrators' ask_assistant tool calls it directly
	// through the local stdio MCP (plain JSON), and the Console's memo tidy and read-aloud
	// summary reach it through the CP (held open).
	mux.HandleFunc("POST /chat/ask", httpx.HeldOpen(chatx.HandleChatAsk))
	// Assistant turn fired by a schedule (docs/log/38 session_mode=assistant): the CP
	// scheduler runs one turn synchronously against a conversation (UUID/slug), delegating
	// to runOperatorTurn (assistant_turn.go).
	mux.HandleFunc("POST /assistant-turns", handleAssistantTurn)
	// Session report kick (docs/log/30): the session-status hook / record-exit process posts
	// here when an operator-armed session reaches an awaiting-input / abnormal-exit
	// state. Internal (Agent REST) only — not proxied by the CP.
	mux.HandleFunc("POST /chat/report", chatx.HandleChatReport)
	// A claude hook process hands over a change of conversation it could not write (ADR 0158).
	mux.HandleFunc("POST /sessions/{name}/conversation-switch", sessionx.HandleClaudeConversation)

	// Assistant templates — configurable chat personas (docs/log/19 Q2). Builtins are
	// code-injected; user-defined ones are stored under ~/.config/agent-fleet/assistants.
	mux.HandleFunc("GET /assistants", handleAssistantsList)
	mux.HandleFunc("POST /assistants", handleAssistantCreate)
	mux.HandleFunc("GET /assistants/{id}", handleAssistantGet)
	mux.HandleFunc("PUT /assistants/{id}", handleAssistantUpdate)
	mux.HandleFunc("DELETE /assistants/{id}", handleAssistantDelete)

	// Preview — reverse-proxy to a service the user started inside the container
	// (Spring Boot, dev server, ...). Reached only via the CP's /preview/{port}.
	mux.HandleFunc("/proxy/{port}/{rest...}", handlePreview)
	// The listener a temporary preview grant is bound to, and the HTTP probe before one is
	// made (control-plane/preview_grant.go).
	mux.HandleFunc("GET /preview-listener/{port}", handlePreviewListener)

	// Repository management — git ops on working copies under ~/repos.
	mux.HandleFunc("GET /repos", gitx.HandleListRepos)
	mux.HandleFunc("POST /repos", gitx.HandleCloneRepo)
	// New working copy with no import source: mkdir ~/repos/<name> and git init, nothing more.
	// Unlike clone / svn checkout it is synchronous — it touches no network, so making it a
	// job would buy nothing.
	mux.HandleFunc("POST /repos/init", gitx.HandleInitRepo)
	// Spaces (ADR 0142): folders under ~/spaces where agents run without a repository. A create
	// names an existing space or asks for a new one through POST /sessions' "space" field; this
	// lists them, makes an empty one, renames one's display name (never its folder) and deletes one
	// through the trash with its sessions.
	mux.HandleFunc("GET /spaces", spacex.HandleList)
	mux.HandleFunc("POST /spaces", spacex.HandleCreate)
	mux.HandleFunc("PATCH /spaces/{folder}", spacex.HandleRename)
	mux.HandleFunc("DELETE /spaces/{folder}", handleDeleteSpace)
	// Projects (ADR 0158): one piece of work across repositories. The writes are the member's own,
	// because what they say goes into the first prompt of the sessions started from the project.
	mux.HandleFunc("GET /projects", projectx.HandleList)
	mux.Handle("POST /projects/create", memberorigin.Require(projectx.MaxRequest, http.HandlerFunc(projectx.HandleCreate)))
	mux.Handle("POST /projects/update", memberorigin.Require(projectx.MaxRequest, http.HandlerFunc(projectx.HandleUpdate)))
	mux.Handle("POST /projects/launch", memberorigin.Require(1<<20, http.HandlerFunc(sessionx.HandleProjectLaunch)))
	mux.Handle("POST /projects/deliver", memberorigin.Require(projectx.MaxRequest, http.HandlerFunc(sessionx.HandleProjectDeliver)))
	mux.Handle("POST /projects/pause", memberorigin.Require(projectx.MaxRequest, http.HandlerFunc(sessionx.HandleProjectPause)))
	mux.Handle("POST /projects/lift", memberorigin.Require(projectx.MaxRequest, http.HandlerFunc(sessionx.HandleProjectLift)))
	mux.Handle("POST /projects/resume", memberorigin.Require(projectx.MaxRequest, http.HandlerFunc(sessionx.HandleProjectResume)))
	mux.Handle("POST /projects/take-up", memberorigin.Require(projectx.MaxRequest, http.HandlerFunc(sessionx.HandleProjectTakeUp)))
	mux.Handle("POST /projects/reset-conversation", memberorigin.Require(projectx.MaxRequest, http.HandlerFunc(sessionx.HandleProjectResetConversation)))
	mux.Handle("POST /projects/delete", memberorigin.Require(projectx.MaxRequest, http.HandlerFunc(projectx.HandleDelete)))
	// Repository import jobs (docs/log/78). clone / svn checkout answer 202 and move here;
	// progress and outcome are observed through this list. DELETE aborts a running job and
	// marks a finished one as read.
	mux.HandleFunc("GET /repo-jobs", handleListRepoJobs)
	mux.HandleFunc("DELETE /repo-jobs/{id}", handleDeleteRepoJob)
	mux.HandleFunc("DELETE /repos/{name}", gitx.HandleDeleteRepo)
	mux.HandleFunc("GET /repos/{name}/delete-sessions", gitx.HandleRepoDeleteSessions) // what a delete would act on
	// A deleted worktree put back at its original path, so its sessions resume (issue #1040).
	mux.HandleFunc("GET /repos/{name}/recreate", handleRecreatePlan)
	mux.HandleFunc("POST /repos/{name}/recreate", handleRecreateWorktree)
	mux.HandleFunc("POST /repos/{name}/lock", sessionx.HandleRepoLock) // deletion lock (docs/log/45)
	mux.HandleFunc("GET /repos/{name}/status", gitx.HandleRepoStatus)
	mux.HandleFunc("GET /repos/{name}/branches", gitx.HandleRepoBranches)
	mux.HandleFunc("DELETE /repos/{name}/branch", handleDeleteBranch) // ?branch=<name> (may contain "/")
	mux.HandleFunc("POST /repos/{name}/checkout", gitx.HandleRepoCheckout)
	mux.HandleFunc("POST /repos/{name}/fetch", gitx.HandleRepoFetch)
	mux.HandleFunc("POST /repos/{name}/ff", gitx.HandleRepoFF)
	mux.HandleFunc("POST /repos/{name}/parent-ff", gitx.HandleRepoParentFF)
	// Subversion (docs/log/41): checkout a URL (URL + basic auth), update to the latest
	// revision, and cleanup a wedged working-copy lock. Delete reuses DELETE /repos/{name}.
	mux.HandleFunc("POST /repos/svn", svnx.HandleCheckout)
	mux.HandleFunc("POST /repos/{name}/svn-update", svnx.HandleUpdate)
	mux.HandleFunc("POST /repos/{name}/svn-cleanup", svnx.HandleCleanup)
	// Re-authenticate an existing SVN working copy (docs/log/41 amendment): GET reports
	// which server it talks to and whether a credential matches, POST proves a credential
	// against that server and stores it. The route is repo-scoped because the URL must
	// come from the working copy, never from the browser.
	mux.HandleFunc("GET /repos/{name}/svn-auth", svnx.HandleGetAuth)
	mux.HandleFunc("POST /repos/{name}/svn-auth", svnx.HandleAuth)
	// Read-only SVN history and local changes (#1705). svn-log / svn-show are NETWORK calls
	// (stored credential injected, 401 svn_auth_required on refusal); svn-changes / svn-diff are
	// local and need no credential. The git /log /show /changes /diff handlers stay git-only.
	mux.HandleFunc("GET /repos/{name}/svn-log", svnx.HandleLog)
	mux.HandleFunc("GET /repos/{name}/svn-show", svnx.HandleShow)
	mux.HandleFunc("GET /repos/{name}/svn-changes", svnx.HandleChanges)
	mux.HandleFunc("GET /repos/{name}/svn-diff", svnx.HandleDiff)
	// Launch prompt templates (repo launch modal): .claude/commands, .claude/skills,
	// .agent-fleet/launch-prompts.md — aggregated read-only from the working copy.
	mux.HandleFunc("GET /repos/{name}/prompt-templates", handleRepoPromptTemplates)
	// The memo queue settings file as committed on origin's default branch (#4881). The Control
	// Plane asks for it and parses it; never the working tree.
	mux.HandleFunc("GET /repos/{name}/autorun-file", gitx.HandleAutorunFile)
	// The file a category's instruction_file names, from the commit the settings file was read at.
	mux.HandleFunc("GET /repos/{name}/autorun-file/instruction", gitx.HandleAutorunInstruction)
	// The launch modal's skill picker: the mirror's list for a session not started yet
	// (?kind=, ?subdir=). Registered in control-plane/routes.go too.
	mux.HandleFunc("GET /repos/{name}/skills", skillsx.HandleRepoSkills)
	// Branch naming resolver (ADR 0103 decision 7): the effective rule, a name for an item or
	// a session, and the advisory check of a typed name.
	mux.HandleFunc("GET /repos/{name}/branch-rule", handleGetBranchRule)
	mux.HandleFunc("POST /repos/{name}/branch-name", handleBranchName)
	mux.HandleFunc("POST /repos/{name}/branch-name/check", handleBranchNameCheck)
	// Initialize Git Flow (ADR 0103 decision 9): writes git-flow's keys into the clone's
	// shared config on a person's press; never switches or creates a branch.
	mux.HandleFunc("GET /repos/{name}/gitflow", handleGetGitflow)
	mux.HandleFunc("POST /repos/{name}/gitflow/init", handleGitflowInit)
	// The user layer of the branch rules. Its own store, not ui-prefs (ADR 0103 decision 2).
	mux.HandleFunc("GET /branch-rules/user", handleGetUserBranchRules)
	mux.HandleFunc("PUT /branch-rules/user", handlePutUserBranchRules)
	// The template preview of the work-items settings, which name no working copy.
	mux.HandleFunc("POST /branch-rules/preview", handleBranchRulesPreview)
	// Project-scope MCP servers (docs/log/56 P0): read-only cross-file snapshot of the
	// working copy's own .mcp.json / opencode.json / .codex/config.toml / etc.
	// Separate axis from the MCP registry (docs/log/48) — never auto-triggered, never
	// touches user/global config.
	mux.HandleFunc("GET /repos/{name}/mcp", mcpx.HandleRepo)
	// docs/log/56 P1: reflect a server from one project MCP file to another
	// (plan → apply, optimistic lock via planHash) and add a git-ignore entry.
	mux.HandleFunc("POST /repos/{name}/mcp/plan", mcpx.HandleRepoPlan)
	mux.HandleFunc("POST /repos/{name}/mcp/apply", mcpx.HandleRepoApply)
	// Source-control view + light edits (docs/17 P3-5).
	mux.HandleFunc("GET /repos/{name}/changes", gitx.HandleRepoChanges)
	mux.HandleFunc("GET /repos/{name}/diff", gitx.HandleRepoDiff)
	mux.HandleFunc("GET /repos/{name}/log", gitx.HandleRepoLog)
	mux.HandleFunc("GET /repos/{name}/graph", gitx.HandleRepoGraph)
	mux.HandleFunc("GET /repos/{name}/submodules", gitx.HandleRepoSubmodules)
	mux.HandleFunc("GET /repos/{name}/show", gitx.HandleRepoShow)
	mux.HandleFunc("POST /repos/{name}/stage", gitx.HandleRepoStage)
	mux.HandleFunc("POST /repos/{name}/unstage", gitx.HandleRepoUnstage)
	mux.HandleFunc("POST /repos/{name}/discard", gitx.HandleRepoDiscard)
	mux.HandleFunc("POST /repos/{name}/commit", gitx.HandleRepoCommit)
	mux.HandleFunc("GET /repos/{name}/identity", gitx.HandleRepoIdentityGet)
	mux.HandleFunc("PUT /repos/{name}/identity", gitx.HandleRepoIdentityPut)
	mux.HandleFunc("GET /git/identity", gitx.HandleGlobalIdentityGet)
	mux.HandleFunc("PUT /git/identity", gitx.HandleGlobalIdentityPut)
	// File browser (docs/17 P3-5 stage 2 + the FILES improvements): read tree/file, download raw,
	// upload into a dir, git-changes filter + viewer line marks.
	mux.HandleFunc("GET /fs/tree", fsx.HandleTree)
	mux.HandleFunc("GET /fs/search", fsx.HandleSearch)
	mux.HandleFunc("GET /fs/file", fsx.HandleFile)
	mux.HandleFunc("PUT /fs/file", fsx.HandleFilePut)
	// Resolves path references in mirror text (internal/fsx/fs_resolve.go) — read-only, stat only.
	mux.HandleFunc("POST /fs/resolve", fsx.HandleResolve)
	// The editor's AI edit suggestion (docs/log/44 Phase 4) — a read-only generation channel
	// that never touches the fs.
	mux.HandleFunc("POST /fs/suggest-edit", httpx.HeldOpen(fsx.HandleSuggestEdit))
	mux.HandleFunc("GET /fs/download", fsx.HandleDownload)
	// A folder as one zip (ADR 0111): read-only, bounded on every axis, built into a temp file.
	mux.HandleFunc("GET /fs/download-zip", fsx.HandleDownloadZip)
	// A picture's width and height from its header, many paths per request (internal/fsx/fs_imagesize.go).
	mux.HandleFunc("POST /fs/imagesize", fsx.HandleImageSize)
	// Every picture under a folder, a bounded walk, flattened into one list (internal/fsx/fs_images.go).
	mux.HandleFunc("GET /fs/images", fsx.HandleImages)
	mux.HandleFunc("POST /fs/upload", fsx.HandleUpload)
	mux.HandleFunc("GET /fs/changes", fsx.HandleChanges)
	mux.HandleFunc("GET /fs/linemarks", fsx.HandleLineMarks)
	mux.HandleFunc("POST /fs/mkdir", fsx.HandleMkdir)
	mux.HandleFunc("POST /fs/newfile", fsx.HandleNewFile)
	mux.HandleFunc("POST /fs/rename", fsx.HandleRename)
	mux.HandleFunc("DELETE /fs/delete", fsx.HandleDelete)

	// Claude settings (Remote Control / notifications / RTK hook) — Console toggles.
	mux.HandleFunc("GET /claude/settings", claude.HandleSettingsGet)
	mux.HandleFunc("PUT /claude/settings", claude.HandleSettingsPut)
	// Claude subscription usage (5-hour + weekly bars) for the WsBar chip.
	mux.HandleFunc("GET /claude/usage", claude.HandleUsage)
	mux.HandleFunc("GET /codex/usage", codex.HandleUsage)
	// Copilot account credit quota (remaining % + reset + plan) for the WsBar chip;
	// structured JSON from copilot_internal/user via the gh transparent-auth token.
	mux.HandleFunc("GET /copilot/usage", copilot.HandleUsage)
	// muse subscription quota (current window + weekly) for the WsBar chip. Unlike the others
	// there is no CLI to ask and no file to read: it is the host's own last observation off
	// the wire (ADR 0095 decision 10), so a workspace with no muse session running answers
	// "signed in, nothing observed".
	mux.HandleFunc("GET /muse/usage", muse.HandleUsage)
	// Every chip above (and agy's) in one response, for the WS bar's single poll (#3127).
	mux.HandleFunc("GET /usage/all", usageall.Handle)
	// What the renewed Assistant speaks from (ADR 0159 decision 3), collected without a model.
	mux.HandleFunc("GET /assistant/facts", assistfacts.Handle)
	// Its main conversation (decision 2), joined with the facts the Control Plane hands down.
	mux.HandleFunc("POST /assistant/main", assistmain.HandleOpen)
	mux.HandleFunc("POST /assistant/summary-run", assistmain.HandleSummaryRun)
	mux.HandleFunc("POST /assistant/read", assistmain.HandleRead)
	mux.HandleFunc("GET /assistant/messages/{id}", assistmain.HandleMessage)
	mux.HandleFunc("GET /assistant/drafts/{message}/{key}", assistmain.HandleDraft)
	mux.HandleFunc("POST /assistant/screen", assistmain.HandleScreen)
	mux.HandleFunc("GET /assistant/voice", assistmain.HandleVoiceNow)
	mux.Handle("POST /assistant/voice", memberorigin.Require(assistmain.VoiceMaxRequest, http.HandlerFunc(assistmain.HandleVoice)))
	mux.Handle("POST /assistant/hide", memberorigin.Require(assistmain.HideMaxRequest, http.HandlerFunc(assistmain.HandleHide)))
	mux.Handle("POST /assistant/answer", memberorigin.Require(assistmain.AnswerMaxRequest, http.HandlerFunc(assistmain.HandleAnswer)))
	mux.Handle("POST /assistant/start", memberorigin.Require(assistmain.StartMaxRequest, http.HandlerFunc(assistmain.HandleStart)))
	// The MCP servers the member picked as its sources (decision 7), read without a model.
	mux.HandleFunc("GET /assistant/servers", assistsrc.HandleSwitches)
	mux.Handle("POST /assistant/servers/switch", memberorigin.Require(assistsrc.MaxRequest, http.HandlerFunc(assistsrc.HandleSwitch)))
	mux.Handle("POST /assistant/servers/words", memberorigin.Require(assistsrc.MaxRequest, http.HandlerFunc(assistsrc.HandleWords)))
	mux.Handle("POST /assistant/servers/allow", memberorigin.Require(assistsrc.MaxRequest, http.HandlerFunc(assistsrc.HandleAllow)))
	mux.Handle("POST /assistant/servers/stop", memberorigin.Require(assistsrc.MaxRequest, http.HandlerFunc(assistsrc.HandleStop)))
	mux.HandleFunc("GET /assistant/sources", assistsrc.HandleList)
	mux.Handle("POST /assistant/sources/tools", memberorigin.Require(assistsrc.MaxRequest, http.HandlerFunc(assistsrc.HandleTools)))
	mux.Handle("POST /assistant/sources/run", memberorigin.Require(assistsrc.MaxRequest, http.HandlerFunc(assistsrc.HandleRun)))
	mux.Handle("POST /assistant/sources/save", memberorigin.Require(assistsrc.MaxRequest, http.HandlerFunc(assistsrc.HandleSave)))
	mux.Handle("POST /assistant/sources/delete", memberorigin.Require(assistsrc.MaxRequest, http.HandlerFunc(assistsrc.HandleDelete)))
	mux.HandleFunc("GET /codex/settings", codex.HandleSettingsGet)
	mux.HandleFunc("GET /codex/launch-defaults", codex.HandleLaunchDefaultsGet)
	mux.HandleFunc("PUT /codex/settings", codex.HandleSettingsPut)
	// codex / opencode rtk toggle (durable pref → on-disk artifacts) — Console.
	mux.HandleFunc("GET /agents/rtk", handleAgentRTKGet)
	mux.HandleFunc("PUT /agents/rtk", handleAgentRTKPut)
	// rtk token-savings history (rtk gain) for the WsBar rtk-effect chip.
	mux.HandleFunc("GET /agents/rtk/gain", handleAgentRTKGain)
	// User instructions (docs/log/60) — the layer between fleet policy and project instructions.
	// The Agent's own copies of the preferences and the instructions (ADR 0160 decision 7).
	mux.HandleFunc("GET /settings-backup", settingsbackup.HandleGet)
	mux.Handle("POST /settings-backup", memberorigin.Require(1<<10, http.HandlerFunc(settingsbackup.HandlePost)))
	mux.HandleFunc("GET /settings-backup/copy", settingsbackup.HandleCopy)
	mux.HandleFunc("POST /settings-scan", settingsbackup.HandleScan)
	mux.Handle("POST /settings-restore", memberorigin.Require(maxRestoreBytes, http.HandlerFunc(handleSettingsRestore)))
	mux.HandleFunc("GET /user-notes", handleUserNotesGet)
	mux.HandleFunc("PUT /user-notes", handleUserNotesPut)
	mux.Handle("POST /user-notes/edit", memberorigin.Require(maxUserNotesEditBytes, http.HandlerFunc(handleUserNotesEdit)))
	mux.HandleFunc("GET /user-notes/preview", handleUserNotesPreview)
	// Live model catalogs (codex: `codex debug models` / opencode: `opencode models`)
	// for the Console's launch model picker.
	mux.HandleFunc("GET /agents/{kind}/models", handleAgentModels)
	// Whether a create with this model is known to be refused. Only the Control Plane asks, when a
	// memo queue's model is saved, so it is not in the CP's relay list.
	mux.HandleFunc("GET /agents/{kind}/models/check", sessionx.HandleModelCheck)
	// The kind catalog (#1077): every registered kind with its caps, for the CP and Console
	// to derive their kind lists from.
	mux.HandleFunc("GET /agents/kinds", handleAgentKinds)
	// The credential policy this Workspace holds and whether it is confirmed (ADR 0138 D12).
	mux.HandleFunc("GET /route-policy", routepolicy.HandleState)
	// Agent memory version control (docs/log/39 / ADR 0022 P1-P3): snapshots claude/codex
	// memory md into a bare repo, giving history, diffs, rollback to a chosen point and
	// transfer between environments.
	// control-plane/routes.go needs the same path registered: the CP is an explicit allowlist.
	// Only the Console calls the manual snapshot, import and import/apply, so they answer only a
	// member-origin mark (ADR 0113); import's mark signs the upload's body hash. restore stays
	// open: the assistant's restore_memory_snapshot tool calls it from the af-mcp process, which
	// the Agent cannot tell from a session shell.
	mux.HandleFunc("GET /agents/memory/roots", memoryx.HandleMemoryRoots)
	mux.HandleFunc("GET /agents/memory/snapshots", memoryx.HandleMemorySnapshots)
	mux.Handle("POST /agents/memory/snapshots", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleMemorySnapshotCreate)))
	mux.HandleFunc("GET /agents/memory/diff", memoryx.HandleMemoryDiff)
	mux.HandleFunc("GET /agents/memory/tree", memoryx.HandleMemoryTree)
	mux.HandleFunc("POST /agents/memory/restore", memoryx.HandleMemoryRestore)
	mux.HandleFunc("PUT /agents/memory/settings", memoryx.HandleMemorySettings)
	// export only lets a download through after the secret scan (★4). import is taken in as
	// an independent lineage first, and only the selected range is then applied to live (P3).
	mux.HandleFunc("GET /agents/memory/export", memoryx.HandleMemoryExport)
	mux.Handle("POST /agents/memory/import", memoryx.MemberImportHandler())
	mux.Handle("POST /agents/memory/import/apply", memberorigin.Require(memoryx.HistoryApplyMaxRequest, http.HandlerFunc(memoryx.HandleMemoryImportApply)))
	// AF-owned agent memory (ADR 0108): what the af MCP memory tools call. Not proxied by the
	// CP: agents reach it on loopback, and the Console's view of it is a separate set of routes.
	mux.HandleFunc("GET /agents/memory/entries", memoryx.HandleAgentMemoryIndex)
	mux.HandleFunc("GET /agents/memory/entries/search", memoryx.HandleAgentMemorySearch)
	mux.HandleFunc("GET /agents/memory/entries/read", memoryx.HandleAgentMemoryRead)
	mux.HandleFunc("POST /agents/memory/entries", memoryx.HandleAgentMemorySave)
	mux.HandleFunc("POST /agents/memory/entries/patch", memoryx.HandleAgentMemoryPatch)
	mux.HandleFunc("POST /agents/memory/entries/feedback", memoryx.HandleAgentMemoryFeedback)
	mux.HandleFunc("POST /agents/memory/entries/forget", memoryx.HandleAgentMemoryForget)
	// The member's way back from the skill curator (#3864): the skill_restore tool calls these on loopback.
	skillAPI := skillcurator.API{Roots: skillRoots}
	mux.HandleFunc("GET /agents/skills/archive", skillAPI.HandleList)
	mux.HandleFunc("POST /agents/skills/archive/restore", skillAPI.HandleRestore)
	// `workspace-agent cpu-profile` calls this on loopback. Deliberately not relayed by the CP.
	mux.HandleFunc("GET /agents/cpu-profile", cpuprof.Handle)
	// The same operations for a client outside Agent Fleet (#1988), reached only through the
	// CP's /mcp. They name the project themselves and answer to the externalMemory setting.
	mux.HandleFunc("GET /agents/memory/external/projects", memoryx.HandleAgentMemoryExternalProjects)
	mux.HandleFunc("GET /agents/memory/external/entries", memoryx.HandleAgentMemoryExternalIndex)
	mux.HandleFunc("GET /agents/memory/external/search", memoryx.HandleAgentMemoryExternalSearch)
	mux.HandleFunc("GET /agents/memory/external/read", memoryx.HandleAgentMemoryExternalRead)
	mux.HandleFunc("POST /agents/memory/external/entries", memoryx.HandleAgentMemoryExternalSave)
	mux.HandleFunc("POST /agents/memory/external/patch", memoryx.HandleAgentMemoryExternalPatch)
	mux.HandleFunc("POST /agents/memory/external/feedback", memoryx.HandleAgentMemoryExternalFeedback)
	mux.HandleFunc("POST /agents/memory/external/forget", memoryx.HandleAgentMemoryExternalForget)
	// The member's after-the-fact view of those writes (ADR 0108 decision 8). These are for the
	// Console, so control-plane/routes.go relays them. The member writes (revert, pin,
	// member-save) answer only a request carrying the CP's member-origin mark (ADR 0113).
	mux.HandleFunc("GET /agents/memory/entries/changes", memoryx.HandleAgentMemoryChanges)
	mux.HandleFunc("GET /agents/memory/entries/diff", memoryx.HandleAgentMemoryChangeDiff)
	mux.Handle("POST /agents/memory/entries/revert", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemoryRevert)))
	// The autonomous consolidator's proposals (ADR 0130 decisions 6 and 7). The reads are open like
	// the rest of the memory reads; approve, reject and retry are member decisions, signed by the
	// Control Plane, so a session cannot decide a proposal. There is deliberately no "run now": a
	// run starts only from the idle trigger.
	mux.HandleFunc("GET /agents/memory-consolidation", memconsol.HandleStatus)
	mux.HandleFunc("GET /agents/memory-consolidation/proposals", memconsol.HandleList)
	mux.HandleFunc("GET /agents/memory-consolidation/proposal", memconsol.HandleGet)
	mux.Handle("POST /agents/memory-consolidation/proposals/approve", memberorigin.Require(memconsol.DecideMaxRequest, http.HandlerFunc(memconsol.HandleApprove)))
	mux.Handle("POST /agents/memory-consolidation/proposals/reject", memberorigin.Require(memconsol.DecideMaxRequest, http.HandlerFunc(memconsol.HandleReject)))
	mux.Handle("POST /agents/memory-consolidation/proposals/retry", memberorigin.Require(memconsol.DecideMaxRequest, http.HandlerFunc(memconsol.HandleRetry)))
	mux.Handle("POST /agents/memory-consolidation/run", memberorigin.Require(memconsol.DecideMaxRequest, http.HandlerFunc(memconsol.HandleRun)))
	// Undo what one past review run published (ADR 0117 decision 5, kept by ADR 0130 decision 2):
	// the review itself is gone, its published history stays revertible. A member write, so only
	// the member-origin mark gets through; outside /agents/memory/ on purpose, no MCP tool reaches it.
	mux.Handle("POST /agents/memory-review/runs/revert", memberorigin.Require(memreview.DecideMaxRequest, http.HandlerFunc(memreview.HandleRevertRun)))
	// The member's list of every memory, and the pin (#1703). No MCP tool
	// reaches the pin route.
	mux.HandleFunc("GET /agents/memory/entries/list", memoryx.HandleAgentMemoryList)
	mux.Handle("POST /agents/memory/entries/pin", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemoryPin)))
	// The member's read of one body (#1985): names the scope and project directly, not gated by
	// the agentMemory switch, writes nothing.
	mux.HandleFunc("GET /agents/memory/entries/member-read", memoryx.HandleAgentMemoryMemberRead)
	// The member's create/edit (#1997).
	mux.Handle("POST /agents/memory/entries/member-save", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemoryMemberSave)))
	mux.HandleFunc("GET /agents/memory/entries/member-search", memoryx.HandleAgentMemoryMemberSearch)
	// Moving the memories of a project whose working copy is gone into another project (#1984).
	// The list and the preview write nothing; the move answers only a member-origin mark, and
	// no MCP tool reaches it.
	mux.HandleFunc("GET /agents/memory/entries/projects", memoryx.HandleAgentMemoryMemberProjects)
	mux.HandleFunc("GET /agents/memory/entries/project-move-preview", memoryx.HandleAgentMemoryMemberMovePreview)
	mux.Handle("POST /agents/memory/entries/project-move", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemoryMemberMove)))
	// The read-only lint report (ADR 0130 decision 5) and the member's retired-term list it
	// reads; the list is edited only behind the member-origin mark.
	mux.HandleFunc("GET /agents/memory/entries/lint", memoryx.HandleAgentMemoryMemberLint)
	mux.HandleFunc("POST /agents/memory/entries/lint-apply", memoryx.HandleAgentMemoryLintApply)
	mux.HandleFunc("GET /agents/memory/entries/lint-terms", memoryx.HandleAgentMemoryLintTerms)
	mux.Handle("POST /agents/memory/entries/lint-terms", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemoryLintTermsSave)))
	// Promotion candidates (ADR 0130 decision 11): read-only, like the lint report it builds on.
	mux.HandleFunc("GET /agents/memory/entries/promotion-candidates", memoryx.HandleAgentMemoryPromoteCandidates)
	// The proposed change for one candidate writes nothing (it runs the repository's pre-commit
	// hook in a throwaway clone); the supersede by the merged document is the member's, behind the mark.
	mux.HandleFunc("POST /agents/memory/entries/promotion-proposal", memoryx.HandleAgentMemoryPromoteProposal)
	mux.Handle("POST /agents/memory/entries/supersede-document", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemorySupersedeDocument)))
	// The repairs of a document target lint reports (moved, heading gone, merge reverted): re-point
	// it, or revert the supersede. The member's, behind the mark.
	mux.Handle("POST /agents/memory/entries/document-retarget", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemoryDocumentRetarget)))
	mux.Handle("POST /agents/memory/entries/document-restore", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemoryDocumentRestore)))
	mux.HandleFunc("GET /agents/memory/entries/member-latest", memoryx.HandleAgentMemoryMemberLatest)
	mux.HandleFunc("GET /agents/memory/entries/member-forgotten", memoryx.HandleAgentMemoryMemberForgotten)
	// The member's purge of one memory's past revisions from the history (#1982): a read-only
	// preview, and the rewrite behind the mark. No MCP tool reaches either.
	mux.HandleFunc("GET /agents/memory/entries/purge-preview", memoryx.HandleAgentMemoryPurgePreview)
	mux.Handle("POST /agents/memory/entries/purge", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemoryPurge)))
	// One-time import of claude's own auto-memory (ADR 0108 decision 6 step 1). Not
	// /agents/memory/import: that is the bundle import of the 0022 history.
	mux.HandleFunc("GET /agents/memory/claude-import", memoryx.HandleAgentMemoryClaudeSources)
	mux.HandleFunc("GET /agents/memory/claude-import/preview", memoryx.HandleAgentMemoryClaudePreview)
	mux.HandleFunc("POST /agents/memory/claude-import", memoryx.HandleAgentMemoryClaudeApply)
	// AF memory out of a memory bundle taken in through POST /agents/memory/import (#1983): a
	// read-only preview, and the import behind the member-origin mark. No MCP tool reaches it.
	mux.HandleFunc("GET /agents/memory/af-import/preview", memoryx.HandleAgentMemoryBundlePreview)
	mux.Handle("POST /agents/memory/af-import", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAgentMemoryBundleApply)))
	mux.HandleFunc("GET /agents/memory/muse-import", memoryx.HandleAgentMemoryMuseSources)
	mux.HandleFunc("GET /agents/memory/muse-import/preview", memoryx.HandleAgentMemoryMusePreview)
	mux.HandleFunc("POST /agents/memory/muse-import", memoryx.HandleAgentMemoryMuseApply)
	// The reverse, explicit and previewed: AF memory copied into claude's own (#1914).
	mux.HandleFunc("GET /agents/memory/claude-export", memoryx.HandleAgentMemoryClaudeExportSources)
	mux.HandleFunc("GET /agents/memory/claude-export/preview", memoryx.HandleAgentMemoryClaudeExportPreview)
	mux.HandleFunc("POST /agents/memory/claude-export", memoryx.HandleAgentMemoryClaudeExportApply)
	// What the Agent memory switch does by itself with claude's native memory (#1972): where the
	// reconciler is, the counts the confirmation shows, and the member's retry / give-up.
	mux.HandleFunc("GET /agents/memory/auto-sync", memoryx.HandleAutoSyncStatus)
	mux.HandleFunc("GET /agents/memory/auto-sync/preview", memoryx.HandleAutoSyncPreview)
	mux.Handle("POST /agents/memory/auto-sync", memberorigin.Require(memoryx.MemberWriteMaxRequest, http.HandlerFunc(memoryx.HandleAutoSyncAction)))

	// Toolchain selection (node via nvm / java via Temurin or Corretto) — Console.
	mux.HandleFunc("GET /env/toolchains", handleToolchainsGet)
	mux.HandleFunc("PUT /env/toolchains", handleToolchainsPut)
	// On-demand JDK install (jdk_install_http.go): the picker offers majors that
	// are not on disk yet, and this is the button that actually fetches one — the only
	// source of a JDK at all on ECS, where /usr/lib/jvm is empty.
	mux.HandleFunc("POST /env/jdk-install", handleJDKInstall)
	mux.HandleFunc("GET /env/jdk-install", handleJDKInstall)
	// Whether the selected JDK has a newer GA patch (jdk_latest_http.go); kept out of
	// the toolchains GET because it needs the network.
	mux.HandleFunc("GET /env/jdk-latest", handleJDKLatest)
	mux.HandleFunc("GET /env/node-latest", handleNodeLatest)
	// Installed JDK / Node trees and removing home-volume ones (toolchain_uninstall.go).
	mux.HandleFunc("GET /env/toolchain-installs", handleToolchainInstalls)
	mux.HandleFunc("DELETE /env/jdk/{major}", handleJDKUninstall)
	mux.HandleFunc("DELETE /env/node/{major}", handleNodeUninstall)
	// The same for node: without this, selecting a version that is not installed silently
	// does nothing, exactly the gap the JDK had (docs/decisions/0068, and the head of
	// node_install.go).
	mux.HandleFunc("POST /env/node-install", handleNodeInstall)
	mux.HandleFunc("GET /env/node-install", handleNodeInstall)
	mux.HandleFunc("GET /env/language-install/{language}", handleLanguageInstall)
	mux.HandleFunc("POST /env/language-install/{language}", handleLanguageInstall)
	// Version report for the bundled tools (effective / baked in / ~/.local override /
	// build-time pin).
	mux.HandleFunc("GET /env/tool-versions", handleToolVersions)
	// Per-workspace databases (ADR 0086 P1) — Console settings Env tab.
	// control-plane/routes.go needs the same paths registered.
	mux.HandleFunc("GET /env/databases", afdb.HandleDatabasesGet)
	mux.HandleFunc("POST /env/databases/{engine}/{action}", afdb.HandleDatabasesAction)

	// Per-user UI preferences (Console display settings, synced across browsers).
	mux.HandleFunc("GET /env/ui-prefs", handleGetUIPrefs)
	mux.HandleFunc("PUT /env/ui-prefs", handlePutUIPrefs)
	mux.HandleFunc("POST /env/ui-prefs/edit", handleEditUIPrefs)

	// AI assist per-feature resolution (docs/log/103 §103.6/§103.7's "いま使うのは"row). Never
	// starts a CLI — see ai_assist.go's header for why.
	// control-plane/routes.go needs the same path registered: the CP is an explicit allowlist.
	mux.HandleFunc("GET /ai-assist/resolution", handleAIAssistResolution)

	// MCP registry (docs/log/48 P0 / ADR0031) — CRUD and a connection test for user-registered
	// MCP servers. Tenant distribution and built-in integrations blend into the same list,
	// read-only.
	// control-plane/routes.go needs the same path registered: the CP is an explicit allowlist.
	mux.HandleFunc("GET /mcp-servers", mcpx.HandleServersGet)
	mux.HandleFunc("POST /mcp-servers", mcpx.HandleServerCreate)
	mux.HandleFunc("POST /mcp-servers/test", mcpx.HandleServerTest)
	mux.HandleFunc("PUT /mcp-servers/{id}", mcpx.HandleServerUpdate)
	mux.HandleFunc("POST /mcp-servers/{id}/enabled", mcpx.HandleServerEnabled)
	mux.HandleFunc("DELETE /mcp-servers/{id}", mcpx.HandleServerDelete)
	// Tenant distribution (docs/log/48 P4) — an explicit refresh, and filling in the values a
	// user_secret definition declares.
	mux.HandleFunc("POST /mcp-servers/tenant-refresh", mcpx.HandleTenantRefresh)
	mux.HandleFunc("PUT /mcp-servers/{id}/secrets", mcpx.HandleServerSecrets)
	// OAuth sign-in (ADR 0119 P2). start and callback are called by the CP's own handlers, which
	// bind them to a member; the CP does not proxy them from the Console.
	mux.HandleFunc("POST /mcp-servers/{id}/oauth/start", mcpx.HandleOAuthStart)
	mux.HandleFunc("POST /mcp-servers/{id}/oauth/callback", mcpx.HandleOAuthCallback)
	mux.HandleFunc("GET /mcp-servers/{id}/oauth", mcpx.HandleOAuthStatus)
	mux.HandleFunc("DELETE /mcp-servers/{id}/oauth", mcpx.HandleOAuthDisconnect)
	mux.HandleFunc("PUT /mcp-servers/{id}/oauth/client", mcpx.HandleOAuthClient)
	// Adding from the MCP catalog (ADR 0150 decision 5). Signed by the CP for the member: AGENT_TOKEN
	// alone would let any session store a catalog reference or move a definition's issuer.
	mux.Handle("POST /mcp-servers/catalog", memberorigin.Require(mcpx.CatalogAddMaxRequest, http.HandlerFunc(mcpx.HandleServerCatalogCreate)))
	// The definition's id travels in the body: the CP signs a relayed route by its literal path.
	mux.Handle("POST /mcp-servers/catalog-issuer", memberorigin.Require(mcpx.CatalogIssuerMaxRequest, http.HandlerFunc(mcpx.HandleCatalogIssuer)))
	// The connection test alone, for a definition the CP stores itself (a tenant's): signed like the
	// add, since it dials a URL from the request with the member's network and header values.
	mux.Handle("POST /mcp-servers/catalog/probe", memberorigin.Require(mcpx.CatalogProbeMaxRequest, http.HandlerFunc(mcpx.HandleCatalogProbe)))
	// Calls the relay holds for a person's confirmation (ADR 0146 decision 6). The answer takes
	// the member-origin mark (an agent must not confirm its own call), so its path is literal and
	// the call's id is in the body.
	mux.Handle("GET /mcp-elicitations", memberorigin.Require(1<<10, http.HandlerFunc(mcpx.HandleElicitationsGet)))
	mux.Handle("POST /mcp-elicitations/answer", memberorigin.Require(mcpx.ElicitAnswerMaxRequest, http.HandlerFunc(mcpx.HandleElicitationAnswer)))

	// Connections — per-user provider credentials (git tokens; Claude in Stage 3).
	mux.HandleFunc("GET /connections", handleConnectionsGet)
	// Stored credentials the credential policy forbids (ADR 0138 D14a): a count and a token, and
	// the member's confirmed removal of exactly those.
	mux.HandleFunc("GET /connections/unusable", handleUnusableGet)
	mux.Handle("POST /connections/unusable/remove", memberorigin.Require(unusableRemoveMaxRequest, http.HandlerFunc(handleUnusableRemove)))
	mux.HandleFunc("GET /connections/git/{host}/repos", gitx.HandleListRemoteRepos)
	mux.HandleFunc("GET /connections/git/{host}/branches", gitx.HandleListRemoteBranches)
	mux.HandleFunc("PUT /connections/git/{host}", handlePutGitConn)
	// The CP pushes a rotated internal git token here (issue #1199). The Console proxy does
	// not route it, but any holder of the Agent bearer can call it: see the handler for why
	// that is the same boundary as PUT /connections/git.
	mux.HandleFunc("PUT /internal-git/token", handlePutInternalGitToken)
	mux.HandleFunc("PUT /connections/git/{host}/identity", gitx.HandleGitProviderIdentityPut)
	mux.HandleFunc("DELETE /connections/git/{host}", handleDeleteGitConn)
	// The certificate a GitLab or Gitea / Forgejo server presents, for the member to pin
	// before connecting (#5793). Reads only; nothing is stored until the PUT above.
	mux.HandleFunc("POST /connections/git-forge/probe", gitx.HandleForgeProbe)
	// There is no /connections/git/github/oauth/{start,poll}: both providers' OAuth flows
	// run in the Control Plane (docs/log/71), where the app can be read per tenant.
	// GitHub's token comes back through PUT /connections/git/github.com above.
	mux.HandleFunc("PUT /connections/git/bitbucket/oauth", gitx.HandleBitbucketStore)
	// Jira (docs/log/80 P1): the second source of work items. site+email+token is verified
	// against /rest/api/3/myself before it is stored — three fields is plenty for a typo.
	mux.HandleFunc("PUT /connections/jira", handlePutJiraConn)
	mux.HandleFunc("DELETE /connections/jira", handleDeleteJiraConn)
	// OAuth (docs/log/80 §80.17): the CP calls /oauth after the code exchange; the Console
	// never touches it. /site is a Console -> CP proxy — one authorization may cover several
	// sites.
	mux.HandleFunc("PUT /connections/jira/oauth", handleJiraOAuthStore)
	mux.HandleFunc("PUT /connections/jira/site", handlePutJiraSite)
	// Microsoft Teams (ADR 0154). The CP calls the two oauth routes; the confirmation takes only
	// the member's own request, because a session holds the Agent's token too.
	mux.HandleFunc("POST /connections/teams/oauth/start", teamsx.HandleOAuthStart)
	mux.HandleFunc("POST /connections/teams/oauth/callback", teamsx.HandleOAuthCallback)
	mux.Handle("POST /connections/teams/confirm", memberorigin.Require(teamsx.ConfirmMaxRequest, http.HandlerFunc(teamsx.HandleConfirm)))
	mux.HandleFunc("DELETE /connections/teams/pending", teamsx.HandleDiscard)
	mux.HandleFunc("DELETE /connections/teams", teamsx.HandleDisconnect)
	// The read tools of `mcp-run teams`, for processes of this workspace only.
	mux.HandleFunc("GET /connections/teams/teams", teamsx.HandleTeams)
	mux.HandleFunc("GET /connections/teams/channels", teamsx.HandleChannels)
	mux.HandleFunc("GET /connections/teams/messages", teamsx.HandleMessages)
	mux.HandleFunc("GET /connections/teams/thread", teamsx.HandleThread)
	mux.HandleFunc("GET /connections/teams/mentions", teamsx.HandleMentions)
	mux.HandleFunc("GET /connections/teams/chats", teamsx.HandleChats)
	mux.HandleFunc("GET /connections/teams/chat", teamsx.HandleChat)
	mux.HandleFunc("POST /connections/teams/self", teamsx.HandleSelf)
	// Its post waits for the member's answer on POST /mcp-elicitations/answer.
	mux.HandleFunc("POST /connections/teams/post", teamsx.HandlePost)
	mux.HandleFunc("POST /connections/teams/chat", teamsx.HandleChatSend)
	// For the Control Plane, which ties a permission to post to the account.
	mux.HandleFunc("GET /connections/teams/account", teamsx.HandleAccount)
	mux.HandleFunc("GET /connections/teams/destination", teamsx.HandleDestination)
	mux.HandleFunc("POST /connections/teams/nothing", teamsx.HandleNothing)
	mux.HandleFunc("POST /connections/teams/replies", teamsx.HandleAllowReplies)
	mux.HandleFunc("GET /connections/teams/tools", teamsx.HandleTools)
	// llama.cpp member connection (docs/log/107): a member's own LAN llama-server, stored in
	// the encrypted secrets store like every other connection here — never in ui-prefs.json
	// (plaintext). check dials the STORED connection live (build_info + n_ctx + model ids);
	// put/delete never do (shape validation only — see connections.go's own doc comment).
	mux.HandleFunc("PUT /connections/lcpp", handlePutLcppConn)
	mux.HandleFunc("DELETE /connections/lcpp", handleDeleteLcppConn)
	mux.HandleFunc("POST /connections/lcpp/check", handleCheckLcppConn)
	mux.HandleFunc("PUT /connections/custom-api", handlePutCustomAPIConn)
	mux.HandleFunc("DELETE /connections/custom-api", handleDeleteCustomAPIConn)
	mux.HandleFunc("POST /connections/claude/start", claude.HandleStart)
	mux.HandleFunc("POST /connections/claude/complete", claude.HandleComplete)
	mux.HandleFunc("DELETE /connections/claude", claude.HandleDisconnect)
	mux.HandleFunc("PUT /connections/opencode", opencode.HandlePutConn)
	mux.HandleFunc("DELETE /connections/opencode/{env}", opencode.HandleDeleteConn)
	// opencode Console account (device flow, docs/log/54). Coexists with the API-key method.
	mux.HandleFunc("POST /connections/opencode/oauth/start", opencode.HandleOAuthStart)
	mux.HandleFunc("POST /connections/opencode/oauth/poll", opencode.HandleOAuthPoll)
	mux.HandleFunc("POST /connections/opencode/oauth/cancel", opencode.HandleOAuthCancel)
	mux.HandleFunc("DELETE /connections/opencode/oauth", opencode.HandleOAuthDisconnect)
	// The id behind the link to the quota page (opencode.ai/workspace/{id}/go). Filled either
	// by hand or learned automatically from a limit / balance error (docs/log/54 §54.7).
	mux.HandleFunc("PUT /connections/opencode/workspace", opencode.HandlePutWorkspace)
	// Applying a key / usage / engine change is the user's call, not ours: it replaces the
	// shared daemon and cuts short any turn still running after the drain.
	mux.HandleFunc("POST /connections/opencode/serve/restart", opencode.HandleServeRestart)
	// SVN saved basic-auth creds (docs/log/41): saved at checkout time, added or corrected
	// here (docs/log/41 amendment — declining the checkout opt-in used to be a one-way
	// door), and forgotten here.
	mux.HandleFunc("PUT /connections/svn", svnx.HandlePutConn)
	mux.HandleFunc("DELETE /connections/svn", svnx.HandleDeleteConn)
	// agy quota gauge for the Console's AgyCard (docs/log/32 Track C — the Starter
	// Quota is an experimental pool, so the card always shows what's left).
	// The claude-style auth routes (start/complete/DELETE) land with Track A.
	mux.HandleFunc("GET /connections/agy/usage", agy.HandleUsage)
	mux.HandleFunc("POST /connections/codex/api-key", codex.HandleAPIKey)
	mux.HandleFunc("POST /connections/codex/device/start", codex.HandleDeviceStart)
	mux.HandleFunc("POST /connections/codex/device/poll", codex.HandleDevicePoll)
	mux.HandleFunc("DELETE /connections/codex", codex.HandleDisconnect)
	mux.HandleFunc("POST /connections/agy/start", agy.HandleStart)
	mux.HandleFunc("POST /connections/agy/complete", agy.HandleComplete)
	mux.HandleFunc("DELETE /connections/agy", agy.HandleDisconnect)
	// cursor login (docs/log/40 Track C): a dedicated flow like claude/agy, but with no pasted
	// code — it polls for browser approval the way codex device-auth does, hence start -> poll.
	mux.HandleFunc("POST /connections/cursor/start", cursor.HandleStart)
	mux.HandleFunc("POST /connections/cursor/poll", cursor.HandlePoll)
	mux.HandleFunc("DELETE /connections/cursor", cursor.HandleDisconnect)
	mux.HandleFunc("POST /connections/grok/start", grok.HandleStart)
	mux.HandleFunc("POST /connections/grok/poll", grok.HandlePoll)
	mux.HandleFunc("GET /connections/pi", pi.HandleLoginStatus)
	mux.HandleFunc("POST /connections/pi/start", pi.HandleLoginStart)
	mux.HandleFunc("POST /connections/pi/complete", pi.HandleLoginComplete)
	mux.HandleFunc("POST /connections/pi/cancel", pi.HandleLoginCancel)
	mux.HandleFunc("DELETE /connections/pi", pi.HandleLoginDisconnect)
	mux.HandleFunc("DELETE /connections/grok", grok.HandleDisconnect)
	mux.HandleFunc("GET /connections/grok/install", grok.HandleInstall)
	mux.HandleFunc("POST /connections/grok/install", grok.HandleInstall)
	// kiro login (docs/log/43 Track C): a device flow, start -> poll like codex/cursor.
	// kiro-cli polls AWS SSO itself and writes the credentials once approved. Nothing is
	// pasted; it only shows a URL and a verification code.
	mux.HandleFunc("POST /connections/kiro/start", kiro.HandleStart)
	mux.HandleFunc("POST /connections/kiro/poll", kiro.HandlePoll)
	mux.HandleFunc("DELETE /connections/kiro", kiro.HandleDisconnect)
	// kiro on-demand install (docs/log/43 Track B/C): the lean image does not bake the ~855MB
	// bundle, so the connection card's Install button comes here. POST starts a background
	// install, GET polls its progress.
	mux.HandleFunc("POST /connections/kiro/install", handleKiroInstall)
	mux.HandleFunc("GET /connections/kiro/install", handleKiroInstall)
	// muse login (ADR 0095 decision 9): a device flow, start -> poll like cursor/kiro — muse
	// polls Meta itself and writes ~/.config/muse/auth.json once approved. api-key is the
	// pay-as-you-go fallback and refuses to overwrite an account sign-in; see auth.go.
	mux.HandleFunc("POST /connections/muse/start", muse.HandleStart)
	mux.HandleFunc("POST /connections/muse/poll", muse.HandlePoll)
	mux.HandleFunc("POST /connections/muse/api-key", muse.HandleAPIKey)
	mux.HandleFunc("DELETE /connections/muse", muse.HandleDisconnect)
	// muse on-demand install (ADR 0095 decision 8): the proprietary ~299MB binary is never in
	// the image, so the connection card's Install button comes here. POST starts a background
	// install, GET polls its progress — and the same pair performs a pin-bump upgrade and the
	// repair of a self-installed shadow, because muse has no launch guard to do it implicitly.
	mux.HandleFunc("POST /connections/muse/install", handleMuseInstall)
	mux.HandleFunc("GET /connections/muse/install", handleMuseInstall)
	mux.HandleFunc("PUT /connections/pagerduty", handlePutPagerDutyConn)
	mux.HandleFunc("DELETE /connections/pagerduty", handleDeletePagerDutyConn)
	mux.HandleFunc("PUT /connections/grafana", handlePutGrafanaConn)
	mux.HandleFunc("DELETE /connections/grafana", handleDeleteGrafanaConn)
	mux.HandleFunc("PUT /connections/cloudwatch", handlePutCloudWatchConn)
	mux.HandleFunc("DELETE /connections/cloudwatch", handleDeleteCloudWatchConn)
	mux.HandleFunc("PUT /connections/aws", handlePutAWSMCPConn)
	mux.HandleFunc("DELETE /connections/aws", handleDeleteAWSMCPConn)
	mux.HandleFunc("PUT /connections/zabbix", handlePutZabbixConn)
	mux.HandleFunc("DELETE /connections/zabbix", handleDeleteZabbixConn)
	// One of several connections per tool, by id (#5778, connections_ops_entries.go).
	mux.HandleFunc("POST /connections/grafana/entries", grafanaEntries.handleAdd)
	mux.HandleFunc("PUT /connections/grafana/entries/{id}", grafanaEntries.handlePut)
	mux.HandleFunc("DELETE /connections/grafana/entries/{id}", grafanaEntries.handleDelete)
	mux.HandleFunc("POST /connections/cloudwatch/entries", cloudwatchEntries.handleAdd)
	mux.HandleFunc("PUT /connections/cloudwatch/entries/{id}", cloudwatchEntries.handlePut)
	mux.HandleFunc("DELETE /connections/cloudwatch/entries/{id}", cloudwatchEntries.handleDelete)
	mux.HandleFunc("POST /connections/aws/entries", awsEntries.handleAdd)
	mux.HandleFunc("PUT /connections/aws/entries/{id}", awsEntries.handlePut)
	mux.HandleFunc("DELETE /connections/aws/entries/{id}", awsEntries.handleDelete)
	mux.HandleFunc("POST /connections/zabbix/entries", zabbixEntries.handleAdd)
	mux.HandleFunc("PUT /connections/zabbix/entries/{id}", zabbixEntries.handlePut)
	mux.HandleFunc("DELETE /connections/zabbix/entries/{id}", zabbixEntries.handleDelete)
	// Chat bridge (docs/log/37 P1): the Discord bot token plus its destination.
	// inspect/guilds serve the card's setup wizard (build an invite link -> channel picker).
	mux.HandleFunc("PUT /connections/discord", handlePutDiscordConn)
	mux.HandleFunc("DELETE /connections/discord", handleDeleteDiscordConn)
	mux.HandleFunc("POST /connections/discord/inspect", handleDiscordInspect)
	mux.HandleFunc("POST /connections/discord/guilds", handleDiscordGuilds)
	// Chat bridge Slack (docs/log/37, Slack follow-up): bot xoxb- plus app-level xapp- token,
	// plus the destination. inspect/channels serve the setup wizard (token validation ->
	// channel picker + email resolution).
	mux.HandleFunc("PUT /connections/slack", handlePutSlackConn)
	mux.HandleFunc("DELETE /connections/slack", handleDeleteSlackConn)
	mux.HandleFunc("POST /connections/slack/inspect", handleSlackInspect)
	mux.HandleFunc("POST /connections/slack/channels", handleSlackChannels)

	return mux
}

// noStoreHandler marks every answer of h, a refusal included, Cache-Control: no-store.
func noStoreHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		h.ServeHTTP(w, r)
	})
}
