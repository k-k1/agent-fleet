package store

import (
	"context"
	"database/sql"
	"errors"
)

// Schedule is one operator-authored scheduled task (docs/log/38 + ADR0021). It lives
// in the CP DB because the CP is the only thing alive while the workspace is stopped.
// SpecKind is "cron" (Spec is a 5-field cron expr), "interval" (Spec is whole
// seconds) or "once" (Spec is an RFC3339 absolute instant). Spec is the evaluated
// source of truth; TZ is the IANA zone cron is evaluated in (DST included); SpecLabel
// keeps the operator's original natural-language phrasing for display only. NextRun/
// LastRun are UTC RFC3339 fire-ledger stamps (NextRun="" means never/disabled).
type Schedule struct {
	ID, MembershipID, TenantID string
	OwnerConv                  string // operator conversation id — the report_to target (docs/log/30)
	SpecKind, Spec, SpecLabel  string
	TZ                         string
	WakePolicy                 string // wake (default) | skip | catch_up
	SessionMode, ReuseTarget   string // new (default) | reuse; ReuseTarget = pinned session name for reuse (P6)
	AgentKind, Model           string
	// Route / RouteConnection are the explicit model route the schedule's created sessions run
	// on (ADR 0128): a route id and a stable reference to the connection. Empty = no selection,
	// the kind's own resolution rules, which every row written before the columns reads as.
	Route, RouteConnection string
	Repo, Worktree         string
	NewBranch              bool
	Prompt                 string
	OverlapPolicy          string // skip (default) | queue | restart (reuse only, P6)
	// Report opts a fire into the docs/log/30 completion report: true passes OwnerConv as the
	// session's report_to so the result comes back to the operator/assistant conversation.
	// Default false = fire silently (run history / failure notifications still surface).
	Report bool
	// StopAfterRun folds the fire's session away once it has finished the prompt
	// (docs/log/85): the Agent is armed to stop the session at the end of that turn, after
	// any report it owes has gone out. Default false = leave it running, which is the
	// behaviour every existing schedule was written against.
	//
	// What it saves is memory, not money: an unattended fire otherwise leaves its session
	// alive for the rest of the night, holding a CLI process on a shared host. It does NOT
	// bring the workspace's own stop forward — a finished session is idle, and idle was
	// never what kept the workspace awake (holdsWorkspace is machineBusy only). Ignored in
	// session_mode=assistant, which drives a conversation and never holds a session.
	StopAfterRun bool
	// DeliverTo is where a fire's result goes when Report is on (issue #1560): a
	// comma-separated subset of operator, notifications, discord and slack. Empty means
	// operator alone, the meaning Report had before the column existed.
	DeliverTo string
	// Silent lets a run whose final answer is exactly the sentinel ([SILENT]) deliver
	// nothing: the run is recorded as fired_silent instead. Failures are never silent.
	Silent bool
	// ShowInSessions lists the worktree children a run of this schedule starts in the Console's
	// repository tree and Sessions list as the member's own (issue #5070). Display only: it never
	// changes what a fire runs. Default false = they stay in the Schedules view.
	ShowInSessions       bool
	Enabled              bool
	NextRun, LastRun     string
	LastStatus           string
	CreatedAt, UpdatedAt string
	// Reuse ledger (P6, docs/log/38): the current long-lived session the scheduler drives in
	// session_mode=reuse, when it started, and how many fires it has taken since the last
	// rotation. Rotation is a JSON blob of triggers (every_runs/after/calendar). MissingTargetPolicy
	// governs a pinned reuse whose target session vanished (recreate default | fail).
	ReuseSession, ReuseStartedAt string
	ReuseRunCount                int
	Rotation                     string
	MissingTargetPolicy          string
	// ManualFirePending is set by run-now and read+cleared by the scheduler on the next
	// fire to tag that run as manual (docs/log/38). A write that replaces the booking (pause,
	// resume, an edit that moves or disarms it or holds it for approval) clears it too,
	// so a regular slot never runs as manual, past a gate. Transient — not part of the schedule DTO.
	ManualFirePending bool
	// ManualFireOrigin is the face the last run-now came from (ScheduleOriginConsole or
	// ScheduleOriginSession). It is read only while ManualFirePending is set.
	ManualFireOrigin string
	// HeldByRemoval: the scheduler paused this row because its owner had been removed
	// (issue #1087); a re-invite resumes it. Cleared by any change the owner makes. Not
	// part of the schedule DTO.
	HeldByRemoval bool
	// RearmedAfterRun: a person armed the row again after its last recorded run (resume, run-now,
	// approval, an arming edit, a moved time, a restore), so LastRun and LastStatus no longer
	// describe it until the scheduler records the next run, which clears it (#5693). A write that
	// arms nothing new (an approval or edit that leaves it disabled, an edit or resume that keeps
	// an armed row's next run) leaves it as it was. In an UPDATE's SET, enabled and next_run are the
	// values before the write on both dialects.
	RearmedAfterRun bool
	// ApprovalPending marks a schedule a session wrote through the schedule token (#4631) that
	// the member has not approved yet. ListDueSchedules skips it, so it never fires and never
	// wakes a stopped workspace. Approval clears it.
	ApprovalPending bool
	// ManagedKind identifies schedules the CP manages. An empty kind uses ordinary handling;
	// a legacy kind means the writer did not record the schedule's provenance.
	ManagedKind string
	// BookingOp is the id the Agent gave the usage-limit resume request this row last answered
	// (BookLimitResume). It finds the row when that answer was lost (LimitResumeByOp).
	BookingOp string
	// Generation counts the writes that change what the member approved or whether it runs: a
	// config edit, pause/resume and an approval each bump it. A write that read the row first
	// (PATCH) or a member who looked at a version (approve) carries the generation it saw, and
	// the write is refused when it moved (#4834). Scheduler bookkeeping (fire ledger) does not bump it,
	// so UpdateSchedule compares the booking (ScheduleArm) as well.
	Generation int
	// Gate (ADR 0021 addendum 2026-11-10). GateKind is "" (no gate) or "work_items"; GateSpec is
	// the JSON the kind reads. The rest is the gate's ledger: the fingerprint it last fired on and
	// when, the 24 hour fire window the daily cap counts in, and the last evaluation (what the
	// Console shows). GateRefs is never stored: the scheduler fills it for one fire so the prompt
	// can expand {{gate.refs}}.
	GateKind, GateSpec                string
	GateFiredFingerprint, GateFiredAt string
	GateWindowStart                   string
	GateWindowCount                   int
	GateLastEvalAt, GateLastVerdict   string
	GateRefs                          []string
}

const (
	ScheduleKindLegacy          = "legacy"
	ScheduleKindLimitResume     = "limit_resume"
	ScheduleKindLimitResumeHeld = "limit_resume_held"
)

// ScheduleRun is one fire-attempt history row (docs/log/38 P3 get_schedule_runs).
// Status mirrors the schedule's last_status token; FiredAt is UTC RFC3339. Session is
// the session the fire drove — the newly created session (session_mode=new) or the
// long-lived reuse target (session_mode=reuse) — so the Console history can open it. It
// is empty for soft skips that ran nothing (skipped_* / error before a session existed).
// Trigger is how the fire was initiated: "manual" (a run-now) or "scheduled" (an automatic
// wall-clock fire, the default), so the history can tell an on-demand run from a timed one.
type ScheduleRun struct {
	ID, ScheduleID, MembershipID string
	FiredAt, Status, Detail      string
	Session                      string
	Trigger                      string
	// Slot is the slot the run fired for (RFC 3339 UTC), empty on rows written before it was
	// recorded. MarkScheduleRunNotExecuted names a run by it.
	Slot string
	// Origin says what the run came from: one of the ScheduleOrigin values, empty on rows written
	// before it was recorded.
	Origin string
}

// ScheduleStatusGateLost is the run row of a gated fire that was claimed and lost in a crash. The
// schedule's own last_run and last_status do not show it.
const ScheduleStatusGateLost = "error:gate:not_delivered"

// What a fire came from. Only a timed fire opens a permission to post to Teams (ADR 0154).
const (
	ScheduleOriginTimer   = "timer"
	ScheduleOriginConsole = "console"
	ScheduleOriginSession = "session"
)

// FireOrigin is what the fire of the booking the row holds as read comes from.
func (sc Schedule) FireOrigin() string {
	if !sc.ManualFirePending {
		return ScheduleOriginTimer
	}
	return sc.ManualFireOrigin
}

// ScheduleStore is the scheduled-execution definition store (docs/log/38 + ADR0021).
// The CP-resident scheduler (internal/schedsrv/scheduler.go) reads ListDueSchedules on every tick and
// stamps the fire ledger via RecordScheduleFire; the operator MCP (P3) drives the
// membership-scoped CRUD. Mutations that a member issues carry membership_id in the
// WHERE so one member never touches another's rows.
type ScheduleStore interface {
	CreateSchedule(ctx context.Context, s Schedule) error
	// BookLimitResume serializes the lookup and write for a member's target session. matches
	// identifies an approved booking or a legacy hold the caller can reuse for that target.
	// matches and ambiguous run under the booking transaction and must not call back into the store.
	// If all matching bookings become unusable, BookLimitResume returns ErrLimitResumeDue.
	// The returned row carries s.BookingOp, when it is set, in place of an earlier request's.
	BookLimitResume(ctx context.Context, s Schedule, matches func(Schedule) bool, ambiguous func([]Schedule) bool) (booking Schedule, created bool, err error)
	// LimitResumeByOp returns the member's row that last answered the booking request op.
	LimitResumeByOp(ctx context.Context, membershipID, op string) (Schedule, bool, error)
	CreateWakeSchedule(ctx context.Context, s Schedule, maxPending int) error
	GetSchedule(ctx context.Context, id string) (Schedule, bool, error)
	ListSchedules(ctx context.Context, membershipID string) ([]Schedule, error)
	// ListHeldLegacyOnceSchedules returns untouched once schedules held by an older CP.
	ListHeldLegacyOnceSchedules(ctx context.Context) ([]Schedule, error)
	RecoverLimitResumes(ctx context.Context, membershipID, target, updatedAt string, decide func([]Schedule) LimitResumeRecovery) (released, removed int, err error)
	// DeleteHeldSchedule deletes a schedule only while it is still the held version the caller read:
	// same membership, approval_pending still set, same generation. false means something changed it.
	DeleteHeldSchedule(ctx context.Context, id, membershipID string, generation int) (bool, error)
	// ListDueSchedules returns enabled schedules whose next_run is non-empty and at
	// or before nowRFC (an RFC3339 UTC cutoff; RFC3339 sorts chronologically).
	ListDueSchedules(ctx context.Context, nowRFC string) ([]Schedule, error)
	// UpdateSchedule writes the row only if its generation is still s.Generation and its booking is
	// still from (both as the caller read them), else ErrScheduleChanged. It bumps the generation.
	// A write that changes session_mode or reuse_target empties the reuse ledger with it; the ledger
	// in s is never written.
	UpdateSchedule(ctx context.Context, s Schedule, from ScheduleArm) error
	SetScheduleEnabled(ctx context.Context, id, membershipID string, enabled bool, nextRun, updatedAt string) error
	// ResumeScheduleUnpermitted is SetScheduleEnabled(true) for a session. ErrTeamsPermitted means the
	// schedule has a permission to post to Teams, whose time only the member may move.
	ResumeScheduleUnpermitted(ctx context.Context, id, membershipID, nextRun, updatedAt string) error
	// MarkManualFirePending is run-now: it sets next_run so the ticker fires immediately and
	// flags manual_fire_pending so the resulting run is tagged as a manual fire (docs/log/38).
	// origin is the face it was asked on (ScheduleOriginConsole, ScheduleOriginSession); from a session
	// it can answer ErrTeamsPermitted, as ResumeScheduleUnpermitted does.
	MarkManualFirePending(ctx context.Context, id, membershipID, origin, nextRun, updatedAt string) error
	DeleteSchedule(ctx context.Context, id, membershipID string) error
	// DeleteScheduleUnlessPaused is DeleteSchedule for a caller that must leave a row a person paused:
	// the check and the delete are one transaction that holds the row. false means no row was deleted:
	// it is paused, or there is none.
	DeleteScheduleUnlessPaused(ctx context.Context, id, membershipID string) (bool, error)
	// DeleteLimitResume is DeleteSchedule for a caller that must leave a row a person has made into
	// another schedule: the row goes only while it is the usage-limit resume b describes, paused or
	// not, and the check and the delete are one statement. false means no row was deleted.
	DeleteLimitResume(ctx context.Context, id, membershipID string, b LimitResumeBooking) (bool, error)
	// DeleteLimitResumeUnlessPaused is DeleteSchedule under both conditions at once: the row goes only
	// while it is the usage-limit resume b describes and no person holds it paused.
	DeleteLimitResumeUnlessPaused(ctx context.Context, id, membershipID string, b LimitResumeBooking) (bool, error)
	// RecordScheduleFire stamps the ledger after a fire attempt: last_run/last_status, and,
	// while the row still holds the booking `from` the fire was taken from, the recomputed
	// next_run, disabling the row (enabled=0) when next_run is "" (a spent "once"). A row armed
	// again meanwhile (a resume, run-now, an edit that moved its time, a pause) keeps that newer
	// booking: advanced=false. The scheduler is the only caller, so no membership scoping.
	RecordScheduleFire(ctx context.Context, id string, from ScheduleArm, lastRun, lastStatus, nextRun string, enabled bool, updatedAt string) (advanced bool, err error)
	// RecordWakeAttempt advances only the listed booking. An empty nextRun disarms it.
	// A failure notice is committed with the disarm and belongs to the booking's active owner.
	RecordWakeAttempt(ctx context.Context, sch Schedule, lastRun, lastStatus, nextRun string, notice *Notification) (bool, error)
	// CancelDueWakeSchedules removes due wake bookings, including ones waiting to retry.
	// The caller holds the workspace lifecycle lease and fence used to start a wake.
	CancelDueWakeSchedules(ctx context.Context, membershipID, nowRFC string) error
	// ApproveSchedule clears approval_pending and sets next_run (the member's act). approved=false
	// means the row was not pending, so a repeated approval changes nothing.
	// ApproveSchedule only approves the version the member saw: generation must still match.
	ApproveSchedule(ctx context.Context, id, membershipID string, generation int, nextRun, updatedAt string) (approved bool, err error)
	// ReleaseHeldLimitResume approves the legacy version read by the release pass and records
	// its kind in the same write.
	ReleaseHeldLimitResume(ctx context.Context, id, membershipID string, generation int, nextRun, updatedAt string) (released bool, err error)
	// HoldScheduleForRemoval / ResumeScheduleHeldByRemoval are the two halves of member
	// removal (issue #1087): the scheduler pauses a slot that came due while the owner
	// was inactive, and a re-invite resumes it. Both are conditional single statements —
	// the hold only while the membership is not active, the resume only while the row is
	// still held — and every owner-side write clears the mark.
	HoldScheduleForRemoval(ctx context.Context, id, slot, lastRun, lastStatus, updatedAt string) (held bool, err error)
	ResumeScheduleHeldByRemoval(ctx context.Context, id, membershipID, nextRun, updatedAt string) (resumed bool, err error)
	// SetScheduleReuse persists the reuse ledger (P6): the current long-lived session,
	// when it started, and the fire count since the last rotation. Only reuse schedules
	// use it; the firer calls it, so no membership scoping. read is the row the fire was taken
	// from: saved=false means the schedule has been pointed elsewhere since, and nothing was written.
	SetScheduleReuse(ctx context.Context, read Schedule, reuseSession, reuseStartedAt string, runCount int, updatedAt string) (saved bool, err error)
	// AppendScheduleRun inserts a run-history row and trims that schedule's history to
	// the keepN most recent rows so a frequent schedule cannot grow it without bound.
	AppendScheduleRun(ctx context.Context, run ScheduleRun, keepN int) error
	// ListLostScheduleRuns returns, oldest first, the runs of a member that did not happen although
	// last_status does not say so: the last run, corrected after it was recorded as fired, and gated
	// fires lost since. Only ScheduleID, FiredAt and Status are filled besides the member.
	ListLostScheduleRuns(ctx context.Context, membershipID string) ([]ScheduleRun, error)
	// ListScheduleRuns returns a schedule's most-recent runs (newest first), scoped by
	// membership so a member only sees their own schedule's history.
	ListScheduleRuns(ctx context.Context, scheduleID, membershipID string, limit int) ([]ScheduleRun, error)
	// MarkScheduleRunNotExecuted rewrites the status and detail of the run that fired into
	// session for slot, when it is still recorded as fired. found is false when no run has that
	// session and slot (trimmed, recorded before slots were, or never fired). changed is false
	// when the run is found but no longer fired: a repeated report, or a run that failed.
	MarkScheduleRunNotExecuted(ctx context.Context, scheduleID, membershipID, session, slot, status, detail string) (found, changed bool, err error)
	// ClaimScheduleGateFire is the gate's claim-then-inject step: one conditional write that
	// advances next_run and records the fingerprint the fire is for, applying only while the row is
	// still the enabled one the scheduler listed at slot with prevFingerprint on its ledger.
	// claimed=false means another tick, or the owner, got there first and nothing was written.
	ClaimScheduleGateFire(ctx context.Context, c ScheduleGateClaim) (claimed bool, err error)
	// RecordScheduleGateEval stores the outcome of a gate evaluation that did not fire: it advances
	// next_run (conditional on slot, like the claim) and sets the last-evaluation columns, and
	// leaves last_run and last_status alone because nothing ran.
	// gateSpec is compared too, so an evaluation of a query the owner has since replaced writes nothing.
	RecordScheduleGateEval(ctx context.Context, id, slot, nextRun, evalAt, verdict, gateSpec string) (recorded bool, err error)
	// MarkScheduleGateDelivered ends a claimed fire's window: the claim wrote verdict "claimed" and
	// the scheduler calls this once the fire has been recorded, so a verdict still "claimed" on a
	// later tick means the process died in between.
	MarkScheduleGateDelivered(ctx context.Context, id string) error
	// ResetScheduleGateLedger clears the fired-fingerprint ledger when the owner changes or removes
	// the gate, so a new query is never compared with the old query's fingerprint.
	ResetScheduleGateLedger(ctx context.Context, id, membershipID string) error
	// MarkScheduleRunSilent records that the run that fired into session for slot answered
	// with the silent sentinel (issue #1560): its status becomes ScheduleStatusFiredSilent.
	// Only a run still recorded as plainly fired changes, so a failure is never overwritten.
	MarkScheduleRunSilent(ctx context.Context, scheduleID, membershipID, session, slot string) (found, changed bool, err error)
}

// ScheduleGateClaim is the write ClaimScheduleGateFire makes. Slot and PrevFingerprint are the
// compare half, the rest is what is set. Window is the fire window after this fire.
type ScheduleGateClaim struct {
	ID, Slot, PrevFingerprint string
	Fingerprint, NextRun      string
	GateKind, GateSpec        string // compared: the gate the result was evaluated for
	FiredAt, Verdict          string
	WindowStart               string
	WindowCount               int
}

// ScheduleStatusFiredSilent is the run status of a fire whose session answered with the
// silent sentinel and so delivered nothing (issue #1560). It keeps the "fired" prefix, which
// every reader of the run history treats as a run that happened.
const ScheduleStatusFiredSilent = "fired_silent"

// --- Schedules (docs/log/38 + ADR0021) ----------------------------------------------

const scheduleCols = `SELECT id, membership_id, tenant_id, owner_conv, spec_kind, spec, spec_label, tz,
	wake_policy, session_mode, reuse_target, agent_kind, model, repo, worktree, new_branch, prompt,
	overlap_policy, enabled, next_run, last_run, last_status, created_at, updated_at,
	reuse_session, reuse_started_at, reuse_run_count, rotation, missing_target_policy,
	manual_fire_pending, report, stop_after_run, held_by_removal, deliver_to, silent,
	route, route_connection, gate_kind, gate_spec, gate_fired_fingerprint, gate_fired_at,
	gate_window_start, gate_window_count, gate_last_eval_at, gate_last_verdict, approval_pending, generation, show_in_sessions, rearmed_after_run, managed_kind, manual_fire_origin, booking_op FROM schedule`

func scanSchedule(row scanner) (Schedule, error) {
	var s Schedule
	var newBranch, enabled, manualFire, report, stopAfterRun, held, silent, pending, showInSessions, rearmed int
	err := row.Scan(&s.ID, &s.MembershipID, &s.TenantID, &s.OwnerConv, &s.SpecKind, &s.Spec, &s.SpecLabel, &s.TZ,
		&s.WakePolicy, &s.SessionMode, &s.ReuseTarget, &s.AgentKind, &s.Model, &s.Repo, &s.Worktree, &newBranch, &s.Prompt,
		&s.OverlapPolicy, &enabled, &s.NextRun, &s.LastRun, &s.LastStatus, &s.CreatedAt, &s.UpdatedAt,
		&s.ReuseSession, &s.ReuseStartedAt, &s.ReuseRunCount, &s.Rotation, &s.MissingTargetPolicy,
		&manualFire, &report, &stopAfterRun, &held, &s.DeliverTo, &silent, &s.Route, &s.RouteConnection,
		&s.GateKind, &s.GateSpec, &s.GateFiredFingerprint, &s.GateFiredAt, &s.GateWindowStart,
		&s.GateWindowCount, &s.GateLastEvalAt, &s.GateLastVerdict, &pending, &s.Generation, &showInSessions, &rearmed, &s.ManagedKind, &s.ManualFireOrigin, &s.BookingOp)
	s.NewBranch = newBranch != 0
	s.Enabled = enabled != 0
	s.ManualFirePending = manualFire != 0
	s.Report = report != 0
	s.StopAfterRun = stopAfterRun != 0
	s.HeldByRemoval = held != 0
	s.Silent = silent != 0
	s.ShowInSessions = showInSessions != 0
	s.ApprovalPending = pending != 0
	s.RearmedAfterRun = rearmed != 0
	return s, err
}

func (s *SQL) CreateSchedule(ctx context.Context, sc Schedule) error {
	_, err := insertSchedule(ctx, s.db, sc, "")
	return err
}

// ErrWakeScheduleLimit means the member has no free wake booking slots.
var ErrWakeScheduleLimit = errors.New("store: too many pending wake bookings")

// CreateWakeSchedule registers an enabled wake schedule if its member has a free slot.
func (s *SQL) CreateWakeSchedule(ctx context.Context, sc Schedule, maxPending int) error {
	if s.dialect == "sqlite" {
		// SQLite serializes writers before evaluating the insert's count.
		return insertWakeSchedule(ctx, s.db, sc, maxPending)
	}
	// Postgres needs a per-member lock, then a fresh snapshot for the count.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`, "af:wake-schedule:"+sc.MembershipID); err != nil {
		return err
	}
	if err := insertWakeSchedule(ctx, tx, sc, maxPending); err != nil {
		return err
	}
	return tx.Commit()
}

func insertWakeSchedule(ctx context.Context, q sqlExecQuery, sc Schedule, maxPending int) error {
	// Spent bookings are disarmed before deletion. Pending retries stay enabled.
	res, err := insertSchedule(ctx, q, sc, ` WHERE (SELECT COUNT(*) FROM schedule
		WHERE membership_id=? AND session_mode='wake' AND enabled=1) < ?`, sc.MembershipID, maxPending)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrWakeScheduleLimit
	}
	return err
}

func insertSchedule(ctx context.Context, q sqlExecQuery, sc Schedule, where string, filterArgs ...any) (sql.Result, error) {
	args := []any{
		sc.ID, sc.MembershipID, sc.TenantID, sc.OwnerConv, sc.SpecKind, sc.Spec, sc.SpecLabel, sc.TZ,
		sc.WakePolicy, sc.SessionMode, sc.ReuseTarget, sc.AgentKind, sc.Model, sc.Repo, sc.Worktree, b2i(sc.NewBranch), sc.Prompt,
		sc.OverlapPolicy, b2i(sc.Enabled), sc.NextRun, sc.LastRun, sc.LastStatus, sc.CreatedAt, sc.UpdatedAt,
		sc.ReuseSession, sc.ReuseStartedAt, sc.ReuseRunCount, sc.Rotation, sc.MissingTargetPolicy, b2i(sc.Report),
		b2i(sc.StopAfterRun), sc.DeliverTo, b2i(sc.Silent), sc.Route, sc.RouteConnection, sc.GateKind, sc.GateSpec, b2i(sc.ApprovalPending), b2i(sc.ShowInSessions), sc.ManagedKind, sc.BookingOp,
	}
	return q.ExecContext(ctx,
		`INSERT INTO schedule(id, membership_id, tenant_id, owner_conv, spec_kind, spec, spec_label, tz,
		   wake_policy, session_mode, reuse_target, agent_kind, model, repo, worktree, new_branch, prompt,
		   overlap_policy, enabled, next_run, last_run, last_status, created_at, updated_at,
		   reuse_session, reuse_started_at, reuse_run_count, rotation, missing_target_policy, report,
		   stop_after_run, deliver_to, silent, route, route_connection, gate_kind, gate_spec, approval_pending, show_in_sessions, managed_kind, booking_op)
		 SELECT ?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?`+where,
		append(args, filterArgs...)...)
}

func (s *SQL) GetSchedule(ctx context.Context, id string) (Schedule, bool, error) {
	sc, err := scanSchedule(s.db.QueryRowContext(ctx, scheduleCols+` WHERE id=?`, id))
	if err == sql.ErrNoRows {
		return Schedule{}, false, nil
	}
	return sc, err == nil, err
}

func (s *SQL) ListSchedules(ctx context.Context, membershipID string) ([]Schedule, error) {
	return scanSchedules(s.db.QueryContext(ctx, scheduleCols+` WHERE membership_id=? ORDER BY created_at`, membershipID))
}

func scanSchedules(rows *sql.Rows, err error) ([]Schedule, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *SQL) ListHeldLegacyOnceSchedules(ctx context.Context) ([]Schedule, error) {
	rows, err := s.db.QueryContext(ctx, scheduleCols+`
		WHERE enabled=1 AND next_run<>'' AND approval_pending=1 AND spec_kind='once'
		  AND ((managed_kind=? AND generation=0) OR (managed_kind=? AND generation=1))
		ORDER BY membership_id, reuse_target, id`, ScheduleKindLegacy, ScheduleKindLimitResumeHeld)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// ListDueSchedules returns enabled, approved rows with a non-empty next_run at or before
// nowRFC. The empty-string guard matters: next_run=” (a paused/spent schedule)
// must never look due, and ” sorts before any real RFC3339 stamp.
func (s *SQL) ListDueSchedules(ctx context.Context, nowRFC string) ([]Schedule, error) {
	rows, err := s.db.QueryContext(ctx,
		scheduleCols+` WHERE enabled=1 AND approval_pending=0 AND next_run!='' AND next_run<=? ORDER BY next_run`, nowRFC)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Schedule
	for rows.Next() {
		sc, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// ErrScheduleChanged is returned by UpdateSchedule when another write moved the row's generation or
// its booking after the caller read it.
var ErrScheduleChanged = errors.New("schedule changed since it was read")

func (s *SQL) UpdateSchedule(ctx context.Context, sc Schedule, from ScheduleArm) error {
	// membership_id in the WHERE so a member can only update their own row. The booking is compared
	// as well as the generation because the writes that spend or move a booking without the member
	// (a fire's record, a gate evaluation, a hold for removal, run-now) leave the generation alone:
	// an edit read before one of them would otherwise write the spent slot back, and it fires again.
	//
	// The ledger names the session the old pin and mode led to, so it is emptied by the same statement
	// that changes either: left for a second write, a failure between the two would keep fires going to
	// the old session under the new pin. In SET, both dialects read the columns as they were before it.
	//
	// The permission to post is suspended in the same transaction: a run must not post under a
	// permission given for what the schedule ran before the edit.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE schedule SET owner_conv=?, spec_kind=?, spec=?, spec_label=?, tz=?, wake_policy=?,
		   session_mode=?, reuse_target=?, agent_kind=?, model=?, repo=?, worktree=?, new_branch=?, prompt=?,
		   overlap_policy=?, enabled=?, next_run=?, updated_at=?, rotation=?, missing_target_policy=?, report=?,
		   stop_after_run=?, deliver_to=?, silent=?, route=?, route_connection=?, gate_kind=?, gate_spec=?, held_by_removal=0, approval_pending=?, show_in_sessions=?, managed_kind=?, generation=generation+1,
		   manual_fire_pending=CASE WHEN ?=1 OR ?=0 OR next_run<>? THEN 0 ELSE manual_fire_pending END,
		   rearmed_after_run=CASE WHEN ?=1 AND ?<>'' AND (enabled=0 OR next_run<>?) THEN 1 ELSE rearmed_after_run END,
		   reuse_session=CASE WHEN session_mode<>? OR reuse_target<>? THEN '' ELSE reuse_session END,
		   reuse_started_at=CASE WHEN session_mode<>? OR reuse_target<>? THEN '' ELSE reuse_started_at END,
		   reuse_run_count=CASE WHEN session_mode<>? OR reuse_target<>? THEN 0 ELSE reuse_run_count END
		 WHERE id=? AND membership_id=? AND generation=? AND next_run=? AND enabled=? AND manual_fire_pending=?`,
		sc.OwnerConv, sc.SpecKind, sc.Spec, sc.SpecLabel, sc.TZ, sc.WakePolicy,
		sc.SessionMode, sc.ReuseTarget, sc.AgentKind, sc.Model, sc.Repo, sc.Worktree, b2i(sc.NewBranch), sc.Prompt,
		sc.OverlapPolicy, b2i(sc.Enabled), sc.NextRun, sc.UpdatedAt, sc.Rotation, sc.MissingTargetPolicy, b2i(sc.Report),
		b2i(sc.StopAfterRun), sc.DeliverTo, b2i(sc.Silent), sc.Route, sc.RouteConnection, sc.GateKind, sc.GateSpec, b2i(sc.ApprovalPending), b2i(sc.ShowInSessions), sc.ManagedKind, b2i(sc.ApprovalPending), b2i(sc.Enabled), sc.NextRun, b2i(sc.Enabled), sc.NextRun, sc.NextRun,
		sc.SessionMode, sc.ReuseTarget, sc.SessionMode, sc.ReuseTarget, sc.SessionMode, sc.ReuseTarget, sc.ID, sc.MembershipID, sc.Generation,
		from.NextRun, b2i(from.Enabled), b2i(from.ManualFirePending))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrScheduleChanged
	}
	if err := suspendEditedTeamsPermission(ctx, tx, sc); err != nil {
		return err
	}
	if !sc.Enabled {
		err = closeTeamsRuns(ctx, tx, "schedule_id=?", sc.ID, TeamsRunPaused)
	} else {
		// An edit that did not suspend leaves the run open, so the run follows the new generation.
		_, err = tx.ExecContext(ctx, `UPDATE teams_permission_run SET schedule_generation=? WHERE schedule_id=? AND closed_at=0 AND schedule_generation=?`,
			sc.Generation+1, sc.ID, sc.Generation)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// SetScheduleReuse persists the reuse ledger (P6) after a reuse fire: which long-lived
// session is now current, when it started, and the fire count since the last rotation.
// Kept separate from RecordScheduleFire (which advances the cron ledger) because the
// firer computes these before the fire ledger is stamped, and only reuse schedules touch
// them.
//
// A fire can take minutes (it wakes the workspace first), and the owner may point the schedule at
// another session meanwhile; that edit empties the ledger, and writing this fire's session back would
// send every later fire to the old target. The generation is not compared, because an edit of the
// prompt alone must not lose the ledger. The session the fire read is, because an edit away from the
// pin and back empties the ledger and leaves the pin and mode equal.
func (s *SQL) SetScheduleReuse(ctx context.Context, read Schedule, reuseSession, reuseStartedAt string, runCount int, updatedAt string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE schedule SET reuse_session=?, reuse_started_at=?, reuse_run_count=?, updated_at=?
		 WHERE id=? AND session_mode=? AND reuse_target=? AND reuse_session=?`,
		reuseSession, reuseStartedAt, runCount, updatedAt, read.ID, read.SessionMode, read.ReuseTarget, read.ReuseSession)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// SetScheduleEnabled is pause and resume. Either one replaces a pending run-now (a pause cancels
// it, a resume books the regular slot), so the flag goes too: left set, the resumed slot would
// run as a manual fire, past a gate.
func (s *SQL) SetScheduleEnabled(ctx context.Context, id, membershipID string, enabled bool, nextRun, updatedAt string) error {
	return s.setScheduleEnabled(ctx, id, membershipID, enabled, false, nextRun, updatedAt)
}

func (s *SQL) ResumeScheduleUnpermitted(ctx context.Context, id, membershipID, nextRun, updatedAt string) error {
	return s.setScheduleEnabled(ctx, id, membershipID, true, true, nextRun, updatedAt)
}

// ErrTeamsPermitted refuses a session's run-now or resume of a schedule that may post to Teams.
var ErrTeamsPermitted = errors.New("store: the schedule has a permission to post to Teams")

// refuseTeamsPermitted takes the schedule's row, which the giving of a permission also takes, and only
// then looks: a look before the lock would miss a permission given in between.
func refuseTeamsPermitted(ctx context.Context, tx *sqlTx, id, membershipID string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE schedule SET id=id WHERE id=? AND membership_id=?`, id, membershipID); err != nil {
		return err
	}
	_, had, err := getTeamsPermission(ctx, tx, id)
	if err == nil && had {
		err = ErrTeamsPermitted
	}
	return err
}

func (s *SQL) setScheduleEnabled(ctx context.Context, id, membershipID string, enabled, unpermitted bool, nextRun, updatedAt string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if unpermitted {
		if err := refuseTeamsPermitted(ctx, tx, id, membershipID); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE schedule SET enabled=?, next_run=?, updated_at=?, held_by_removal=0, generation=generation+1, manual_fire_pending=0,
		   rearmed_after_run=CASE WHEN ?=1 AND (enabled=0 OR next_run<>?) THEN 1 ELSE rearmed_after_run END WHERE id=? AND membership_id=?`,
		b2i(enabled), nextRun, updatedAt, b2i(enabled), nextRun, id, membershipID)
	if err != nil {
		return err
	}
	// A pause ends the posting of a run that is under way; a resume does not bring it back.
	if n, err := res.RowsAffected(); err == nil && n > 0 && !enabled {
		if err := closeTeamsRuns(ctx, tx, "schedule_id=?", id, TeamsRunPaused); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ApproveSchedule is the member's approval of a held schedule: one conditional write, so a second
// approval (or one racing an edit that put the row back on hold) is a no-op rather than a re-arm.
// A member-approved ambiguous hold becomes an ordinary legacy booking again.
func (s *SQL) ApproveSchedule(ctx context.Context, id, membershipID string, generation int, nextRun, updatedAt string) (bool, error) {
	return approveSchedule(ctx, s.db, id, membershipID, generation, nextRun, updatedAt, "")
}

func (s *SQL) ReleaseHeldLimitResume(ctx context.Context, id, membershipID string, generation int, nextRun, updatedAt string) (bool, error) {
	return approveSchedule(ctx, s.db, id, membershipID, generation, nextRun, updatedAt, ScheduleKindLimitResume)
}

func approveSchedule(ctx context.Context, q sqlExecQuery, id, membershipID string, generation int, nextRun, updatedAt, managedKind string) (bool, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE schedule SET approval_pending=0, next_run=?, updated_at=?,
		   managed_kind=COALESCE(NULLIF(?, ''), CASE WHEN managed_kind=? THEN ? ELSE managed_kind END),
		   generation=generation+1,
		   rearmed_after_run=CASE WHEN ?<>'' THEN 1 ELSE rearmed_after_run END
		 WHERE id=? AND membership_id=? AND approval_pending=1 AND generation=?`,
		nextRun, updatedAt, managedKind, ScheduleKindLimitResumeHeld, ScheduleKindLegacy, nextRun, id, membershipID, generation)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *SQL) DeleteHeldSchedule(ctx context.Context, id, membershipID string, generation int) (bool, error) {
	deleted := false
	err := s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) (err error) {
		deleted, err = deleteHeldSchedule(ctx, tx, id, membershipID, generation, "membership", membershipID)
		return err
	})
	return deleted && err == nil, err
}

func deleteHeldSchedule(ctx context.Context, tx *sqlTx, id, membershipID string, generation int, actorKind, actorID string) (bool, error) {
	return deleteScheduleTx(ctx, tx, actorKind, actorID, id,
		`membership_id=? AND approval_pending=1 AND generation=?`, membershipID, generation)
}

func (s *SQL) DeleteSchedule(ctx context.Context, id, membershipID string) error {
	return s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) error {
		_, err := deleteScheduleTx(ctx, tx, "membership", membershipID, id, `membership_id=?`, membershipID)
		return err
	})
}

// deleteScheduleTx deletes schedule id if cond still holds, ending its permission to post first: the
// foreign key would take the permission with it and the audit log would never say it ended. The
// schedule is locked before the permission, as every other writer does.
func deleteScheduleTx(ctx context.Context, tx *sqlTx, actorKind, actorID, id, cond string, args ...any) (bool, error) {
	where, args := `id=? AND `+cond, append([]any{id}, args...)
	found, err := affected(tx.ExecContext(ctx, `UPDATE schedule SET id=id WHERE `+where, args...))
	if err != nil || !found {
		return false, err
	}
	if err := deleteTeamsPermissions(ctx, tx, "schedule_id=?", id, TeamsRunScheduleDeleted, actorKind, actorID); err != nil {
		return false, err
	}
	return affected(tx.ExecContext(ctx, `DELETE FROM schedule WHERE `+where, args...))
}

// scheduleNotPaused spares exactly the rows scheduleOutcomeOf (package main) calls paused: not armed,
// and never run or armed again since the last run. The two must agree, or the Agent is told "pending"
// about a row its delete is then refused for.
const scheduleNotPaused = `((enabled=1 AND next_run<>'' AND approval_pending=0) OR (last_run<>'' AND rearmed_after_run=0))`

func (s *SQL) DeleteScheduleUnlessPaused(ctx context.Context, id, membershipID string) (bool, error) {
	deleted := false
	err := s.teamsTx(ctx, func(tx *sqlTx, _ func(Notification) error) (err error) {
		deleted, err = deleteScheduleTx(ctx, tx, "membership", membershipID, id, `membership_id=? AND `+scheduleNotPaused, membershipID)
		return err
	})
	return deleted && err == nil, err
}

func (s *SQL) CancelDueWakeSchedules(ctx context.Context, membershipID, nowRFC string) error {
	// spec is the original time watch instant. next_run moves on retry.
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM schedule WHERE membership_id=? AND session_mode='wake' AND (spec<=? OR next_run<>spec)`,
		membershipID, nowRFC)
	return err
}

// RecordWakeAttempt moves a wake's next attempt or disarms a spent wake.
// A stale attempt cannot change the current booking or recreate a cancelled one.
func (s *SQL) RecordWakeAttempt(ctx context.Context, sch Schedule, lastRun, lastStatus, nextRun string, notice *Notification) (bool, error) {
	if notice == nil {
		return recordWakeAttempt(ctx, s.db, sch, lastRun, lastStatus, nextRun)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if advanced, err := recordWakeAttempt(ctx, tx, sch, lastRun, lastStatus, nextRun); err != nil || !advanced {
		return false, err
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM membership WHERE id=? AND status='active')`, sch.MembershipID).Scan(&active); err != nil {
		return false, err
	}
	n := *notice
	n.MembershipID = sch.MembershipID
	var inserted bool
	if active {
		inserted, err = insertNotification(ctx, tx, n)
		if err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if inserted && s.onNotification != nil {
		s.onNotification(n)
	}
	return true, nil
}

func recordWakeAttempt(ctx context.Context, q memoQuerier, sch Schedule, lastRun, lastStatus, nextRun string) (bool, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE schedule SET next_run=?, last_run=?, last_status=?, updated_at=?, enabled=?
		 WHERE id=? AND membership_id=? AND session_mode='wake' AND enabled=1 AND next_run=?`,
		nextRun, lastRun, lastStatus, lastRun, b2i(nextRun != ""), sch.ID, sch.MembershipID, sch.NextRun)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ScheduleArm is the booking a fire is taken from: the row's next_run, enabled and
// manual_fire_pending as the scheduler listed them. Every write that arms or disarms a row
// changes at least one of them, while an edit that keeps an armed row's time changes none,
// so the fire still spends that slot. Generation is deliberately not part of it: an edit
// that leaves the time alone bumps it, and refusing the advance then would fire the slot again.
type ScheduleArm struct {
	NextRun           string
	Enabled           bool
	ManualFirePending bool
}

// Arm is the booking the row holds as read.
func (sc Schedule) Arm() ScheduleArm {
	return ScheduleArm{NextRun: sc.NextRun, Enabled: sc.Enabled, ManualFirePending: sc.ManualFirePending}
}

func (s *SQL) RecordScheduleFire(ctx context.Context, id string, from ScheduleArm, lastRun, lastStatus, nextRun string, enabled bool, updatedAt string) (bool, error) {
	// Clear manual_fire_pending on every fire: the run-now signal is consumed once the
	// fire it requested has happened (the scheduler already read it to tag the run).
	res, err := s.db.ExecContext(ctx,
		`UPDATE schedule SET last_run=?, last_status=?, next_run=?, enabled=?, updated_at=?, manual_fire_pending=0, held_by_removal=0, rearmed_after_run=0
		 WHERE id=? AND next_run=? AND enabled=? AND manual_fire_pending=?`,
		lastRun, lastStatus, nextRun, b2i(enabled), updatedAt, id, from.NextRun, b2i(from.Enabled), b2i(from.ManualFirePending))
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return n > 0, err
	}
	// Changed (or deleted) while the fire was delivered. The run still happened, so it is stamped;
	// the booking, its run-now flag and rearmed_after_run belong to the newer write and stay, which
	// also keeps that run reading as superseded until the scheduler records the next. The flag is
	// still set only by a run-now pressed during the delivery: every write that replaces a booking
	// (pause, resume, an edit that moves or disarms it) clears it; a move needs a booking that is
	// not due yet, which a pending run-now never is.
	_, err = s.db.ExecContext(ctx,
		`UPDATE schedule SET last_run=?, last_status=?, updated_at=? WHERE id=?`,
		lastRun, lastStatus, updatedAt, id)
	return false, err
}

// ClaimScheduleGateFire: see the interface. The compare is on next_run and the stored
// fingerprint, so two concurrent ticks that both listed the row cannot both win, and an owner's
// pause or edit between the list and the claim wins over the claim.
func (s *SQL) ClaimScheduleGateFire(ctx context.Context, c ScheduleGateClaim) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE schedule SET next_run=?, gate_fired_fingerprint=?, gate_fired_at=?, gate_window_start=?,
		   gate_window_count=?, gate_last_eval_at=?, gate_last_verdict=?
		 WHERE id=? AND enabled=1 AND next_run=? AND gate_fired_fingerprint=? AND gate_kind=? AND gate_spec=?`,
		c.NextRun, c.Fingerprint, c.FiredAt, c.WindowStart, c.WindowCount, c.FiredAt, c.Verdict,
		c.ID, c.Slot, c.PrevFingerprint, c.GateKind, c.GateSpec)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RecordScheduleGateEval: see the interface.
func (s *SQL) RecordScheduleGateEval(ctx context.Context, id, slot, nextRun, evalAt, verdict, gateSpec string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE schedule SET next_run=?, gate_last_eval_at=?, gate_last_verdict=?
		 WHERE id=? AND enabled=1 AND next_run=? AND gate_spec=?`,
		nextRun, evalAt, verdict, id, slot, gateSpec)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MarkScheduleGateDelivered: see the interface.
func (s *SQL) MarkScheduleGateDelivered(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE schedule SET gate_last_verdict='fire' WHERE id=? AND gate_last_verdict='claimed'`, id)
	return err
}

// ResetScheduleGateLedger: see the interface.
func (s *SQL) ResetScheduleGateLedger(ctx context.Context, id, membershipID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE schedule SET gate_fired_fingerprint='', gate_fired_at='', gate_window_start='',
		   gate_window_count=0, gate_last_eval_at='', gate_last_verdict=''
		 WHERE id=? AND membership_id=?`, id, membershipID)
	return err
}

// HoldScheduleForRemoval records a slot that came due while the owner's membership was
// inactive: the fire is stamped as skipped and the row paused and marked held_by_removal,
// in one statement that applies only while the membership is still not active AND the row
// is still the enabled one the scheduler listed at slot (enabled=1, next_run=slot). held=
// false means nothing was written: the person was re-invited first, or the owner paused,
// edited or re-ran the row after it was listed — a hold must never be stamped on top of
// the owner's own change, or the next re-invite would resume what they stopped.
func (s *SQL) HoldScheduleForRemoval(ctx context.Context, id, slot, lastRun, lastStatus, updatedAt string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE schedule SET last_run=?, last_status=?, next_run='', enabled=0, updated_at=?,
		   manual_fire_pending=0, held_by_removal=1, rearmed_after_run=0
		 WHERE id=? AND enabled=1 AND next_run=?
		   AND NOT EXISTS (SELECT 1 FROM membership m WHERE m.id=schedule.membership_id AND m.status='active')`,
		lastRun, lastStatus, updatedAt, id, slot)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ResumeScheduleHeldByRemoval re-enables a row only while it still carries
// held_by_removal, so an owner's pause landing between the caller's read and this write
// wins. resumed=false means there was nothing to resume.
func (s *SQL) ResumeScheduleHeldByRemoval(ctx context.Context, id, membershipID, nextRun, updatedAt string) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE schedule SET enabled=1, next_run=?, updated_at=?, held_by_removal=0, rearmed_after_run=1
		 WHERE id=? AND membership_id=? AND held_by_removal=1`,
		nextRun, updatedAt, id, membershipID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// MarkManualFirePending flags a run-now request: it sets next_run so the ticker fires the
// schedule immediately AND records that this next fire was manually triggered, so the run
// history can distinguish it from an automatic scheduled fire (docs/log/38). enabled is forced
// true (run-now on a paused schedule is rejected earlier). membership_id scopes the write.
func (s *SQL) MarkManualFirePending(ctx context.Context, id, membershipID, origin, nextRun, updatedAt string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if origin == ScheduleOriginSession {
		if err := refuseTeamsPermitted(ctx, tx, id, membershipID); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE schedule SET enabled=1, next_run=?, manual_fire_pending=1, manual_fire_origin=?, updated_at=?, held_by_removal=0, rearmed_after_run=1 WHERE id=? AND membership_id=?`,
		nextRun, origin, updatedAt, id, membershipID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQL) AppendScheduleRun(ctx context.Context, run ScheduleRun, keepN int) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO schedule_run(id, schedule_id, membership_id, fired_at, status, detail, session, trigger_kind, slot, origin) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		run.ID, run.ScheduleID, run.MembershipID, run.FiredAt, run.Status, run.Detail, run.Session, run.Trigger, run.Slot, run.Origin); err != nil {
		return err
	}
	if keepN <= 0 {
		return nil
	}
	// Trim to the keepN most recent rows for this schedule. The NOT IN (…LIMIT…)
	// subquery is dialect-neutral across SQLite and Postgres.
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM schedule_run WHERE schedule_id=? AND id NOT IN (
		   SELECT id FROM schedule_run WHERE schedule_id=? ORDER BY fired_at DESC LIMIT ?)`,
		run.ScheduleID, run.ScheduleID, keepN)
	return err
}

func (s *SQL) MarkScheduleRunNotExecuted(ctx context.Context, scheduleID, membershipID, session, slot, status, detail string) (bool, bool, error) {
	if slot == "" {
		return false, false, nil
	}
	// The status condition sits in the UPDATE, not in choosing the run: a repeated report
	// must find the run it already marked and change nothing, never move on to a later run.
	res, err := s.db.ExecContext(ctx,
		`UPDATE schedule_run SET status=?, detail=?
		 WHERE schedule_id=? AND membership_id=? AND session=? AND slot=? AND status LIKE 'fired%'`,
		status, detail, scheduleID, membershipID, session, slot)
	if err != nil {
		return false, false, err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return n > 0, n > 0, err
	}
	var n int
	err = s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schedule_run WHERE schedule_id=? AND membership_id=? AND session=? AND slot=?`,
		scheduleID, membershipID, session, slot).Scan(&n)
	return n > 0, false, err
}

func (s *SQL) MarkScheduleRunSilent(ctx context.Context, scheduleID, membershipID, session, slot string) (bool, bool, error) {
	if slot == "" {
		return false, false, nil
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE schedule_run SET status=?
		 WHERE schedule_id=? AND membership_id=? AND session=? AND slot=? AND status='fired'`,
		ScheduleStatusFiredSilent, scheduleID, membershipID, session, slot)
	if err != nil {
		return false, false, err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return n > 0, n > 0, err
	}
	var n int
	err = s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schedule_run WHERE schedule_id=? AND membership_id=? AND session=? AND slot=?`,
		scheduleID, membershipID, session, slot).Scan(&n)
	return n > 0, false, err
}

func (s *SQL) ListLostScheduleRuns(ctx context.Context, membershipID string) ([]ScheduleRun, error) {
	// A gate can record a lost fire and make the next one in the same second: that one is over.
	rows, err := s.db.QueryContext(ctx, `SELECT r.schedule_id, r.fired_at, r.status FROM schedule_run r
		JOIN schedule s ON s.id=r.schedule_id AND s.membership_id=r.membership_id
		WHERE r.membership_id=? AND ((r.fired_at=s.last_run AND s.last_status LIKE 'fired%' AND r.status NOT LIKE 'fired%' AND r.status NOT LIKE 'error:gate:%')
			OR (r.fired_at>s.last_run AND r.status=?)) ORDER BY r.fired_at`, membershipID, ScheduleStatusGateLost)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScheduleRun
	for rows.Next() {
		r := ScheduleRun{MembershipID: membershipID}
		if err := rows.Scan(&r.ScheduleID, &r.FiredAt, &r.Status); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *SQL) ListScheduleRuns(ctx context.Context, scheduleID, membershipID string, limit int) ([]ScheduleRun, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, schedule_id, membership_id, fired_at, status, detail, session, trigger_kind, slot, origin FROM schedule_run
		 WHERE schedule_id=? AND membership_id=? ORDER BY fired_at DESC LIMIT ?`,
		scheduleID, membershipID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScheduleRun
	for rows.Next() {
		var r ScheduleRun
		if err := rows.Scan(&r.ID, &r.ScheduleID, &r.MembershipID, &r.FiredAt, &r.Status, &r.Detail, &r.Session, &r.Trigger, &r.Slot, &r.Origin); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
