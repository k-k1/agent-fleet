package schedsrv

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
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/cronspec"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedlimit"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Scheduled execution P6 (docs/log/38 + ADR0021): long-lived session reuse. When a schedule
// runs with session_mode=reuse the scheduler sends each fire's prompt into the SAME
// long-lived session (send_to_session) instead of creating a fresh one, so the
// conversation context carries across fires. Two shapes:
//
//   - pinned (reuse_target set): the operator names an existing session. The scheduler
//     sends there; the session's lifecycle is the user's. Rotation does not apply (we do
//     not retire a session the user owns). If the target is gone, missing_target_policy
//     decides recreate-and-adopt vs fail-and-notify.
//   - managed (reuse_target empty): the schedule owns a dedicated session it creates on
//     the first fire and rotates per the rotation policy (every_runs / after / calendar).
//
// The reuse ledger (reuse_session / reuse_started_at / reuse_run_count) tracks which real
// session is current, when it began, and its fire count since the last rotation. kind /
// model / dir come from the EXISTING session (not the schedule) once it exists, so a
// driver switch (★5 busy_switch) never happens in reuse — we never recreate to change it.

// fireReuse is the reuse counterpart of the new-session inject in fire(). It runs after
// the workspace is awake, the keep-alive is held, and the Agent is reachable, so it only
// has to pick/rotate the target session and deliver the prompt. It persists the reuse
// ledger itself (SetScheduleReuse); fireOne stamps the cron ledger afterward.
func (f *WakeFirer) fireReuse(ctx context.Context, res *Workspace, sch store.Schedule, slot time.Time) (string, string, error) {
	sessions, err := f.cp.AgentSessions(ctx, res.RT)
	if err != nil {
		return "", "", fmt.Errorf("list sessions: %w", err)
	}
	pinned := sch.ReuseTarget != ""
	loc := cronspec.Location(sch.TZ)

	// Effective current session name: the adopted reuse_session if we have one, else the
	// operator-named pinned target on its first fire.
	curName := sch.ReuseSession
	if curName == "" {
		curName = sch.ReuseTarget
	}
	cur := findSessionByName(sessions, curName)
	run, err := f.beginReuseRun(ctx, res.RT, curName)
	if err != nil {
		return "", "", err
	}
	if run.Paused {
		return statusProjectPaused, nameOf(cur), nil
	}

	// Rotation is managed-only: never retire a user-owned pinned session.
	rotated := false
	if cur != nil && !pinned && !run.OfProject && rotationDue(sch, slot, loc) {
		f.retireSession(ctx, res.RT, cur.Name)
		cur = nil
		rotated = true
	}

	if cur == nil {
		// (Re)create is required. A pinned schedule whose target is absent honors the
		// missing-target policy before creating a replacement. A session of a project never gets
		// one: it would work outside of the project, where a pause does not reach it (ADR 0158).
		if run.OfProject || pinned && reuseMissingPolicy(sch) == "fail" {
			// GET /sessions omits the shelf, so an archived target and a deleted one look the
			// same here; the member's next step differs (restore it, or point the schedule
			// elsewhere), so the skip says which.
			if f.sessionArchived(ctx, res.RT, curName) {
				return statusTargetArchived, "", nil
			}
			return "skipped_target_missing", "", nil
		}
		title := reuseCreateTitle(sch, pinned)
		name, cerr := f.createReuseSession(ctx, res.RT, sch, slot, title)
		if cerr != nil {
			return "", "", cerr
		}
		f.saveReuse(ctx, sch, name, slot.UTC().Format(time.RFC3339), 1)
		switch {
		case rotated:
			return "fired_rotated", name, nil
		case sch.ReuseSession != "":
			// We had an adopted session before but it was gone — this is a recreate.
			return "fired_recreated", name, nil
		default:
			return "fired", name, nil
		}
	}

	// The current session exists: apply overlap policy, then deliver. Link the run to it
	// even on an overlap skip so the history can open the busy session that deferred us.
	if err := reuseRouteMismatch(sch, cur); err != nil {
		return "", "", err
	}
	skip, derr := f.deliverReuse(ctx, res.RT, sch, cur, slot, run)
	if errors.Is(derr, errProjectPaused) {
		return statusProjectPaused, cur.Name, nil
	}
	if derr != nil {
		// A pause can stop the session where no request of the run meets it: while the run waits for
		// the session to become ready.
		if again, err := f.askReuseRun(ctx, res.RT, cur.Name, run); err == nil && again.Paused {
			return statusProjectPaused, cur.Name, nil
		}
		return "", "", derr
	}
	if skip != "" {
		return skip, cur.Name, nil
	}
	started := sch.ReuseStartedAt
	if started == "" {
		started = slot.UTC().Format(time.RFC3339)
	}
	f.saveReuse(ctx, sch, cur.Name, started, sch.ReuseRunCount+1)
	return "fired", cur.Name, nil
}

// statusTargetArchived is the run status of a fire skipped because its pinned target is on the
// archive shelf (missing_target_policy=fail). It is a soft skip like skipped_target_missing and
// notifies the same way.
const statusTargetArchived = "skipped_target_archived"

const (
	shelfLookupTimeout = 10 * time.Second
	shelfBodyCap       = 16 << 20
)

// sessionArchived reports whether the Agent's archive shelf holds a session called name. It is
// asked only after the live list lacked the name, and it answers false for anything it cannot
// establish (an old Agent without the route, an error, an unreadable body): the caller then
// records the plain "missing" status it recorded before the shelf was consulted.
func (f *WakeFirer) sessionArchived(ctx context.Context, rt runtime.Runtime, name string) bool {
	if name == "" {
		return false
	}
	// A short bound of its own: this lookup is an add-on to a skip that main records at once, so a
	// stalled shelf must not hold the tick (which waits for every fire) for the shared client's 2 min.
	limit := f.shelfTimeout
	if limit <= 0 {
		limit = shelfLookupTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rt.Endpoint()+"/sessions/archived", nil)
	if err != nil {
		return false
	}
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := f.cp.AgentClient().Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return false
	}
	// The whole body, then one decode: a stream cut mid-array, a read error after a complete first
	// object, or trailing garbage is not an answer, and neither is a body past the cap (not agentReq:
	// its 64 KiB cap would cut a long shelf and read as "not there").
	body, err := io.ReadAll(io.LimitReader(resp.Body, shelfBodyCap+1))
	if err != nil || len(body) > shelfBodyCap {
		return false
	}
	var env struct {
		Sessions []struct {
			Name string `json:"name"`
		} `json:"sessions"`
	}
	if json.Unmarshal(body, &env) != nil {
		return false
	}
	for _, s := range env.Sessions {
		if s.Name == name {
			return true
		}
	}
	return false
}

// deliverReuse resolves the overlap policy against the target's live state, then sends
// the prompt (resuming the session if it is stopped). A non-empty skipStatus means the
// overlap policy declined to deliver this fire (recorded, not an error).
func (f *WakeFirer) deliverReuse(ctx context.Context, rt runtime.Runtime, sch store.Schedule, target *agentsession.Session, slot time.Time, run reuseRun) (skipStatus string, err error) {
	body := reuseSendBody(sch, slot)
	alive := target.Alive
	if target.Alive && sessionBusy(target.State) {
		switch reuseOverlap(sch) {
		case "skip":
			return "skipped_overlap", nil
		case "restart":
			// Interrupt the running turn (disarm its now-superseded report), which leaves
			// the session stopped; the send below resumes it fresh.
			halt, _ := json.Marshal(map[string]bool{"disarm_report": true})
			hbody, hstatus, herr := f.agentReq(ctx, rt, http.MethodPost, run.on("/sessions/"+url.PathEscape(target.Name)+"/halt"), halt)
			if herr != nil {
				return "", fmt.Errorf("restart halt: %w", herr)
			}
			if pausedAnswer(hstatus, hbody) {
				return "", errProjectPaused
			}
			if hstatus >= 300 && hstatus != http.StatusNotFound {
				// Still running: the prompt would go into the turn it was to replace.
				return "", fmt.Errorf("restart halt %d: %s", hstatus, strings.TrimSpace(string(hbody)))
			}
			alive = false
		case "queue":
			// Fall through: POST /input to a working session queues it as steering.
		}
	}
	if serr := f.sendToSession(ctx, rt, target.Name, alive, body, run); serr != nil {
		return "", serr
	}
	if sch.StopAfterRun {
		f.armStopAfterRun(ctx, rt, target.Name, run)
	}
	return "", nil
}

// armStopAfterRun asks the Agent to fold this session away once the turn just delivered
// ends (docs/log/85). Only the reuse SEND path needs it — a fire that creates its session
// carries the arm in the create body instead.
//
// ★ It must run AFTER the send, never before: a prompt delivered to an armed session is
// exactly what releases the arm ("stop when you are done" is about the work in flight, and
// anything arriving afterwards is not part of it). Armed first, the fire's own prompt would
// cancel it.
//
// Best-effort by design. The prompt is already delivered, so failing the fire here would
// invite a retry that delivers it twice; the cost of the miss is a session that stays up
// until the ordinary idle timeout, which is the behaviour without the option at all.
func (f *WakeFirer) armStopAfterRun(ctx context.Context, rt runtime.Runtime, name string, run reuseRun) {
	body, _ := json.Marshal(map[string]bool{"on": true})
	_, status, err := f.agentReq(ctx, rt, http.MethodPost,
		run.on("/sessions/"+url.PathEscape(name)+"/stop-after-turn"), body)
	if err != nil || status >= 300 {
		log.Printf("scheduler: %s: could not arm stop_after_run (status %d): %v", name, status, err)
	}
}

// sendToSession delivers body to an existing session's /input, first confirming the
// session is actually input-ready — its composer is drawn, not a still-booting or zombie
// pane — so a typed prompt cannot silently vanish. It mirrors the Agent-side
// agentSendToSession contract (a session that stopped between the list read and the POST,
// 409 not_running, is resumed and retried) but adds the readiness gate on the ALREADY-ALIVE
// path too: /input types keystrokes into the pane and returns 200 regardless of whether
// the CLI can accept them, and the unattended cron has no human to notice a swallowed
// prompt. This is the sbk7oej silent-drop fix (docs/log/38 + ADR0021).
func (f *WakeFirer) sendToSession(ctx context.Context, rt runtime.Runtime, name string, alive bool, body []byte, run reuseRun) error {
	inputPath := run.on("/sessions/" + url.PathEscape(name) + "/input")
	if !alive {
		return f.resumeAndSend(ctx, rt, name, inputPath, body, run)
	}
	if err := f.awaitSessionReady(ctx, rt, name); err != nil {
		return err
	}
	respBody, status, err := f.agentReq(ctx, rt, http.MethodPost, inputPath, body)
	if err != nil {
		return err
	}
	if status == http.StatusConflict && respHasCode(respBody, "not_running") {
		// Stopped between the readiness check and this POST — resume and retry. Other
		// conflicts (e.g. question_pending) are real errors, not a reason to resend.
		return f.resumeAndSend(ctx, rt, name, inputPath, body, run)
	}
	if pausedAnswer(status, respBody) {
		return errProjectPaused
	}
	if quotaAnswer(status, respBody) {
		return retryableFireErr(startRefusalError(status, respBody))
	}
	if status >= 300 {
		return fmt.Errorf("send_to_session %d: %s", status, strings.TrimSpace(string(respBody)))
	}
	return nil
}

// codeQuotaSessions is the Agent's code for a start refused at the member's session limit.
const codeQuotaSessions = "quota_sessions"

// quotaAnswer reports the Agent's refusal at the member's session limit, from /start or from an
// input that would have started the session. Nothing was delivered, and a place can free up, so the
// fire is retried on the same slot: a booked resume must not be lost to it.
func quotaAnswer(status int, body []byte) bool {
	code, _ := agentError(body)
	return status == http.StatusTooManyRequests && code == codeQuotaSessions
}

// startOriginAutomaticQuery is how a start that fires by itself says so to the Agent (its
// StartOriginQuery). The Agent then records no act for it and refuses it on a retired session
// with 409 session_retired; a caller that says nothing is a person's start, which is what the
// Console's relay of the Start button must stay, and an older Agent ignores the parameter.
const startOriginAutomaticQuery = "?origin=automatic"

func (f *WakeFirer) resumeAndSend(ctx context.Context, rt runtime.Runtime, name, inputPath string, body []byte, run reuseRun) error {
	// The schedule fired by itself, so its start is automatic: a retired session stays stopped,
	// and the refusal (with its reason) is the run's recorded failure.
	startBody, status, err := f.agentReq(ctx, rt, http.MethodPost, run.on("/sessions/"+url.PathEscape(name)+"/start"+startOriginAutomaticQuery), nil)
	if err != nil {
		return fmt.Errorf("resume: %w", err)
	} else if pausedAnswer(status, startBody) {
		return errProjectPaused
	} else if quotaAnswer(status, startBody) {
		return retryableFireErr(startRefusalError(status, startBody))
	} else if status >= 300 {
		return startRefusalError(status, startBody)
	}
	// Wait for input-readiness (alive AND composer drawn), not mere aliveness: a freshly
	// resumed TUI has a pane before its composer is up, and a prompt typed into that boot
	// screen is lost while /input still returns 200 (the sbk7oej silent-drop — WS running,
	// session stopped, resumed at the fire). Mirrors the Agent's agentWaitSessionReady.
	if err := f.awaitSessionReady(ctx, rt, name); err != nil {
		return err
	}
	respBody, status, err := f.agentReq(ctx, rt, http.MethodPost, inputPath, body)
	if err != nil {
		return err
	}
	if pausedAnswer(status, respBody) {
		return errProjectPaused
	}
	if quotaAnswer(status, respBody) {
		return retryableFireErr(startRefusalError(status, respBody))
	}
	if status >= 300 {
		return fmt.Errorf("send after resume %d: %s", status, strings.TrimSpace(string(respBody)))
	}
	return nil
}

// startRefusalError is the failure of a refused resume: the status, the Agent's code and its
// message when the body carries them, so a run's recorded outcome (cut to 120 characters) says
// why, e.g. "resume 409 session_retired: this session was retired; ...".
func startRefusalError(status int, body []byte) error {
	code, message := agentError(body)
	switch {
	case code != "" && message != "":
		return fmt.Errorf("resume %d %s: %s", status, code, strings.TrimPrefix(message, code+": "))
	case code != "":
		return fmt.Errorf("resume %d %s", status, code)
	}
	return fmt.Errorf("resume %d", status)
}

// agentError reads the code and message of an Agent's refusal, "" for what the body does not carry.
func agentError(body []byte) (code, message string) {
	var b struct {
		Code  string `json:"code"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &b) != nil {
		return "", ""
	}
	if b.Error.Code != "" {
		return b.Error.Code, b.Error.Message
	}
	return b.Code, b.Error.Message
}

// createReuseSession creates the long-lived session for reuse and returns the Agent's
// assigned session name (stored in the reuse ledger so later fires find it). title lets a
// human recognize it in the Console; the idempotency key collapses a CP-restart re-fire.
func (f *WakeFirer) createReuseSession(ctx context.Context, rt runtime.Runtime, sch store.Schedule, slot time.Time, title string) (string, error) {
	body := buildReuseCreateBody(sch, slot, title)
	respBody, status, err := f.agentReq(ctx, rt, http.MethodPost, "/sessions", body)
	if err != nil {
		return "", err
	}
	if status >= 300 {
		return "", fmt.Errorf("create_session %d: %s", status, strings.TrimSpace(string(respBody)))
	}
	var wire struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(respBody, &wire); err != nil || wire.Name == "" {
		return "", fmt.Errorf("create_session: could not read session name from response")
	}
	return wire.Name, nil
}

// retireSession best-effort archives the outgoing managed session on rotation so it stops
// occupying a slot and lands in the cleanup machinery. A failure is logged, not fatal —
// the new session is created regardless.
func (f *WakeFirer) retireSession(ctx context.Context, rt runtime.Runtime, name string) {
	if _, _, err := f.agentReq(ctx, rt, http.MethodPost, "/sessions/"+url.PathEscape(name)+"/archive", nil); err != nil {
		log.Printf("scheduler: retire session %s: %v", name, err)
	}
}

// awaitSessionReady polls the session's /status until it reports input-ready (alive AND
// its composer is drawn — the Agent's sessionInputReady), or a deadline passes. This is
// the delivery precondition the old awaitSessionAlive missed: liveness ("a tmux pane
// exists") is not readiness ("the CLI can accept a prompt"), so a reuse send gated only on
// alive could type into a booting/zombie pane and lose the prompt while /input returned 200
// and reuse_run_count still advanced. A timeout surfaces as an error, so the fire is
// recorded "error:" and the operator is notified — never a bogus "fired" with an unadvanced
// session.
func (f *WakeFirer) awaitSessionReady(ctx context.Context, rt runtime.Runtime, name string) error {
	timeout := f.sessionReadyTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	interval := f.readyInterval
	if interval <= 0 {
		interval = time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		if ready, err := f.sessionReady(ctx, rt, name); err == nil && ready {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for session %s to become input-ready", name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// sessionReady reads the Agent's /status input-readiness for one session (alive && ready).
// A transport/HTTP/parse error is returned so the caller's poll can retry within its
// deadline rather than treating a hiccup as "not ready forever".
func (f *WakeFirer) sessionReady(ctx context.Context, rt runtime.Runtime, name string) (bool, error) {
	body, status, err := f.agentReq(ctx, rt, http.MethodGet, "/sessions/"+url.PathEscape(name)+"/status", nil)
	if err != nil {
		return false, err
	}
	if status >= 300 {
		return false, fmt.Errorf("status %d", status)
	}
	var st struct {
		Alive bool `json:"alive"`
		Ready bool `json:"ready"`
	}
	if err := json.Unmarshal(body, &st); err != nil {
		return false, err
	}
	return st.Alive && st.Ready, nil
}

// saveReuse persists the reuse ledger, logging (not failing the fire) on a write error —
// a lost ledger update at worst recreates the session on the next fire. sch is the row this fire
// read: a schedule pointed elsewhere since keeps the empty ledger that edit left.
func (f *WakeFirer) saveReuse(ctx context.Context, sch store.Schedule, session, startedAt string, runCount int) {
	if startedAtT, err := time.Parse(time.RFC3339, startedAt); err == nil {
		startedAt = startedAtT.UTC().Format(time.RFC3339)
	}
	saved, err := f.cp.Store().SetScheduleReuse(ctx, sch, session, startedAt, runCount, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		log.Printf("scheduler: save reuse ledger %s: %v", sch.ID, err)
	} else if !saved {
		log.Printf("scheduler: reuse ledger %s not saved: the schedule was retargeted or removed while it fired into %s", sch.ID, session)
	}
}

// agentReq performs one CP→Agent HTTP call and returns the response body + status. A
// transport error (err != nil) is distinct from an HTTP error status the caller
// interprets (e.g. 409 to trigger a resume).
func (f *WakeFirer) agentReq(ctx context.Context, rt runtime.Runtime, method, path string, body []byte) ([]byte, int, error) {
	return f.agentReqClient(ctx, f.cp.AgentClient(), rt, method, path, body)
}

// agentReqClient is agentReq with an explicit client — the assistant-turn fire
// passes AgentLongCallClient because its 8-minute ctx (not the shared 2-minute
// client timeout) is the intended bound.
func (f *WakeFirer) agentReqClient(ctx context.Context, cl *http.Client, rt runtime.Runtime, method, path string, body []byte) ([]byte, int, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rt.Endpoint()+path, rdr)
	if err != nil {
		return nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if rt.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+rt.Token())
	}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	return b, resp.StatusCode, nil
}

// --- pure helpers (unit-tested) -------------------------------------------------

// respHasCode reports whether an Agent JSON error body carries {"code": code}. Lets the
// reuse send distinguish a "stopped between check and POST" 409 (not_running -> resume and
// retry) from other conflicts (e.g. question_pending) that must surface as errors rather
// than trigger a spurious resend. Mirrors the Agent-side agentHTTPError.hasCode.
func respHasCode(body []byte, code string) bool {
	var b struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(body, &b) == nil && b.Code == code
}

// findSessionByName returns the session with the given name, or nil. An empty name never
// matches (a reuse schedule with no adopted session yet).
func findSessionByName(sessions []agentsession.Session, name string) *agentsession.Session {
	if name == "" {
		return nil
	}
	for i := range sessions {
		if sessions[i].Name == name {
			return &sessions[i]
		}
	}
	return nil
}

// sessionBusy reports whether a session's state means a turn is in flight, so a reuse send
// would overlap it (subject to overlap_policy).
func sessionBusy(state string) bool { return state == "working" || state == "question" }

// reuseOverlap returns the schedule's overlap policy, defaulting to skip.
func reuseOverlap(sch store.Schedule) string {
	if sch.OverlapPolicy == "" {
		return "skip"
	}
	return sch.OverlapPolicy
}

// reuseMissingPolicy returns the pinned-target-missing policy, defaulting to recreate.
func reuseMissingPolicy(sch store.Schedule) string {
	if sch.MissingTargetPolicy == "" {
		return "recreate"
	}
	return sch.MissingTargetPolicy
}

// reuseCreateTitle is the human-readable title for a reuse session the scheduler creates.
// A pinned recreate adopts the operator's target name so the replacement is recognizable;
// a managed session is titled from the label/id.
//
// The "定時: " prefix stays Japanese on purpose — do not "finish" it in an i18n sweep.
// It is the only thing marking a managed session as schedule-owned in the session list,
// which matters because rotation archives it (retireSession) and a session named only
// "毎朝レビュー" gives the user no warning of that. The turn-level origin badge
// (TurnSourceSchedule) covers the mirror, not the list. Translating the prefix in place
// would freeze the language into a stored, user-renameable name — the write-time locale
// resolution ADR 0033 rejected — and an English Console would still show the label in
// whatever language the operator wrote it. Removing the prefix needs a session-level
// origin field and a badge to replace it; until that exists, leaving it alone is the
// decision (2026-09-05).
func reuseCreateTitle(sch store.Schedule, pinned bool) string {
	if pinned {
		return sch.ReuseTarget
	}
	if sch.SpecLabel != "" {
		return "定時: " + sch.SpecLabel
	}
	return "定時: " + sch.ID
}

// reuseSendBody is the /input body for a reuse fire: the expanded prompt plus report_to
// (the operator conversation when report=true, else empty = no completion report).
// confirm exists because declaring "fired" on tmux keystroke success is not proof of
// delivery: a CLI that momentarily could not accept input (cold resume before slash
// commands register, a swallowed Enter) silently ate the prompt while the ledger recorded
// success.
// With confirm the Agent blocks until the prompt provably became a turn (a user line
// appended to the conversation log), self-heals once, and otherwise answers
// delivery_unconfirmed — which lands here as an error: status plus a notification,
// never a bogus "fired".
func reuseSendBody(sch store.Schedule, slot time.Time) []byte {
	body := map[string]any{
		"prompt":    schedlimit.DeliveryPrompt(sch, schedulePrompt(sch, slot)),
		"report_to": scheduleReportToFor(sch),
		"confirm":   true,
		"source":    scheduleSource(sch), // mirror badge: scheduled vs manual fire
		// The run's identity, so an Agent that drops the prompt before it runs can record
		// the run as not executed (#1257).
		"schedule_id":   sch.ID,
		"schedule_slot": slot.UTC().Format(time.RFC3339),
		// Whether the row is a usage-limit resume as this fire read it. The Agent refuses a cancelled
		// one, and an edit keeps both the id and maybe the text of a row a person made of it (#6993).
		"limit_resume": schedlimit.IsBooking(sch),
	}
	if d := scheduleDelivery(sch); d != nil {
		body["schedule_delivery"] = d
	}
	b, _ := json.Marshal(body)
	return b
}

// buildReuseCreateBody marshals the create_session body for a reuse session — the same
// fields as a new-mode fire plus a title so the created session is recognizable.
func buildReuseCreateBody(sch store.Schedule, slot time.Time, title string) []byte {
	kind := agentkinds.InjectKind(sch.AgentKind)
	body := map[string]any{
		"dir":             sch.Repo,
		"title":           title,
		"kind":            kind,
		"model":           sch.Model,
		"initial_prompt":  schedulePrompt(sch, slot),
		"driver":          agentkinds.InjectDriver(kind),
		"report_to":       scheduleReportToFor(sch),
		"idempotency_key": scheduleIdempotencyKey(sch.ID, slot),
		"source":          scheduleSource(sch), // mirror badge: scheduled vs manual fire
		"stop_after_turn": sch.StopAfterRun,    // docs/log/85 — see buildInjectBody
		"schedule_id":     sch.ID,              // see reuseSendBody
		"schedule_slot":   slot.UTC().Format(time.RFC3339),
	}
	if d := scheduleDelivery(sch); d != nil {
		body["schedule_delivery"] = d
	}
	if r := scheduleRouteBody(sch); r != nil {
		body["route"] = r
	}
	b, _ := json.Marshal(body)
	return b
}

// --- rotation ------------------------------------------------------------------

// rotationSpec is the parsed rotation policy (docs/log/38 P6). Triggers are OR-composed: any
// satisfied trigger rotates the managed session on the next fire. context_pct is reserved
// for a later best-effort usage trigger (running-only) and is ignored by rotationDue.
type rotationSpec struct {
	EveryRuns  int    `json:"every_runs"`
	After      string `json:"after"`
	Calendar   string `json:"calendar"`
	ContextPct int    `json:"context_pct"`
}

func (r rotationSpec) isEmpty() bool {
	return r.EveryRuns <= 0 && strings.TrimSpace(r.After) == "" && strings.TrimSpace(r.Calendar) == ""
}

// parseRotation parses the rotation JSON blob. An empty string is "no rotation".
func parseRotation(s string) (rotationSpec, error) {
	var r rotationSpec
	if strings.TrimSpace(s) == "" {
		return r, nil
	}
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		return rotationSpec{}, fmt.Errorf("rotation JSON: %w", err)
	}
	return r, nil
}

// validateRotation checks the rotation JSON at create/update (operator API). An empty
// string is valid (no rotation). every_runs must be non-negative, after must parse as a
// duration, and calendar must be one of the known granularities.
func validateRotation(s string) error {
	r, err := parseRotation(s)
	if err != nil {
		return err
	}
	if r.EveryRuns < 0 {
		return fmt.Errorf("rotation every_runs must be >= 0")
	}
	if strings.TrimSpace(r.After) != "" {
		if _, ok := parseRotateDuration(r.After); !ok {
			return fmt.Errorf("rotation after %q: want a duration like 7d, 12h, or 30m", r.After)
		}
	}
	if r.Calendar != "" && !oneOf(r.Calendar, "daily", "weekly", "monthly") {
		return fmt.Errorf("rotation calendar must be daily, weekly, or monthly")
	}
	return nil
}

// rotationDue reports whether the current managed reuse session should be retired before
// this fire. Deterministic triggers only (v1): every_runs (fires since last rotation),
// after (age of the current session), calendar (a boundary crossed). loc is the
// schedule's zone so calendar boundaries align to the user's week/day.
func rotationDue(sch store.Schedule, slot time.Time, loc *time.Location) bool {
	r, err := parseRotation(sch.Rotation)
	if err != nil || r.isEmpty() {
		return false
	}
	if r.EveryRuns > 0 && sch.ReuseRunCount >= r.EveryRuns {
		return true
	}
	started, perr := time.Parse(time.RFC3339, sch.ReuseStartedAt)
	if perr != nil {
		return false // no baseline yet — period/calendar cannot trigger
	}
	if d, ok := parseRotateDuration(r.After); ok && d > 0 && !slot.Before(started.Add(d)) {
		return true
	}
	if r.Calendar != "" && calendarCrossed(started.In(loc), slot.In(loc), r.Calendar) {
		return true
	}
	return false
}

// parseRotateDuration accepts a Go duration ("12h", "30m") or a whole-day form ("7d").
func parseRotateDuration(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if strings.HasSuffix(s, "d") {
		if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour, true
		}
		return 0, false
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d, true
	}
	return 0, false
}

// calendarCrossed reports whether slot falls in a later calendar bucket than started, for
// the given granularity. "weekly" uses ISO year-week, so a Monday boundary ("a new
// session each Monday") rotates whenever a fire lands in a new week.
func calendarCrossed(started, slot time.Time, calendar string) bool {
	switch calendar {
	case "daily":
		sy, sm, sd := started.Date()
		ty, tm, td := slot.Date()
		return sy != ty || sm != tm || sd != td
	case "weekly":
		sy, sw := started.ISOWeek()
		ty, tw := slot.ISOWeek()
		return sy != ty || sw != tw
	case "monthly":
		sy, sm, _ := started.Date()
		ty, tm, _ := slot.Date()
		return sy != ty || sm != tm
	default:
		return false
	}
}

// reuseRouteMismatch refuses, before anything is sent, a fire whose schedule names a route when
// the existing session it would send to does not demonstrably run on it (ADR 0128 decisions 3
// and 12). A prompt sent to a session on another route, or one whose route the Agent did not
// report, would run on that session's bill while the schedule says otherwise: a silently ignored
// selection. A schedule with no route sends exactly as before.
func reuseRouteMismatch(sch store.Schedule, cur *agentsession.Session) error {
	want := scheduleRouteBody(sch)
	if want == nil {
		return nil
	}
	if cur.Route == nil {
		return fmt.Errorf("schedule route %q: the session %s has no explicit route (or its Agent does not report one); a prompt is not sent to a session that is not on the schedule's route", want["route"], cur.Name)
	}
	if cur.Route.Route != want["route"] {
		return fmt.Errorf("schedule route %q: the session %s runs on %q", want["route"], cur.Name, cur.Route.Route)
	}
	if conn, _ := want["connection"].(string); conn != "" {
		// A bound reference ("SLOT@<key fingerprint>") names one key instance and has to match
		// exactly: the slot alone would let a schedule bound to one account's key run on
		// another's. A bare slot name means "the member's connection in that slot" and is
		// compared by slot.
		have := cur.Route.Connection
		// An AWS-profile connection is stored bound to the profile's identity
		// ("<id>@<region>#<fingerprint>", ADR 0128 P2b): a schedule naming the profile and region,
		// or the profile with an empty region (its own), matches the session it was bound from.
		if base, _, bound := strings.Cut(have, "#"); bound && !strings.Contains(conn, "#") {
			have = base
			if strings.HasSuffix(conn, "@") {
				have, _, _ = strings.Cut(base, "@")
				have += "@"
			}
		}
		if strings.Contains(conn, "@") {
			if conn != have {
				return fmt.Errorf("schedule route %q: the session %s runs on connection %q, not %q", want["route"], cur.Name, have, conn)
			}
		} else if slot, _, _ := strings.Cut(have, "@"); slot != conn {
			return fmt.Errorf("schedule route %q: the session %s runs on connection %q, not %q", want["route"], cur.Name, have, conn)
		}
	}
	return nil
}
