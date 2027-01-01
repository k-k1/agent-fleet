// Command agent is the Workspace Agent: a thin in-container process that the
// Control Plane drives over an internal HTTP/WS API. It manages tmux+claude
// sessions and bridges a PTY to the browser terminal. Internal-only; never
// exposed outside the VPC / docker network. See docs/07-workspace-agent.md.
package main

import (
	"context"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gocachetrim"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/taskid"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/afdb"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistmain"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/awsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/browserx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/imagegen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memconsol"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memlintsched"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mempressure"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memreview"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routegw"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionlimit"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/skillcurator"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sshx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/statemig"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/teamsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

// buildVersion is stamped by the release pipeline via
// `-ldflags "-X main.buildVersion=<v>"` (docs/log/35 §35.6.1); dev builds stay "dev".
var buildVersion = "dev"

func main() {
	// Every argument this binary accepts is one row of the table in cli.go, and anything it
	// does not name is rejected there with usage and exit 2. Only "no arguments" (the
	// container's CMD, the native runtime's exec) and the explicit `serve` reach the boot
	// below — inspecting the binary must never start an Agent.
	if code, handled := dispatchCLI(os.Args[1:], os.Stdout, os.Stderr); handled {
		if code != 0 {
			os.Exit(code)
		}
		return
	}
	serve()
}

// runAFDB is the af-db subcommand, with the state migration in front of it. That order is
// the point: this is the one subcommand a USER runs from a terminal, with no Agent involved
// (ADR 0087 decision 4), and af-db reads a registry it cannot find as an EMPTY one and writes
// that back. Run before the Agent has migrated, it would leave a `{"instances":{}}` at the
// destination that "the destination is the truth" then keeps — discarding the real registry
// and orphaning a running postmaster. Cheap once done: the marker plus one failed stat per
// entry.
//
// The Result is dropped on purpose: anything skipped or failed leaves its entry unfinished,
// so the next Agent boot runs into it again and logs it there, where a reader is looking for
// boot diagnostics rather than a database command's output.
func runAFDB(args []string) {
	statemig.RunQuiet()
	afdb.RunAFDB(args)
}

func serve() {
	addr := envOr("AGENT_ADDR", ":7700")

	// First, before anything is spawned: every child inherits this process's environment,
	// and the workload identity must not reach a session or terminal.
	removed := awsx.IsolateWorkloadChain()
	if awsx.IsolationActive() {
		tmuxx.SetLaunchEnv(awsx.WorkloadChainVars(), []string{awsx.MetadataDisabled})
	}
	if len(removed) > 0 {
		log.Printf("aws: workload credentials withheld from sessions (%s unset, IMDS disabled; %s=1 keeps them)",
			strings.Join(removed, ", "), awsx.WorkloadOptIn)
	}
	// The credential policy's bridge token leaves the environment here too, for the same reason,
	// and the start environment's policy is held before any create can ask (ADR 0138 D12).
	routepolicy.Shared()

	// Take the listening socket BEFORE any of the boot work below, and die if it is busy.
	// Every step from here to Serve mutates container-wide state — the credential store, the
	// instruction files, and above all af's MCP server name, whose rotation rewrites every
	// CLI's config. A second Agent in this container used to do all of that on its way to
	// failing on bind, because the listen was last. Losing the race has to cost nothing.
	// (Nothing is served until http.Serve runs, so a health probe in this window queues
	// rather than being refused — a boot takes a second or two.)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("listen %s: %v (is an Agent already running in this container?)", addr, err)
	}

	// Move the mutable state off ~/.config/agent-fleet (an EFS mount on ecs-ec2) into the
	// home volume, once (ADR 0087 decision 4). FIRST, before anything below reads a store:
	// every one of them resolves through paths.AgentStateDir now, and a read that lands there
	// before the migration reads an empty store — the session ledger included, which is the
	// Console's whole session list.
	//
	// After the listen above, deliberately: that bind is what stops a second Agent in this
	// container, so the migration cannot be running twice here. What it does not stop is the
	// af-db subcommand, which a user runs by hand — runAFDB migrates for itself.
	if r := statemig.Run(); r.Files > 0 || r.Skipped > 0 || len(r.Errs) > 0 {
		log.Printf("state: migrated %d entr(y|ies), %d file(s), %.1f MB in %s",
			r.Entries, r.Files, float64(r.Bytes)/(1<<20), r.Took.Round(time.Millisecond))
		for _, p := range r.SkippedPaths {
			// Named, not counted: a live socket left behind costs nothing, while a
			// credential left behind is a token the next chat turn will NOT fold back into
			// the shared file — that CLI may ask for a fresh sign-in. The reader of a
			// container log has no source tree to look any of this up in.
			log.Printf("state: left in place (not migrated): %s", p)
		}
		for _, err := range r.Errs {
			log.Printf("state: migration: %v", err)
		}
	}
	// Folder deletes that did not settle all their sessions (#6388), before anything can start one.
	gitx.LoadUnfinishedDeletes()
	// codex's SQLite databases off an NFS ~/.codex (#3013), before anything below can start a
	// codex process. Exported here and into every tmux launch, so the app-server, image
	// generation, Terminal sessions and a codex a member types in a pane all open the same copy;
	// two codex processes on two copies would each show a different thread list.
	// The tmux server takes the value on every launch either way: one that outlived an earlier
	// boot still carries that boot's value (or none) in its global environment.
	dir, note := codex.RelocateSQLite()
	if dir != "" {
		_ = os.Setenv(codex.SQLiteHomeEnv, dir)
	}
	if v := os.Getenv(codex.SQLiteHomeEnv); v != "" {
		tmuxx.AddLaunchEnv(nil, []string{codex.SQLiteHomeEnv + "=" + v})
	} else {
		tmuxx.AddLaunchEnv([]string{codex.SQLiteHomeEnv}, nil)
	}
	if note != "" {
		log.Print(note)
	}
	// Re-seal the credential store under the home's own key when the CP sent one, before
	// anything below reads or writes the store.
	secretsKeyState, secretsKeyNext = secrets.MigrateKey(), secrets.NextKeyInUse()
	secretsKeyStart = os.Getenv("AF_HOME_KEY_START")
	// Fold any pre-A3 plaintext credential files into the encrypted store.
	migrateLegacySecrets()
	// Seed the CP-injected internal git token (docs/reference/internal-git-provider)
	// into the cred store so clone/push against the tenant's self-hosted repos auth
	// transparently. No-op when the CP didn't inject one.
	seedInternalGit()
	// Point the workspace's git at the CP's workspace listener where it has one (ADR 0106
	// decision 8); remove the rewrite where it no longer does.
	syncInternalGitRewrite()
	// Record where the git OAuth refresh bridge lives (docs/log/71 §71.8) so the separate
	// `workspace-agent cred` process can reach it without depending on its own env.
	seedGitOAuthBridge()
	// A meta that cannot be read would keep every retire from completing: set it aside while no
	// write is in flight and nothing has been started or accepted (sessionx.SetAsideBrokenMetas).
	sessionx.SetAsideBrokenMetas(
		sessionx.RuntimeProbe{Name: "opencode serve", MayBeRunning: opencode.Serve().MayBeRunning},
		sessionx.RuntimeProbe{Name: "codex app-server", MayBeRunning: codex.Serve().MayBeRunning},
	)
	// Make claude emit working/idle/question via hooks into the status files.
	claude.EnsureStatusHooks()
	// Drop expired carried interactions (docs/log/75). This is the only place they are
	// ever deleted — nothing else sweeps a carried interaction whose session is gone, and
	// the lifetime-less pending-* files really did pile up five to six weeks deep.
	if n := status.SweepCarried(); n > 0 {
		log.Printf("carried-interaction: dropped %d expired entr(y|ies)", n)
	}
	// Wire claude's statusLine to us so we capture its rate_limits (5h/weekly usage)
	// locally for the WsBar chip. Wraps a user's own statusLine rather than clobbering.
	claude.EnsureStatusLine()
	// Compose the instruction files every session reads: the baked fleet guide, the
	// user's own instructions (docs/log/60) and the rtk block — in that order, through one
	// writer. This replaces the entrypoint's old `cp -f` of workspace-notes.md, which
	// destroyed anything the user had added to those files on every container start.
	// Sessions are started by us, so nothing can read a half-composed file.
	reconcileAgentInstructions()
	// opencode 2 starts a shared background service that outlives, and takes the environment of,
	// the first command that needs it; keep every command on a private server instead.
	if err := opencode.EnsureServiceDisabled(); err != nil {
		log.Printf("opencode service: %v (left as is)", err)
	}
	// A home whose last opencode was 1.x has its history in tables opencode 2 reads only after
	// importing them; start that now rather than at the first opencode launch.
	opencode.MigrateInBackground()
	// Mint this boot's name for af's own MCP server, BEFORE anything materializes a
	// config. A repository's project-scoped MCP config beats af's user-scope one on
	// every kind but claude (docs/log/48 §8.4), so a repo that happens to define a server
	// called "af" would silently take over self-report, the handoff proposal and
	// Chromium attach; a random suffix makes that collision go away, and rotating it
	// per boot means even a deliberate one is shaken off by a restart.
	log.Printf("mcp: af server name for this boot = %s", mcpreg.RotateAFServerName())
	// The relay for OAuth-protected MCP servers (ADR 0119 decision 6) has to be listening before
	// the materialization below: an OAuth definition is written into a config only as the
	// relay's URL, and only while something answers there. Fail-open: without it those
	// servers are simply not written, as before the relay existed.
	// Set before the relay serves: a CLI from the last boot reconnects as soon as it listens.
	mcpreg.CallerPID = routegw.LoopbackPeer
	mcpreg.CallerRunning = routegw.ProcRunning
	mcpreg.SharedOpenCodeCaller = opencode.SharedMCPCaller
	mcpreg.SessionHoldsPID = routegw.PIDInSession
	if stopRelay, err := mcpreg.StartRelay(); err != nil {
		log.Printf("mcp relay: not started: %v (OAuth MCP servers are left out of sessions)", err)
	} else {
		defer stopRelay()
		mcpreg.OnGrantChange = mcpx.MaterializeAll
	}
	teamsx.RecoverPosts()
	// Write the MCP registry into each CLI's own config (docs/log/48 P3) so the servers a
	// user registered are live from container start — including for a CLI they launch
	// by hand in a terminal, which never passes through the session launch hook.
	mcpx.MaterializeAll()
	// Pull the tenant-distributed MCP set from the CP and keep it fresh (docs/log/48 P4).
	// Backgrounded and fail-open: boot must not wait on the CP, and an unreachable CP
	// keeps the cached set rather than stripping everyone's servers.
	mcpx.StartTenantSync()
	// Pull the role-scoped docs when the runtime mounted none (ECS — docs/build/04 §4.9).
	// Backgrounded: it is a few hundred KB over the network and nothing at boot waits on
	// it, but the Console's user guide and every agent's environment answers need it.
	go syncWorkspaceDocs("agent boot")
	// Export the member's SSO profiles (Settings → AWS profiles) into ~/.aws/config so a plain
	// `aws --profile <name>`, an SDK or a build tool can select them (issue #998).
	// Backgrounded and fail-open like the MCP pull.
	awsx.StartSync()
	// A shell that arrived over Workspace SSH has none of this process's environment, so it asks
	// for the same pull over a socket of the Agent's (internal/awsx/localsync.go).
	if stop, err := awsx.ServeLocalSync(); err != nil {
		log.Printf("aws local sync: not served: %v", err)
	} else {
		defer stop()
	}
	// The AF route gateway (ADR 0128 P2a): a loopback listener of its own that forwards a
	// session's Bedrock model calls with credentials the session never sees. Nothing selects it
	// until a harness is wired to the route.
	defer routegw.StartForAgent(ensureAWSCLI)()
	// The member's Google Cloud profiles become configurations in the Agent's own gcloud
	// root (ADR 0107 decision 1). Backgrounded and fail-open like the AWS pull.
	gcpx.StartSync()
	// The SSH host key exists from the start, so the Control Plane can record it before the first
	// connection (ADR 0152). Backgrounded: it runs ssh-keygen once, and a no-op unless enabled.
	go sshx.Prepare()
	// Pull the tenant's branch naming rules (ADR 0103 decision 10). Backgrounded and
	// fail-open like the MCP pull: an unreachable CP keeps the last copy.
	startBranchRulesTenantSync()
	sessionlimit.Start()
	// The credential policy (ADR 0138 D12): the start environment's copy, then a pull every 30 s.
	go routepolicy.Shared().Run(context.Background())
	awsx.LoginAWSBin = ensureAWSCLI
	gcpx.LoginGCloudBin = ensureGCloud
	startTerminalHistoryJanitor()
	// Route a managed driver's turn completion (it has no hooks) into the same
	// notification/report path the hook route uses (the "answered" notice plus the
	// docs/log/30 operator report). Drivers live under internal/agents and cannot import
	// package main, so the single implementation of that decision is registered on the
	// seam here. Must be installed before the app-server start and the reconcilers below.
	agents.SetStateNotifierWithTurnEnd(sessionx.RecordSessionNotificationWithTurnEnd)
	agents.SetTurnEndRecorder(sessionx.RecordTurnOutcome)
	// The decision that an instruction's report has been consumed (docs/log/51 Phase 1 /
	// ADR 0035). The hooks, the notify seam and record-exit's kick are wake-up hints only;
	// whether an instruction is complete is decided by this reconciler's tick alone. A
	// dead hint costs nothing because the next tick reads the same state by level, so a
	// miss degrades into a late report rather than a lost one.
	// docs/log/51 Phase 2: convert instructions still waiting on the old 1-bit arm into
	// ledger rows first. Run before the reconciler — a tick before the conversion sees
	// "no unreported instructions".
	chatx.MigrateReportArms()
	chatx.StartReportReconciler()
	// Fleet session graph (ADR 0096): resync marks the observation boundary before the
	// server accepts its first request, and the Meta backfill (once per AgentStateDir)
	// writes lineage for sessions that predate the ledger.
	sessionx.FleetGraphResync()
	sessionx.FleetGraphBackfillFromMeta()
	// Fill the usage caches (main transcripts and subagents) in the background so the first get_session_usage
	// without a name after a restart is not a cold parse of every session.
	go sessionx.WarmSessionUsage()
	go fleetgraph.StartActivityPruner()
	// Delivery ledger for browser attach handoffs (docs/log/53, completion-notice section):
	// pick up the ones where resolveBrowserHandoff finished last boot but
	// deliverBrowserHandoff did not. It has no busy/idle settle decision, so unlike the
	// reconciler above a single pass is enough.
	browserx.SweepUndeliveredBrowserHandoffs()
	// Repo import jobs (docs/log/78): a clone / checkout dies with the Agent (task
	// replacement, idle-stop). Unless a surviving marker is restored as "interrupted", a
	// half-made working copy comes back into the list looking like an ordinary repository.
	sweepRepoJobMarkers()
	// Image-generation input sets (ADR 0100 decision 4) belong to jobs in a queue that lives in
	// memory, so none of them can still be needed after a restart.
	imagegen.ClearInputSets()
	// A session whose initial prompt was still being typed when the previous process ended
	// would read "sending" forever (ADR 0100 decision 2); settle those as unknown.
	// A first-turn ledger still waiting for its input's start may belong to an input this process
	// lost; its turn is not to be reported (status.FirstTurn).
	status.VoidUnconfirmedFirstTurns()
	// A create that failed after arming its ledger left it behind; no session reads it.
	if n := sessionx.SweepFirstTurnOrphans(); n > 0 {
		log.Printf("first-turn: removed %d ledger(s) of creates that left no session", n)
	}
	// The text of prompts sent into sessions that are gone for good (#7469). The second part reads
	// the trash, which can be large, so it does not hold up the start.
	if err := sessionx.ClearStagedInjections(); err != nil {
		log.Printf("injected prompts: could not remove an unfinished copy: %v", err)
	}
	go sweepOrphanInjections()
	teamsx.CloseRuns()
	go teamsx.WatchRuns(context.Background())
	if n := sessionx.RecoverPendingInitialPrompts(); n > 0 {
		log.Printf("initial-prompt: %d pending delivery(ies) from the previous process marked unknown", n)
	}
	// A move the previous process committed but did not finish (ADR 0115 decision 11.5): its
	// source may still be running and its peer messages still spooled.
	if n := sessionx.RecoverMoves(); n > 0 {
		log.Printf("move: finished %d move(s) the previous process had committed", n)
	}
	// A route switch the previous process left half-done (ADR 0128 decision 10): rolled back or
	// completed from its persisted step.
	if n := sessionx.RecoverRouteSwitches(); n > 0 {
		log.Printf("route-switch: settled %d switch(es) the previous process had left", n)
	}
	// The image studios: install the store, settle a binding written on one side only, and give
	// every press the previous process left without a result one (ADR 0100 decisions 2 and 9).
	imagegen.StartStudios()
	// Codex sessions use a shared local app-server when available (from P3 on, the
	// RuntimeSupervisor in codex.Serve() owns the daemon). AF attaches a read-only
	// observer per loaded thread: compaction state, rate limits, and the model-switch
	// observation log (docs/log/27 P1).
	// This does NOT wake the daemon (docs/log/27 §7 addendum): demand — a managed Resume
	// or a TUI launch — wakes it, and it folds away once demand stays at zero. All that is
	// installed here is the seam and the observer.
	startCodexAppServer()
	// Reconnect managed sessions (docs/log/27 P2: opencode / P3: codex) so an Agent
	// restart feels like the tmux tui sessions surviving one (§6, reconciliation). Ensure
	// starts a runtime if one is needed; with no managed metadata this is an immediate
	// no-op.
	//
	// Held inputs no start will deliver are swept before reconciliation delivers the rest
	// (#1255): a crash can leave them behind a deleted or archived session. The drop hook goes
	// in first, so an operator or scheduled prompt swept here is reported (#1257).
	sessionx.InstallHeldDropHook()
	sessionx.InstallProjectBlock()
	sessionx.WireProjectPrompts()
	memoryx.ProjectExists = projectx.Exists
	memoryx.ListedRepos = func(ctx context.Context, project string) (out []memoryx.ListedRepo) {
		for _, c := range projectx.ListedCopies(ctx, project) {
			out = append(out, memoryx.ListedRepo{Dir: c.Dir, Still: c.Still})
		}
		return out
	}
	agents.SweepHeld()
	// Peer messages waiting for a user's answer (#1031) get their delivery loops back.
	sessionx.ResumePendingPeers()
	// Siblings still to be told that a session was started in their working copy (#5453).
	sessionx.ResumeSharedCopyNotices()
	// A plan auto-review round that died between its claim and its reject is ended with a reason (#2810).
	sessionx.RecoverPlanAutoInflight()
	// In the background, because shelving can wait on the Control Plane. The reconcile below does
	// not depend on it: a session still to settle is refused either way.
	go gitx.RetryUnfinishedDeletes()
	// Started in internal/kinds order (managedLifecycles).
	for _, lc := range managedLifecycles() {
		go lc.Reconcile("agent boot")
	}
	// Assistant-conversation slugs (docs/log/38 assistant triggering): stamp "a…" slugs onto
	// conversations created before the field existed, so schedules/operator tools can
	// address every conversation. One-time per store state; cheap when nothing to do.
	go chatx.BackfillConvSlugs()
	// Databases the member asked to have running (ADR 0086). Only starts what is
	// already installed and marked, so this is a no-op on a workspace that has
	// never used one.
	go afdb.Autostart("agent boot")
	// Old copilot / cursor versions that earlier installs left in home.
	go pruneOldCLIVersionsAtBoot()
	// Throwaway chromium profiles, orphaned ~/.af-work dirs, superseded node / kiro versions.
	go pruneLeftoversAtBoot()
	go pruneLeftoversDaily(leftoverInterval, nil) // nil stop: runs for the life of the Agent
	// Home low: drop old Go build-cache entries (#4560).
	go gocachetrim.Run(goBuildCacheDir, goBuildCacheAllowed, nil)

	mux := buildMux()

	// Translate the runtime's stop signal (SIGTERM from docker stop / ECS task
	// stop) into a graceful in-container shutdown before the SIGKILL deadline.
	watchShutdownSignals()

	// Keep origin refs fresh in the background so repo rows can badge
	// "origin advanced" without a manual fetch (fetch_loop.go).
	startAutoFetch()

	// Automatic agent-memory snapshots (docs/log/39 / ADR 0022 P1): store claude's and
	// codex's memory markdown into a bare repo as diffs. Driven by polling
	// (memory_trigger.go), committing only when the changes have gone quiet and the
	// session in question is not running. AF_MEMORY_SNAPSHOT=off disables it.
	memoryx.StartMemorySnapshotLoop()
	// The Agent memory switch's import / write-back of claude's native memory (#1972). Level
	// triggered: starting it is what resumes a run a restart interrupted.
	memoryx.AutoSyncStart()
	// The memory consolidator (ADR 0130 decisions 6 and 7): off unless the member switched it on;
	// when on, it looks while the workspace is idle and only queues proposals for the member.
	memconsol.Configure(memconsol.Production())
	memconsol.Start(context.Background())
	// The scheduled lint --apply (ADR 0130 decision 5): its own switch (memoryLintSchedule, default
	// off) and window, no model; see internal/memlintsched.
	memlintsched.Start(context.Background(), memlintsched.Production())
	// The skill curator (#1562): off unless the member switched agentSkillCuration on; moves only
	// marked agent-authored skills, only while idle. See internal/skillcurator.
	skillcurator.Start(context.Background(), skillcurator.Deps{
		Enabled:  uiprefs.AgentSkillCuration,
		Activity: memconsol.SessionActivity,
		// The user skills root of every kind that has one; roots may repeat, the curator de-duplicates.
		Roots: func() []string { roots, _ := skillRoots(); return roots },
	})
	// The retired memory review's pending queue is exported once (ADR 0130 decision 2) and the
	// review's state removed. A failure leaves the queue where it is and is retried next start.
	if err := memreview.MigrateQueue(); err != nil {
		log.Printf("memory review: exporting the pending queue failed (retried at next start): %v", err)
	}

	// Automatic recovery of a claude session stopped by a rate limit (docs/log/47 §4-4):
	// dismiss the menu on its default ("wait for the reset") and hand the CP a one-shot
	// schedule that sends "continue" when the limit lifts. It has to work while nobody is
	// watching the screen, so it runs on its own loop rather than off the list polling.
	sessionx.StartRateLimitWatch()

	// Automatic resume from an abort that a retry fixes — a dropped connection, a
	// transient rate limit, the stream watchdog (docs/log/47 §4-6): the Agent itself sends
	// "continue" to a claude session whose transcript ends in a retryable abort. It works
	// for sessions with no assistant conversation too, and only reaches the assistant or
	// the user as a report when it gives up.
	sessionx.StartAbortResumeWatch()

	// Nudge a parent session once when it and all its live children have sat idle with nothing
	// in flight (stalled_tree.go). Its own loop: it must work while nobody has a screen open.
	sessionx.StartStalledTreeWatch()
	// Tell an agy session to continue once its background tasks have finished and it did not
	// start the follow-up turn itself (background_wake.go, #4581).
	sessionx.StartBackgroundWakeWatch()
	sessionx.StartPRFeedbackWatch()
	sessionx.StartWatchEngine()
	go assistmain.RunDay(context.Background()) // the Assistant's messages during the day (ADR 0159 decision 5)
	// A retire the previous process did not finish (marked, still running or not yet swept).
	go func() {
		time.Sleep(45 * time.Second) // after tmux and the drivers are up
		if n := sessionx.ReconcileRetired(context.Background()); n > 0 {
			log.Printf("retire: finished %d retire(s) the previous process had begun", n)
		}
	}()

	// Self-hosted inference engines (ADR 0071 P0): ask the CP which engines this deployment
	// runs and declare them in opencode's config, so `llamacpp/<model>` is in the launch
	// menu. In the background because it is a call out over the public hairpin and nothing
	// else waits on it; a deployment with no engines answers 404 and this is a no-op.
	go syncEngineProviders()

	// The Agent's own daily copy of the models.dev price catalog (Issue #972): the usage
	// estimates and the cheapest-model recommendation read it even where opencode never ran.
	// Best-effort and in the background; AF_MODELS_DEV_URL=off turns it off.
	startModelsDevRefresh()

	// Chat-bridge delivery loop (docs/log/37 P1): drains the on-disk queue that
	// notice.Put / record-exit enqueue into (possibly from hook subprocesses)
	// and pushes to the configured chat providers (Discord first).
	bridge.StartSender(notice.RequeueHeld)

	// Chat-bridge receive (docs/log/37 P2a): the Discord Gateway supervisor that routes the
	// bound user's thread replies back into sessions. No-op until a user opts into receive
	// (Discord.Receive) — bounds the WSS connection to opted-in users only.
	sessionx.StartBridgeReceiver()

	// Memory-pressure sampler (ADR 0120 phase 0): measure only, no behaviour change.
	// AF_MEM_PRESSURE=off disables it.
	mempressure.Start(addr)

	// af-db idle-stop: polls every 60 s and stops servers with no client backends for 30 min.
	afdb.StartIdleLoop()

	log.Printf("workspace-agent %s listening on %s", buildVersion, addr)
	warmAgentStatuses()
	go syncOpsAWSAtStart()
	go syncForgeCAAtStart()
	taskid.Start()
	if err := http.Serve(ln, httpx.LogRequests(httpx.Gzip(httpx.RequireToken(mux)))); err != nil {
		log.Fatal(err)
	}
}

// secretsKeyState is secrets.MigrateKey's answer at boot, secretsKeyNext whether the store is
// sealed under AF_SECRET_KEY_NEXT, and secretsKeyStart the nonce of the CP start that booted
// this Agent (AF_HOME_KEY_START), which ties the report to that start; all set before the
// listener serves.
var (
	secretsKeyState = secrets.KeyStateUnreadable
	secretsKeyNext  bool
	secretsKeyStart string
)

func handleHealth(w http.ResponseWriter, r *http.Request) {
	body := map[string]any{"ok": true, "secrets_key": secretsKeyState, "secrets_key_next": secretsKeyNext, "secrets_key_start": secretsKeyStart,
		// The CP hands a restricted member's create only to an Agent that reports this.
		"route_policy": routepolicy.EnforceCapability}
	if id := taskid.Current(); id != "" {
		body["task_id"] = id // optional: absent outside ECS and on an Agent older than this field
	}
	httpx.WriteJSON(w, http.StatusOK, body)
}

// --- small helpers ---

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
