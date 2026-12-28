package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/cronspec"
	"github.com/k-k1/agent-fleet/control-plane/internal/routepolicysrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Scheduled execution P2 (docs/log/38 + ADR0021): the real scheduleFirer that turns a
// due schedule into a running session. It fills the seam P1 left behind logFirer.
//
// Flow per fire:
//  1. resolve the schedule's owner membership -> *schedsrv.Workspace (runtime + records),
//     reusing the header-less MCP path (IdentityIDForMembership + CP.Resolve,
//     the same one the memo bridge flush uses).
//  2. apply the wake policy against the live workspace state (wake / skip / catch_up).
//  3. register a reaper keep-alive so scale-to-zero cannot stop the workspace out from
//     under the just-woken session (★1), released after a settle window.
//  4. wait for the Agent to become reachable, then inject a session via the Agent's
//     create_session REST (POST /sessions) with report_to + a deterministic idempotency
//     key. Completion rides docs/log/30 back to the operator conversation — no new report path.
//
// Deferred to later phases (kept explicit so the seam is honest): jitter / wake
// concurrency caps / rate-limit pre-checks / unattended-failure reporting are P4; the
// repo/worktree/new_branch -> Agent create fields and prompt-var whitelist validation
// are finalized alongside the operator MCP in P3. P2 injects the execution nucleus
// (kind/model/expanded-prompt/report_to/idempotency) and passes dir through verbatim.

type wakeFirer struct {
	cp schedsrv.CP
	// settle is how long the keep-alive is held after a fire so the reaper does not
	// reclaim the freshly-woken workspace before its session runs and reports (★1).
	settle time.Duration
	// readyTimeout bounds the wait for the Agent to come up after a wake.
	readyTimeout time.Duration
	// shelfTimeout bounds the archive-shelf lookup of a skipped reuse fire (0 = shelfLookupTimeout).
	shelfTimeout time.Duration
	// sessionReadyTimeout bounds the per-session input-readiness wait a reuse send makes
	// before typing (awaitSessionReady). Deliberately SEPARATE from readyTimeout: the two
	// wait for different things. readyTimeout covers a container boot (minutes on ECS),
	// while this one covers a CLI drawing its composer in an already-running container —
	// tying them together would make a wedged session hold a fire slot for the whole boot
	// budget, on a workspace that is demonstrably up.
	sessionReadyTimeout time.Duration
	// readyInterval is the poll gap for awaitSessionReady (0 -> 1s). Tests set it small.
	readyInterval time.Duration
	// releases counts keep-alive releases that are scheduled and not yet finished, so a
	// test can wait for their final presence write (waitReleases). Production never waits.
	releases sync.WaitGroup
}

// scheduleSessionReadyWait is the default sessionReadyTimeout: how long a reuse fire waits
// for its target session to become input-ready once the Agent is answering.
const scheduleSessionReadyWait = 90 * time.Second

const (
	codeWakeBookingInactive = "wake_booking_inactive"
	codeWakeRetryExpired    = "wake_retry_expired"
	// codeHomeOperationInProgress is package main's errCodeHomeOperationInProgress.
	codeHomeOperationInProgress = "home_operation_in_progress"
)

func newWakeFirer(cp schedsrv.CP, settle, readyTimeout time.Duration) *wakeFirer {
	return &wakeFirer{
		cp:                  cp,
		settle:              settle,
		readyTimeout:        readyTimeout,
		sessionReadyTimeout: scheduleSessionReadyWait,
	}
}

// pendingLimitResumeID asks an already-running workspace for its own episode record.
// The schedule token is shared by session processes, so a booking retry cannot supply this ID.
func (f *wakeFirer) pendingLimitResumeID(ctx context.Context, membershipID, target string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, active, err := f.cp.Store().GetMembershipByID(ctx, membershipID); err != nil || !active {
		return ""
	}
	ws, found, err := f.cp.Store().GetWorkspaceByMembership(ctx, membershipID)
	if err != nil || !found {
		return ""
	}
	rt := f.cp.ReadRuntime(ws)
	if rt.State(ctx) != "running" {
		return ""
	}
	b, code, err := f.agentReq(ctx, rt, http.MethodGet, "/sessions/"+url.PathEscape(target)+"/status?limit_resume=1", nil)
	var reply struct {
		Name string `json:"name"`
		ID   string `json:"pendingLimitResumeId"`
	}
	if err != nil || code != http.StatusOK || json.Unmarshal(b, &reply) != nil || reply.Name != target {
		return ""
	}
	return reply.ID
}

func (f *wakeFirer) fire(ctx context.Context, sch store.Schedule, slot time.Time) (string, string, error) {
	// A kind the Agent does not register is refused before the Workspace is woken for it. A row
	// saved before create/update validated agent_kind can still carry one; it used to launch
	// claude silently. An assistant fire ignores agent_kind.
	wakeOnly := sch.SessionMode == scheduleModeWake
	if sch.SessionMode != "assistant" && !wakeOnly {
		if err := agentkinds.CheckCreateKind(agentkinds.InjectKind(sch.AgentKind)); err != nil {
			return "", "", fmt.Errorf("schedule agent_kind: %w", err)
		}
	}
	// The route is judged again for the same reason: a row saved before create/update checked
	// it, or one the snapshot has since stopped accepting, must not wake a Workspace to run on
	// the default route instead. This is the one entry every fire passes through: a new session,
	// a reused one's recreate and a rotation all create from here on.
	if code, err := scheduleRouteError(sch.AgentKind, sch.Route, sch.RouteConnection, sch.SessionMode); err != nil && !wakeOnly {
		return "", "", fmt.Errorf("schedule route (%s): %w", code, err)
	}
	// A provided route is judged at the fire, not at save: a budget used up this month or a
	// grant switched off refuses this run, and a later month's run may pass (ADR 0129 D3).
	if sch.SessionMode != "assistant" && !wakeOnly {
		if aerr := f.cp.ProvidedRouteRefusal(ctx, sch.MembershipID, sch.Route); aerr != nil {
			return "", "", fmt.Errorf("schedule route (%s): %s", aerr.Code, aerr.Message)
		}
		// The credential policy at the fire (ADR 0138 D12): a tightening after the save refuses
		// this run, and the failed run notifies the member (notifyOutcome). The Agent judges
		// again, an empty selection included.
		if aerr := f.cp.RoutePolicyRefusal(ctx, sch.TenantID, sch.Route); aerr != nil {
			// The policy is being replaced by a newer Control Plane (a rollover): retry the same slot.
			if aerr.Code == routepolicysrv.CodePolicyUnconfirmed {
				return "", "", retryableFireErr(fmt.Errorf("schedule route (%s): %s", aerr.Code, aerr.Message))
			}
			return "", "", fmt.Errorf("schedule route (%s): %s", aerr.Code, aerr.Message)
		}
	}
	// 1. membership -> resolved (no gateway headers; the MCP/memo-bridge path).
	identityID, ok, err := f.cp.Store().IdentityIDForMembership(ctx, sch.MembershipID)
	if err != nil {
		return "", "", fmt.Errorf("resolve identity: %w", err)
	}
	if !ok {
		// Soft outcome: the membership was revoked. Record it (not an error) so the
		// ledger advances and the operator can see why nothing ran.
		return statusMembershipInactive, "", nil
	}
	res, aerr := f.cp.Resolve(ctx, identityID, sch.MembershipID)
	if aerr != nil {
		if aerr.Code == "forbidden_tenant" {
			return statusMembershipInactive, "", nil
		}
		return "", "", fmt.Errorf("resolve membership: %s", aerr.Message)
	}

	return f.fireResolved(ctx, res, sch, slot, wakeOnly)
}

func (f *wakeFirer) fireResolved(ctx context.Context, res *schedsrv.Workspace, sch store.Schedule, slot time.Time, wakeOnly bool) (string, string, error) {
	// 2. wake policy vs live state.
	state := res.RT.State(ctx)
	shouldWake, soft := wakeDecision(state, sch.WakePolicy)
	if soft != "" {
		return soft, "", nil
	}
	// 3. keep-alive: hold a tier-2 pseudo-connection so the reaper cannot stop this
	//    workspace while the session runs; release after the settle window (★1). The
	//    settle grace also covers auto-turn follow-ups and a user opening the Console
	//    right after. A workspace that was already running before this fire is left to
	//    the reaper's normal timeout (we still hold+release, which only defers it).
	//
	//    Armed BEFORE the wake, not after: a start that overruns its health budget used
	//    to return early from here, leaving a container that was still coming up with no
	//    keep-alive at all — the reaper could then reclaim the very workspace this fire
	//    had just booted. Holding it across the start closes that window, and the
	//    AfterFunc release runs on every path (including the early returns below).
	releasePresence, presenceErr := f.cp.TrackConnection(ctx, res.WS.ID)
	if presenceErr != nil {
		if errors.Is(presenceErr, agentsession.ErrWorkspaceStopping) {
			if wakeOnly {
				return "skipped_stopped", "", retryableFireErr(presenceErr)
			}
			return "skipped_stopped", "", nil
		}
		return "", "", presenceErr
	}
	f.scheduleRelease(releasePresence)
	if wakeOnly && !shouldWake {
		// The Agent fires the timer itself; keep it alive until it has had time to do so.
		return statusWakeRunning, "", nil
	}

	var wakeErr error
	if shouldWake {
		var allowed func(context.Context) *schedsrv.APIError
		if wakeOnly {
			allowed = func(ctx context.Context) *schedsrv.APIError {
				// The retry can expire while it waits for a fire slot or the start fence.
				if wakeRetryPending(sch) && !time.Now().Before(slot.Add(scheduleRetryWindow)) {
					return &schedsrv.APIError{Status: http.StatusConflict, Code: codeWakeRetryExpired, Message: "wake retry window elapsed"}
				}
				return f.checkWakeBooking(ctx, sch)
			}
		}
		if aerr := f.cp.StartUnattended(ctx, res, allowed); aerr != nil {
			if wakeOnly {
				switch aerr.Code {
				case codeWakeBookingInactive:
					return statusWakeCancelled, "", nil
				case codeWakeRetryExpired:
					return sch.LastStatus, "", nil
				case "quota_workspaces":
					return "skipped_quota", "", retryableFireErr(errors.New(aerr.Message))
				case "workspace_operation_in_progress", codeHomeOperationInProgress:
					return "skipped_" + aerr.Code, "", retryableFireErr(errors.New(aerr.Message))
				}
			}
			if aerr.Code == "quota_workspaces" {
				return "skipped_quota", "", nil // soft: tenant is at its running cap
			}
			// NOT fatal on its own. A readiness overrun is no longer reported as a start
			// failure at all (runtime_health.go), so this now only catches real ones —
			// but the tolerance stays: the very next step polls the Agent patiently for
			// readyTimeout, and a start error that the Agent then contradicts by coming
			// up must not lose the fire. Remember the error and let awaitAgentReady
			// adjudicate: if the Agent does come up, the fire proceeds; if it does not,
			// the failure below reports both causes.
			wakeErr = fmt.Errorf("wake: %s", aerr.Message)
		}
	}

	// 4. wait for the Agent, then inject.
	//
	// A failure HERE is retryable and is marked as such: nothing has been delivered yet,
	// so re-running this same slot cannot double-deliver, and on a substrate whose boot
	// time is measured in minutes (ecs-ec2) the workspace this fire just woke is usually
	// answering a tick or two later. Past this point the fire has started talking to the
	// Agent and a retry could duplicate a prompt, so nothing below is retryable.
	if err := f.awaitAgentReady(ctx, res.RT); err != nil {
		if wakeErr != nil {
			return "", "", retryableFireErr(fmt.Errorf("%w (after %v)", err, wakeErr))
		}
		return "", "", retryableFireErr(fmt.Errorf("agent not ready: %w", err))
	}
	// A restricted member's run goes only to an Agent that enforces the credential policy (D12,
	// Upgrade). Nothing has been delivered, and a restart of the Workspace upgrades the Agent.
	if sch.SessionMode != "assistant" && !wakeOnly {
		if aerr := f.cp.AgentPolicyRefusal(ctx, sch.TenantID, agentkinds.InjectKind(sch.AgentKind), res.RT); aerr != nil {
			return "", "", fmt.Errorf("schedule route (%s): %s", aerr.Code, aerr.Message)
		}
	}
	if wakeErr != nil {
		// The start reported failure but the Agent is up — it was only slow. Finish the
		// bookkeeping ensureWorkspaceStarted skipped on its error path, so the workspace
		// is not left recorded as stopped while it is serving this fire.
		if wakeOnly {
			// Stop can run while readiness is being polled. Repair the state only
			// under the same fence and while this wake still owns its booking.
			_ = f.cp.UnderLifecycle(ctx, res, func(ctx context.Context) *schedsrv.APIError {
				if aerr := f.checkWakeBooking(ctx, sch); aerr != nil {
					return aerr
				}
				f.recordWakeRecovery(ctx, res.WS.ID, sch.ID)
				return nil
			})
		} else {
			f.recordWakeRecovery(ctx, res.WS.ID, sch.ID)
		}
	}
	if wakeOnly {
		// Up and answering is all a wake is for: no prompt, no message to the Agent. On start the
		// engine fires every time watch that fell due from its own store.
		return statusWakeFired, "", nil
	}
	// session_mode=assistant: run one assistant-chat turn
	// instead of driving a session.
	if sch.SessionMode == "assistant" {
		return f.fireAssistant(ctx, res, sch, slot)
	}
	// session_mode=reuse (P6): send into the long-lived session instead of creating one.
	if sch.SessionMode == "reuse" {
		return f.fireReuse(ctx, res, sch, slot)
	}
	// The clock of a permission to post starts here and not at the wake. Nothing was delivered yet,
	// so a store that does not answer is worth the same slot again.
	mayPost, err := f.cp.Store().OpenTeamsRun(ctx, sch, store.TeamsSlot(slot), time.Now())
	if err != nil {
		return "", "", retryableFireErr(fmt.Errorf("open its Teams run: %w", err))
	}
	teamsNote, teamsSelf := "", false
	if mayPost {
		p, ok, err := f.cp.Store().GetTeamsPermission(ctx, sch.ID, sch.MembershipID)
		if err != nil {
			return "", "", retryableFireErr(fmt.Errorf("read its Teams permission: %w", err))
		}
		if ok {
			teamsNote, teamsSelf = teamsRunNote(p), p.Self()
		}
	}
	session, err := f.injectSession(ctx, res.RT, buildInjectBodyFor(sch, slot, teamsNote, teamsSelf))
	if err != nil {
		return "", "", fmt.Errorf("inject: %w", err)
	}
	if mayPost {
		// The same slot again finds the same session by its idempotency key, and binds that.
		if session == "" {
			return "", "", retryableFireErr(errors.New("the Agent's answer named no session for a run that may post to Teams"))
		}
		if err := f.cp.Store().BindTeamsRun(ctx, sch.ID, store.TeamsSlot(slot), session); err != nil {
			return "", "", retryableFireErr(fmt.Errorf("bind its Teams run: %w", err))
		}
	}
	return "fired", session, nil
}

// checkWakeBooking runs under the start fence. Stop and retries both change the
// durable booking, so a scheduler's cached due list cannot authorize a start.
func (f *wakeFirer) checkWakeBooking(ctx context.Context, sch store.Schedule) *schedsrv.APIError {
	row, ok, err := f.cp.Store().GetSchedule(ctx, sch.ID)
	if err != nil {
		return scheduleErr(internalErr(err))
	}
	if !ok || !row.Enabled || !isWakeSchedule(row) || row.Spec != sch.Spec || row.NextRun != sch.NextRun {
		return &schedsrv.APIError{Status: http.StatusConflict, Code: codeWakeBookingInactive, Message: "wake booking is no longer due"}
	}
	return nil
}

func (f *wakeFirer) recordWakeRecovery(ctx context.Context, workspaceID, scheduleID string) {
	log.Printf("scheduler: %s recovered — agent became ready after the start deadline (schedule %s)", workspaceID, scheduleID)
	_ = f.cp.Store().SetWorkspaceState(ctx, workspaceID, "running")
	_ = f.cp.TouchWorkspace(ctx, workspaceID)
}

// scheduleRelease drops the keep-alive after the settle window. time.AfterFunc runs on
// its own goroutine so the fire path does not block; doneConn is safe on an already-
// gone workspace (it only decrements a positive counter).
func (f *wakeFirer) scheduleRelease(release func()) {
	settle := f.settle
	if settle <= 0 {
		settle = 5 * time.Minute
	}
	f.releases.Add(1)
	time.AfterFunc(settle, func() {
		defer f.releases.Done()
		release()
	})
}

// waitReleases blocks until every scheduled release has run, final presence write included.
// A test with a short settle calls it before its database goes away: the release writes
// workspace activity in a transaction, and closing a pool does not stop a transaction that
// is already in flight, so a drop of the schema under it can deadlock (SQLSTATE 40P01).
// With the default 5-minute settle this would block for that long; production never calls it.
// Call it only after every caller of scheduleRelease has returned: a Wait that sees a zero
// counter returns at once, and an Add after it would again race the drop.
func (f *wakeFirer) waitReleases() { f.releases.Wait() }

// awaitAgentReady polls the Agent's session list until it responds or readyTimeout
// elapses — a just-started container's Agent needs a moment before it accepts a create.
//
// ⚠️ The clock starts HERE, at the wake, not at the runtime's own notion of "Start".
// On ecs-ec2 a stopped slot's StartInstances / ECS registration / home mount all run in
// the adapter's BACKGROUND convergence (place.deferred) and Start returns immediately, so
// roughly 20 seconds of the boot are already spent before the adapter's "Agent healthy Ns
// after Start" clock even begins. A budget picked against that number is ~20s tighter than
// it reads (measured on the acrt deployment: a fire that logged "healthy 73s after Start"
// was 93.8s after the wake, and was dropped by the old 90s budget).
func (f *wakeFirer) awaitAgentReady(ctx context.Context, rt runtime.Runtime) error {
	deadline := time.Now().Add(f.readyTimeout)
	if f.readyTimeout <= 0 {
		deadline = time.Now().Add(runtime.AgentBootBudget)
	}
	var lastErr error
	for {
		if _, err := f.cp.AgentSessions(ctx, rt); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for agent: %w", lastErr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// injectSession POSTs a create_session to the Agent (same REST the Console/MCP use) and
// returns the created session's name so the run history can link to it. The idempotency
// key collapses a retry onto the first session, and the Agent replays that session's wire
// body verbatim, so the returned name is stable across a CP restart that re-fires the slot.
func (f *wakeFirer) injectSession(ctx context.Context, rt runtime.Runtime, body []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", rt.Endpoint()+"/sessions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := f.cp.AgentClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return "", fmt.Errorf("agent create_session %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	// The response is the wire session; pull its name (best-effort — a fire whose session
	// name we cannot parse still counts as fired, it just has no history link).
	var created struct {
		Name string `json:"name"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	_ = json.Unmarshal(b, &created)
	return created.Name, nil
}

// --- pure helpers (unit-tested) -------------------------------------------------

// wakeDecision maps the live workspace state + policy to (shouldWake, softStatus).
// A non-empty softStatus means "do not run, record this status and advance" — used
// when the policy declines to wake a stopped workspace. A running workspace always
// proceeds (shouldWake=false, soft=""), regardless of policy.
func wakeDecision(state, policy string) (shouldWake bool, softStatus string) {
	if state == "running" {
		return false, ""
	}
	// starting: a launch is already converging; treat like a wake in progress and let
	// the readiness wait catch up rather than double-driving Start.
	switch policy {
	case "skip":
		return false, "skipped_stopped"
	default: // "wake" (default) and "catch_up" both bring it up. The catch_up vs skip
		// distinction on missed slots is moot here because the ledger already collapses
		// a backlog to a single fire (advanceNextRun uses now).
		return true, ""
	}
}

// scheduleSource is the injection-origin tag stamped on every prompt this scheduler
// delivers (create initial_prompt and reuse /input), so the mirror can badge the turn
// as schedule-driven — and tell a run-now (manual fire) from a timed one. The
// Agent whitelists these values (session_injections.go injectionSource).
func scheduleSource(sch store.Schedule) string {
	if sch.ManualFirePending {
		return "schedule-manual"
	}
	return "schedule"
}

// scheduleReportTo is the docs/log/30 report_to target for a fire: the owner conversation
// when the schedule opted into completion reports (report=true), empty otherwise — an
// empty report_to disables the report obligation on the Agent side, so the default is
// a silent fire (the run history / failure notifications still surface it).
func scheduleReportTo(sch store.Schedule) string {
	if sch.Report {
		return sch.OwnerConv
	}
	return ""
}

// scheduleDelivery is the per-run delivery instruction the Agent attaches to the run's
// instruction row (#1560), or nil when the schedule asks for nothing beyond today's report —
// then the body is exactly what it was before delivery targets existed, and the Agent
// handles the run as it always has. Targets is empty when report is off: a silent schedule
// still needs the row, to recognise the sentinel and keep its answer out of the
// notifications.
func scheduleDelivery(sch store.Schedule) map[string]any {
	targets := scheduleTargets(sch.DeliverTo)
	legacy := len(targets) == 1 && targets[0] == scheduleTargetOperator
	if !sch.Silent && (!sch.Report || legacy) {
		return nil
	}
	if !sch.Report {
		targets = []string{}
	}
	return map[string]any{
		"schedule_id": sch.ID, "targets": targets, "silent": sch.Silent,
		"label": sch.SpecLabel,
	}
}

// scheduleReportToFor is scheduleReportTo once delivery targets exist: the owner
// conversation is the report_to only when the operator is one of the targets.
func scheduleReportToFor(sch store.Schedule) string {
	if !scheduleHasTarget(sch, scheduleTargetOperator) {
		return ""
	}
	return scheduleReportTo(sch)
}

// scheduleSilentNote tells the agent about the sentinel. Only a schedule that enables it
// carries the note: an agent that has never heard of [SILENT] cannot answer with it by
// accident. Bilingual for the reason selfReportHintLine gives (the Agent's af_report note).
const scheduleSilentNote = "[agent-fleet] これは定時実行です。作業の結果、伝えるべきことが何も無ければ、最後の返答を " +
	scheduleSilentSentinel + " の 1 語だけにしてください（その場合は誰にも届けません）。" +
	"伝えることがあれば普段どおり答えてください。この注記自体への返答は不要で、回答の言語も変えないでください。 / " +
	"This is a scheduled run. If, once the task is done, there is nothing worth reporting, make your final reply exactly " +
	scheduleSilentSentinel + " and nothing else (it is then delivered to no one). Otherwise answer as usual. " +
	"No reply to this note is needed; keep your output language unchanged."

// schedulePrompt is the prompt a session-driving fire delivers: the expanded prompt, after
// the silent note when the schedule enables the sentinel.
func schedulePrompt(sch store.Schedule, slot time.Time) string {
	p := expandSchedulePrompt(sch, slot)
	if sch.Silent {
		return scheduleSilentNote + "\n\n" + p
	}
	return p
}

// teamsRunNote tells the agent that its run may post, where and how often. It names the destination by
// ids only: the names are text from Teams, which anybody there can write.
func teamsRunNote(p store.TeamsPermission) string {
	if p.Self() {
		return fmt.Sprintf("[agent-fleet] この定時実行の結果は、Microsoft Teams の本人のチャット（自分宛て）に送ることになっています。teams の send_to_self で、確認なしで %d 件まで送れます。"+
			"送ることが無いと判断したら、最後に nothing_to_post を呼んでください。どちらもしないと失敗として扱われます。この注記自体への返答は不要で、回答の言語も変えないでください。 / "+
			"The result of this scheduled run is expected in the member's own Microsoft Teams chat with themselves. Send it with send_to_self of the teams server, without a confirmation, at most %d time(s). "+
			"If you decide that there is nothing to send, call nothing_to_post at the end. A run that does neither counts as failed. No reply to this note is needed; keep your output language unchanged.",
			p.PostsPerRun, p.PostsPerRun)
	}
	where := "team " + p.TeamID + ", channel " + p.ChannelID
	jaHow, enHow := "post_message（自分の投稿への返信は reply_to_thread）", "post_message (reply_to_thread for replies under your own posts)"
	if p.RootID != "" {
		where += ", message " + p.RootID
		jaHow, enHow = "reply_to_thread", "reply_to_thread"
	}
	return fmt.Sprintf("[agent-fleet] この定時実行は、Microsoft Teams の決められた場所（%s）に、確認なしで %d 件まで投稿できます。投稿は teams の %s で行い、呼んだ時点で送信されます。"+
		"投稿することが無いと判断したら、最後に nothing_to_post を呼んでください。どちらもしないと失敗として扱われます。この注記自体への返答は不要で、回答の言語も変えないでください。 / "+
		"This scheduled run may post to one place in Microsoft Teams (%s) without a confirmation, at most %d time(s). Post with %s of the teams server; it is sent as soon as you call it. "+
		"If you decide that there is nothing to post, call nothing_to_post at the end. A run that does neither counts as failed. No reply to this note is needed; keep your output language unchanged.",
		where, p.PostsPerRun, jaHow, where, p.PostsPerRun, enHow)
}

// scheduleIdempotencyKey derives a deterministic create key from (schedule, slot) so a
// CP restart that re-fires the same slot collapses onto the first session via the
// Agent's create_session ledger (★4). The slot (not now) is the dedupe axis.
func scheduleIdempotencyKey(scheduleID string, slot time.Time) string {
	return "sch_" + scheduleID + "@" + slot.UTC().Format(time.RFC3339)
}

// buildInjectBody marshals the Agent create_session request for a scheduled fire.
func buildInjectBody(sch store.Schedule, slot time.Time) []byte {
	return buildInjectBodyFor(sch, slot, "", false)
}

// buildInjectBodyFor is buildInjectBody for a run that may post to Teams without a card, which
// teamsNote tells the agent; empty for any other run. teamsSelf: it posts to the member's own chat.
func buildInjectBodyFor(sch store.Schedule, slot time.Time, teamsNote string, teamsSelf bool) []byte {
	kind := agentkinds.InjectKind(sch.AgentKind)
	prompt := schedulePrompt(sch, slot)
	if teamsNote != "" {
		prompt = teamsNote + "\n\n" + prompt
	}
	body := map[string]any{
		"dir":             sch.Repo, // P2 verbatim passthrough; repo/worktree resolution is P3
		"kind":            kind,
		"model":           sch.Model,
		"initial_prompt":  prompt,
		"driver":          agentkinds.InjectDriver(kind),
		"report_to":       scheduleReportToFor(sch),
		"idempotency_key": scheduleIdempotencyKey(sch.ID, slot),
		"source":          scheduleSource(sch), // mirror badge: scheduled vs manual fire
		// stop_after_run (docs/log/85): the arm rides the create rather than a POST that
		// follows it, so it is on disk before the Agent delivers initial_prompt — an arm set
		// afterwards races the delivery, and a prompt arriving after an arm releases it.
		"stop_after_turn": sch.StopAfterRun,
		"schedule_id":     sch.ID, // see reuseSendBody
		"schedule_slot":   slot.UTC().Format(time.RFC3339),
	}
	if d := scheduleDelivery(sch); d != nil {
		body["schedule_delivery"] = d
	}
	if r := scheduleRouteBody(sch); r != nil {
		body["route"] = r
	}
	if teamsNote != "" {
		body["teams_run"] = true
		if teamsSelf {
			body["teams_self"] = true
		}
	}
	b, _ := json.Marshal(body)
	return b
}

// expandSchedulePrompt substitutes the fixed metadata template variables (ADR0021 §④”')
// into the prompt. Every value is deterministically computed by the scheduler from the
// fire slot and the schedule row — no user/report/external data is ever injected, so the
// prompt-injection surface stays zero. The one exception is {{gate.refs}} on a gated schedule:
// the matched item keys, each checked against a strict pattern (ADR 0021 addendum 2026-11-10).
// An undefined {{foo}} is passed through literally.
func expandSchedulePrompt(sch store.Schedule, slot time.Time) string {
	loc := cronspec.Location(sch.TZ)
	st := slot.In(loc)
	lastRun := ""
	if t, err := time.Parse(time.RFC3339, sch.LastRun); err == nil {
		lastRun = t.In(loc).Format("2006-01-02 15:04")
	}
	tz := sch.TZ
	if tz == "" {
		tz = "UTC"
	}
	pairs := []string{
		"{{date}}", st.Format("2006-01-02"),
		"{{time}}", st.Format("15:04"),
		"{{datetime}}", st.Format("2006-01-02 15:04 MST"),
		"{{tz}}", tz,
		"{{schedule_id}}", sch.ID,
		"{{schedule_label}}", sch.SpecLabel,
		"{{last_run}}", lastRun,
	}
	// {{gate.refs}} is the one variable that carries matched data, so it only exists on a gated
	// schedule and only as validated keys (gateRefs). On any other schedule it stays literal.
	if sch.GateKind != "" {
		pairs = append(pairs, "{{gate.refs}}", gateRefsText(sch))
	}
	return strings.NewReplacer(pairs...).Replace(sch.Prompt)
}

// logSchedulerFirerNote records once, at wiring time, which firer is active.
func logSchedulerFirerNote(f scheduleFirer) {
	if _, ok := f.(*wakeFirer); ok {
		log.Printf("scheduler: wake firer active (P2 — will wake + inject on due)")
	}
}
