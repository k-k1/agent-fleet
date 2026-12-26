package memosrv

import (
	"context"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// QueueFacts is what of one queue waits for the member (ADR 0159 decision 3).
type QueueFacts struct {
	Queue    store.MemoQueue
	Category store.MemoCategory
	// Held and Unconfirmed are the messages the member has to release, or to settle because it is
	// not known whether they reached a session.
	Held, Unconfirmed []DTO
	// Blocked are the conditions that keep messages from a run until somebody changes something.
	Blocked []string
}

// ReadQueueFacts reads every queue of a member. Only what stays until a person acts is told. A wait
// that ends by itself (a closed window, the daily cap, a usage limit, no free place, a
// prerequisite) is left out, and so are the notes of a queue the member turned off. The conditions
// are read one by one and not from memoQueueWaiting, which names the first that holds: a window that
// closes at night would hide a lasting one, and its return would read as news every morning.
func ReadQueueFacts(ctx context.Context, st store.Store, mv store.MembershipView) ([]QueueFacts, error) {
	on, err := st.GetTenantMemoQueues(ctx, mv.TenantID)
	if err != nil {
		return nil, err
	}
	queues, err := st.ListMemoQueues(ctx, mv.MembershipID)
	if err != nil || len(queues) == 0 {
		return nil, err
	}
	cats, err := st.ListCategories(ctx, mv.MembershipID)
	if err != nil {
		return nil, err
	}
	stats, err := st.ListMemberQueuePendingStats(ctx, mv.MembershipID)
	if err != nil {
		return nil, err
	}
	memos, err := memoListFor(ctx, st, mv.MembershipID)
	if err != nil {
		return nil, err
	}
	type bucket struct{ repo, category string }
	held, unconfirmed := map[bucket][]DTO{}, map[bucket][]DTO{}
	for _, m := range memos {
		b := bucket{m.Repo, m.Category}
		switch m.State {
		case store.MemoStateHeld:
			held[b] = append(held[b], m)
		case store.MemoStateUnconfirmed:
			unconfirmed[b] = append(unconfirmed[b], m)
		}
	}
	byID := make(map[string]store.MemoCategory, len(cats))
	for _, c := range cats {
		byID[c.ID] = c
	}
	out := make([]QueueFacts, 0, len(queues))
	for _, q := range queues {
		c, ok := byID[q.CategoryID]
		if !ok {
			continue
		}
		b := bucket{c.Repo, c.Name}
		f := QueueFacts{Queue: q, Category: c, Unconfirmed: unconfirmed[b]}
		if q.Enabled {
			f.Held = held[b]
			f.Blocked = memoLastingBlocks(q, on, stats[q.CategoryID])
		}
		out = append(out, f)
	}
	return out, nil
}

// memoLastingBlocks are the reasons of memoQueueWaiting that no time lifts, for the messages they
// hold back.
func memoLastingBlocks(q store.MemoQueue, tenantOn bool, pending store.QueuePending) []string {
	var out []string
	if !tenantOn && pending.Count > 0 {
		out = append(out, waitTenantOff)
	}
	if q.NoReportAt != "" && pending.Count > 0 {
		out = append(out, waitNoReport)
	}
	if q.NoRefsAt != "" && pending.Refs > 0 {
		out = append(out, waitNoRefs)
	}
	if q.NoTidyAt != "" && pending.Curators > 0 {
		out = append(out, waitNoTidy)
	}
	return out
}
