package schedsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/cronspec"
	"github.com/k-k1/agent-fleet/control-plane/internal/memosrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedlimit"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Scheduled execution (docs/log/38 + ADR0021). A single CP-resident goroutine — the
// counterpart to the reaper (reaper.go) — watches the wall clock and drives due
// schedules. It exists on the CP, not in the workspace, because the CP is the only
// thing alive while a workspace is stopped, and only the CP can wake it.
//
// This file is P1: the tick loop, the fire ledger (next_run bookkeeping), and the
// interval/once evaluator. The actual "wake the workspace and inject a session"
// is P2 and lives behind the Firer seam, so the skeleton is safe to run on
// its own — the default firer only logs and never touches a workspace.
//
// The cron evaluator and its TZ/DST semantics are internal/cronspec.

// Firer performs the side-effecting execution of a due schedule. P1 ships
// logFirer (no-op + log); P2 implements wake + create_session injection against this
// same interface. slot is the fire instant taken from next_run. The returned status
// is stamped into last_status (short token, e.g. "fired" / "skipped_rate_limited").
// session is the session the fire drove (created for session_mode=new, the reuse target
// for session_mode=reuse) so the run history can link to it; empty when nothing ran.
type Firer interface {
	Fire(ctx context.Context, sch store.Schedule, slot time.Time) (status, session string, err error)
}

// logFirer is the P1 default: it records that a schedule came due without waking any
// workspace, so the ledger advances and the loop can be exercised end-to-end before
// the P2 wake path exists.
type logFirer struct{}

func (logFirer) Fire(_ context.Context, sch store.Schedule, slot time.Time) (string, string, error) {
	log.Printf("scheduler: schedule %s due at %s (P1 no-op firer — wake/inject is P2; kind=%s repo=%s)",
		sch.ID, slot.UTC().Format(time.RFC3339), sch.AgentKind, sch.Repo)
	return "fired_noop", "", nil
}

// Store is the narrow store view the scheduler needs (docs/log/23 narrow view).
type Store interface {
	schedlimit.HeldStore
	ListDueSchedules(ctx context.Context, nowRFC string) ([]store.Schedule, error)
	RecordScheduleFire(ctx context.Context, id string, from store.ScheduleArm, lastRun, lastStatus, nextRun string, enabled bool, updatedAt string) (bool, error)
	HoldScheduleForRemoval(ctx context.Context, id, slot, lastRun, lastStatus, updatedAt string) (bool, error)
	ResumeScheduleHeldByRemoval(ctx context.Context, id, membershipID, nextRun, updatedAt string) (bool, error)
	GetMembershipByID(ctx context.Context, membershipID string) (store.MembershipView, bool, error)
	AppendScheduleRun(ctx context.Context, run store.ScheduleRun, keepN int) error
	// InsertNotification surfaces an unattended failure/skip in the notification center
	// (★3, P4) — WS-independent because the CP notification store is the durable sink.
	InsertNotification(ctx context.Context, n store.Notification) error
	// DeleteSchedule removes a spent hidden wake-only row (finishWake).
	DeleteSchedule(ctx context.Context, id, membershipID string) error
	RecordWakeAttempt(ctx context.Context, sch store.Schedule, lastRun, lastStatus, nextRun string, notice *store.Notification) (bool, error)
}

// scheduleRunKeep bounds the per-schedule run history (docs/log/38 P3 get_schedule_runs).
const scheduleRunKeep = 50

// RetryWindow is how long past its slot a fire may be re-attempted before the
// failure becomes final. It exists because "the workspace is not answering yet" is a
// STATE, not a verdict: the fire itself woke that workspace, and on ecs-ec2 the wake is
// minutes long and varies by tens of seconds run to run. Advancing the ledger on the first
// miss threw the whole slot away — for a daily cron, the whole day (measured: 3 of 5
// consecutive mornings on the acrt deployment, same workspace, same schedule).
//
// Bounded, because a retry re-wakes a stopped workspace: a workspace that can never come
// up must stop costing wakes and must surface as a failure instead of retrying forever.
const RetryWindow = 15 * time.Minute

// Retryable marks a fire error that may be re-attempted on a later tick. Only the
// firer may decide this, and only where NOTHING has been delivered yet — a retry after a
// prompt reached the Agent would duplicate it (assistant/reuse have no per-slot idempotency
// key). Everything past the readiness wait is therefore final by construction, except the binding
// of a run that may post to Teams: its create carries the key and finds the same session again.
type Retryable struct{ err error }

func (e Retryable) Error() string { return e.err.Error() }
func (e Retryable) Unwrap() error { return e.err }

func retryableFireErr(err error) error { return Retryable{err: err} }

// StatusMembershipInactive is the outcome the firer reports when the schedule's owner
// membership is no longer active (revoked / tenant access removed). It is durable, not a
// blip — the lookup succeeded and found no active membership — so fireOne disables the
// row on it rather than letting it no-op forever where nobody can see it.
const StatusMembershipInactive = "skipped_membership_inactive"

// JitterMax caps the deterministic per-schedule fire jitter (★2 thundering-herd
// → host-OOM mitigation). Set once at startup from AF_SCHEDULE_JITTER; 0 disables. A
// package global (not a param) so both initialNextRun and advanceNextRun apply it
// without threading config through the operator API. Defaults to 0 so unit tests that
// assert exact fire instants are unaffected.
var JitterMax time.Duration

// Running reports whether the CP scheduler goroutine was started this process
// (AF_SCHEDULER_INTERVAL > 0). The operator API reads it so create_schedule / run_now can
// warn that a definition will never fire on a deployment where the scheduler is disabled
// (the default) — otherwise those calls succeed silently and nothing ever runs. Set once
// at startup in main.go before the HTTP server serves; read-only afterward.
var Running bool

// scheduleJitter returns a stable offset in [0, JitterMax] derived from the
// schedule id, so many schedules aligned to the same wall-clock (e.g. everyone at 09:00)
// fire spread across a window instead of all waking at once. Deterministic — the same
// schedule always jitters by the same amount — so the deferral is reproducible across CP
// restarts.
//
// Jitter is applied as a FIRE-TIME GATE (see tick), not baked into next_run: next_run
// stays the nominal wall-clock instant, so the operator's read-back confirmation, the
// next_run_local display, and the {{time}} prompt variable all show the time the user
// actually asked for (09:00, not 09:01), and the idempotency slot stays the nominal
// instant. Keeping next_run nominal also makes the gate immune to an AF_SCHEDULE_JITTER
// change across a restart. jitterForSchedule limits it to cron (an interval is already
// spread by its own phase, and deferring it each period would drift it; a once is an
// exact user-chosen instant we must not move).
func scheduleJitter(scheduleID string) time.Duration {
	if JitterMax <= 0 || scheduleID == "" {
		return 0
	}
	maxSecs := int64(JitterMax / time.Second)
	if maxSecs <= 0 {
		return 0
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(scheduleID))
	return time.Duration(h.Sum64()%uint64(maxSecs+1)) * time.Second
}

// jitterForSchedule is the fire deferral applied to a due schedule: the deterministic
// per-id jitter for cron, zero for interval/once (which must fire on their exact slot).
func jitterForSchedule(sch store.Schedule) time.Duration {
	if sch.SpecKind != "cron" {
		return 0
	}
	return scheduleJitter(sch.ID)
}

type Scheduler struct {
	store    Store
	firer    Firer
	interval time.Duration
	// gateStore / gateRunner arm the gate step of a gated schedule (gate.go). Unset, a
	// gated schedule is never fired.
	gateStore  schedGateStore
	gateRunner schedGateRunner
	// queue is the message queues' work (internal/memosrv/delivery.go). Unset, the tick does none.
	queue memoQueueTick
	// assistant answers the Assistant's starts that are due (assistant_wake.go). Unset, none.
	assistant            func(context.Context, time.Time) []func(context.Context)
	PendingLimitResumeID func(context.Context, string, string) string
}

// WithAssistantWake has the tick start the workspaces that members allowed for the daily summary.
func (sc *Scheduler) WithAssistantWake(due func(context.Context, time.Time) []func(context.Context)) *Scheduler {
	sc.assistant = due
	return sc
}

func New(st Store, firer Firer, interval time.Duration) *Scheduler {
	if firer == nil {
		firer = logFirer{}
	}
	return &Scheduler{store: st, firer: firer, interval: interval}
}

func (sc *Scheduler) Run(ctx context.Context) {
	log.Printf("scheduler: interval=%s (P1 skeleton — firer=%T)", sc.interval, sc.firer)
	t := time.NewTicker(sc.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			sc.Tick(ctx)
		}
	}
}

// Tick fires every schedule that is due as of now, advancing each one's ledger.
func (sc *Scheduler) Tick(ctx context.Context) { sc.TickAt(ctx, time.Now().UTC()) }

// schedulerMaxConcurrentFires bounds how many due schedules fire in parallel per
// tick: enough that one cold wake (up to ~5 min) or assistant turn (up to ~8 min)
// no longer delays every other schedule until it finishes, small enough not to
// stampede the host with simultaneous container wakes.
const schedulerMaxConcurrentFires = 2 * memosrv.SendsPerTick

// TickAt is Tick with an injected clock so the jitter gate is unit-testable.
// Due schedules fire CONCURRENTLY (capped); the tick still waits for them all, so
// a schedule can never double-fire — the next tick only lists rows whose ledger
// this one has already advanced, or (RetryWindow) deliberately left where it
// was for a re-attempt, which cannot start until this tick's attempt has returned.
//
// The message queues ride the same tick (ADR 0137 section 6): their reconciliation runs first,
// bounded by its own deadline, and their sends take at most memosrv.SendsPerTick of the fire
// slots, after the schedules have been handed theirs.
func (sc *Scheduler) TickAt(ctx context.Context, now time.Time) {
	var sends []store.MemoDelivery
	var wakes []func(context.Context)
	if sc.queue != nil {
		sends = sc.queue.Settle(ctx, now)
		// The fires a queue makes by itself share the sends' part of the tick.
		if room := memosrv.SendsPerTick - len(sends); room > 0 {
			var fired []store.MemoDelivery
			fired, wakes = sc.queue.Dispatch(ctx, now, room)
			sends = append(sends, fired...)
		} else {
			_, wakes = sc.queue.Dispatch(ctx, now, 0)
		}
	}
	if sc.assistant != nil {
		wakes = append(wakes, sc.assistant(ctx, now)...)
	}
	if _, _, err := schedlimit.ReleaseHeld(ctx, sc.store, now, RetryWindow, sc.PendingLimitResumeID); err != nil {
		log.Printf("scheduler: release held usage-limit resumes: %v", err)
	}
	if st, ok := sc.store.(teamsPostSettler); ok {
		if err := st.SettleTeamsPosts(ctx, now); err != nil {
			log.Printf("scheduler: settle posts to Teams: %v", err)
		}
	}
	due, err := sc.store.ListDueSchedules(ctx, now.Format(time.RFC3339))
	if err != nil {
		log.Printf("scheduler: list due: %v", err)
		due = nil
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, schedulerMaxConcurrentFires)
	for _, sch := range due {
		// Jitter gate (★2): next_run is the nominal slot, but a cron fire is held back
		// by its deterministic per-id offset so aligned schedules (everyone at 09:00) do
		// not wake at once. A row stays "due" in the SQL sense but is skipped this tick
		// until now reaches slot+jitter; it fires on a later tick. interval/once have no
		// jitter so they fire immediately. A row with an unparseable next_run falls
		// through to fireOne (which defends with slot=now).
		if slot, err := time.Parse(time.RFC3339, sch.NextRun); err == nil {
			if now.Before(slot.Add(jitterForSchedule(sch))) {
				continue
			}
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(sch store.Schedule) {
			defer func() { <-sem; wg.Done() }()
			sc.fireOne(ctx, sch, now)
		}(sch)
	}
	for _, d := range sends {
		wg.Add(1)
		sem <- struct{}{}
		go func(d store.MemoDelivery) {
			defer func() { <-sem; wg.Done() }()
			sc.queue.Send(ctx, d)
		}(d)
	}
	for _, wake := range wakes {
		wg.Add(1)
		sem <- struct{}{}
		go func(wake func(context.Context)) {
			defer func() { <-sem; wg.Done() }()
			wake(ctx)
		}(wake)
	}
	wg.Wait()
}

// fireOne runs the firer for one due schedule then advances its ledger: last_run/
// last_status stamped, next_run recomputed (cron/interval) or cleared and the row
// disabled (a spent "once"). A firer error is recorded as an "error:" status but
// does not stop the ledger from advancing — otherwise a permanently failing schedule
// would re-fire every tick.
func (sc *Scheduler) fireOne(ctx context.Context, sch store.Schedule, now time.Time) {
	slot, err := time.Parse(time.RFC3339, sch.NextRun)
	if err != nil {
		slot = now // defensive: a corrupt next_run should not wedge the loop
	}
	if IsWake(sch) {
		sc.fireWake(ctx, sch, slot, now)
		return
	}
	// A gated schedule evaluates its gate first and fires only on a claimed verdict. A run-now
	// is the member's own press, so it goes past the gate (and carries no {{gate.refs}}).
	gated := false
	if sch.GateKind != "" && !sch.ManualFirePending {
		var ok bool
		if sch, ok = sc.gateStep(ctx, sch, slot, now); !ok {
			return
		}
		gated = true
	}
	status, session, ferr := sc.firer.Fire(ctx, sch, slot)
	if ferr != nil {
		// Retryable and still inside the window: leave the ledger ALONE so this same slot
		// is listed again on the next tick. Nothing is recorded — not last_status, not a
		// run row, not a notification — because this is one fire still in progress, and
		// the row that eventually lands (fired or error) is the honest account of it.
		// Leaving next_run untouched is also what keeps the retry on the nominal slot, so
		// the idempotency key, {{time}} and manual_fire_pending all stay put.
		var retry Retryable
		// A gated fire has already claimed its slot (next_run moved on), so there is no slot left to
		// re-list: its failure is final, and the fingerprint stays claimed (at-most-once).
		if !gated && errors.As(ferr, &retry) && now.Before(slot.Add(RetryWindow)) {
			log.Printf("scheduler: schedule %s not delivered yet (%v) — retrying on a later tick (slot %s, until %s)",
				sch.ID, ferr, slot.UTC().Format(time.RFC3339), slot.Add(RetryWindow).UTC().Format(time.RFC3339))
			return
		}
		status = "error:" + truncStatus(ferr.Error())
		sc.endUnstartedTeamsRun(ctx, sch, slot, now)
	}
	// Compute the next fire strictly after `now` (not after the slot) so a backlog
	// from a stopped CP collapses to a single catch-up fire rather than replaying
	// every missed slot on the next tick.
	next, keep, cerr := advanceNextRun(sch, now)
	if cerr != nil {
		// Cannot compute the next slot (bad spec/tz) — disable so it stops re-firing
		// and surface why in the status. P4 turns this into an operator report.
		log.Printf("scheduler: schedule %s advance: %v (disabling)", sch.ID, cerr)
		next, keep = "", false
		if status == "fired_noop" || strings.HasPrefix(status, "fired") {
			status = "error:" + truncStatus(cerr.Error())
		}
	}
	// The owner membership is gone (suspended, or the row deleted — `schedule` has no FK
	// to membership, so its rows outlive it). Everything about this schedule is reachable
	// ONLY through that membership: the Console lists by membership, its run history is
	// scoped the same way, and the unattended-failure notification below either lands in a
	// mailbox nobody can open or fails outright on notification's membership FK. Left
	// enabled it would no-op on every slot forever, appending run rows no one will ever
	// read — an invisible schedule that quietly keeps ticking. Disable it instead: the
	// membership id is stable per (identity, tenant) (EnsureMembership upserts on that
	// pair), so the row is still this person's when they are re-invited, and the restore
	// resumes it (ResumeHeldByRemoval).
	nowRFC := now.UTC().Format(time.RFC3339)
	if status == StatusMembershipInactive {
		if !sc.holdForRemoval(ctx, sch, nowRFC) {
			return
		}
	} else if advanced, err := sc.store.RecordScheduleFire(ctx, sch.ID, sch.Arm(), nowRFC, status, next, sch.Enabled && keep, nowRFC); err != nil {
		// If the ledger does not advance, the next tick re-fires this slot. The reuse and
		// assistant paths have no per-slot idempotency, so that means a prompt delivered
		// twice — loud on purpose.
		log.Printf("scheduler: WARNING record fire %s failed — ledger did not advance; "+
			"next tick may re-fire this slot (possible duplicate prompt delivery): %v", sch.ID, err)
	} else if !advanced {
		log.Printf("scheduler: schedule %s was changed during its fire (slot %s) — keeping the newer booking",
			sch.ID, slot.UTC().Format(time.RFC3339))
	}
	// The claim is delivered once the fire is recorded: until then the verdict reads "claimed",
	// which is how the next tick learns that a crash lost the fire (gate.go).
	if gated {
		if err := sc.gateStore.MarkScheduleGateDelivered(ctx, sch.ID); err != nil {
			log.Printf("scheduler: gated schedule %s: mark delivered: %v", sch.ID, err)
		}
	}
	// Append to the run history (docs/log/38 P3). Best-effort: a failed history write must
	// not affect the ledger advance above. Session links the run to what it drove; trigger
	// records whether this was a manual run-now (flag set on the row) or an automatic fire.
	trigger := "scheduled"
	if sch.ManualFirePending {
		trigger = "manual"
	}
	run := store.ScheduleRun{ID: store.NewID(), ScheduleID: sch.ID, MembershipID: sch.MembershipID, FiredAt: nowRFC, Status: status, Session: session, Trigger: trigger, Origin: sch.FireOrigin(),
		Slot: slot.UTC().Format(time.RFC3339)}
	if err := sc.store.AppendScheduleRun(ctx, run, scheduleRunKeep); err != nil {
		log.Printf("scheduler: append run %s: %v", sch.ID, err)
	}
	// Unattended failure/skip must not be silent (★3, P4): surface it in the
	// notification center, which is the WS-independent durable sink (the CP store,
	// unlike the operator conversation which lives in the possibly-stopped agent).
	// A successful fire reports itself via the session's report_to (docs/log/30).
	if NotifyStatus(status) {
		sc.notifyOutcome(ctx, sch, slot, status, nowRFC)
	}
}

// ResumeHeldByRemoval is the restore half of holdForRemoval: re-inviting a removed
// member brings back the schedules the scheduler paused because of the removal, so a
// restore needs no clean-up by the owner. Which rows those are is the held_by_removal mark,
// which every owner-side write clears, so a schedule its owner paused stays paused.
func ResumeHeldByRemoval(ctx context.Context, st store.ScheduleStore, membershipID string) (int, error) {
	rows, err := st.ListSchedules(ctx, membershipID)
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	n := 0
	for _, sch := range rows {
		ok, err := resumeHeldSchedule(ctx, st, sch, now)
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	return n, nil
}

// resumeHeldSchedule resumes one held row. next_run is recomputed from now, as the resume
// button does, so a restore never replays the slots missed while the person was away; a
// `once` whose instant has passed stays paused (and held) for the same reason resume
// refuses it (once_in_past). The write is conditional on the mark, so an owner's pause
// between the read and the write wins.
func resumeHeldSchedule(ctx context.Context, st interface {
	ResumeScheduleHeldByRemoval(ctx context.Context, id, membershipID, nextRun, updatedAt string) (bool, error)
}, sch store.Schedule, now time.Time) (bool, error) {
	if !sch.HeldByRemoval {
		return false, nil
	}
	if sch.SpecKind == "once" {
		if t, perr := parseOnce(sch.Spec); perr != nil || !t.After(now) {
			return false, nil
		}
	}
	next, err := initialNextRun(sch, now)
	if err != nil {
		return false, nil
	}
	return st.ResumeScheduleHeldByRemoval(ctx, sch.ID, sch.MembershipID, next, store.NowTS())
}

// holdForRemoval pauses a schedule whose owner was inactive at the slot and reports
// whether the fire should be recorded. The pause is written only while the membership is
// still not active (HoldScheduleForRemoval), and the membership is read again afterwards:
// a re-invite that committed while the pause was being written found nothing held to
// resume, so the pause is undone here. Between the two, a restore either sees the hold or
// is seen by this re-read, so no restored owner is left with a paused schedule.
func (sc *Scheduler) holdForRemoval(ctx context.Context, sch store.Schedule, nowRFC string) bool {
	held, err := sc.store.HoldScheduleForRemoval(ctx, sch.ID, sch.NextRun, nowRFC, StatusMembershipInactive, nowRFC)
	if err != nil {
		log.Printf("scheduler: WARNING hold %s for its removed owner failed — next tick retries: %v", sch.ID, err)
		return false
	}
	if !held {
		// Re-invited between the firer's check and this write (the slot stays due and the
		// next tick fires it as the active member's), or the owner changed the row since it
		// was listed (their change stands).
		log.Printf("scheduler: schedule %s: not held for removal — owner %s restored or the row changed since it was listed", sch.ID, sch.MembershipID)
		return false
	}
	log.Printf("scheduler: schedule %s owner membership %s is inactive — paused "+
		"(nothing can run and nobody can see it; a re-invite resumes it)", sch.ID, sch.MembershipID)
	if _, active, err := sc.store.GetMembershipByID(ctx, sch.MembershipID); err == nil && active {
		sch.HeldByRemoval = true
		if _, err := resumeHeldSchedule(ctx, sc.store, sch, time.Now().UTC()); err != nil {
			log.Printf("scheduler: schedule %s: owner restored during the pause, resume failed: %v", sch.ID, err)
		}
	}
	return true
}

// teamsPostSettler is the part of the store the scheduler's tick needs.
type teamsPostSettler interface {
	SettleTeamsPosts(ctx context.Context, now time.Time) error
}

type teamsRunEnder interface {
	EndTeamsRun(ctx context.Context, membershipID, scheduleID, slot, session, reason string, now time.Time) error
}

// endUnstartedTeamsRun closes the run of a fire that failed for good, so that nothing can post for it.
func (sc *Scheduler) endUnstartedTeamsRun(ctx context.Context, sch store.Schedule, slot, now time.Time) {
	st, ok := sc.store.(teamsRunEnder)
	if !ok || sch.FireOrigin() != store.ScheduleOriginTimer {
		return
	}
	if err := st.EndTeamsRun(ctx, sch.MembershipID, sch.ID, store.TeamsSlot(slot), "", store.TeamsRunNotStarted, now); err != nil {
		log.Printf("scheduler: schedule %s: close its Teams run: %v", sch.ID, err)
	}
}

// NotifyStatus reports whether an outcome deserves an unattended-failure
// notification. Hard failures always do; among the soft skips, quota/rate-limit/
// membership/target-missing are surprises worth surfacing. skipped_overlap is also
// surfaced: the fire WAS due and expected to deliver but couldn't because the reuse
// target's prior turn is still running — a busy-forever target would otherwise silently
// never run, the same "unattended non-delivery" class as the sbk7oej drop. Only
// skipped_stopped stays quiet — a policy "skip" of a stopped workspace is the user's
// explicit no-wake choice where nothing was expected to run (recorded in history only).
func NotifyStatus(status string) bool {
	if strings.HasPrefix(status, "error") {
		return true
	}
	switch status {
	case "skipped_quota", "skipped_rate_limited", StatusMembershipInactive,
		"skipped_target_missing", statusTargetArchived, statusProjectPaused, "skipped_overlap":
		return true
	}
	return false
}

// notifyOutcome inserts a membership-scoped notification for a failed/skipped fire. The
// EventID is deterministic per (schedule, slot) so a CP-restart re-fire of the same slot
// does not double-notify (InsertNotification is ON CONFLICT DO NOTHING).
func (sc *Scheduler) notifyOutcome(ctx context.Context, sch store.Schedule, slot time.Time, status, nowRFC string) {
	label := sch.SpecLabel
	if label == "" {
		label = sch.ID
	}
	payload, _ := json.Marshal(map[string]any{
		"schedule_id": sch.ID, "status": status, "spec_label": sch.SpecLabel, "spec": sch.Spec,
	})
	kind := "schedule-failed"
	if strings.HasPrefix(status, "skipped") {
		kind = "schedule-skipped"
	}
	n := store.Notification{
		EventID:      "sched-" + status + "-" + sch.ID + "-" + slot.UTC().Format(time.RFC3339),
		MembershipID: sch.MembershipID, Kind: kind,
		TargetType: "schedule", TargetID: sch.ID, TargetKind: sch.AgentKind,
		DisplayName: label, Payload: string(payload), CreatedAt: nowRFC,
	}
	if err := sc.store.InsertNotification(ctx, n); err != nil {
		log.Printf("scheduler: notify outcome %s: %v", sch.ID, err)
	}
}

func truncStatus(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}

// initialNextRun computes the first fire time for a freshly created (or re-armed)
// schedule, as a UTC RFC3339 string. `from` is the reference instant (typically now).
//   - once:     the absolute Spec instant (may be in the past — the wake policy then
//     decides catch-up vs skip; P1 fires once immediately then disables).
//   - cron:     the next wall-clock match at/after `from`.
//   - interval: from + interval.
func initialNextRun(sch store.Schedule, from time.Time) (string, error) {
	switch sch.SpecKind {
	case "once":
		t, err := parseOnce(sch.Spec)
		if err != nil {
			return "", err
		}
		return t.UTC().Format(time.RFC3339), nil
	case "cron":
		t, err := cronspec.Next(sch.Spec, from.Add(-time.Second), cronspec.Location(sch.TZ))
		if err != nil {
			return "", err
		}
		// Nominal instant (no jitter) — jitter is a fire-time gate (see tick), so next_run
		// reads back to the operator as the exact time the user asked for.
		return t.UTC().Format(time.RFC3339), nil
	case "interval":
		d, err := intervalDuration(sch.Spec)
		if err != nil {
			return "", err
		}
		return from.Add(d).UTC().Format(time.RFC3339), nil
	default:
		return "", fmt.Errorf("unknown spec_kind %q", sch.SpecKind)
	}
}

// advanceNextRun computes the next fire after a schedule has just fired. `after` is
// the fire instant. keepEnabled is false only for a spent "once" (nothing more to
// run). Returns ("", false, nil) in that case.
func advanceNextRun(sch store.Schedule, after time.Time) (nextRun string, keepEnabled bool, err error) {
	switch sch.SpecKind {
	case "once":
		return "", false, nil
	case "cron":
		t, err := cronspec.Next(sch.Spec, after, cronspec.Location(sch.TZ))
		if err != nil {
			return "", false, err
		}
		// Nominal instant (no jitter) — jitter is applied as a fire-time gate (see tick).
		return t.UTC().Format(time.RFC3339), true, nil
	case "interval":
		d, err := intervalDuration(sch.Spec)
		if err != nil {
			return "", false, err
		}
		return after.Add(d).UTC().Format(time.RFC3339), true, nil
	default:
		return "", false, fmt.Errorf("unknown spec_kind %q", sch.SpecKind)
	}
}

// RunsInWeek counts the fires of the seven days after now, up to one a minute.
func RunsInWeek(sch store.Schedule, now time.Time) int {
	end := now.Add(7 * 24 * time.Hour)
	n := 0
	next, err := initialNextRun(sch, now)
	if sch.SpecKind == "cron" {
		// A fire due right now belongs to the week behind, so that both ends are not counted.
		next, _, err = advanceNextRun(sch, now)
	}
	for err == nil && next != "" && n < 7*24*60 {
		t, perr := time.Parse(time.RFC3339, next)
		if perr != nil || t.After(end) {
			break
		}
		if n++; sch.SpecKind == "once" {
			break
		}
		next, _, err = advanceNextRun(sch, t)
	}
	return n
}

// validateSpec checks a schedule spec+tz without computing a fire time — used by the
// operator API (P3) to reject a bad cron/interval/once or tz at create/update.
func validateSpec(kind, spec, tz string) error {
	switch kind {
	case "cron":
		if _, err := cronspec.Parse(spec); err != nil {
			return err
		}
	case "interval":
		if _, err := intervalDuration(spec); err != nil {
			return err
		}
	case "once":
		if _, err := parseOnce(spec); err != nil {
			return err
		}
	default:
		return fmt.Errorf("spec_kind must be cron, interval, or once")
	}
	if tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return fmt.Errorf("unknown tz %q", tz)
		}
	}
	return nil
}

func parseOnce(spec string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(spec))
	if err != nil {
		return time.Time{}, fmt.Errorf("once spec %q: want RFC3339: %w", spec, err)
	}
	return t, nil
}

// minIntervalSecs is the frequency floor: sub-minute schedules are
// rejected so a runaway interval cannot hammer the fleet. The scheduler ticks per
// minute anyway, so anything below this is meaningless.
const minIntervalSecs = 60

func intervalDuration(spec string) (time.Duration, error) {
	secs, err := strconv.Atoi(strings.TrimSpace(spec))
	if err != nil {
		return 0, fmt.Errorf("interval spec %q: want whole seconds: %w", spec, err)
	}
	if secs < minIntervalSecs {
		return 0, fmt.Errorf("interval %ds below floor of %ds", secs, minIntervalSecs)
	}
	return time.Duration(secs) * time.Second, nil
}

const (
	statusWakeFired     = "fired_wake"
	statusWakeRunning   = "fired_wake_running"
	statusWakeCancelled = "cancelled_wake"
)

// fireWake retries refusals within RetryWindow of the original watch time.
// The retry time and previous attempt time carry the backoff across restarts.
func (sc *Scheduler) fireWake(ctx context.Context, sch store.Schedule, due, now time.Time) {
	slot, slotErr := time.Parse(time.RFC3339, sch.Spec)
	if slotErr != nil {
		slot = due
	}
	deadline := slot.Add(RetryWindow)
	// An untried booking still catches up after CP downtime. Once an attempt
	// has been deferred, its original watch time governs the retry deadline.
	if wakeRetryPending(sch) && (slotErr != nil || !now.Before(deadline)) {
		sc.finishWake(ctx, sch, sch.LastStatus, slot, now)
		return
	}
	status, _, err := sc.firer.Fire(ctx, sch, slot)
	if err != nil && status == "" {
		status = "error:" + truncStatus(err.Error())
	}
	var retry Retryable
	if slotErr == nil && errors.As(err, &retry) {
		delay := time.Minute
		if last, err := time.Parse(time.RFC3339, sch.LastRun); wakeRetryPending(sch) && err == nil {
			delay = max(delay, min(2*due.Sub(last), 4*time.Minute))
		}
		if next := now.Add(delay); next.Before(deadline) {
			nextRFC := next.UTC().Format(time.RFC3339)
			deferred, err := sc.store.RecordWakeAttempt(ctx, sch, now.UTC().Format(time.RFC3339), status, nextRFC, nil)
			if err != nil {
				log.Printf("scheduler: wake %s: defer retry: %v", sch.ID, err)
			} else if deferred {
				log.Printf("scheduler: wake %s: %s, retry at %s", sch.ID, status, nextRFC)
			}
			return
		}
	}
	sc.finishWake(ctx, sch, status, slot, now)
}

func wakeRetryPending(sch store.Schedule) bool {
	return sch.NextRun != sch.Spec && sch.LastRun != ""
}

// finishWake disarms a spent booking and commits any notification in the same transaction.
// Stop or Agent cleanup can delete the booking first, in which case the attempt has no outcome
// to report. Once disarmed, the row cannot fire again even if cleanup fails.
func (sc *Scheduler) finishWake(ctx context.Context, sch store.Schedule, status string, slot, now time.Time) {
	nowRFC := now.UTC().Format(time.RFC3339)
	failed := strings.HasPrefix(status, "error:") || strings.HasPrefix(status, "skipped_")
	var notice *store.Notification
	// A re-invite may restore the owner before the booking disarms, but the wake
	// was already refused while the membership was inactive.
	if failed && status != StatusMembershipInactive {
		payload, _ := json.Marshal(map[string]string{
			"at": slot.UTC().Format(time.RFC3339), "reason": watchWakeFailureReason(status),
		})
		notice = &store.Notification{
			EventID: "watch-wake-failed:" + sch.ID, Kind: "watch-wake-failed", TargetType: "workspace",
			Payload: string(payload), CreatedAt: nowRFC,
		}
	}
	advanced, err := sc.store.RecordWakeAttempt(ctx, sch, nowRFC, status, "", notice)
	if err != nil {
		log.Printf("scheduler: wake %s: ledger did not advance (it may fire again): %v", sch.ID, err)
		return
	}
	if !advanced {
		return
	}
	if failed {
		log.Printf("scheduler: wake %s: %s", sch.ID, status)
	}
	if err := sc.store.DeleteSchedule(ctx, sch.ID, sch.MembershipID); err != nil {
		log.Printf("scheduler: wake %s: could not delete the spent row: %v", sch.ID, err)
	}
}

// Only stable reason codes reach the member. Runtime errors can contain internal details.
func watchWakeFailureReason(status string) string {
	switch status {
	case "skipped_quota":
		return "quota"
	case "skipped_stopped", "skipped_workspace_operation_in_progress", "skipped_" + codeHomeOperationInProgress:
		return "workspace_busy"
	default:
		return ""
	}
}

// memoQueueTick is the queue work of a scheduler tick. Settle runs first: it reconciles and
// closes, and answers the claimed deliveries this tick should send. Send runs each of them in
// one of the tick's fire slots. Its methods are exported so that an implementation in another
// package can satisfy it.
type memoQueueTick interface {
	Settle(ctx context.Context, now time.Time) []store.MemoDelivery
	// Dispatch fires the queues that are open by themselves, at most room deliveries, and
	// answers the claimed ones for the tick to send (internal/memosrv/dispatch.go).
	Dispatch(ctx context.Context, now time.Time, room int) ([]store.MemoDelivery, []func(context.Context))
	Send(ctx context.Context, d store.MemoDelivery)
}

// WithQueue arms the scheduler's queue work.
func (sc *Scheduler) WithQueue(q memoQueueTick) *Scheduler {
	sc.queue = q
	return sc
}
