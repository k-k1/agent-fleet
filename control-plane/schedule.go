package main

// schedule.go — scheduled-execution operator API (docs/log/38 + ADR0021 P3). The handlers
// are the CP-native face the in-container operator reaches through the /internal/schedules
// bridge (schedule_bridge.go, AF_SCHEDULE_TOKEN). Definitions live in the CP DB because
// the CP is the only thing alive while a workspace is stopped. The scheduler goroutine
// (scheduler.go) reads them; these handlers are the write/inspect side.
//
// The NL->spec translation is the operator LLM's job (ADR0021 decision 7): the create/
// update tools receive a STRUCTURED spec (spec_kind + spec + tz) and this API validates
// it and computes the concrete next fire, which the operator reads back to the user.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/cronspec"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedlimit"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

type scheduleAPI struct {
	cp    schedsrv.CP
	store store.ScheduleStore
	// holdTokenWrites holds a schedule written on the schedule-token face until the member
	// approves it in the Console (#4631). The token is shared by every process of the workspace, so
	// the Fleet Operator's schedules are held too: nothing tells it apart from a session without a
	// credential the sessions cannot read.
	holdTokenWrites bool
}

func newScheduleAPI(cp schedsrv.CP) scheduleAPI {
	return scheduleAPI{cp: cp, store: cp.Store(), holdTokenWrites: true}
}

// scheduleHeldNotice is what a token-face answer says about a schedule waiting for approval.
const scheduleHeldNotice = "このスケジュールはメンバーの承認待ちです。Console で承認されるまで実行されません。"

// scheduleDTO is the wire shape for a schedule (create input + list/get output). Snake
// case matches the MCP tool args, forwarded verbatim as the request body.
type scheduleDTO struct {
	ID          string `json:"id,omitempty"`
	SpecKind    string `json:"spec_kind"`
	Spec        string `json:"spec"`
	SpecLabel   string `json:"spec_label,omitempty"`
	TZ          string `json:"tz,omitempty"`
	WakePolicy  string `json:"wake_policy,omitempty"`
	SessionMode string `json:"session_mode,omitempty"`
	ReuseTarget string `json:"reuse_target,omitempty"`
	AgentKind   string `json:"agent_kind,omitempty"`
	Model       string `json:"model,omitempty"`
	// Route / RouteConnection are the explicit model route the fire's created session runs on
	// (ADR 0128): a route id and a stable reference to its connection. Omitted = no selection,
	// the kind's own resolution rules, as every schedule written before them.
	Route           string `json:"route,omitempty"`
	RouteConnection string `json:"route_connection,omitempty"`
	Repo            string `json:"repo,omitempty"`
	Worktree        string `json:"worktree,omitempty"`
	NewBranch       bool   `json:"new_branch,omitempty"`
	Prompt          string `json:"prompt,omitempty"`
	OverlapPolicy   string `json:"overlap_policy,omitempty"`
	// Reuse (P6): Rotation is the JSON rotation policy blob, MissingTargetPolicy governs a
	// pinned reuse whose target is gone. The reuse ledger (ReuseSession/ReuseRunCount) is
	// read-only output so the operator/Console can show which session is current.
	Rotation            string `json:"rotation,omitempty"`
	MissingTargetPolicy string `json:"missing_target_policy,omitempty"`
	ReuseSession        string `json:"reuse_session,omitempty"`
	ReuseRunCount       int    `json:"reuse_run_count,omitempty"`
	OwnerConv           string `json:"owner_conv,omitempty"`
	// Report opts the fire's session into the docs/log/30 completion report back to the
	// owner conversation. Default false = no report (the fire runs silently).
	Report bool `json:"report"`
	// StopAfterRun folds the fire's session away once it has finished the prompt
	// (docs/log/85). Default false = leave it running. Ignored in session_mode=assistant,
	// which drives a conversation and holds no session.
	StopAfterRun bool `json:"stop_after_run"`
	// DeliverTo is where a fire's result goes when Report is on (issue #1560): any of
	// operator, notifications, discord, slack. Empty on input means operator alone, today's
	// report; the output always names the resolved list.
	DeliverTo []string `json:"deliver_to"`
	// Silent lets an answer that is exactly scheduleSilentSentinel deliver nothing.
	Silent bool `json:"silent"`
	// ShowInSessions lists the worktree children a run starts in the Console's repository tree and
	// Sessions list as the member's own (#5070). Default false = Schedules view only.
	ShowInSessions bool `json:"show_in_sessions"`
	Enabled        bool `json:"enabled"`
	// ApprovalPending is true while a schedule a session wrote waits for the member's approval:
	// it does not fire until then (#4631).
	ApprovalPending bool `json:"approval_pending,omitempty"`
	// Generation is the version the Console sends back on approve and on an edit, so a write judged
	// from a version the member no longer sees is refused with 409 (#4834, #5492).
	Generation   int    `json:"generation"`
	NextRun      string `json:"next_run,omitempty"`
	NextRunLocal string `json:"next_run_local,omitempty"` // next_run rendered in the schedule's tz
	LastRun      string `json:"last_run,omitempty"`
	LastStatus   string `json:"last_status,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
	// Warning is set on a create/run_now response when the scheduler goroutine is not
	// running on this deployment — the schedule is stored but will never fire until an
	// operator enables it (AF_SCHEDULER_INTERVAL). Empty otherwise. The operator relays it.
	Warning string `json:"warning,omitempty"`
	// Gate is the optional check that decides whether a due tick fires (scheduler_gate.go). Nil
	// = ungated, today's behaviour. On output it also carries the gate's last evaluation.
	Gate *scheduleGateDTO `json:"gate,omitempty"`
}

// withSchedulerWarning stamps the "scheduler disabled" note onto a DTO when the scheduler
// goroutine is not running, so create/run_now do not silently succeed on a deployment that
// never fires anything. A no-op when the scheduler is enabled.
func withSchedulerWarning(d scheduleDTO) scheduleDTO {
	if !schedulerRunning {
		d.Warning = "このデプロイでは定時実行スケジューラが無効（AF_SCHEDULER_INTERVAL 未設定）のため、登録しても発火しません。運用者に有効化を依頼してください。"
	}
	return d
}

func scheduleToDTO(s store.Schedule) scheduleDTO {
	d := scheduleDTO{
		ID: s.ID, SpecKind: s.SpecKind, Spec: s.Spec, SpecLabel: s.SpecLabel, TZ: s.TZ,
		WakePolicy: s.WakePolicy, SessionMode: s.SessionMode, ReuseTarget: s.ReuseTarget,
		AgentKind: s.AgentKind, Model: s.Model, Route: s.Route, RouteConnection: s.RouteConnection,
		Repo: s.Repo, Worktree: s.Worktree,
		NewBranch: s.NewBranch, Prompt: s.Prompt, OverlapPolicy: s.OverlapPolicy,
		Rotation: s.Rotation, MissingTargetPolicy: s.MissingTargetPolicy,
		ReuseSession: s.ReuseSession, ReuseRunCount: s.ReuseRunCount,
		OwnerConv: s.OwnerConv, Report: s.Report, StopAfterRun: s.StopAfterRun,
		DeliverTo: scheduleTargets(s.DeliverTo), Silent: s.Silent, ShowInSessions: s.ShowInSessions, Enabled: s.Enabled, ApprovalPending: s.ApprovalPending, Generation: s.Generation, NextRun: s.NextRun, LastRun: s.LastRun,
		LastStatus: s.LastStatus, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
		Gate: scheduleGateToDTO(s),
	}
	// Render the next fire in the schedule's own zone so the operator can read back a
	// human-friendly "next: 2026-07-23 09:00 JST" for confirmation (ADR0021 §④'').
	//
	// Deliberately NOT the member's timeZone / regionFormat (#3217): those live in the
	// workspace's ui-prefs, which the CP neither stores nor can read while the workspace is
	// stopped, and the read-back must match the spec it confirms ("daily 09:00 JST"). A viewer
	// that wants its own zone formats the machine field next_run (RFC 3339 UTC) instead; the
	// Console does so when the member has chosen a zone or region.
	if t, err := time.Parse(time.RFC3339, s.NextRun); err == nil {
		d.NextRunLocal = t.In(cronspec.Location(s.TZ)).Format("2006-01-02 15:04 MST")
	}
	return d
}

// applyScheduleDefaults fills the optional policy fields so the operator can omit them.
func applyScheduleDefaults(s *store.Schedule) {
	if s.TZ == "" {
		s.TZ = "UTC"
	}
	if s.WakePolicy == "" {
		s.WakePolicy = "wake"
	}
	if s.SessionMode == "" {
		s.SessionMode = "new"
	}
	if s.AgentKind == "" {
		s.AgentKind = "claude"
	}
	if s.OverlapPolicy == "" {
		s.OverlapPolicy = "skip"
	}
	if s.MissingTargetPolicy == "" {
		s.MissingTargetPolicy = "recreate"
	}
}

// validateScheduleDTO normalizes + validates a create input into a Schedule (id/ledger
// unset). It enforces the enum fields and the spec/tz, and requires a prompt.
// scheduleRoutePolicyRefusal is the credential policy at a schedule's save (ADR 0138 D12): a
// route the policy forbids is not saved. An assistant or wake-only schedule launches no session,
// and an empty selection is the Agent's to judge at the fire.
func (a scheduleAPI) scheduleRoutePolicyRefusal(ctx context.Context, s store.Schedule) *apiError {
	if s.SessionMode == "assistant" || s.SessionMode == scheduleModeWake {
		return nil
	}
	return fromScheduleErr(a.cp.RoutePolicyRefusal(ctx, s.TenantID, s.Route))
}

func validateScheduleDTO(mv store.MembershipView, in scheduleDTO) (store.Schedule, *apiError) {
	s := store.Schedule{
		MembershipID: mv.MembershipID, TenantID: mv.TenantID,
		OwnerConv: strings.TrimSpace(in.OwnerConv),
		SpecKind:  strings.TrimSpace(in.SpecKind), Spec: strings.TrimSpace(in.Spec),
		SpecLabel: strings.TrimSpace(in.SpecLabel), TZ: strings.TrimSpace(in.TZ),
		WakePolicy: strings.TrimSpace(in.WakePolicy), SessionMode: strings.TrimSpace(in.SessionMode),
		ReuseTarget: strings.TrimSpace(in.ReuseTarget), AgentKind: strings.TrimSpace(in.AgentKind),
		Model: strings.TrimSpace(in.Model), Repo: strings.TrimSpace(in.Repo),
		Route: strings.TrimSpace(in.Route), RouteConnection: strings.TrimSpace(in.RouteConnection),
		Worktree: strings.TrimSpace(in.Worktree), NewBranch: in.NewBranch,
		Prompt: in.Prompt, OverlapPolicy: strings.TrimSpace(in.OverlapPolicy),
		Rotation: strings.TrimSpace(in.Rotation), MissingTargetPolicy: strings.TrimSpace(in.MissingTargetPolicy),
		Report: in.Report, StopAfterRun: in.StopAfterRun, Silent: in.Silent, ShowInSessions: in.ShowInSessions,
	}
	// Checked on the raw value: the trim above would turn " codex" into a registered kind, and
	// the create paths take a kind exactly or not at all (the stored row is then exact too).
	if aerr := checkScheduleKind(in.AgentKind, in.SessionMode); aerr != nil {
		return store.Schedule{}, aerr
	}
	targets, aerr := normalizeScheduleTargets(in.DeliverTo)
	if aerr != nil {
		return store.Schedule{}, aerr
	}
	s.DeliverTo = targets
	applyScheduleDefaults(&s)
	// After the defaults: a blank agent_kind is claude, and the route is judged against that.
	if aerr := checkScheduleRoute(s.AgentKind, s.Route, s.RouteConnection, s.SessionMode); aerr != nil {
		return store.Schedule{}, aerr
	}
	if strings.TrimSpace(s.Prompt) == "" {
		return store.Schedule{}, &apiError{http.StatusBadRequest, "bad_prompt", "prompt is required"}
	}
	if aerr := validateScheduleFields(s); aerr != nil {
		return store.Schedule{}, aerr
	}
	return s, nil
}

// checkScheduleKind refuses an unregistered agent_kind as typed. An assistant fire ignores
// agent_kind, so it is not validated there; otherwise it is the kind every fire creates, and an
// unregistered spelling would only fail at fire time (it used to run claude silently).
func checkScheduleKind(kind, sessionMode string) *apiError {
	if strings.TrimSpace(sessionMode) == "assistant" {
		return nil
	}
	if err := agentkinds.CheckCreateKind(kind); err != nil {
		return &apiError{http.StatusBadRequest, "bad_kind", err.Error()}
	}
	return nil
}

// scheduleRouteError is the static route gate for the sessions a schedule creates, shared by
// create, update and the fire itself (ADR 0128 decision 12). An empty route with an empty
// connection is the unchanged case. An assistant fire drives no session, so a route on it could
// only be ignored, and ignoring a selection is never allowed: it is refused instead.
func scheduleRouteError(kind, route, connection, sessionMode string) (code string, err error) {
	route, connection = strings.TrimSpace(route), strings.TrimSpace(connection)
	if route == "" && connection == "" {
		return "", nil
	}
	if strings.TrimSpace(sessionMode) == "assistant" {
		return agentroutes.CodeBadRoute, fmt.Errorf("route does not apply to an assistant schedule, which creates no session")
	}
	return agentroutes.CheckCreateRoute(agentkinds.InjectKind(kind), &agentroutes.Selection{Route: route, Connection: connection})
}

// checkScheduleRoute is scheduleRouteError as an API answer.
func checkScheduleRoute(kind, route, connection, sessionMode string) *apiError {
	if code, err := scheduleRouteError(kind, route, connection, sessionMode); err != nil {
		return &apiError{http.StatusBadRequest, code, err.Error()}
	}
	return nil
}

// scheduleRouteBody is a schedule's selection as the create body's route field: nil when the
// schedule names none, so a create without a selection carries no route key at all.
func scheduleRouteBody(sch store.Schedule) map[string]any {
	route := strings.TrimSpace(sch.Route)
	if route == "" && strings.TrimSpace(sch.RouteConnection) == "" {
		return nil
	}
	out := map[string]any{"route": route}
	if c := strings.TrimSpace(sch.RouteConnection); c != "" {
		out["connection"] = c
	}
	return out
}

// validateScheduleFields checks the enums + spec/tz shared by create and update.
func validateScheduleFields(s store.Schedule) *apiError {
	if err := validateSpec(s.SpecKind, s.Spec, s.TZ); err != nil {
		return &apiError{http.StatusBadRequest, "bad_spec", err.Error()}
	}
	if !oneOf(s.WakePolicy, "wake", "skip", "catch_up") {
		return &apiError{http.StatusBadRequest, "bad_wake_policy", "wake_policy must be wake, skip, or catch_up"}
	}
	if !oneOf(s.OverlapPolicy, "skip", "queue", "restart") {
		return &apiError{http.StatusBadRequest, "bad_overlap_policy", "overlap_policy must be skip, queue, or restart"}
	}
	// "assistant" (docs/log/38, assistant fire): the fire runs one assistant-chat turn in a
	// conversation (reuse_target = "a…" slug / UUID, empty = the schedule's owner_conv)
	// instead of driving a session. repo/agent_kind/model are ignored in that mode —
	// the conversation carries its own provider/model/persona.
	if !oneOf(s.SessionMode, "new", "reuse", "assistant") {
		return &apiError{http.StatusBadRequest, "bad_session_mode", "session_mode must be new, reuse, or assistant"}
	}
	if s.MissingTargetPolicy != "" && !oneOf(s.MissingTargetPolicy, "recreate", "fail") {
		return &apiError{http.StatusBadRequest, "bad_missing_target_policy", "missing_target_policy must be recreate or fail"}
	}
	if err := validateRotation(s.Rotation); err != nil {
		return &apiError{http.StatusBadRequest, "bad_rotation", err.Error()}
	}
	// An assistant fire's result is the turn it adds to the conversation itself, so there is
	// nothing for a target list or the sentinel to route.
	if s.SessionMode == "assistant" && (s.Silent || (s.DeliverTo != "" && s.DeliverTo != scheduleTargetOperator)) {
		return &apiError{http.StatusBadRequest, "bad_delivery", "deliver_to and silent apply to session_mode new and reuse only"}
	}
	return nil
}

// Delivery targets of a schedule's result (issue #1560). Only destinations that already
// exist: the owner's operator conversation, the notification center, and the member's own
// chat-bridge connections. The Agent checks a bridge's connection and identity binding at
// delivery time, because the connection lives in the member's workspace, not here.
const (
	scheduleTargetOperator      = "operator"
	scheduleTargetNotifications = "notifications"
	scheduleTargetDiscord       = "discord"
	scheduleTargetSlack         = "slack"
)

// scheduleSilentSentinel is the whole final answer that marks a run with nothing to say.
// Compared trimmed and case-sensitive, by the Agent, which sees the answer.
const scheduleSilentSentinel = "[SILENT]"

// normalizeScheduleTargets validates a target list and stores it in a fixed order, so the
// same choice is always the same column value. An empty list stays empty (= operator).
func normalizeScheduleTargets(in []string) (string, *apiError) {
	seen := map[string]bool{}
	for _, t := range in {
		t = strings.TrimSpace(t)
		if !oneOf(t, scheduleTargetOperator, scheduleTargetNotifications, scheduleTargetDiscord, scheduleTargetSlack) {
			return "", &apiError{http.StatusBadRequest, "bad_deliver_to", "deliver_to entries must be operator, notifications, discord, or slack"}
		}
		seen[t] = true
	}
	var out []string
	for _, t := range []string{scheduleTargetOperator, scheduleTargetNotifications, scheduleTargetDiscord, scheduleTargetSlack} {
		if seen[t] {
			out = append(out, t)
		}
	}
	return strings.Join(out, ","), nil
}

// scheduleTargets is the resolved target list of a stored column value: empty is operator.
func scheduleTargets(col string) []string {
	if col == "" {
		return []string{scheduleTargetOperator}
	}
	return strings.Split(col, ",")
}

// scheduleHasTarget reports whether the schedule's resolved targets include t.
func scheduleHasTarget(sch store.Schedule, t string) bool {
	return oneOf(t, scheduleTargets(sch.DeliverTo)...)
}

func oneOf(v string, allowed ...string) bool {
	for _, a := range allowed {
		if v == a {
			return true
		}
	}
	return false
}

// getOwned fetches a schedule and asserts the caller owns it (404 otherwise, so a
// foreign id is indistinguishable from a missing one).
func (a scheduleAPI) getOwned(r *http.Request, id string, mv store.MembershipView) (store.Schedule, *apiError) {
	sch, ok, err := a.store.GetSchedule(r.Context(), id)
	if err != nil {
		return store.Schedule{}, internalErr(err)
	}
	// A wake-only target is not a schedule the member owns: it answers like a missing one.
	if !ok || sch.MembershipID != mv.MembershipID || isWakeSchedule(sch) {
		return store.Schedule{}, &apiError{http.StatusNotFound, "not_found", "schedule not found"}
	}
	return sch, nil
}

// --- handlers -------------------------------------------------------------------

func (a scheduleAPI) list(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	rows, err := a.store.ListSchedules(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := make([]scheduleDTO, 0, len(rows))
	for _, s := range rows {
		if isWakeSchedule(s) {
			continue // the watch engine's hidden target (scheduler_wake.go)
		}
		out = append(out, scheduleToDTO(s))
	}
	writeJSON(w, http.StatusOK, out)
}

func (a scheduleAPI) create(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in scheduleDTO
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	s, aerr := validateScheduleDTO(mv, in)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if aerr := a.scheduleRoutePolicyRefusal(r.Context(), s); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if in.Gate != nil {
		if _, aerr := applyGateDTO(r.Context(), a.cp.Store(), &s, *in.Gate); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		if aerr := checkGateFits(s); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}
	next, err := initialNextRun(s, time.Now().UTC())
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_spec", err.Error()})
		return
	}
	s.ID = "sch_" + store.NewID()
	s.ApprovalPending = a.holdTokenWrites && viaScheduleToken(r)
	s.Enabled = true
	s.NextRun = next
	s.CreatedAt = store.NowTS()
	s.UpdatedAt = s.CreatedAt
	if err := a.store.CreateSchedule(r.Context(), s); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	d := withSchedulerWarning(scheduleToDTO(s))
	if s.ApprovalPending {
		d.Warning = scheduleHeldNotice
	}
	writeJSON(w, http.StatusCreated, d)
}

// update patches a schedule. Nil pointer fields are left unchanged; when the spec or tz
// changes the next fire is recomputed so the ledger stays consistent with the new spec.
//
// The Console face must name the generation the member saw: a form or a confirmation left open while
// another tab changed the schedule would otherwise overwrite that change (#5492). The token face may
// omit it, since the operator's tool describes an edit rather than the version it was read from.
func (a scheduleAPI) update(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	sch, aerr := a.getOwned(r, id, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	var p schedulePatch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	if p.Generation == nil && !viaScheduleToken(r) {
		writeAPIErr(w, errScheduleGenerationRequired)
		return
	}
	// Before the fields are judged: a patch built on an old version may be invalid only against the
	// new one, and the member's next step is to look at that version. UpdateSchedule's WHERE compares
	// the same generation again, so a write landing after this read is refused too.
	if p.Generation != nil && *p.Generation != sch.Generation {
		writeAPIErr(w, errScheduleEditStale)
		return
	}
	before := sch
	specChanged, aerr := p.apply(&sch)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	applyScheduleDefaults(&sch)
	// A re-sent identical timing must not move an approved next fire (#4631): only a token-face
	// write under the hold is judged, so the Console and the default keep recomputing as before.
	if specChanged && a.holdTokenWrites && viaScheduleToken(r) &&
		before.SpecKind == sch.SpecKind && before.Spec == sch.Spec && before.TZ == sch.TZ {
		specChanged = false
	}
	if aerr := validateScheduleFields(sch); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if aerr := a.scheduleRoutePolicyRefusal(r.Context(), sch); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if strings.TrimSpace(sch.Prompt) == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_prompt", "prompt is required"})
		return
	}
	resetGate := false
	if p.Gate != nil {
		var aerr *apiError
		if resetGate, aerr = applyGateDTO(r.Context(), a.cp.Store(), &sch, *p.Gate); aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
	}
	// Judged on every edit, not only a gate edit: moving a gated schedule to reuse or once
	// would otherwise leave a gate nothing evaluates.
	if aerr := checkGateFits(sch); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	// Recompute the next fire when the schedule is enabled and its timing changed, so an
	// edited cron/interval/once takes effect on the right instant.
	if specChanged && sch.Enabled {
		next, err := initialNextRun(sch, time.Now().UTC())
		if err != nil {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_spec", err.Error()})
			return
		}
		sch.NextRun = next
	}
	if before.GateKind != sch.GateKind || before.GateSpec != sch.GateSpec || scheduleRunShapeChanged(before, sch) {
		// A generic edit may move a booking or repurpose it, but cannot turn a schedule into one.
		if !schedlimit.IsBooking(before) || !schedlimit.IsBooking(sch) {
			sch.ManagedKind = ""
		}
		if a.holdTokenWrites && viaScheduleToken(r) {
			sch.ApprovalPending = true
		}
		// Only here: a time after the last run says that somebody changed what runs, and the
		// Assistant then stops telling that run's failure.
		sch.UpdatedAt = store.NowTS()
	}
	if err := a.store.UpdateSchedule(r.Context(), sch, before.Arm()); err != nil {
		if errors.Is(err, store.ErrScheduleChanged) {
			// The same refusal covers two cases the member answers differently. With the generation
			// unmoved only the booking changed (errScheduleEditRaced): what they
			// saw is still the schedule, and the same edit can be sent again.
			if cur, ok, gerr := a.store.GetSchedule(r.Context(), id); gerr == nil && ok && cur.Generation == before.Generation {
				writeAPIErr(w, errScheduleEditRaced)
				return
			}
			writeAPIErr(w, errScheduleEditStale)
			return
		}
		writeAPIErr(w, internalErr(err))
		return
	}
	sch.Generation++
	if resetGate {
		if err := a.cp.Store().ResetScheduleGateLedger(r.Context(), sch.ID, sch.MembershipID); err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		sch.GateFiredFingerprint, sch.GateFiredAt, sch.GateWindowStart, sch.GateWindowCount = "", "", "", 0
		sch.GateLastEvalAt, sch.GateLastVerdict = "", ""
	}
	// UpdateSchedule emptied the stored ledger on the same condition; the answer shows the row as it is.
	if sch.ReuseTarget != before.ReuseTarget || sch.SessionMode != before.SessionMode {
		sch.ReuseSession, sch.ReuseStartedAt, sch.ReuseRunCount = "", "", 0
	}
	d := scheduleToDTO(sch)
	if sch.ApprovalPending {
		d.Warning = scheduleHeldNotice
	}
	writeJSON(w, http.StatusOK, d)
}

// errScheduleEditStale refuses an edit made from a version of the schedule that is no longer current.
var errScheduleEditStale = &apiError{http.StatusConflict, "schedule_changed", "schedule was changed by another request since it was read; read it again and retry"}

// errScheduleEditRaced refuses an edit whose write met a change of the booking on the same version of
// the schedule: a run was recorded or requested, or a gate check moved the next run without one.
// Nothing was written and sending it again is safe.
var errScheduleEditRaced = &apiError{http.StatusConflict, "schedule_run_raced", "the schedule's next run changed while the edit was being saved; nothing was changed, send the edit again"}

// errScheduleGenerationRequired has a code of its own because a Console loaded before the field
// existed shows the message of a code it does not know, and its own words for bad_request.
var errScheduleGenerationRequired = &apiError{http.StatusBadRequest, "schedule_generation_required", "generation (the version being edited) is required; reload the Console and edit the schedule again"}

// scheduleRunShapeChanged reports whether an edit changed anything a fire does or when it fires:
// prompt, timing, target, delivery, and the policies that alter whether or how a fire starts.
// The member approved that whole shape, so a session changing any of it puts the schedule back on
// hold (#4631). spec_label is included because a prompt may reference it as a template value, and
// silent because it appends to the instruction.
func scheduleRunShapeChanged(a, b store.Schedule) bool {
	return a.Prompt != b.Prompt || a.SpecKind != b.SpecKind || a.Spec != b.Spec || a.TZ != b.TZ ||
		a.SpecLabel != b.SpecLabel || a.WakePolicy != b.WakePolicy || a.OverlapPolicy != b.OverlapPolicy ||
		a.AgentKind != b.AgentKind || a.Model != b.Model || a.Route != b.Route || a.RouteConnection != b.RouteConnection ||
		a.Repo != b.Repo || a.Worktree != b.Worktree || a.NewBranch != b.NewBranch ||
		a.SessionMode != b.SessionMode || a.ReuseTarget != b.ReuseTarget ||
		a.Rotation != b.Rotation || a.MissingTargetPolicy != b.MissingTargetPolicy ||
		a.Report != b.Report || a.StopAfterRun != b.StopAfterRun || a.Silent != b.Silent || a.DeliverTo != b.DeliverTo
}

// approve is the member's approval of a held schedule (Console face only). It re-arms next_run
// from the stored timing when the schedule is enabled.
func (a scheduleAPI) approve(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	sch, aerr := a.getOwned(r, id, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	// The member approves the version they looked at: without its generation an edit that landed
	// after they opened the row would be approved unseen (#4834).
	var body struct {
		Generation *int `json:"generation"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.Generation == nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "generation (the version being approved) is required"})
		return
	}
	// Generation first: an approval made in another tab bumps it, and the stale modal then gets the
	// same "changed" answer as for an edit rather than a bare not_pending.
	if *body.Generation != sch.Generation {
		writeAPIErr(w, &apiError{http.StatusConflict, "schedule_changed", "schedule changed since you opened it; review the new version"})
		return
	}
	if !sch.ApprovalPending {
		writeAPIErr(w, &apiError{http.StatusConflict, "not_pending", "schedule is not waiting for approval"})
		return
	}
	next := ""
	if sch.Enabled {
		if sch.SpecKind == "once" {
			if t, perr := parseOnce(sch.Spec); perr == nil && !t.After(time.Now().UTC()) {
				writeAPIErr(w, &apiError{http.StatusBadRequest, "once_in_past",
					"この once スケジュールは指定時刻を過ぎています。承認せず、新しく作成してください"})
				return
			}
		}
		var err error
		if next, err = initialNextRun(sch, time.Now().UTC()); err != nil {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_spec", err.Error()})
			return
		}
	}
	ok, err := a.store.ApproveSchedule(r.Context(), id, mv.MembershipID, sch.Generation, next, store.NowTS())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusConflict, "schedule_changed", "schedule changed since you opened it; review the new version"})
		return
	}
	a.writeOne(w, r, id, mv)
}

func (a scheduleAPI) delete(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	a.deleteRow(w, r, mv, func(ctx context.Context, id string) (bool, error) {
		return true, a.store.DeleteSchedule(ctx, id, mv.MembershipID)
	}, nil)
}

// The answers of a conditional delete that kept the row.
var (
	errSchedulePaused = &apiError{http.StatusConflict, "schedule_paused", "the schedule is paused, so it was not deleted"}
	errNotLimitResume = &apiError{http.StatusConflict, "not_limit_resume", "the schedule is not a usage-limit resume of this session, so it was not deleted"}
)

// deleteUnlessPaused is DELETE /internal/schedules/{id}/unless-paused[?session=…]: a paused row is kept
// and the answer is 409 schedule_paused. The Agent gives up its usage-limit bookings that way, since a
// person can pause one at any moment. It is a route of its own, not a parameter of the plain delete, so
// that a Control Plane from before it answers "no such route" instead of deleting the row.
//
// With session the row also has to be that session's usage-limit resume still, as for
// deleteLimitResume, and any other row, paused or not, is kept with 409 not_limit_resume (#7030). An
// Agent from before the parameter does not send it.
func (a scheduleAPI) deleteUnlessPaused(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	session := r.URL.Query().Get("session")
	a.deleteRow(w, r, mv, func(ctx context.Context, id string) (bool, error) {
		if session == "" {
			return a.store.DeleteScheduleUnlessPaused(ctx, id, mv.MembershipID)
		}
		return a.store.DeleteLimitResumeUnlessPaused(ctx, id, mv.MembershipID, schedlimit.BookingOf(session))
	}, func(sch store.Schedule) *apiError {
		if session != "" && !(schedlimit.IsBooking(sch) && sch.ReuseTarget == session) {
			return errNotLimitResume
		}
		return errSchedulePaused
	})
}

// deleteLimitResume is DELETE /internal/schedules/{id}/limit-resume?session=…: the row goes only while
// it is that session's usage-limit resume, paused or not, and any other row is kept with 409
// not_limit_resume. The Agent ends the bookings of a session that goes away with it, since an edit
// keeps the id of a row a person has made into another schedule (#6993). A route of its own for the
// reason deleteUnlessPaused is one.
func (a scheduleAPI) deleteLimitResume(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	session := r.URL.Query().Get("session")
	if session == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_session", "session is required"})
		return
	}
	a.deleteRow(w, r, mv, func(ctx context.Context, id string) (bool, error) {
		return a.store.DeleteLimitResume(ctx, id, mv.MembershipID, schedlimit.BookingOf(session))
	}, func(store.Schedule) *apiError { return errNotLimitResume })
}

// deleteRow answers a delete. kept is the answer when del left the row in place, given the row as it
// reads right after.
func (a scheduleAPI) deleteRow(w http.ResponseWriter, r *http.Request, mv store.MembershipView, del func(ctx context.Context, id string) (bool, error), kept func(store.Schedule) *apiError) {
	id := r.PathValue("id")
	if _, aerr := a.getOwned(r, id, mv); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	deleted, err := del(r.Context(), id)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !deleted {
		// Still there means the condition kept it; gone means another delete came first (404).
		sch, aerr := a.getOwned(r, id, mv)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		writeAPIErr(w, kept(sch))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (a scheduleAPI) pause(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	if _, aerr := a.getOwned(r, id, mv); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	// Clear next_run so a paused schedule is never due (the due query also filters
	// enabled=1, but an empty next_run makes the paused state explicit).
	if err := a.store.SetScheduleEnabled(r.Context(), id, mv.MembershipID, false, "", store.NowTS()); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	a.writeOne(w, r, id, mv)
}

// limitResumeTokenRefusal keeps the token face from firing or re-arming a usage-limit resume. The
// booking is exempt from the approval hold only for its one timed fire; run-now, or a resume after
// a spent fire, would let a session deliver the fixed nudge as often as it likes.
func (a scheduleAPI) limitResumeTokenRefusal(r *http.Request, sch store.Schedule) *apiError {
	if a.holdTokenWrites && viaScheduleToken(r) && schedlimit.IsBooking(sch) {
		return &apiError{http.StatusConflict, "limit_resume_fixed",
			"a usage-limit resume fires once at its time; book a new one instead of running or resuming it"}
	}
	return nil
}

func (a scheduleAPI) resume(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	sch, aerr := a.getOwned(r, id, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if aerr := a.limitResumeTokenRefusal(r, sch); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	// A spent `once` whose instant is in the past must not be resumed: initialNextRun
	// would return that past instant and it would fire again immediately. Reject so the
	// operator creates a fresh schedule instead of silently re-running a one-shot.
	if sch.SpecKind == "once" {
		if t, perr := parseOnce(sch.Spec); perr == nil && !t.After(time.Now().UTC()) {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "once_in_past",
				"この once スケジュールは指定時刻を過ぎているため再開できません。新しく作成してください"})
			return
		}
	}
	next, err := initialNextRun(sch, time.Now().UTC())
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_spec", err.Error()})
		return
	}
	if viaScheduleToken(r) {
		err = a.store.ResumeScheduleUnpermitted(r.Context(), id, mv.MembershipID, next, store.NowTS())
	} else {
		err = a.store.SetScheduleEnabled(r.Context(), id, mv.MembershipID, true, next, store.NowTS())
	}
	if err != nil {
		writeAPIErr(w, teamsPermittedErr(err))
		return
	}
	a.writeOne(w, r, id, mv)
}

// runNow marks a schedule due immediately by setting next_run to now, so the scheduler
// fires it on its next tick through the SAME path as a timed fire (wake policy, keep-
// alive, idempotency) — ADR0021 decision 8. It does not fire inline (a cold wake could
// exceed the bridge request timeout). Requires the scheduler goroutine to be enabled and
// the schedule to be enabled (a paused schedule must be resumed first).
func (a scheduleAPI) runNow(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	sch, aerr := a.getOwned(r, id, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if aerr := a.limitResumeTokenRefusal(r, sch); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if sch.ApprovalPending {
		writeAPIErr(w, &apiError{http.StatusConflict, "approval_pending", "schedule is waiting for the member's approval"})
		return
	}
	if !sch.Enabled {
		writeAPIErr(w, &apiError{http.StatusConflict, "schedule_paused", "schedule is paused; resume it before run_now"})
		return
	}
	// Set next_run to now MINUS the schedule's fire jitter so the tick's jitter gate
	// (now >= next_run+jitter) passes immediately — run_now is a "fire now" affordance and
	// must not inherit the cron spread delay. For interval/once jitter is 0, so this is now.
	now := time.Now().UTC()
	next := now.Add(-jitterForSchedule(sch)).Format(time.RFC3339)
	// Flag manual_fire_pending too so the resulting run history row is tagged as a manual
	// run-now rather than an automatic scheduled fire (both go through the same ticker path).
	origin := store.ScheduleOriginConsole
	if viaScheduleToken(r) {
		origin = store.ScheduleOriginSession
	}
	if err := a.store.MarkManualFirePending(r.Context(), id, mv.MembershipID, origin, next, store.NowTS()); err != nil {
		writeAPIErr(w, teamsPermittedErr(err))
		return
	}
	// Re-read and return, surfacing the disabled-scheduler warning: run_now on a
	// deployment with no scheduler goroutine would otherwise report success yet never fire.
	sch, aerr = a.getOwned(r, id, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, withSchedulerWarning(scheduleToDTO(sch)))
}

// teamsPermittedErr words the store's refusal to let the workspace move the time a permission is bound
// to: a session may neither run such a schedule nor bring its next run forward by resuming it.
func teamsPermittedErr(err error) *apiError {
	if errors.Is(err, store.ErrTeamsPermitted) {
		return &apiError{http.StatusConflict, "teams_permission",
			"this schedule may post to Teams by itself, so only the member can run or resume it, in the Console"}
	}
	return internalErr(err)
}

// teamsRunResultDTO is what came of a run's posting, in the schedule's history.
type teamsRunResultDTO struct {
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Posted  int    `json:"posted"`
	Unknown int    `json:"unknown"`
	Failed  int    `json:"failed"`
}

func (a scheduleAPI) runs(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	if _, aerr := a.getOwned(r, id, mv); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	rows, err := a.store.ListScheduleRuns(r.Context(), id, mv.MembershipID, 50)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	posts, err := a.cp.Store().ListTeamsRunResults(r.Context(), id, mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, rn := range rows {
		run := map[string]any{
			"fired_at": rn.FiredAt, "status": rn.Status, "detail": rn.Detail,
			"session": rn.Session, "trigger": rn.Trigger,
		}
		// A run-now can carry the due time of a timed run; only the timed one could post.
		if p, ok := posts[rn.Slot]; ok && rn.Origin == store.ScheduleOriginTimer {
			run["teams"] = teamsRunResultDTO{State: p.State, Reason: p.Reason, Posted: p.Posted, Unknown: p.Unknown, Failed: p.Failed}
		}
		out = append(out, run)
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedule_id": id, "runs": out})
}

// The values of scheduleOutcomeDTO.Outcome. pending and paused mean the row is not (or no
// longer) described by a recorded run; fired, skipped and failed are the result of its last run.
const (
	// pending: armed, the due query lists it, also once its time has passed. It says nothing about
	// whether this CP runs a scheduler at all: SchedulerOff does.
	scheduleOutcomePending = "pending"
	scheduleOutcomePaused  = "paused" // not armed, and never run or armed again since its last run: it runs only if a person acts
	scheduleOutcomeFired   = "fired"
	scheduleOutcomeSkipped = "skipped"
	scheduleOutcomeFailed  = "failed"
)

// scheduleOutcomeDTO is the answer of GET /internal/schedules/{id}/outcome.
type scheduleOutcomeDTO struct {
	ScheduleID string `json:"schedule_id"`
	Outcome    string `json:"outcome"`
	Status     string `json:"status,omitempty"`   // last_status, when the outcome is a run's result
	FiredAt    string `json:"fired_at,omitempty"` // last_run, likewise
	NextRun    string `json:"next_run,omitempty"`
	// SchedulerOff: this CP's scheduler is turned off (AF_SCHEDULER_INTERVAL=0), so a pending row
	// will not fire here however long the caller waits.
	SchedulerOff bool `json:"scheduler_off,omitempty"`
}

// outcome is GET /internal/schedules/{id}/outcome: whether a once-schedule the caller booked has
// been run, and how it ended (#5693). The Agent's usage-limit resume needs it: a booking whose time
// has passed may still be waiting for a tick (a CP that was down or starting), or be inside the
// retry window, and only the CP knows that. Judged from the clock, the Agent could give up on, and
// delete, a resume that was still going to fire. 404 not_found = no such schedule of the caller's.
func (a scheduleAPI) outcome(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	sch, aerr := a.getOwned(r, r.PathValue("id"), mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	out := scheduleOutcomeOf(sch)
	out.SchedulerOff = !schedulerRunning
	writeJSON(w, http.StatusOK, out)
}

// scheduleOutcomeOf classifies one read of a schedule row. The run history is deliberately not
// read: its rows are keyed by a one-second fire time that two fires can share, and the one
// correction only it holds (runNotExecuted) is the Agent's own report, which the Agent already
// knows. So fired is the CP's account of the fire: the Agent accepted the prompt, which for a
// Managed session may mean it was queued behind a running turn.
//
// A row that is armed is pending whatever its past runs were (a once a member moved after it
// fired waits again). A row a person armed again after its last run and then disarmed (run-now,
// resume, then pause) is no longer described by that run: RearmedAfterRun, which only the arming
// writes set and the scheduler's record of a run clears, makes it read as paused rather than as
// the old result. An edit that arms nothing (an empty PATCH, a new label) leaves the result.
func scheduleOutcomeOf(sch store.Schedule) scheduleOutcomeDTO {
	out := scheduleOutcomeDTO{ScheduleID: sch.ID, NextRun: sch.NextRun}
	switch {
	case sch.Enabled && sch.NextRun != "" && !sch.ApprovalPending:
		out.Outcome = scheduleOutcomePending
		return out
	case sch.LastRun == "" || sch.RearmedAfterRun:
		// Paused or held for approval before it ran, or armed again and then stopped by a person:
		// the due query skips it.
		out.Outcome = scheduleOutcomePaused
		return out
	}
	out.Status, out.FiredAt = sch.LastStatus, sch.LastRun
	switch {
	case out.Status == "fired_noop":
		// The logging firer of a CP with no real firer: nothing was delivered.
		out.Outcome = scheduleOutcomeSkipped
	case strings.HasPrefix(out.Status, "fired"):
		out.Outcome = scheduleOutcomeFired
	case strings.HasPrefix(out.Status, "skipped"):
		out.Outcome = scheduleOutcomeSkipped
	default:
		// "error:…", and anything this build does not know: it is not a delivery.
		out.Outcome = scheduleOutcomeFailed
	}
	return out
}

// runNotExecuted records that a run the scheduler recorded as fired never ran (#1257): a
// Managed session queued its prompt behind a running turn and dropped it before it started
// (an archive, a discarding stop, a removal). The Agent learns of the drop long after the fire,
// so it names the run by schedule, session and slot. The run's status becomes an error, which
// the history shows as a failure, and the member is notified as for a failed fire.
func (a scheduleAPI) runNotExecuted(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	sch, aerr := a.getOwned(r, id, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	var body struct {
		Session string `json:"session"`
		Slot    string `json:"slot"`
		Reason  string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&body); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_body", "invalid JSON body"})
		return
	}
	slot, err := time.Parse(time.RFC3339, body.Slot)
	if err != nil || strings.TrimSpace(body.Session) == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_body", "session and an RFC 3339 slot are required"})
		return
	}
	reason := truncStatus(body.Reason)
	if reason == "" {
		reason = "dropped"
	}
	status := truncStatus("error:not executed: the queued prompt was dropped before it ran (" + reason + ")")
	found, changed, err := a.store.MarkScheduleRunNotExecuted(r.Context(), id, mv.MembershipID, body.Session,
		slot.UTC().Format(time.RFC3339), status, reason)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found {
		writeAPIErr(w, &apiError{http.StatusNotFound, "run_not_found", "no run of this schedule for that session and slot"})
		return
	}
	if changed {
		notifyScheduleNotExecuted(r.Context(), a.cp.Store(), sch, slot, body.Session, status)
	}
	writeJSON(w, http.StatusOK, scheduleRunNotExecutedResp{ScheduleID: id, Status: status, Changed: changed})
}

// runSilent records that a run answered with the silent sentinel and so delivered nothing
// (#1560). The Agent decides it, because only the Agent sees the answer; the run keeps its
// place in the history as fired_silent so a quiet monitor still shows that it ran. Nothing
// is notified: saying nothing is what the schedule asked for.
func (a scheduleAPI) runSilent(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	if _, aerr := a.getOwned(r, id, mv); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	var body struct {
		Session string `json:"session"`
		Slot    string `json:"slot"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&body); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_body", "invalid JSON body"})
		return
	}
	slot, err := time.Parse(time.RFC3339, body.Slot)
	if err != nil || strings.TrimSpace(body.Session) == "" {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_body", "session and an RFC 3339 slot are required"})
		return
	}
	found, changed, err := a.store.MarkScheduleRunSilent(r.Context(), id, mv.MembershipID, body.Session,
		slot.UTC().Format(time.RFC3339))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !found {
		writeAPIErr(w, &apiError{http.StatusNotFound, "run_not_found", "no run of this schedule for that session and slot"})
		return
	}
	resp := scheduleRunNotExecutedResp{ScheduleID: id, Changed: changed}
	if changed {
		resp.Status = store.ScheduleStatusFiredSilent
	}
	writeJSON(w, http.StatusOK, resp)
}

// scheduleRunNotExecutedResp is runNotExecuted's (and runSilent's) answer. Changed is false for a repeated
// report, or a run that had already failed: nothing was written.
type scheduleRunNotExecutedResp struct {
	ScheduleID string `json:"schedule_id"`
	Status     string `json:"status"`
	Changed    bool   `json:"changed"`
}

// notifyScheduleNotExecuted is notifyOutcome's notification for a run found not executed after
// the fact. The EventID names the session too: one slot of a reuse schedule has one run, but a
// new-mode schedule's create is retried under the same slot.
func notifyScheduleNotExecuted(ctx context.Context, st interface {
	InsertNotification(context.Context, store.Notification) error
}, sch store.Schedule, slot time.Time, session, status string) {
	label := sch.SpecLabel
	if label == "" {
		label = sch.ID
	}
	payload, _ := json.Marshal(map[string]any{
		"schedule_id": sch.ID, "status": status, "spec_label": sch.SpecLabel, "spec": sch.Spec,
	})
	n := store.Notification{
		EventID:      "sched-not-executed-" + sch.ID + "-" + slot.UTC().Format(time.RFC3339) + "-" + session,
		MembershipID: sch.MembershipID, Kind: "schedule-failed",
		TargetType: "schedule", TargetID: sch.ID, TargetKind: sch.AgentKind,
		DisplayName: label, Payload: string(payload), CreatedAt: store.NowTS(),
	}
	if err := st.InsertNotification(ctx, n); err != nil {
		log.Printf("schedule: notify not executed %s: %v", sch.ID, err)
	}
}

// writeOne re-reads and returns a schedule DTO — the shared tail of the toggle handlers
// so the operator sees the resulting state (including the recomputed next_run).
func (a scheduleAPI) writeOne(w http.ResponseWriter, r *http.Request, id string, mv store.MembershipView) {
	sch, aerr := a.getOwned(r, id, mv)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, scheduleToDTO(sch))
}

// schedulePatch carries partial edits (nil = unchanged), mirroring memoPatch.
type schedulePatch struct {
	// Generation is the precondition, not a field to write: the version this patch was made from.
	Generation          *int             `json:"generation"`
	SpecKind            *string          `json:"spec_kind"`
	Spec                *string          `json:"spec"`
	SpecLabel           *string          `json:"spec_label"`
	TZ                  *string          `json:"tz"`
	WakePolicy          *string          `json:"wake_policy"`
	SessionMode         *string          `json:"session_mode"`
	ReuseTarget         *string          `json:"reuse_target"`
	AgentKind           *string          `json:"agent_kind"`
	Model               *string          `json:"model"`
	Route               *string          `json:"route"`
	RouteConnection     *string          `json:"route_connection"`
	Repo                *string          `json:"repo"`
	Worktree            *string          `json:"worktree"`
	NewBranch           *bool            `json:"new_branch"`
	Prompt              *string          `json:"prompt"`
	OverlapPolicy       *string          `json:"overlap_policy"`
	Rotation            *string          `json:"rotation"`
	MissingTargetPolicy *string          `json:"missing_target_policy"`
	Report              *bool            `json:"report"`
	StopAfterRun        *bool            `json:"stop_after_run"`
	DeliverTo           *[]string        `json:"deliver_to"`
	Silent              *bool            `json:"silent"`
	ShowInSessions      *bool            `json:"show_in_sessions"`
	Gate                *scheduleGateDTO `json:"gate"`
	// owner_conv is intentionally NOT patchable: create stamps it to the operator's own
	// conversation (mcp_stdio withOwnerConv) so completion reports always return to the
	// operator. Letting update change it would let a report be redirected within the
	// membership, so it is fixed for the schedule's lifetime.
}

// apply overlays the non-nil fields onto sch and reports whether the timing (spec_kind/
// spec/tz) changed, so the caller knows to recompute next_run. A malformed deliver_to is
// the one field it rejects itself, since only it is normalized on the way in.
func (p schedulePatch) apply(sch *store.Schedule) (specChanged bool, aerr *apiError) {
	// Re-checked when either half of the (mode, kind) pair changes: an assistant schedule may
	// hold any agent_kind, and switching it to new/reuse makes that kind live. A raw patched
	// kind wins over the stored one; an edit touching neither is left alone.
	if p.AgentKind != nil || p.SessionMode != nil {
		kind, mode := sch.AgentKind, sch.SessionMode
		if p.AgentKind != nil {
			kind = *p.AgentKind
		}
		if p.SessionMode != nil {
			mode = *p.SessionMode
		}
		if aerr := checkScheduleKind(kind, mode); aerr != nil {
			return false, aerr
		}
	}
	// The selection is judged as it will be stored: the patched route or connection over the
	// stored one, against the kind and mode as they will be. Re-checked when any of the four
	// changes, so a kind change cannot leave behind a route its new kind does not accept.
	if p.AgentKind != nil || p.SessionMode != nil || p.Route != nil || p.RouteConnection != nil {
		kind, mode, route, conn := sch.AgentKind, sch.SessionMode, sch.Route, sch.RouteConnection
		if p.AgentKind != nil {
			kind = strings.TrimSpace(*p.AgentKind)
		}
		if p.SessionMode != nil {
			mode = strings.TrimSpace(*p.SessionMode)
		}
		if p.Route != nil {
			route = *p.Route
		}
		if p.RouteConnection != nil {
			conn = *p.RouteConnection
		}
		if aerr := checkScheduleRoute(kind, route, conn, mode); aerr != nil {
			return false, aerr
		}
	}
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	if p.SpecKind != nil {
		sch.SpecKind = strings.TrimSpace(*p.SpecKind)
		specChanged = true
	}
	if p.Spec != nil {
		sch.Spec = strings.TrimSpace(*p.Spec)
		specChanged = true
	}
	if p.TZ != nil {
		sch.TZ = strings.TrimSpace(*p.TZ)
		specChanged = true
	}
	set(&sch.SpecLabel, p.SpecLabel)
	set(&sch.WakePolicy, p.WakePolicy)
	set(&sch.SessionMode, p.SessionMode)
	set(&sch.ReuseTarget, p.ReuseTarget)
	set(&sch.OverlapPolicy, p.OverlapPolicy)
	set(&sch.Rotation, p.Rotation)
	set(&sch.MissingTargetPolicy, p.MissingTargetPolicy)
	set(&sch.AgentKind, p.AgentKind)
	set(&sch.Model, p.Model)
	set(&sch.Route, p.Route)
	set(&sch.RouteConnection, p.RouteConnection)
	set(&sch.Repo, p.Repo)
	set(&sch.Worktree, p.Worktree)
	if p.Prompt != nil {
		sch.Prompt = *p.Prompt // prompt kept verbatim (leading/trailing space may matter)
	}
	if p.NewBranch != nil {
		sch.NewBranch = *p.NewBranch
	}
	if p.Report != nil {
		sch.Report = *p.Report
	}
	if p.StopAfterRun != nil {
		sch.StopAfterRun = *p.StopAfterRun
	}
	if p.DeliverTo != nil {
		targets, aerr := normalizeScheduleTargets(*p.DeliverTo)
		if aerr != nil {
			return specChanged, aerr
		}
		sch.DeliverTo = targets
	}
	if p.Silent != nil {
		sch.Silent = *p.Silent
	}
	if p.ShowInSessions != nil {
		sch.ShowInSessions = *p.ShowInSessions
	}
	return specChanged, nil
}

// --- the hidden wake-only target (ADR 0133 §7) ---------------------------------------
//
// A time watch asked for with `wake` books a schedule so the Control Plane, the only component
// alive while a workspace is stopped, starts the workspace when the watch falls due. It sends no
// prompt and no message to the Agent: on start the engine fires the watch from its own store.
//
// It reuses the ADR 0021 scheduler, table and fire path; what is new is one session_mode value
// and the two internal routes below. The value is deliberately not accepted by
// validateScheduleFields, so a member cannot create, patch or convert a schedule into one.
// The row is hidden: the list omits it and every by-id handler answers 404 (getOwned).

// scheduleModeWake is the session_mode of the hidden wake-only target.
const scheduleModeWake = "wake"

// maxWakesPerMembership bounds a member's pending wake bookings. The Agent's own limit is
// 200 watches per workspace; the margin covers a booking whose watch never got saved.
const maxWakesPerMembership = 250

// maxWakeHorizon is the farthest instant a wake may be booked for: the longest a watch lives.
const maxWakeHorizon = 30 * 24 * time.Hour

func isWakeSchedule(s store.Schedule) bool { return s.SessionMode == scheduleModeWake }

// wakeBookedResp is createWake's answer, wakeDeletedResp deleteWake's.
type wakeBookedResp struct {
	ID string `json:"id"`
	At string `json:"at"`
}

type wakeDeletedResp struct {
	Deleted bool   `json:"deleted"`
	ID      string `json:"id"`
}

// wakeBody is POST /internal/wakes.
type wakeBody struct {
	At string `json:"at"` // RFC 3339; stored in UTC
}

// createWake books a wake-only schedule for one instant. It refuses where the scheduler is not
// running, because a row nothing fires would make the Agent trust a timer that never goes off.
func (a scheduleAPI) createWake(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	if !schedulerRunning {
		writeAPIErr(w, &apiError{http.StatusConflict, "scheduler_disabled",
			"the Control Plane scheduler is not running on this deployment, so a wake would never fire"})
		return
	}
	var in wakeBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	at, err := time.Parse(time.RFC3339, in.At)
	now := time.Now().UTC()
	if err != nil || !at.After(now) || at.After(now.Add(maxWakeHorizon)) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_spec", "at must be an RFC 3339 instant in the future, at most 30 days ahead"})
		return
	}
	spec := at.UTC().Format(time.RFC3339)
	stamp := store.NowTS()
	s := store.Schedule{
		ID: "sch_" + store.NewID(), MembershipID: mv.MembershipID, TenantID: mv.TenantID,
		SpecKind: "once", Spec: spec, SpecLabel: "wake", TZ: "UTC",
		WakePolicy: "wake", SessionMode: scheduleModeWake, OverlapPolicy: "skip", MissingTargetPolicy: "fail",
		AgentKind: "claude", Enabled: true, NextRun: spec, CreatedAt: stamp, UpdatedAt: stamp,
	}
	err = a.store.CreateWakeSchedule(r.Context(), s, maxWakesPerMembership)
	if errors.Is(err, store.ErrWakeScheduleLimit) {
		writeAPIErr(w, &apiError{http.StatusConflict, "too_many_wakes", "too many wake bookings are outstanding"})
		return
	}
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusCreated, wakeBookedResp{ID: s.ID, At: spec})
}

// deleteWake removes a wake booking. A missing id, or one that is an ordinary schedule, is a
// 404: the Agent reads 404 as "already gone", which makes its clean-up safe to repeat.
func (a scheduleAPI) deleteWake(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	id := r.PathValue("id")
	sch, ok, err := a.store.GetSchedule(r.Context(), id)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok || sch.MembershipID != mv.MembershipID || !isWakeSchedule(sch) {
		writeAPIErr(w, &apiError{http.StatusNotFound, "not_found", "wake not found"})
		return
	}
	if err := a.store.DeleteSchedule(r.Context(), id, mv.MembershipID); err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, wakeDeletedResp{Deleted: true, ID: id})
}

// --- usage-limit resume (internal/schedlimit) ------------------------------------

type limitResumeIn struct {
	Session   string `json:"session"`
	ResumeAt  string `json:"resume_at"`
	AgentKind string `json:"agent_kind"`
	Locale    string `json:"locale"`
	TZ        string `json:"tz"`
	// Op is an id the caller made for this request (limitResumeByOp). Optional: an older Agent sends none.
	Op string `json:"op"`
}

// limitResumeOp is what an op may look like: it is a key, never a name anybody reads.
var limitResumeOp = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// createLimitResume is POST /internal/schedules/limit-resume. The body names no field of the row
// beyond the target session, the instant and the kind; everything else is fixed here.
func (a scheduleAPI) createLimitResume(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	var in limitResumeIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	session := strings.TrimSpace(in.Session)
	if session == "" || len(session) > 128 {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_session", "session is required"})
		return
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(in.ResumeAt))
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_spec", "resume_at must be RFC3339"})
		return
	}
	if in.Op != "" && !limitResumeOp.MatchString(in.Op) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_op", "op must be 16 to 64 letters, digits, - or _"})
		return
	}
	now := time.Now().UTC()
	if at.After(now.Add(schedlimit.MaxAhead)) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_spec", "resume_at is further ahead than any usage-limit window"})
		return
	}
	s, aerr := validateScheduleDTO(mv, scheduleDTO{
		SpecKind: "once", Spec: at.UTC().Format(time.RFC3339), SpecLabel: schedlimit.Label(in.Locale, session),
		TZ: in.TZ, WakePolicy: "wake", SessionMode: "reuse", ReuseTarget: session,
		AgentKind: in.AgentKind, Prompt: schedlimit.PromptFor(in.Locale), OverlapPolicy: "skip",
		MissingTargetPolicy: "fail", Report: false,
	})
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	if !schedlimit.IsShape(s) { // defence: the builder above and the matcher must agree
		writeAPIErr(w, internalErr(errLimitResumeShape))
		return
	}
	next, err := initialNextRun(s, now)
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_spec", err.Error()})
		return
	}
	s.ID = "sch_" + store.NewID()
	s.Enabled = true
	s.NextRun = next
	s.CreatedAt = store.NowTS()
	s.UpdatedAt = s.CreatedAt
	s.BookingOp = in.Op
	// The Agent recomputes a near or past reset as "now + 2 minutes". Recover the same id
	// and update its slot when a lost reply is retried a few seconds later.
	booking, created, err := a.store.BookLimitResume(r.Context(), s, func(old store.Schedule) bool {
		if old.ApprovalPending {
			slot, ok := schedlimit.HeldBookingTime(old, time.Now().UTC())
			return ok && schedlimit.SameResetWindow(slot, at)
		}
		ot, err := time.Parse(time.RFC3339, old.Spec)
		return err == nil && schedlimit.SameResetWindow(ot, at) && schedlimit.IsBooking(old)
	}, func(rows []store.Schedule) bool {
		return schedlimit.AmbiguousRetry(rows, at, time.Now().UTC())
	})
	if errors.Is(err, store.ErrLimitResumeAmbiguous) {
		writeAPIErr(w, &apiError{http.StatusConflict, "booking_ambiguous",
			"legacy bookings for this reset are held until the pending schedule is identified or a member approves one"})
		return
	}
	if errors.Is(err, store.ErrLimitResumeDue) {
		writeAPIErr(w, &apiError{http.StatusConflict, "booking_due",
			"the booking for this session is due or already fired; read it again before booking"})
		return
	}
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, withSchedulerWarning(scheduleToDTO(booking)))
}

// limitResumeByOp is GET /internal/schedules/limit-resume?op=…: the booking a request of the caller
// made or was answered with, for an Agent that lost the answer (#6941). It creates nothing, so an Agent
// can ask it for a session that must not be booked any more. The answer is the row's outcome.
//
// 404 not_found also stands for a row a person has made into another schedule: the Agent takes what it
// finds here for its own booking, and deletes it when the session goes away.
func (a scheduleAPI) limitResumeByOp(w http.ResponseWriter, r *http.Request, mv store.MembershipView) {
	op := r.URL.Query().Get("op")
	if !limitResumeOp.MatchString(op) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_op", "op must be 16 to 64 letters, digits, - or _"})
		return
	}
	sch, ok, err := a.store.LimitResumeByOp(r.Context(), mv.MembershipID, op)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok || !schedlimit.IsBooking(sch) {
		writeAPIErr(w, &apiError{http.StatusNotFound, "not_found", "no usage-limit resume was booked by this request"})
		return
	}
	out := scheduleOutcomeOf(sch)
	out.SchedulerOff = !schedulerRunning
	writeJSON(w, http.StatusOK, out)
}

type limitResumeShapeError struct{}

func (limitResumeShapeError) Error() string { return "limit-resume row does not match its own shape" }

var errLimitResumeShape error = limitResumeShapeError{}
