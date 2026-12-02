package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// lhNow is the CP clock the tests pass as `at`. The observation times below sit before it.
const lhNow = "2026-10-01T12:30:00Z"

func lhObs(unit string, pct float64, reset string, mins int, at string) LimitObservation {
	return LimitObservation{Unit: unit, UsedPct: pct, ResetsAt: reset, WindowMins: mins, ObservedAt: at,
		ReceivedAt: lhNow, Source: "agent", History: true}
}

func lhRuns(t *testing.T, st *SQL, m, kind string) []LimitRun {
	t.Helper()
	h, err := st.ListLimitHistory(context.Background(), LimitHistoryQuery{MembershipID: m, Kind: kind,
		From: "2026-09-25T00:00:00Z", To: "2026-10-02T00:00:00Z"})
	if err != nil {
		t.Fatal(err)
	}
	return h.Runs
}

func lhRecord(t *testing.T, st *SQL, m, epoch, since string, obs ...LimitObservation) bool {
	t.Helper()
	ok, err := st.RecordLimitObservations(context.Background(), m, "claude", epoch, since, lhNow, obs)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func TestLimitHistoryAppend(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1 := "2026-10-01T09:00:00.000000000Z"
		u := func(pct float64, at string) LimitObservation { return lhObs("5h", pct, lhReset, 300, at) }

		lhRecord(t, st, m, "A", g1, u(10, "2026-10-01T10:00:00Z"))
		// A resend, and a restatement: one run, extended.
		lhRecord(t, st, m, "A", g1, u(10, "2026-10-01T10:00:00Z"))
		lhRecord(t, st, m, "A", g1, u(10, "2026-10-01T10:05:00Z"))
		runs := lhRuns(t, st, m, "claude")
		if len(runs) != 1 || runs[0].FirstObservedAt != "2026-10-01T10:00:00Z" || runs[0].LastObservedAt != "2026-10-01T10:05:00Z" {
			t.Fatalf("runs = %+v, want one run 10:00-10:05", runs)
		}
		// A late observation of the same series is left out.
		lhRecord(t, st, m, "A", g1, u(12, "2026-10-01T10:02:00Z"))
		// A change, and a decrease, are runs.
		lhRecord(t, st, m, "A", g1, u(20, "2026-10-01T10:10:00Z"))
		lhRecord(t, st, m, "A", g1, u(18, "2026-10-01T10:15:00Z"))
		runs = lhRuns(t, st, m, "claude")
		if len(runs) != 3 || runs[1].UsedPct != 20 || runs[2].UsedPct != 18 {
			t.Fatalf("runs = %+v, want 3 (10, 20, 18)", runs)
		}
		if runs[0].WindowID != runs[2].WindowID {
			t.Errorf("window ids differ inside one window: %q vs %q", runs[0].WindowID, runs[2].WindowID)
		}
		// An observation without History reaches the current value and never the history.
		o := u(30, "2026-10-01T10:20:00Z")
		o.History = false
		lhRecord(t, st, m, "A", g1, o)
		if n := len(lhRuns(t, st, m, "claude")); n != 3 {
			t.Fatalf("a post without the limits block fed the history: %d runs", n)
		}
		if rows, _ := st.ListLimitObservations(context.Background(), []string{m}); len(rows) != 1 || rows[0].UsedPct != 30 {
			t.Fatalf("the current value did not follow: %+v", rows)
		}
		// Approximate then exact keeps the window and replaces its reset on every run.
		lhRecord(t, st, m, "A", g1, LimitObservation{Unit: "7d", UsedPct: 5, ResetsAt: "2026-10-05T00:01:00Z", ResetApprox: true,
			WindowMins: 10080, ObservedAt: "2026-10-01T10:00:00Z", ReceivedAt: lhNow, Source: "agent", History: true})
		lhRecord(t, st, m, "A", g1, LimitObservation{Unit: "7d", UsedPct: 6, ResetsAt: "2026-10-05T00:00:00Z",
			WindowMins: 10080, ObservedAt: "2026-10-01T10:30:00Z", ReceivedAt: lhNow, Source: "agent", History: true})
		var week []LimitRun
		for _, r := range lhRuns(t, st, m, "claude") {
			if r.Unit == "7d" {
				week = append(week, r)
			}
		}
		if len(week) != 2 || week[0].WindowID != week[1].WindowID || week[0].WindowReset != "2026-10-05T00:00:00Z" ||
			week[0].ResetApprox || week[1].ResetApprox {
			t.Fatalf("approx->exact: %+v", week)
		}
		// A reading of an earlier window is dropped and counted.
		before, _ := st.LimitHistoryDropped(context.Background())
		lhRecord(t, st, m, "A", g1, lhObs("5h", 21, "2026-10-01T13:00:00Z", 300, "2026-10-01T10:40:00Z"))
		if after, _ := st.LimitHistoryDropped(context.Background()); after != before+1 {
			t.Fatalf("dropped = %d, want %d", after, before+1)
		}
	})
}

func TestLimitHistoryRetentionAndRefusal(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1 := "2026-10-01T09:00:00.000000000Z"
		rec := func(at string, o LimitObservation) {
			t.Helper()
			if _, err := st.RecordLimitObservations(ctx, m, "claude", "A", g1, at, []LimitObservation{o}); err != nil {
				t.Fatal(err)
			}
		}
		// Older than 90 days when it arrives: refused outright.
		rec(lhNow, lhObs("5h", 10, "2026-06-01T15:00:00Z", 300, "2026-06-01T10:00:00Z"))
		if n := len(lhRuns2(t, st, m, "2026-05-01T00:00:00Z", "2026-07-01T00:00:00Z")); n != 0 {
			t.Fatalf("an observation older than 90 days was taken: %d runs", n)
		}
		// The same payload twice: taken on 2 Sep (a day old), pruned by the real cutoff once
		// the CP clock is past 90 days, and refused when it is sent again.
		payload := lhObs("5h", 10, "2026-09-01T15:00:00Z", 300, "2026-09-01T10:00:00Z")
		rec("2026-09-02T00:00:00Z", payload)
		span := func() int { return len(lhRuns2(t, st, m, "2026-08-25T00:00:00Z", "2026-09-10T00:00:00Z")) }
		if span() != 1 {
			t.Fatalf("the capture was not taken while recent: %d runs", span())
		}
		asOf := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC) // 95 days later
		cut := asOf.Add(-LimitHistoryRetention).Format(time.RFC3339)
		if n, err := st.PruneLimitHistory(ctx, cut, 10); err != nil || n != 1 {
			t.Fatalf("prune = %d, %v", n, err)
		}
		if span() != 0 {
			t.Fatal("the run was not pruned")
		}
		rec(asOf.Format(time.RFC3339), payload)
		if span() != 0 {
			t.Fatal("a re-sent capture older than 90 days came back after pruning")
		}
	})
}

func lhRuns2(t *testing.T, st *SQL, m, from, to string) []LimitRun {
	t.Helper()
	h, err := st.ListLimitHistory(context.Background(), LimitHistoryQuery{MembershipID: m, Kind: "claude", From: from, To: to})
	if err != nil {
		t.Fatal(err)
	}
	return h.Runs
}

func TestLimitHistoryPruneKeepsObservedRunsWholeAndBatches(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		ins := func(first, last string) {
			t.Helper()
			if _, err := st.DB().ExecContext(ctx, `INSERT INTO limit_history_run(membership_id, kind, unit, epoch, epoch_since, window_id,
				used_pct, first_observed_at, last_observed_at) VALUES(?,?,?,?,?,?,?,?,?)`,
				m, "claude", "5h", "A", "g", first, 1, first, last); err != nil {
				t.Fatal(err)
			}
		}
		// Started before the cutoff, observed since: kept whole.
		ins("2026-06-01T00:00:00Z", "2026-09-20T00:00:00Z")
		for i := 0; i < 5; i++ {
			ins(fmt.Sprintf("2026-06-0%dT10:00:00Z", i+2), fmt.Sprintf("2026-06-0%dT11:00:00Z", i+2))
		}
		n, err := st.PruneLimitHistory(ctx, "2026-09-01T00:00:00Z", 3)
		if err != nil || n != 3 {
			t.Fatalf("first batch = %d, %v, want 3", n, err)
		}
		n, err = st.PruneLimitHistory(ctx, "2026-09-01T00:00:00Z", 3)
		if err != nil || n != 2 {
			t.Fatalf("second batch = %d, %v, want 2", n, err)
		}
		if c := countRows(t, st, "limit_history_run"); c != 1 {
			t.Fatalf("%d runs left, want the one observed since", c)
		}
	})
}

func TestLimitHistoryReadOverlapAndCaps(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "alice", "bob")
		m := ms[0].ID
		ins := func(member, unit, first, last string) {
			t.Helper()
			if _, err := st.DB().ExecContext(ctx, `INSERT INTO limit_history_run(membership_id, kind, unit, epoch, epoch_since, window_id,
				used_pct, first_observed_at, last_observed_at) VALUES(?,?,?,?,?,?,?,?,?)`,
				member, "claude", unit, "A", "g", first, 1, first, last); err != nil {
				t.Fatal(err)
			}
		}
		ins(m, "5h", "2026-10-01T00:00:00Z", "2026-10-01T02:00:00Z") // ends before the span
		ins(m, "5h", "2026-10-01T03:00:00Z", "2026-10-01T05:00:00Z") // straddles from
		ins(m, "5h", "2026-10-01T06:00:00Z", "2026-10-01T07:00:00Z") // inside
		ins(m, "5h", "2026-10-01T09:00:00Z", "2026-10-01T11:00:00Z") // straddles to
		ins(m, "5h", "2026-10-01T12:00:00Z", "2026-10-01T13:00:00Z") // starts after the span
		ins(m, "5h", "2026-10-01T01:00:00Z", "2026-10-01T12:30:00Z") // spans all of it
		ins(ms[1].ID, "5h", "2026-10-01T06:00:00Z", "2026-10-01T07:00:00Z")
		h, err := st.ListLimitHistory(ctx, LimitHistoryQuery{MembershipID: m, Kind: "claude", From: "2026-10-01T04:00:00Z", To: "2026-10-01T10:00:00Z"})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range h.Runs {
			got = append(got, r.FirstObservedAt[11:13])
		}
		// Oldest first: 01 (spans all), 03 (straddles from), 06, 09 (straddles to). Edges are whole.
		if fmt.Sprint(got) != "[01 03 06 09]" || h.Truncated {
			t.Fatalf("overlap = %v truncated=%v, want [01 03 06 09]", got, h.Truncated)
		}
		if h.Runs[1].FirstObservedAt != "2026-10-01T03:00:00Z" {
			t.Fatalf("a straddling run must come back whole, got %+v", h.Runs[1])
		}

		// Span cap.
		for _, q := range []LimitHistoryQuery{
			{MembershipID: m, Kind: "claude", From: "2026-01-01T00:00:00Z", To: "2026-10-01T00:00:00Z"},
			{MembershipID: m, Kind: "claude", From: "2026-10-02T00:00:00Z", To: "2026-10-01T00:00:00Z"},
			{MembershipID: m, Kind: "claude", From: "x", To: "y"},
		} {
			if _, err := st.ListLimitHistory(ctx, q); err != ErrLimitHistorySpan {
				t.Errorf("%+v: err = %v, want ErrLimitHistorySpan", q, err)
			}
		}

		// Row cap per series: the newest runs win, and a series under the cap is untouched.
		tx, err := st.DB().BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		base, _ := time.Parse(time.RFC3339, "2026-09-26T00:00:00Z")
		for i := 0; i < LimitHistoryMaxRowsPerSeries+3; i++ {
			at := base.Add(time.Duration(i) * time.Second).Format(time.RFC3339)
			if _, err := tx.ExecContext(ctx, `INSERT INTO limit_history_run(membership_id, kind, unit, epoch, epoch_since, window_id,
				used_pct, first_observed_at, last_observed_at) VALUES(?,?,?,?,?,?,?,?,?)`,
				m, "claude", "7d", "A", "g", at, i, at, at); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		h, err = st.ListLimitHistory(ctx, LimitHistoryQuery{MembershipID: m, Kind: "claude", From: "2026-09-25T00:00:00Z", To: "2026-10-02T00:00:00Z"})
		if err != nil {
			t.Fatal(err)
		}
		var week, five int
		var oldestWeek float64 = -1
		for _, r := range h.Runs {
			if r.Unit == "7d" {
				week++
				if oldestWeek < 0 {
					oldestWeek = r.UsedPct
				}
			} else {
				five++
			}
		}
		if week != LimitHistoryMaxRowsPerSeries || oldestWeek != 3 || !h.Truncated || five != 6 {
			t.Fatalf("7d rows=%d oldest=%v truncated=%v 5h rows=%d, want %d rows from #3, truncated, 5h untouched",
				week, oldestWeek, h.Truncated, five, LimitHistoryMaxRowsPerSeries)
		}
	})
}

func TestLimitHistoryCascadesWithMembership(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		lhRecord(t, st, m, "A", "2026-10-01T09:00:00.000000000Z", lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z"))
		if countRows(t, st, "limit_history_run") != 1 {
			t.Fatal("no run written")
		}
		if err := st.SetMembershipStatus(ctx, m, "inactive"); err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteMembership(ctx, m); err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, st, "limit_history_run"); n != 0 {
			t.Fatalf("%d runs left after the membership was deleted", n)
		}
	})
}

// Both paths carry the same observation at once: one run, whichever lands first.
func TestLimitHistoryBothPathsAtOnce(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1 := "2026-10-01T09:00:00.000000000Z"
		for i := 0; i < 15; i++ {
			at := time.Date(2026, 10, 1, 10, i, 0, 0, time.UTC).Format(time.RFC3339)
			var wg sync.WaitGroup
			start := make(chan struct{})
			for p := 0; p < 4; p++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if _, err := st.RecordLimitObservations(context.Background(), m, "claude", "A", g1, lhNow,
						[]LimitObservation{lhObs("5h", float64(i), lhReset, 300, at)}); err != nil {
						t.Error(err)
					}
				}()
			}
			close(start)
			wg.Wait()
		}
		runs := lhRuns(t, st, m, "claude")
		if len(runs) != 15 {
			t.Fatalf("%d runs, want 15 (one per distinct value)", len(runs))
		}
		for _, r := range runs {
			if r.FirstObservedAt != r.LastObservedAt {
				t.Fatalf("run %+v was extended by its own twin", r)
			}
		}
	})
}

// A late write of generation A, after A -> B -> A, is refused and never reaches history.
func TestLimitHistoryLateGenerationAfterABA(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1, g2, g3 := "2026-10-01T09:00:00.000000000Z", "2026-10-01T10:00:00.000000000Z", "2026-10-01T11:00:00.000000000Z"
		u := func(pct float64, at string) LimitObservation { return lhObs("5h", pct, lhReset, 300, at) }
		lhRecord(t, st, m, "A", g1, u(10, "2026-10-01T09:30:00Z"))
		lhRecord(t, st, m, "B", g2, u(50, "2026-10-01T10:30:00Z"))
		lhRecord(t, st, m, "A", g3, u(10, "2026-10-01T11:30:00Z"))
		if lhRecord(t, st, m, "A", g1, u(99, "2026-10-01T12:00:00Z")) {
			t.Fatal("a late write of generation A was accepted after A->B->A")
		}
		var a, b []LimitRun
		for _, r := range lhRuns(t, st, m, "claude") {
			if r.Epoch == "A" {
				a = append(a, r)
			} else {
				b = append(b, r)
			}
		}
		// A's two generations are two runs although the value (10) and the window are the same
		// in both: only the generation tells them apart. B keeps its own line.
		if len(a) != 2 || a[0].EpochSince != g1 || a[1].EpochSince != g3 || len(b) != 1 {
			t.Fatalf("A runs = %+v, B runs = %+v", a, b)
		}
		for _, r := range a {
			if r.UsedPct == 99 {
				t.Fatal("the late write reached the history")
			}
		}
		// The history survived the generation changes, the current value did not.
		if rows, _ := st.ListLimitObservations(context.Background(), []string{m}); len(rows) != 1 || rows[0].Epoch != "A" || rows[0].UsedPct != 10 {
			t.Fatalf("current value = %+v", rows)
		}
	})
}

func TestLimitHistoryBoardSwitch(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		tn, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1 := "2026-10-01T09:00:00.000000000Z"
		clock := time.Date(2026, 10, 1, 12, 0, 0, 500_000_000, time.UTC)
		st.limitNow = func() time.Time { return clock }
		u := func(pct float64, at string) LimitObservation {
			return lhObs("5h", pct, "2026-10-01T17:00:00Z", 300, at)
		}
		now := "2026-10-01T12:30:00Z"
		rec := func(o ...LimitObservation) bool {
			t.Helper()
			ok, err := st.RecordLimitObservations(ctx, m, "claude", "A", g1, now, o)
			if err != nil {
				t.Fatal(err)
			}
			return ok
		}
		if !rec(u(10, "2026-10-01T11:00:00Z")) {
			t.Fatal("board on by default must accept")
		}
		// A PUT that changes nothing moves neither resumed_at nor the period.
		if err := st.SetLimitBoardEnabled(ctx, tn.ID, true, "t1"); err != nil {
			t.Fatal(err)
		}
		sw := lhSwitch(t, st, tn.ID)
		if sw.ResumedAt != "" || sw.Period != 0 {
			t.Fatalf("on->on moved the switch: %+v", sw)
		}
		// Off: nothing is written, history included.
		if err := st.SetLimitBoardEnabled(ctx, tn.ID, false, "t2"); err != nil {
			t.Fatal(err)
		}
		if rec(u(20, "2026-10-01T11:10:00Z")) {
			t.Fatal("a write was accepted while the board is off")
		}
		if err := st.SetLimitBoardEnabled(ctx, tn.ID, false, "t2b"); err != nil {
			t.Fatal(err)
		}
		if sw = lhSwitch(t, st, tn.ID); sw.Period != 0 || sw.ResumedAt != "" {
			t.Fatalf("off->off moved the switch: %+v", sw)
		}
		// Off to on: resumed_at is the CP clock read in the switching transaction, period + 1.
		if err := st.SetLimitBoardEnabled(ctx, tn.ID, true, "t3"); err != nil {
			t.Fatal(err)
		}
		sw = lhSwitch(t, st, tn.ID)
		if sw.ResumedAt != "2026-10-01T12:00:00.500000000Z" || sw.Period != 1 || !sw.Enabled {
			t.Fatalf("switch = %+v", sw)
		}
		// After the resume: the same value and window as before the pause. Only the period tells
		// the runs apart, and a restatement inside the period extends its run.
		rec(u(10, "2026-10-01T12:10:00Z"))
		rec(u(10, "2026-10-01T12:20:00Z"))
		var periods []int
		var lasts []string
		for _, r := range lhRuns(t, st, m, "claude") {
			periods = append(periods, r.Period)
			lasts = append(lasts, r.LastObservedAt)
		}
		if fmt.Sprint(periods) != "[0 1]" || lasts[1] != "2026-10-01T12:20:00Z" {
			t.Fatalf("periods %v lasts %v, want [0 1] and the second run extended to 12:20", periods, lasts)
		}
		// A second off/on is another period.
		clock = clock.Add(time.Hour)
		_ = st.SetLimitBoardEnabled(ctx, tn.ID, false, "t4")
		_ = st.SetLimitBoardEnabled(ctx, tn.ID, true, "t5")
		if sw = lhSwitch(t, st, tn.ID); sw.Period != 2 || sw.ResumedAt != "2026-10-01T13:00:00.500000000Z" {
			t.Fatalf("switch = %+v", sw)
		}
	})
}

func lhSwitch(t *testing.T, st *SQL, tenantID string) limitSwitch {
	t.Helper()
	tx, err := st.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	sw, err := st.lockLimitSwitch(context.Background(), tx, tenantID, false)
	if err != nil {
		t.Fatal(err)
	}
	return sw
}

// An observation that read "on" before a switch to "off" committed must not land after it, the
// first "off" (no limit_board_tenant row yet) and a later one alike. The test holds the switch's
// own lock, starts the observation, and lets the switch commit.
func TestLimitHistoryObservationVersusOff(t *testing.T) {
	for _, first := range []bool{true, false} {
		name := "later off"
		if first {
			name = "first off"
		}
		t.Run(name, func(t *testing.T) {
			limitBoardStores(t, func(t *testing.T, st *SQL) {
				ctx := context.Background()
				tn, ms := limitMembers(t, st, "alice")
				m := ms[0].ID
				g1 := "2026-10-01T09:00:00.000000000Z"
				if !first {
					// A row exists: on, then the held switch turns it off.
					if err := st.SetLimitBoardEnabled(ctx, tn.ID, true, "t0"); err != nil {
						t.Fatal(err)
					}
				}
				tx, err := st.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := st.lockLimitSwitch(ctx, tx, tn.ID, true); err != nil {
					t.Fatal(err)
				}
				done := make(chan bool, 1)
				go func() {
					ok, err := st.RecordLimitObservations(ctx, m, "claude", "A", g1, lhNow,
						[]LimitObservation{lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z")})
					if err != nil {
						t.Error(err)
					}
					done <- ok
				}()
				select {
				case <-done:
					t.Fatal("the observation did not wait for the switch's lock")
				case <-time.After(300 * time.Millisecond):
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO limit_board_tenant(tenant_id, enabled, updated_at, resumed_at, period) VALUES(?,0,'t',?,0)
					ON CONFLICT(tenant_id) DO UPDATE SET enabled=0`, tn.ID, ""); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				if ok := <-done; ok {
					t.Fatal("an observation that waited for the switch was accepted after it turned the board off")
				}
				if n := countRows(t, st, "limit_history_run") + countRows(t, st, "limit_observation"); n != 0 {
					t.Fatalf("%d rows written after the board was switched off", n)
				}
			})
		})
	}
}

// Every write of one (membership, kind) waits for the epoch row, same generation or not, so the
// history append never reads one tail twice. The test holds the row the way a rival writer would.
func TestLimitHistoryWriterWaitsForEpochRow(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1 := "2026-10-01T09:00:00.000000000Z"
		lhRecord(t, st, m, "A", g1, lhObs("5h", 1, lhReset, 300, "2026-10-01T10:00:00Z"))
		tx, err := st.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		lock := ""
		if st.dialect == "postgres" {
			lock = " FOR UPDATE"
		}
		var e string
		if err := tx.QueryRowContext(ctx, `SELECT epoch FROM limit_epoch WHERE membership_id=? AND kind=?`+lock, m, "claude").Scan(&e); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			lhRecord(t, st, m, "A", g1, lhObs("5h", 2, lhReset, 300, "2026-10-01T10:05:00Z"))
		}()
		select {
		case <-done:
			t.Fatal("a same-generation write did not wait for the epoch row")
		case <-time.After(300 * time.Millisecond):
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		<-done
		if n := len(lhRuns(t, st, m, "claude")); n != 2 {
			t.Fatalf("%d runs, want 2", n)
		}
	})
}

// The boundary of "after the board was switched back on" is resumed_at plus the skew margin,
// built from real instants and an Agent clock offset: a reading is stamped real + offset. The
// switch commits two seconds after resumed_at was read, so a boundary taken from the commit
// would differ from the right one by two seconds.
func TestLimitHistoryResumeBoundary(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		tn, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1 := "2026-10-01T09:00:00.000000000Z"
		x := time.Date(2026, 10, 1, 12, 0, 0, 500_000_000, time.UTC) // resumed_at
		clock := x
		st.limitNow = func() time.Time { return clock }
		st.beforeLimitSwitchCommit = func() { clock = x.Add(2 * time.Second) } // the commit instant
		if err := st.SetLimitBoardEnabled(ctx, tn.ID, false, "t0"); err != nil {
			t.Fatal(err)
		}
		clock = x
		if err := st.SetLimitBoardEnabled(ctx, tn.ID, true, "t1"); err != nil {
			t.Fatal(err)
		}
		if sw := lhSwitch(t, st, tn.ID); sw.ResumedAt != "2026-10-01T12:00:00.500000000Z" {
			t.Fatalf("resumed_at = %q: it must be the clock read under the lock, not the commit's", sw.ResumedAt)
		}
		at := x.Add(20 * time.Minute).Format(time.RFC3339)
		cases := []struct {
			name      string
			real, off time.Duration // real instant after resumed_at, Agent clock offset
			taken     bool
		}{
			{"clock 4 min fast, 1 s after resumed_at (before the commit)", time.Second, 4 * time.Minute, false},
			{"clock 4 min fast, 61 s after (about a minute lost)", 61 * time.Second, 4 * time.Minute, true},
			{"clock 4 min fast, 59 s after", 59 * time.Second, 4 * time.Minute, false},
			{"in step, 30 s after resumed_at (before the commit)", 30 * time.Second, 0, false},
			{"in step, 4 min 59 s after", 299 * time.Second, 0, false},
			{"in step, 5 min 1 s after (five minutes lost)", 301 * time.Second, 0, true},
			{"clock 4 min slow, 9 min after", 9 * time.Minute, -4 * time.Minute, false},
			{"clock 4 min slow, 9 min 1 s after (about nine lost)", 9*time.Minute + time.Second, -4 * time.Minute, true},
			{"reading while still off (before the lock), clock 4 min fast", -time.Minute, 4 * time.Minute, false},
			{"clock 6 min fast slips a reading from before the lock in (documented limit)", -30 * time.Second, 6 * time.Minute, true},
		}
		for i, c := range cases {
			stamp := x.Add(c.real + c.off).Truncate(time.Second).Format(time.RFC3339)
			unit := fmt.Sprintf("u%d", i)
			if _, err := st.RecordLimitObservations(ctx, m, "claude", "A", g1, at,
				[]LimitObservation{lhObs(unit, 10, "2026-10-01T17:00:00Z", 300, stamp)}); err != nil {
				t.Fatal(err)
			}
			got := false
			for _, r := range lhRuns(t, st, m, "claude") {
				if r.Unit == unit {
					got = true
				}
			}
			if got != c.taken {
				t.Errorf("%s: stamped %s, taken=%v, want %v", c.name, stamp, got, c.taken)
			}
		}
	})
}

// Postgres only: the prune and an append meet on the series' tail. SQLite has one connection,
// so the two cannot overlap there.
func lhPostgres(t *testing.T, f func(t *testing.T, st *SQL)) {
	t.Helper()
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		if st.dialect != "postgres" {
			t.Skip("needs row locks")
		}
		f(t, st)
	})
}

func TestLimitHistoryPruneSkipsALockedTailAndKeepsAnExtendedRun(t *testing.T) {
	lhPostgres(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1 := "2026-10-01T09:00:00.000000000Z"
		lhRecord(t, st, m, "A", g1, lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z"))
		cut := "2026-10-01T11:00:00Z"
		// An append holds the tail (locked FOR UPDATE, then extended, not yet committed).
		tx, err := st.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tail, err := limitTail(ctx, tx, "postgres", m, "claude", "5h", "A"); err != nil || tail == nil {
			t.Fatalf("tail = %v, %v", tail, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE limit_history_run SET last_observed_at='2026-10-01T11:30:00Z' WHERE membership_id=?`, m); err != nil {
			t.Fatal(err)
		}
		// The prune does not wait for it and does not delete it.
		done := make(chan int, 1)
		go func() {
			n, err := st.PruneLimitHistory(ctx, cut, 10)
			if err != nil {
				t.Error(err)
			}
			done <- n
		}()
		select {
		case n := <-done:
			if n != 0 {
				t.Fatalf("prune deleted %d runs an append held", n)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("the prune waited for a locked run instead of skipping it")
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		// The extended run is no longer expired: the same cutoff leaves it.
		if n, err := st.PruneLimitHistory(ctx, cut, 10); err != nil || n != 0 {
			t.Fatalf("prune after the extension = %d, %v, want 0", n, err)
		}
		if countRows(t, st, "limit_history_run") != 1 {
			t.Fatal("the extended run was deleted")
		}
	})
}

// A prune that took its candidates before an append extended and committed the run must not
// delete the newer version: the expiry is checked again on the row being deleted.
func TestLimitHistoryPruneRechecksExpiryOnDelete(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1 := "2026-10-01T09:00:00.000000000Z"
		lhRecord(t, st, m, "A", g1, lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z"))
		lhRecord(t, st, m, "A", g1, lhObs("5h", 10, lhReset, 300, "2026-10-01T10:30:00Z"))
		if n, err := st.PruneLimitHistory(ctx, "2026-10-01T10:15:00Z", 10); err != nil || n != 0 {
			t.Fatalf("prune of a run observed after the cutoff = %d, %v", n, err)
		}
	})
}

func TestLimitHistoryAppendWaitsForLockedTailThenExtends(t *testing.T) {
	lhPostgres(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		g1 := "2026-10-01T09:00:00.000000000Z"
		lhRecord(t, st, m, "A", g1, lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z"))
		// A prune holds the expired tail, and an append arrives: it waits, then finds the run gone
		// and starts a fresh one instead of reporting success with nothing written.
		tx, err := st.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM limit_history_run WHERE membership_id=? FOR UPDATE) t`, m).Scan(&n); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			lhRecord(t, st, m, "A", g1, lhObs("5h", 10, lhReset, 300, "2026-10-01T10:30:00Z"))
		}()
		select {
		case <-done:
			t.Fatal("the append did not wait for the locked tail")
		case <-time.After(300 * time.Millisecond):
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM limit_history_run WHERE membership_id=?`, m); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		<-done
		runs := lhRuns(t, st, m, "claude")
		if len(runs) != 1 || runs[0].LastObservedAt != "2026-10-01T10:30:00Z" {
			t.Fatalf("runs = %+v, want the new observation kept", runs)
		}
	})
}

// A hook that parks RecordLimitObservations right after it took the tenant and membership locks.
// release is idempotent and also runs at cleanup, so a failed test never leaves the writer parked.
func lhParkRecord(t *testing.T, st *SQL) (entered <-chan struct{}, release func()) {
	t.Helper()
	in, out := make(chan struct{}), make(chan struct{})
	var once, rel sync.Once
	st.afterLimitTenantLock = func() {
		once.Do(func() { close(in) })
		<-out
	}
	release = func() { rel.Do(func() { close(out) }) }
	t.Cleanup(release)
	return in, release
}

// lhAwaitParked waits until the writer is parked in the hook. A writer that returns first (it was
// refused before the hook, for instance because its membership is not active) fails the test
// instead of leaving it waiting forever.
func lhAwaitParked[T any](t *testing.T, entered <-chan struct{}, done <-chan T) {
	t.Helper()
	select {
	case <-entered:
	case v := <-done:
		t.Fatalf("the writer returned before it was parked in the lock hook: %v", v)
	case <-time.After(10 * time.Second):
		t.Fatal("the writer never reached the lock hook")
	}
}

// Deleting a tenant or a membership while a limit write is in flight must neither deadlock nor
// leave rows behind (the writer takes tenant -> membership -> epoch).
func TestLimitWriteVersusTenantAndMembershipDelete(t *testing.T) {
	g1 := "2026-10-01T09:00:00.000000000Z"
	t.Run("tenant delete after the writer took the tenant lock", func(t *testing.T) {
		lhPostgres(t, func(t *testing.T, st *SQL) {
			ctx := context.Background()
			tn, ms := limitMembers(t, st, "alice")
			m := ms[0].ID
			// The writer is an active member: a removed one is refused before the hook (its own test).
			entered, release := lhParkRecord(t, st)
			rec := make(chan error, 1)
			go func() {
				_, err := st.RecordLimitObservations(ctx, m, "claude", "A", g1, lhNow,
					[]LimitObservation{lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z")})
				rec <- err
			}()
			lhAwaitParked(t, entered, rec)
			del := make(chan error, 1)
			go func() { del <- st.DeleteTenant(ctx, tn.ID) }()
			select {
			case err := <-del:
				t.Fatalf("the tenant delete did not wait for the writer's tenant lock: %v", err)
			case <-time.After(400 * time.Millisecond):
			}
			release()
			if err := <-rec; err != nil {
				t.Fatalf("record: %v", err)
			}
			if err := <-del; err != nil {
				t.Fatalf("delete tenant: %v", err)
			}
			for _, table := range []string{"limit_history_run", "limit_observation", "limit_epoch", "limit_board_tenant"} {
				if n := countRows(t, st, table); n != 0 {
					t.Errorf("%s: %d rows left", table, n)
				}
			}
		})
	})
	t.Run("writer after the tenant delete committed", func(t *testing.T) {
		lhPostgres(t, func(t *testing.T, st *SQL) {
			ctx := context.Background()
			tn, ms := limitMembers(t, st, "alice")
			m := ms[0].ID
			if err := st.SetMembershipStatus(ctx, m, "inactive"); err != nil {
				t.Fatal(err)
			}
			// The writer read the membership, the delete then committed, the writer locks.
			if err := st.DeleteTenant(ctx, tn.ID); err != nil {
				t.Fatal(err)
			}
			ok, err := st.RecordLimitObservations(ctx, m, "claude", "A", g1, lhNow,
				[]LimitObservation{lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z")})
			if err != nil || ok {
				t.Fatalf("record after delete = %v, %v, want false, nil", ok, err)
			}
		})
	})
	t.Run("switch held while the tenant is deleted", func(t *testing.T) {
		lhPostgres(t, func(t *testing.T, st *SQL) {
			ctx := context.Background()
			tn, ms := limitMembers(t, st, "alice")
			if err := st.SetMembershipStatus(ctx, ms[0].ID, "inactive"); err != nil {
				t.Fatal(err)
			}
			if err := st.SetLimitBoardEnabled(ctx, tn.ID, false, "t0"); err != nil {
				t.Fatal(err)
			}
			in, out := make(chan struct{}), make(chan struct{})
			var once sync.Once
			st.beforeLimitSwitchCommit = func() { once.Do(func() { close(in) }); <-out }
			set := make(chan error, 1)
			go func() { set <- st.SetLimitBoardEnabled(ctx, tn.ID, true, "t1") }()
			<-in
			del := make(chan error, 1)
			go func() { del <- st.DeleteTenant(ctx, tn.ID) }()
			select {
			case err := <-del:
				t.Fatalf("the tenant delete did not wait for the switch: %v", err)
			case <-time.After(400 * time.Millisecond):
			}
			close(out)
			if err := <-set; err != nil {
				t.Fatalf("set: %v", err)
			}
			if err := <-del; err != nil {
				t.Fatalf("delete tenant: %v", err)
			}
			if n := countRows(t, st, "limit_board_tenant"); n != 0 {
				t.Fatalf("%d switch rows left", n)
			}
		})
	})
	t.Run("membership delete waits for a parked writer", func(t *testing.T) {
		lhPostgres(t, func(t *testing.T, st *SQL) {
			ctx := context.Background()
			_, ms := limitMembers(t, st, "alice")
			m := ms[0].ID
			entered, release := lhParkRecord(t, st)
			rec := make(chan bool, 1)
			go func() {
				ok, err := st.RecordLimitObservations(ctx, m, "claude", "A", g1, lhNow,
					[]LimitObservation{lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z")})
				if err != nil {
					t.Errorf("record: %v", err)
				}
				rec <- ok
			}()
			lhAwaitParked(t, entered, rec)
			del := make(chan error, 1)
			go func() { del <- st.DeleteMembership(ctx, m) }()
			select {
			case err := <-del:
				t.Fatalf("the membership delete did not wait for the writer's membership lock: %v", err)
			case <-time.After(400 * time.Millisecond):
			}
			release()
			if ok := <-rec; !ok {
				t.Fatal("the writer that held the membership first was refused")
			}
			if err := <-del; err != nil {
				t.Fatalf("delete membership: %v", err)
			}
			for _, table := range []string{"limit_history_run", "limit_observation", "limit_epoch"} {
				if n := countRows(t, st, table); n != 0 {
					t.Errorf("%s: %d rows left", table, n)
				}
			}
		})
	})
	t.Run("writer after the membership delete committed", func(t *testing.T) {
		lhPostgres(t, func(t *testing.T, st *SQL) {
			ctx := context.Background()
			_, ms := limitMembers(t, st, "alice")
			m := ms[0].ID
			if err := st.SetMembershipStatus(ctx, m, "inactive"); err != nil {
				t.Fatal(err)
			}
			if err := st.DeleteMembership(ctx, m); err != nil {
				t.Fatal(err)
			}
			ok, err := st.RecordLimitObservations(ctx, m, "claude", "A", g1, lhNow,
				[]LimitObservation{lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z")})
			if err != nil || ok {
				t.Fatalf("record after delete = %v, %v, want false, nil", ok, err)
			}
		})
	})
}

// Two orders already exist on Postgres: the memo transactions that switch on the tenant, and the
// MCP OAuth grant / PAT issue, both end up holding the tenant row and the membership row. The
// limit write and the tenant delete must be in step with both (tenant first, then membership).
func TestLimitWriteVersusMemoAndMCPLockOrders(t *testing.T) {
	g1 := "2026-10-01T09:00:00.000000000Z"
	// holders park inside a transaction that already holds its first lock, then take the second.
	holders := map[string]func(st *SQL, m, tenantID string) (entered, proceed chan struct{}, done chan error){
		"memo transaction with the tenant switch": func(st *SQL, m, _ string) (chan struct{}, chan struct{}, chan error) {
			entered, proceed, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			go func() {
				done <- st.MemoTxSwitch(context.Background(), m, func(tx MemoTxOps) error {
					close(entered)
					<-proceed
					_, err := tx.LockTenantSwitch()
					return err
				})
			}()
			return entered, proceed, done
		},
		"MCP grant order (tenant, then membership)": func(st *SQL, m, tenantID string) (chan struct{}, chan struct{}, chan error) {
			entered, proceed, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			go func() {
				ctx := context.Background()
				tx, err := st.db.BeginTx(ctx, nil)
				if err != nil {
					done <- err
					return
				}
				defer tx.Rollback()
				if _, err := tx.ExecContext(ctx, `UPDATE tenant SET status=status WHERE id=?`, tenantID); err != nil {
					done <- err
					return
				}
				close(entered)
				<-proceed
				if _, err := tx.ExecContext(ctx, `UPDATE membership SET status=status WHERE id=?`, m); err != nil {
					done <- err
					return
				}
				done <- tx.Commit()
			}()
			return entered, proceed, done
		},
	}
	// A share insert locks its membership, then its foreign key checks the tenant (a key share).
	holders["share insert order (membership, then tenant key share)"] = func(st *SQL, m, tenantID string) (chan struct{}, chan struct{}, chan error) {
		entered, proceed, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			ctx := context.Background()
			tx, err := st.db.BeginTx(ctx, nil)
			if err != nil {
				done <- err
				return
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `UPDATE membership SET status=status WHERE id=?`, m); err != nil {
				done <- err
				return
			}
			close(entered)
			<-proceed
			var one int
			if err := tx.QueryRowContext(ctx, `SELECT 1 FROM tenant WHERE id=? FOR KEY SHARE`, tenantID).Scan(&one); err != nil {
				done <- err
				return
			}
			done <- tx.Commit()
		}()
		return entered, proceed, done
	}
	for name, hold := range holders {
		t.Run(name+"/limit write", func(t *testing.T) {
			lhPostgres(t, func(t *testing.T, st *SQL) {
				tn, ms := limitMembers(t, st, "alice")
				m := ms[0].ID
				entered, proceed, holder := hold(st, m, tn.ID)
				<-entered
				rec := make(chan error, 1)
				go func() {
					_, err := st.RecordLimitObservations(context.Background(), m, "claude", "A", g1, lhNow,
						[]LimitObservation{lhObs("5h", 10, lhReset, 300, "2026-10-01T10:00:00Z")})
					rec <- err
				}()
				select {
				case err := <-rec:
					t.Fatalf("the writer did not wait for the holder: %v", err)
				case <-time.After(400 * time.Millisecond):
				}
				close(proceed)
				if err := <-holder; err != nil {
					t.Fatalf("holder: %v", err)
				}
				if err := <-rec; err != nil {
					t.Fatalf("record: %v", err)
				}
				if n := countRows(t, st, "limit_history_run"); n != 1 {
					t.Fatalf("%d runs, want 1", n)
				}
			})
		})
		t.Run(name+"/tenant delete", func(t *testing.T) {
			lhPostgres(t, func(t *testing.T, st *SQL) {
				ctx := context.Background()
				tn, ms := limitMembers(t, st, "alice")
				m := ms[0].ID
				if err := st.SetMembershipStatus(ctx, m, "inactive"); err != nil {
					t.Fatal(err)
				}
				entered, proceed, holder := hold(st, m, tn.ID)
				<-entered
				del := make(chan error, 1)
				go func() { del <- st.DeleteTenant(ctx, tn.ID) }()
				select {
				case err := <-del:
					t.Fatalf("the tenant delete did not wait for the holder: %v", err)
				case <-time.After(400 * time.Millisecond):
				}
				close(proceed)
				if err := <-holder; err != nil {
					t.Fatalf("holder: %v", err)
				}
				if err := <-del; err != nil {
					t.Fatalf("delete tenant: %v", err)
				}
			})
		})
	}
}

// The bounds mean the same instant whatever offset or fraction they are written in.
func TestLimitHistoryReadBoundsAreNormalised(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "alice")
		m := ms[0].ID
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO limit_history_run(membership_id, kind, unit, epoch, epoch_since, window_id,
			used_pct, first_observed_at, last_observed_at) VALUES(?,?,?,?,?,?,?,?,?)`,
			m, "claude", "5h", "A", "g", "w", 1, "2026-10-01T10:00:00Z", "2026-10-01T10:40:00Z"); err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			name, from, to string
			want           int
		}{
			{"Z", "2026-10-01T10:30:00Z", "2026-10-01T11:00:00Z", 1},
			{"same instants at +01:00", "2026-10-01T11:30:00+01:00", "2026-10-01T12:00:00+01:00", 1},
			{"to at the first second, written with a zero fraction", "2026-10-01T09:00:00Z", "2026-10-01T10:00:00.000Z", 1},
			{"to a fraction after the first second floors to it", "2026-10-01T09:00:00Z", "2026-10-01T10:00:00.900Z", 1},
			{"to a fraction before the first second", "2026-10-01T09:00:00Z", "2026-10-01T09:59:59.900Z", 0},
			{"from a fraction after the last second rounds up past it", "2026-10-01T10:40:00.500Z", "2026-10-01T11:00:00Z", 0},
			{"from exactly the last second", "2026-10-01T10:40:00.000Z", "2026-10-01T11:00:00Z", 1},
			{"from at +01:00 after the last second", "2026-10-01T11:40:01+01:00", "2026-10-01T12:30:00+01:00", 0},
			{"a positive interval inside one second, inside the run", "2026-10-01T10:30:00.100Z", "2026-10-01T10:30:00.900Z", 1},
			{"a single instant inside the run", "2026-10-01T10:30:00.500Z", "2026-10-01T10:30:00.500Z", 1},
			{"a sub-second interval after the run's last second", "2026-10-01T10:40:00.100Z", "2026-10-01T10:40:00.900Z", 0},
			{"a sub-second interval before the run's first second", "2026-10-01T09:59:59.100Z", "2026-10-01T09:59:59.900Z", 0},
		}
		for _, c := range cases {
			h, err := st.ListLimitHistory(ctx, LimitHistoryQuery{MembershipID: m, Kind: "claude", From: c.from, To: c.to})
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if len(h.Runs) != c.want {
				t.Errorf("%s: %d runs, want %d", c.name, len(h.Runs), c.want)
			}
		}
	})
}

func TestLimitSeriesLabelStore(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		tn, ms := limitMembers(t, st, "a", "b")
		a, b := ms[0].ID, ms[1].ID
		key := LimitSeriesKey("claude", "0123456789abcdef")
		if ok, err := st.PutLimitSeriesLabel(ctx, a, "claude", key, "work", "2026-12-02T00:00:00Z", 0); !ok || err != nil {
			t.Fatalf("put = %v, %v", ok, err)
		}
		if ok, err := st.PutLimitSeriesLabel(ctx, a, "claude", key, "renamed", "2026-12-02T00:01:00Z", 0); !ok || err != nil {
			t.Fatalf("rename = %v, %v", ok, err)
		}
		if _, err := st.PutLimitSeriesLabel(ctx, b, "claude", key, "bobs", "2026-12-02T00:02:00Z", 0); err != nil {
			t.Fatal(err)
		}
		if m, _ := st.ListLimitSeriesLabels(ctx, a, "claude"); len(m) != 1 || m[key] != "renamed" {
			t.Fatalf("a's labels = %v", m)
		}
		if m, _ := st.ListLimitSeriesLabels(ctx, a, "codex"); len(m) != 0 {
			t.Fatalf("another kind: %v", m)
		}
		// With the board off nothing is written or removed.
		if err := st.SetLimitBoardEnabled(ctx, tn.ID, false, "2026-12-02T00:03:00Z"); err != nil {
			t.Fatal(err)
		}
		if ok, _ := st.PutLimitSeriesLabel(ctx, a, "claude", key, "off", "2026-12-02T00:04:00Z", 0); ok {
			t.Fatal("a label was written with the board off")
		}
		if ok, _ := st.DeleteLimitSeriesLabel(ctx, a, "claude", key); ok {
			t.Fatal("a label was removed with the board off")
		}
		if m, _ := st.ListLimitSeriesLabels(ctx, a, "claude"); m[key] != "renamed" {
			t.Fatalf("labels changed with the board off: %v", m)
		}
		if err := st.SetLimitBoardEnabled(ctx, tn.ID, true, "2026-12-02T00:05:00Z"); err != nil {
			t.Fatal(err)
		}
		if ok, err := st.DeleteLimitSeriesLabel(ctx, a, "claude", key); !ok || err != nil {
			t.Fatalf("delete = %v, %v", ok, err)
		}
		// A membership that is gone writes nothing and leaves no row.
		if err := st.DeleteMembership(ctx, b); err != nil {
			t.Fatal(err)
		}
		if ok, _ := st.PutLimitSeriesLabel(ctx, b, "claude", key, "x", "2026-12-02T00:06:00Z", 0); ok {
			t.Fatal("a label was written for a deleted membership")
		}
		if c := countRows(t, st, "limit_series_label"); c != 0 {
			t.Fatalf("%d label rows left, want 0", c)
		}
	})
}

func TestLimitPeriodFollowsTheSwitch(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		tn, _ := limitMembers(t, st, "a")
		p0, err := st.LimitPeriod(ctx, tn.ID)
		if err != nil {
			t.Fatal(err)
		}
		_ = st.SetLimitBoardEnabled(ctx, tn.ID, false, "2026-12-02T00:00:00Z")
		_ = st.SetLimitBoardEnabled(ctx, tn.ID, true, "2026-12-02T00:01:00Z")
		if p1, _ := st.LimitPeriod(ctx, tn.ID); p1 <= p0 {
			t.Fatalf("period %d then %d, want it to grow after off and on", p0, p1)
		}
	})
}

// A removal keeps the membership row and flips its status: a nickname or an observation that
// arrives after it must be refused, not just one for a deleted row.
func TestLimitWritesRefuseARemovedMembership(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "a")
		a := ms[0].ID
		key := LimitSeriesKey("claude", "0123456789abcdef")
		if err := st.SetMembershipStatus(ctx, a, "inactive"); err != nil {
			t.Fatal(err)
		}
		if ok, err := st.PutLimitSeriesLabel(ctx, a, "claude", key, "x", "2026-12-02T00:00:00Z", 64); ok || err != nil {
			t.Fatalf("put on a removed membership = %v, %v", ok, err)
		}
		if ok, err := st.DeleteLimitSeriesLabel(ctx, a, "claude", key); ok || err != nil {
			t.Fatalf("delete on a removed membership = %v, %v", ok, err)
		}
		obs := []LimitObservation{{Unit: "5h", UsedPct: 10, ResetsAt: "2026-12-02T05:00:00Z", WindowMins: 300, ObservedAt: "2026-12-02T00:00:00Z"}}
		if ok, err := st.RecordLimitObservations(ctx, a, "claude", "0123456789abcdef", "2026-12-02T00:00:00Z", "2026-12-02T00:00:00Z", obs); ok || err != nil {
			t.Fatalf("observation for a removed membership = %v, %v", ok, err)
		}
		if c := countRows(t, st, "limit_series_label"); c != 0 {
			t.Fatalf("%d label rows, want 0", c)
		}
	})
}

// The per-kind cap is checked and the row written under one exclusive section: two new keys that
// race at cap-1 cannot both get in, a rename at the cap still works.
func TestLimitSeriesLabelCapIsAtomic(t *testing.T) {
	limitBoardStores(t, func(t *testing.T, st *SQL) {
		ctx := context.Background()
		_, ms := limitMembers(t, st, "a")
		a := ms[0].ID
		const capN = 4
		keyN := func(i int) string { return LimitSeriesKey("claude", fmt.Sprintf("%016x", i)) }
		for i := 0; i < capN-1; i++ {
			if ok, err := st.PutLimitSeriesLabel(ctx, a, "claude", keyN(i), "n", "2026-12-02T00:00:00Z", capN); !ok || err != nil {
				t.Fatalf("put %d = %v, %v", i, ok, err)
			}
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for j := 0; j < 2; j++ {
			wg.Add(1)
			go func(j int) {
				defer wg.Done()
				_, errs[j] = st.PutLimitSeriesLabel(ctx, a, "claude", keyN(100+j), "race", "2026-12-02T00:01:00Z", capN)
			}(j)
		}
		wg.Wait()
		full := 0
		for _, e := range errs {
			if errors.Is(e, ErrLimitLabelsFull) {
				full++
			} else if e != nil {
				t.Fatal(e)
			}
		}
		if m, _ := st.ListLimitSeriesLabels(ctx, a, "claude"); len(m) != capN || full != 1 {
			t.Fatalf("%d labels, %d refused; want %d and 1", len(m), full, capN)
		}
		if ok, err := st.PutLimitSeriesLabel(ctx, a, "claude", keyN(0), "renamed", "2026-12-02T00:02:00Z", capN); !ok || err != nil {
			t.Fatalf("a rename at the cap = %v, %v", ok, err)
		}
	})
}
