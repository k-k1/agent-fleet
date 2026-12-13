// Package schedlimit holds what the CP knows about the Agent's usage-limit auto-resume booking
// (ADR 0021): the fixed prompts, the exact shape of such a row, and recovery of held bookings
// from Control Planes that predate the dedicated route.
//
// Why a booking is exempt from the approval hold: the schedule token is shared by every process of
// the workspace, so the CP cannot tell the Agent from a session or the Fleet Operator, and holds
// every token write (#4631). Held, the resume of a limited session never fires on its own, and a
// queue run that reaches the limit stalls with its slot. The exemption cannot be a flag the caller
// sets: the CP builds the whole row itself from a session name, an instant and an agent kind, plus a
// locale that picks one of two fixed prompts. A token holder can at most book a once-nudge of the
// fixed text into a session of its own membership, no later than the longest limit window.
package schedlimit

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// MaxAhead is the furthest a booking may lie ahead: the weekly window plus a day of slack.
const MaxAhead = 8 * 24 * time.Hour

// Prompts are the fixed nudges. They are copies of the Agent's wording
// (workspace/agent/internal/sessionx/rate_limit_resume.go): the Agent recognises its own resume by
// the exact text, and a test there reads this file to keep the two in step. Index 0 and 1 are
// previous CP bookings with a notice prefix. Index 2 and 3 are the same text without the prefix
// so Agents from before the notice was introduced can still recognise it. The last two are
// earlier Agent wordings.
var Prompts = [...]string{
	"[agent-fleet:notice kind=limit-resume reply=none] " +
		"利用上限がリセットされました。上限で中断した作業を、止まったところから続けてください。" +
		"直前の依頼が着手前に上限で断られ、まだ何も実行していない場合は、その依頼を最初から実行してください" +
		"（途中まで実行していた場合は、その続きから再開してください）。" +
		"これは自動再開なので新しい指示はありません。" +
		"それ以外でどこで止まったか分からない場合は、新しい作業を始めずにその旨を伝えてください。",
	"[agent-fleet:notice kind=limit-resume reply=none] " +
		"The usage limit has reset. Continue the work that was cut off, from where it stopped. " +
		"If the limit refused the latest request before you started it and you have done none of it yet, " +
		"carry it out from the beginning; if you had done part of it, continue from there instead. " +
		"This is an automatic resume — there is no new instruction. " +
		"Otherwise, if you cannot tell where it stopped, say so instead of starting something new.",
	"利用上限がリセットされました。上限で中断した作業を、止まったところから続けてください。" +
		"直前の依頼が着手前に上限で断られ、まだ何も実行していない場合は、その依頼を最初から実行してください" +
		"（途中まで実行していた場合は、その続きから再開してください）。" +
		"これは自動再開なので新しい指示はありません。" +
		"それ以外でどこで止まったか分からない場合は、新しい作業を始めずにその旨を伝えてください。",
	"The usage limit has reset. Continue the work that was cut off, from where it stopped. " +
		"If the limit refused the latest request before you started it and you have done none of it yet, " +
		"carry it out from the beginning; if you had done part of it, continue from there instead. " +
		"This is an automatic resume — there is no new instruction. " +
		"Otherwise, if you cannot tell where it stopped, say so instead of starting something new.",
	"The usage limit has reset. Continue the work that was cut off, from where it stopped. " +
		"This is an automatic resume — there is no new instruction. " +
		"If you cannot tell where it stopped, say so instead of starting something new.",
	"利用上限がリセットされました。上限で中断した作業を、止まったところから続けてください。" +
		"これは自動再開なので新しい指示はありません。" +
		"どこで止まったか分からない場合は、新しい作業を始めずにその旨を伝えてください。",
}

const prefixedPrompts = 2

// PromptFor uses the unprefixed wording even at rest, since a rolled-back CP can fire a new
// booking. The current Agent restores the notice prefix when it matches the booking to its episode.
func PromptFor(locale string) string {
	if locale == "en" {
		return Prompts[3]
	}
	return Prompts[2]
}

// DeliveryPrompt converts stored prefixed bookings for Agents that predate notice prefixes.
func DeliveryPrompt(s store.Schedule, prompt string) string {
	if IsBooking(s) {
		switch strings.TrimSpace(prompt) {
		case Prompts[0]:
			return Prompts[2]
		case Prompts[1]:
			return Prompts[3]
		}
	}
	return prompt
}

// Label is the row's display label.
func Label(locale, session string) string {
	if locale == "en" {
		return "auto-resume after usage limit (" + session + ")"
	}
	return "利用上限リセット後の自動再開（" + session + "）"
}

// IsShape reports whether a stored schedule is exactly a usage-limit resume: the shape the CP's
// builder makes, with any of the fixed prompts. Nothing else is ever released.
func IsShape(s store.Schedule) bool {
	prompt := strings.TrimSpace(s.Prompt)
	known := false
	for _, p := range Prompts {
		if prompt == strings.TrimSpace(p) {
			known = true
		}
	}
	return known && s.SpecKind == "once" && s.SessionMode == "reuse" && s.ReuseTarget != "" &&
		s.MissingTargetPolicy == "fail" && s.OverlapPolicy == "skip" && s.WakePolicy == "wake" &&
		!s.Report && !s.StopAfterRun && !s.Silent && s.GateKind == "" && s.GateSpec == "" &&
		s.OwnerConv == "" && s.Rotation == "" && s.Repo == "" && s.Worktree == "" && !s.NewBranch &&
		s.Model == "" && s.Route == "" && s.RouteConnection == "" && (s.DeliverTo == "" || s.DeliverTo == "operator")
}

// IsBooking uses the recorded kind for both token protections and reuse. An older CP can edit
// a marked row without clearing its kind, so the fixed configuration must still be present.
// Rows written without provenance keep the previous shape check.
func IsBooking(s store.Schedule) bool {
	return (s.ManagedKind == store.ScheduleKindLimitResume || s.ManagedKind == store.ScheduleKindLegacy) && hasBookingShape(s)
}

func hasBookingShape(s store.Schedule) bool {
	return IsShape(s) && (s.SpecLabel == Label("ja", s.ReuseTarget) || s.SpecLabel == Label("en", s.ReuseTarget))
}

// HeldStore is the part of the schedule store needed to recover old bookings.
type HeldStore interface {
	ListHeldLegacyOnceSchedules(context.Context) ([]store.Schedule, error)
	ReleaseHeldLimitResume(ctx context.Context, id, membershipID string, generation int, nextRun, updatedAt string) (bool, error)
	DeleteHeldSchedule(ctx context.Context, id, membershipID string, generation int) (bool, error)
}

// HeldBookingTime matches untouched rows from old writers. New generic writes explicitly have
// no managed kind. A matching row from an old writer is indistinguishable from its fixed booking.
func HeldBookingTime(s store.Schedule, now time.Time) (time.Time, bool) {
	if !s.ApprovalPending || s.ManagedKind != store.ScheduleKindLegacy || s.Generation != 0 ||
		!hasBookingShape(s) || !slices.Contains(Prompts[prefixedPrompts:], strings.TrimSpace(s.Prompt)) ||
		s.UpdatedAt != s.CreatedAt || !s.Enabled || s.NextRun != s.Spec || s.ManualFirePending || s.HeldByRemoval ||
		s.DeliverTo != "" || s.ShowInSessions || s.ReuseSession != "" || s.LastRun != "" || s.LastStatus != "" {
		return time.Time{}, false
	}
	created, cerr := time.Parse(time.RFC3339, s.CreatedAt)
	at, aerr := time.Parse(time.RFC3339, s.Spec)
	return at, cerr == nil && aerr == nil && !created.After(now) && !at.Before(created) && !at.After(created.Add(MaxAhead))
}

// ReleaseHeld reconciles on every scheduler tick because older CPs can keep writing held
// bookings after startup. A booking still inside the scheduler's retry window keeps its
// original slot. Expired bookings are removed. Both writes check the version read so any
// concurrent edit, approval or second reconciler leaves the newer row alone.
func ReleaseHeld(ctx context.Context, st HeldStore, now time.Time, grace time.Duration) (released, removed int, err error) {
	rows, err := st.ListHeldLegacyOnceSchedules(ctx)
	if err != nil {
		return 0, 0, err
	}
	expired := now.Add(-grace)
	updatedAt := now.UTC().Format(time.RFC3339)
	for _, s := range rows {
		at, candidate := HeldBookingTime(s, now)
		if !candidate {
			continue
		}
		if !at.After(expired) {
			ok, derr := st.DeleteHeldSchedule(ctx, s.ID, s.MembershipID, s.Generation)
			if derr != nil {
				return released, removed, derr
			}
			if ok {
				removed++
			}
			continue
		}
		ok, aerr := st.ReleaseHeldLimitResume(ctx, s.ID, s.MembershipID, s.Generation, s.NextRun, updatedAt)
		if aerr != nil {
			return released, removed, aerr
		}
		if ok {
			released++
		}
	}
	if released+removed > 0 {
		log.Printf("schedules: released %d and removed %d held usage-limit resume(s)", released, removed)
	}
	return released, removed, nil
}
