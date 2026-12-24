package status

import "testing"

// A polled turn end whose completion key cannot be written stays unsettled, so a later poll settles
// it with its key: settled without one, it would be notified under an id nothing else for the same
// end agrees on.
func TestPolledSettleWaitsForItsCompletionKey(t *testing.T) {
	for _, tc := range []struct {
		name   string
		settle func(sid, rev string) bool
	}{
		{"failed turn", func(sid, rev string) bool { at, _ := SettleObservedFailure(sid, rev); return at != "" }},
		{"finished turn", func(sid, rev string) bool { return SettlePolledTurnEnd(sid, rev, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			const sid = "key-write"
			rev := PersistInput(sid)
			RecordTurnEndFailure(sid, rev, "refused")
			allow := blockStaging(t, completionKeys.Dir())
			if tc.settle(sid, rev) {
				t.Fatal("settled without a completion key")
			}
			if st, _ := Read(sid); st.State != "working" || st.Rev != rev {
				t.Fatalf("the record moved on: %+v", st)
			}
			allow()
			if !tc.settle(sid, rev) {
				t.Fatal("not settled once the key could be written")
			}
			st, _ := Read(sid)
			if key, ok := ReadCompletionKey(sid); !ok || st.State != "idle" || key != st.TurnEndAt {
				t.Fatalf("key %q, record %+v", key, st)
			}
		})
	}
}

// A hook's end is told once, so a key that cannot be written does not hold it back.
func TestHookTurnEndIsWrittenWithoutItsCompletionKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "key-write-hook"
	PersistInput(sid)
	defer blockStaging(t, completionKeys.Dir())()
	PersistTurnEnd(sid, "idle")
	if st, _ := Read(sid); st.State != "idle" || !st.TurnEnd {
		t.Fatalf("the end was lost: %+v", st)
	}
}

// A usage limit's refusal is a failed turn whose identity survives the settle and ends with the
// next turn, and it leaves the ledger of a delivery's first turn without a failure: the run waits
// for the limit and goes on.
func TestTurnEndAtLimit(t *testing.T) {
	for _, limit := range []bool{true, false} {
		t.Setenv("HOME", t.TempDir())
		const sid = "limit-end"
		ArmFirstTurn(sid, true)
		MarkFirstTurnDelivering(sid, "")
		rev := PersistInput(sid)
		RecordTurnEndSeen(sid, rev, TurnEndSeen{Failure: "refused", Limit: limit, Exact: true})
		end := LatestTurnEndExact(sid)
		if end.Reason != TurnEndReasonFailed || end.Limit != limit || TurnEndAtLimit(sid, end.At) != limit {
			t.Fatalf("limit %v: end %+v, at limit %v", limit, end, TurnEndAtLimit(sid, end.At))
		}
		at, _ := SettleObservedFailure(sid, rev)
		if at != end.At || TurnEndAtLimit(sid, at) != limit {
			t.Fatalf("limit %v: settled at %q (seen %q), at limit %v", limit, at, end.At, TurnEndAtLimit(sid, at))
		}
		if got := LatestTurnEndExact(sid); got.Limit != limit || got.Reason != TurnEndReasonFailed {
			t.Fatalf("limit %v: settled end %+v", limit, got)
		}
		want := TurnEndReasonFailed
		if limit {
			want = ""
		}
		if ft, ok := ReadFirstTurn(sid); !ok || ft.Outcome != want {
			t.Fatalf("limit %v: first turn %+v (%v), want outcome %q", limit, ft, ok, want)
		}
		rev = PersistInput(sid)
		if TurnEndAtLimit(sid, at) != limit {
			t.Fatalf("limit %v: lost by the next input", limit)
		}
		RecordTurnEndSeen(sid, rev, TurnEndSeen{Exact: true})
		if TurnEndAtLimit(sid, at) || TurnEndAtLimit(sid, LatestTurnEndExact(sid).At) || TurnEndAtLimit(sid, "") {
			t.Fatal("the next turn's end still reads as the refusal")
		}
	}
}
