package limitwire

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitobs"
)

var t0 = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

// Each window is admitted to the epoch on its own observation time (ADR 0148 decision 1): after a
// re-login, the window captured before it is dropped and its sibling captured after it stays. One
// observation time for both would have kept or dropped them together.
func TestKindOfAdmitsEachWindowOnItsOwnTime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, ok := KindOf("claude", limitobs.Reading{Identity: "a"}, t0); !ok {
		t.Fatal("a not recorded")
	}
	login := t0.Add(10 * time.Minute)
	r := limitobs.Reading{Identity: "b", Windows: []limitobs.Window{
		{Unit: "5h", UsedPct: 90, ResetsAt: t0.Add(3 * time.Hour), WindowMins: 300, ObservedAt: t0.Add(5 * time.Minute)},   // a's, before the login
		{Unit: "7d", UsedPct: 12, ResetsAt: t0.Add(72 * time.Hour), WindowMins: 10080, ObservedAt: login.Add(time.Minute)}, // b's
	}}
	k, ok := KindOf("claude", r, login)
	if !ok {
		t.Fatal("kind not reported")
	}
	if len(k.Units) != 1 || k.Units[0].Unit != "7d" || k.Units[0].UsedPct != 12 {
		t.Fatalf("units = %+v, want only the 7d window observed after the login", k.Units)
	}
}

// An account that is known but has nothing admitted still reports its epoch, with an empty
// array (never null): that is how a re-login or a sign-out clears the previous account's values.
func TestKindOfEpochOnlyHasAnEmptyUnitsArray(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := Of("muse", limitobs.Reading{Identity: ""}, t0) // signed out is an account state of its own
	if s == nil {
		t.Fatal("signed-out kind not reported")
	}
	b, _ := json.Marshal(s)
	var got struct {
		V     int `json:"v"`
		Kinds map[string]struct {
			Epoch, EpochSince string
			Units             []json.RawMessage
		} `json:"kinds"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	k := got.Kinds["muse"]
	if got.V != 1 || k.Epoch == "" || k.EpochSince == "" || k.Units == nil || len(k.Units) != 0 {
		t.Fatalf("wire = %s", b)
	}
}

// A kind whose account cannot be named at all is left out, and its ledger is not touched.
func TestOfLeavesOutAKindWithNoIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if s := Of("copilot", limitobs.Reading{NoIdentity: true}, t0); s != nil {
		t.Fatalf("got %+v, want nil", s)
	}
}

// resetApprox rides the unit only with a reset to be approximate about.
func TestKindOfCarriesResetApprox(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	KindOf("agy", limitobs.Reading{Identity: "a@example.com"}, t0)
	obs := t0.Add(time.Minute)
	k, _ := KindOf("agy", limitobs.Reading{Identity: "a@example.com", Windows: []limitobs.Window{
		{Unit: "gemini:7d", UsedPct: 1, ResetsAt: t0.Add(24 * time.Hour), ResetApprox: true, WindowMins: 10080, ObservedAt: obs},
		{Unit: "argon:7d", UsedPct: 2, ResetApprox: true, WindowMins: 10080, ObservedAt: obs},
	}}, obs)
	b, _ := json.Marshal(k.Units)
	want := `[{"unit":"argon:7d","usedPct":2,"windowMins":10080,"observedAt":"2026-10-01T12:01:00Z"},` +
		`{"unit":"gemini:7d","usedPct":1,"resetsAt":"2026-10-02T12:00:00Z","windowMins":10080,"observedAt":"2026-10-01T12:01:00Z","resetApprox":true}]`
	if string(b) != want {
		t.Fatalf("units = %s\nwant    %s", b, want)
	}
}

// A (read) -> B (issued) -> A (resumed): the order the review fixed. A's identity read and its
// login record are one step under the kind's lock, so B cannot be issued in between, and the
// ledger ends on B with B's login the later one. The CP therefore never sees A as newer.
func TestCaptureReadsAndRecordsTheAccountAsOneStep(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	aReading, release := make(chan struct{}), make(chan struct{})
	var ca, cb Captured
	aDone, bDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(aDone)
		ca, _ = Capture("claude", func() limitobs.Reading {
			close(aReading)
			<-release // the reaper stalls after reading account a
			return limitobs.Reading{Identity: "a"}
		}, func() time.Time { return t0 })
	}()
	<-aReading
	go func() {
		defer close(bDone)
		cb, _ = Capture("claude", func() limitobs.Reading { return limitobs.Reading{Identity: "b"} }, func() time.Time { return t0 })
	}()
	select {
	case <-bDone:
		t.Fatal("account b was issued while a's read-and-record was in flight")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	<-aDone
	<-bDone
	if ca.Kind.Epoch == cb.Kind.Epoch || cb.Kind.EpochSince <= ca.Kind.EpochSince {
		t.Fatalf("a=%+v b=%+v: b must carry the later login", ca.Kind, cb.Kind)
	}
}

// The admission bound is the time the new account is recognised, read inside the critical
// section: a snapshot started at T0, a statusline update of account A at T1, B signing in at T2
// and B being recognised at T3. A's T1 window must not become B's, and a clock read before the
// recognition (T0) would have admitted it.
func TestCaptureStampsTheLoginWhenItIsRecognisedNotWhenTheCallStarted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	T0 := t0
	T1 := t0.Add(1 * time.Minute)
	T3 := t0.Add(3 * time.Minute)
	Capture("claude", func() limitobs.Reading { return limitobs.Reading{Identity: "a"} }, func() time.Time { return T0.Add(-time.Hour) })
	aWindow := limitobs.Window{Unit: "5h", UsedPct: 90, ResetsAt: T0.Add(3 * time.Hour), WindowMins: 300, ObservedAt: T1}
	c, ok := Capture("claude", func() limitobs.Reading {
		return limitobs.Reading{Identity: "b", Windows: []limitobs.Window{aWindow}}
	}, func() time.Time { return T3 })
	if !ok || len(c.Kind.Units) != 0 {
		t.Fatalf("units = %+v, want account a's window dropped (observed %v, b recognised %v)", c.Kind.Units, T1, T3)
	}
	// The same reading taken with a clock from before the recognition would have kept it: the
	// bound is what the test pins.
	if c.Stamp.Since != T3 {
		t.Fatalf("Since = %v, want the recognition time %v", c.Stamp.Since, T3)
	}
}
