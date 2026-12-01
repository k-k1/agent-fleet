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
