package store

import (
	"context"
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
		old := "2026-06-01T10:00:00Z" // 122 days before lhNow
		lhRecord(t, st, m, "A", g1, lhObs("5h", 10, "2026-06-01T15:00:00Z", 300, old))
		if n := len(lhRuns2(t, st, m, "2026-05-01T00:00:00Z", "2026-07-01T00:00:00Z")); n != 0 {
			t.Fatalf("an observation older than 90 days was taken: %d runs", n)
		}
		// A run pruned by retention does not come back when its capture is re-sent.
		recent := "2026-09-01T10:00:00Z"
		lhRecord(t, st, m, "A", g1, lhObs("5h", 10, "2026-09-01T15:00:00Z", 300, recent))
		n, err := st.PruneLimitHistory(ctx, "2026-09-15T00:00:00Z", 10)
		if err != nil || n != 1 {
			t.Fatalf("prune = %d, %v", n, err)
		}
		lhRecord(t, st, m, "A", "2026-10-01T09:00:00.000000000Z", lhObs("5h", 10, "2026-09-01T15:00:00Z", 300, "2026-07-01T10:00:00Z"))
		if n := len(lhRuns2(t, st, m, "2026-06-30T00:00:00Z", "2026-09-28T00:00:00Z")); n != 0 {
			t.Fatalf("a re-sent capture older than 90 days came back after pruning: %d", n)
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
		lhRecord(t, st, m, "A", g3, u(12, "2026-10-01T11:30:00Z"))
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
		// A's two generations are two runs even though the value and window are one: a run never
		// crosses a generation. B keeps its own line.
		if len(a) != 2 || a[0].EpochSince != g1 || a[1].EpochSince != g3 || len(b) != 1 {
			t.Fatalf("A runs = %+v, B runs = %+v", a, b)
		}
		for _, r := range a {
			if r.UsedPct == 99 {
				t.Fatal("the late write reached the history")
			}
		}
		// The history survived the generation changes, the current value did not.
		if rows, _ := st.ListLimitObservations(context.Background(), []string{m}); len(rows) != 1 || rows[0].Epoch != "A" || rows[0].UsedPct != 12 {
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
		// Observation times against resumed_at + 5 min = 12:05:00.5 (boundary is resumed_at).
		rec(u(30, "2026-10-01T12:00:10Z")) // between resumed_at and the commit, a clock in step
		rec(u(31, "2026-10-01T12:05:00Z")) // a second short of the margin
		rec(u(32, "2026-10-01T12:05:01Z")) // a clock four minutes fast, about a minute after the switch
		rec(u(33, "2026-10-01T12:20:00Z"))
		var pcts []float64
		var periods []int
		for _, r := range lhRuns(t, st, m, "claude") {
			pcts = append(pcts, r.UsedPct)
			periods = append(periods, r.Period)
		}
		// 10 from the first period, then 32 and 33 from the second: the runs never cross it.
		if fmt.Sprint(pcts) != "[10 32 33]" || fmt.Sprint(periods) != "[0 1 1]" {
			t.Fatalf("runs = %v periods %v, want [10 32 33] in periods [0 1 1]", pcts, periods)
		}
		// The current value follows its own rule, whatever the history takes.
		if rows, _ := st.ListLimitObservations(ctx, []string{m}); len(rows) != 1 || rows[0].UsedPct != 33 {
			t.Fatalf("current = %+v", rows)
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
