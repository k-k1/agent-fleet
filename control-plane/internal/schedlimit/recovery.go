package schedlimit

import (
	"context"
	"log"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// SameResetWindow is the tolerance for a retry that recomputes its resume instant.
func SameResetWindow(a, b time.Time) bool {
	return a.Sub(b).Abs() < 5*time.Minute
}

// HeldStore is the part of the schedule store needed to recover old bookings.
type HeldStore interface {
	ListHeldLegacyOnceSchedules(context.Context) ([]store.Schedule, error)
	RecoverLimitResumes(ctx context.Context, membershipID, target, updatedAt string, decide func([]store.Schedule) store.LimitResumeRecovery) (released, removed int, err error)
}

type heldBooking struct {
	row  store.Schedule
	slot time.Time
}

// heldGroups takes rows for one membership and reuse target. A chain of overlapping
// slots is ambiguous throughout because each adjacent pair could be a lost-reply retry.
func heldGroups(rows []store.Schedule, now time.Time) [][]heldBooking {
	var held []heldBooking
	for _, row := range rows {
		if at, ok := HeldBookingTime(row, now); ok {
			held = append(held, heldBooking{row: row, slot: at})
		}
	}
	slices.SortFunc(held, func(a, b heldBooking) int { return a.slot.Compare(b.slot) })
	var groups [][]heldBooking
	start := 0
	for i := 1; i < len(held); i++ {
		if !SameResetWindow(held[i-1].slot, held[i].slot) {
			groups = append(groups, held[start:i])
			start = i
		}
	}
	if len(held) > 0 {
		groups = append(groups, held[start:])
	}
	return groups
}

func waitingForID(group []heldBooking) bool {
	return len(group) > 1 || group[0].row.ManagedKind == store.ScheduleKindLimitResumeHeld
}

// AmbiguousRetry prevents a retry without a saved ID from picking an unresolved hold
// or creating a new armed booking for the same reset.
func AmbiguousRetry(rows []store.Schedule, at, now time.Time) bool {
	for _, group := range heldGroups(rows, now) {
		if slices.ContainsFunc(group, func(b heldBooking) bool { return SameResetWindow(at, b.slot) }) &&
			(waitingForID(group) || approvedOverlap(rows, group)) {
			return true
		}
	}
	return false
}

// ReleaseHeld checks the legacy holds at startup and each tick. Only a running Agent
// can identify the survivor of an ambiguous group. A missing answer leaves each row
// available for member approval, including after its automatic retry window closes.
func ReleaseHeld(ctx context.Context, st HeldStore, now time.Time, grace time.Duration, pendingID func(context.Context, string, string) string) (released, removed int, err error) {
	rows, err := st.ListHeldLegacyOnceSchedules(ctx)
	if err != nil {
		return 0, 0, err
	}
	expired := now.Add(-grace)
	updatedAt := now.UTC().Format(time.RFC3339)
	// A slow Agent lookup must not stall delivery of unrelated due schedules.
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for start := 0; start < len(rows); {
		first := rows[start]
		end := start + 1
		for end < len(rows) && rows[end].MembershipID == first.MembershipID && rows[end].ReuseTarget == first.ReuseTarget {
			end++
		}
		groups := heldGroups(rows[start:end], now)
		start = end
		if len(groups) == 0 {
			continue
		}
		seenHeld := make(map[string]bool)
		for _, group := range groups {
			if waitingForID(group) {
				for _, b := range group {
					seenHeld[b.row.ID] = true
				}
			}
		}
		// Persist the hold before asking the Agent. A member can delete or approve a
		// sibling while the lookup is in flight without making the survivor look unique.
		needsID := false
		r, d, recoveryErr := st.RecoverLimitResumes(ctx, first.MembershipID, first.ReuseTarget, updatedAt, func(current []store.Schedule) store.LimitResumeRecovery {
			decision, waiting := recoverHeldGroups(current, now, expired, seenHeld, "")
			needsID = waiting
			return decision
		})
		if recoveryErr != nil {
			return released, removed, recoveryErr
		}
		released += r
		removed += d
		if !needsID || pendingID == nil || probeCtx.Err() != nil {
			continue
		}
		id := pendingID(probeCtx, first.MembershipID, first.ReuseTarget)
		if id == "" {
			continue
		}
		r, d, recoveryErr = st.RecoverLimitResumes(ctx, first.MembershipID, first.ReuseTarget, updatedAt, func(current []store.Schedule) store.LimitResumeRecovery {
			decision, _ := recoverHeldGroups(current, now, expired, seenHeld, id)
			return decision
		})
		if recoveryErr != nil {
			return released, removed, recoveryErr
		}
		released += r
		removed += d
	}
	if released+removed > 0 {
		log.Printf("schedules: released %d and removed %d held usage-limit resume(s)", released, removed)
	}
	return released, removed, nil
}

func recoverHeldGroups(rows []store.Schedule, now, expired time.Time, seenHeld map[string]bool, pendingID string) (store.LimitResumeRecovery, bool) {
	var decision store.LimitResumeRecovery
	needsID := false
	for _, group := range heldGroups(rows, now) {
		blocked := approvedOverlap(rows, group)
		if !waitingForID(group) && !seenHeld[group[0].row.ID] && !blocked {
			b := group[0]
			if b.slot.After(expired) {
				decision.Release = append(decision.Release, b.row)
			} else {
				decision.Delete = append(decision.Delete, b.row)
			}
			continue
		}
		winner := slices.IndexFunc(group, func(b heldBooking) bool { return b.row.ID == pendingID && b.slot.After(expired) })
		if winner < 0 || blocked {
			needsID = needsID || (!blocked && group[len(group)-1].slot.After(expired))
			for _, b := range group {
				if b.row.ManagedKind == store.ScheduleKindLegacy {
					decision.Hold = append(decision.Hold, b.row)
				}
			}
			continue
		}
		for i, b := range group {
			if i == winner {
				decision.Release = append(decision.Release, b.row)
			} else {
				decision.Delete = append(decision.Delete, b.row)
			}
		}
	}
	return decision, needsID
}

// A previous release or member approval may have won before another old writer
// committed its hold. A recorded run also counts, since the input may have landed.
func approvedOverlap(rows []store.Schedule, group []heldBooking) bool {
	for _, row := range rows {
		if row.ApprovalPending || !IsBooking(row) || ((!row.Enabled || row.NextRun == "") && row.LastRun == "") {
			continue
		}
		at, err := time.Parse(time.RFC3339, row.Spec)
		if err == nil && slices.ContainsFunc(group, func(b heldBooking) bool { return SameResetWindow(at, b.slot) }) {
			return true
		}
	}
	return false
}
