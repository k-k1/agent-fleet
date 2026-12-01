package agy

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitobs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagestore"
)

// resetAgyState gives a test a clean cache and published copy, and puts the globals back.
func resetAgyState(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	prevScrape := scrape
	usageMu.Lock()
	pc, pa, pe := usageCached, usageAt, usageEmail
	usageCached, usageAt, usageEmail = nil, time.Time{}, ""
	usageMu.Unlock()
	prevPub := publishedUsage.Swap(nil)
	t.Cleanup(func() {
		scrape = prevScrape
		usageMu.Lock()
		usageCached, usageAt, usageEmail = pc, pa, pe
		usageMu.Unlock()
		publishedUsage.Store(prevPub)
	})
}

func windowByUnit(r limitobs.Reading, unit string) (limitobs.Window, bool) {
	for _, w := range r.Windows {
		if w.Unit == unit {
			return w, true
		}
	}
	return limitobs.Window{}, false
}

func groupsAt(reset5, reset7 string) []UsageGroup {
	return []UsageGroup{
		{Label: "GEMINI MODELS", RemainingPct: 60.5, ResetsAt: reset7, FiveHour: &UsageLimit{RemainingPct: 90, ResetsAt: reset5}},
		{Label: "Claude and GPT models", RemainingPct: 100, ResetsAt: ""},
		{Label: "Gemini 4 Argon", RemainingPct: 30, ResetsAt: reset7},
		{Label: "SOMETHING NEW MODELS", RemainingPct: 10, ResetsAt: reset7},
	}
}

// Both of agy's sources name a group differently; the fixed table maps both onto the ids the CP
// accepts, an unknown group is skipped, used is 100 - remaining, a bucket with no reset (never
// opened) is not sent, and TUI readings carry the approximate-reset flag.
func TestLimitReadingGroupTableAndUnits(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	at := time.Now().Add(-time.Minute)
	r5, r7 := at.Add(2*time.Hour).UTC().Format(time.RFC3339), at.Add(72*time.Hour).UTC().Format(time.RFC3339)
	publish("a@example.com", at, &usageResult{Origin: originPrint, Groups: groupsAt(r5, r7)})

	r := LimitReading()
	if r.Identity != "a@example.com" || r.NoIdentity {
		t.Fatalf("identity = %+v", r)
	}
	if w, ok := windowByUnit(r, "gemini:7d"); !ok || w.UsedPct != 39.5 || w.WindowMins != 10080 || w.ResetApprox {
		t.Fatalf("gemini:7d = %+v ok=%v", w, ok)
	}
	if w, ok := windowByUnit(r, "gemini:5h"); !ok || w.UsedPct != 10 || w.WindowMins != 300 {
		t.Fatalf("gemini:5h = %+v ok=%v", w, ok)
	}
	if w, ok := windowByUnit(r, "argon:7d"); !ok || w.UsedPct != 70 {
		t.Fatalf("argon:7d = %+v ok=%v", w, ok)
	}
	if _, ok := windowByUnit(r, "claude_gpt:7d"); ok {
		t.Fatal("an unstarted bucket (no reset) was sent")
	}
	if len(r.Windows) != 3 {
		t.Fatalf("windows = %+v, want gemini:5h, gemini:7d, argon:7d only", r.Windows)
	}

	// The TUI's TUI-style labels map to the same ids, with approximate resets.
	publish("a@example.com", at.Add(time.Second), &usageResult{Origin: originTUI, Groups: []UsageGroup{
		{Label: "GEMINI MODELS", RemainingPct: 50, ResetsAt: r7},
		{Label: "CLAUDE AND GPT MODELS", RemainingPct: 20, ResetsAt: r7},
		{Label: "GEMINI 4 ARGON MODELS", RemainingPct: 5, ResetsAt: r7},
	}})
	r = LimitReading()
	for _, u := range []string{"gemini:7d", "claude_gpt:7d", "argon:7d"} {
		if w, ok := windowByUnit(r, u); !ok || !w.ResetApprox {
			t.Fatalf("%s = %+v ok=%v, want an approximate reset", u, w, ok)
		}
	}
}

// A real reading whose reset has since passed is still sent with its own reset: rolling it
// forward would send a value nobody observed.
func TestLimitReadingKeepsAPastResetAsRead(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	at := time.Now().Add(-3 * time.Hour)
	past := at.Add(time.Hour).UTC().Format(time.RFC3339)
	publish("a@example.com", at, &usageResult{Origin: originPrint, Groups: []UsageGroup{
		{Label: "Gemini Models", RemainingPct: 40, ResetsAt: past, FiveHour: &UsageLimit{RemainingPct: 80, ResetsAt: past}}}})
	w, ok := windowByUnit(LimitReading(), "gemini:5h")
	if !ok || w.UsedPct != 20 || w.ResetsAt.Format(time.RFC3339) != past {
		t.Fatalf("gemini:5h = %+v ok=%v, want used 20 and the reset as read (%s)", w, ok, past)
	}
}

// The published copy is a deep copy: the cache the chip serves can be modified (adjustGroups
// copies, but a later change must not reach a snapshot being built).
func TestPublishedCopyIsIndependent(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	at := time.Now().Add(-time.Minute)
	reset := at.Add(time.Hour).UTC().Format(time.RFC3339)
	res := &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 40, ResetsAt: reset,
		FiveHour: &UsageLimit{RemainingPct: 80, ResetsAt: reset}}}}
	publish("a@example.com", at, res)
	res.Groups[0].RemainingPct, res.Groups[0].FiveHour.RemainingPct = 0, 0
	if w, _ := windowByUnit(LimitReading(), "gemini:5h"); w.UsedPct != 20 {
		t.Fatalf("a change to the cache reached the published copy: %+v", w)
	}
}

// The snapshot builder must never wait on the scrape: HandleUsage holds usageMu for the whole
// scrape, which takes up to 45 s.
func TestLimitReadingDoesNotWaitOnUsageMu(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	at := time.Now().Add(-time.Minute)
	publish("a@example.com", at, &usageResult{Origin: originPrint, Groups: groupsAt(at.Add(time.Hour).UTC().Format(time.RFC3339), at.Add(48*time.Hour).UTC().Format(time.RFC3339))})
	usageMu.Lock()
	defer usageMu.Unlock()
	done := make(chan limitobs.Reading, 1)
	go func() { done <- LimitReading() }()
	select {
	case r := <-done:
		if len(r.Windows) == 0 {
			t.Fatal("no windows")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("LimitReading waited on usageMu")
	}
}

// An account switched during the scrape: the scrape is discarded whole, nothing is published or
// stored, and the cache stays empty, so the next request scrapes again under the new account.
func TestScrapeAcrossAnAccountSwitchIsDiscarded(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	scrape = func() (*usageResult, error) {
		writeToken(t, "b@example.com") // the member signs in to b while the TUI runs
		return &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 40, ResetsAt: reset}}}, nil
	}
	out := agyUsageJSON(t)
	if out["ok"] != false || out["error"] == nil {
		t.Fatalf("usage = %+v, want the scrape refused", out)
	}
	if publishedUsage.Load() != nil {
		t.Fatal("a scrape across an account switch was published")
	}
	if loadStored("a@example.com") != nil || loadStored("b@example.com") != nil {
		t.Fatal("a scrape across an account switch was stored")
	}
	usageMu.Lock()
	cached := usageCached
	usageMu.Unlock()
	if cached != nil {
		t.Fatal("a scrape across an account switch was cached")
	}
	// The reading for b is an epoch alone.
	if r := LimitReading(); r.Identity != "b@example.com" || len(r.Windows) != 0 {
		t.Fatalf("reading = %+v, want b with no windows", r)
	}
}

// A copy of the previous account is never served to the next: the chip's cache is bound to its
// account, and the history's reading is empty until the new account is scraped.
func TestAccountSwitchNeverServesThePreviousAccount(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	calls := 0
	scrape = func() (*usageResult, error) {
		calls++
		pct := 40.0
		if calls > 1 {
			pct = 90
		}
		return &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: pct, ResetsAt: reset}}}, nil
	}
	agyUsageJSON(t)
	if w, _ := windowByUnit(LimitReading(), "gemini:7d"); w.UsedPct != 60 {
		t.Fatalf("a's reading = %+v", w)
	}
	writeToken(t, "b@example.com")
	// Before b is scraped, the history's reading is an epoch alone.
	if r := LimitReading(); r.Identity != "b@example.com" || len(r.Windows) != 0 {
		t.Fatalf("reading under b before its scrape = %+v, want no windows", r)
	}
	// The chip does not serve a's cache to b: it scrapes again (calls == 2).
	agyUsageJSON(t)
	if calls != 2 {
		t.Fatalf("scrapes = %d, want a second one for the new account", calls)
	}
	if w, _ := windowByUnit(LimitReading(), "gemini:7d"); w.UsedPct != 10 {
		t.Fatalf("b's reading = %+v, want its own", w)
	}
	// Signing out: an epoch of its own, no windows.
	if err := os.Remove(tokenPath()); err != nil {
		t.Fatal(err)
	}
	if r := LimitReading(); r.NoIdentity || r.Identity != "" || len(r.Windows) != 0 {
		t.Fatalf("signed-out reading = %+v, want an empty identity and no windows", r)
	}
}

// The disk fallback after a restart is the account-bound form only: the form from before the
// history (no account in it) and another account's entry are both refused.
func TestStoredFallbackIsAccountBound(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	at := time.Now().Add(-time.Hour)
	reset := at.Add(72 * time.Hour).UTC().Format(time.RFC3339)
	old := &usageResult{Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 70, ResetsAt: reset}}}

	usagestore.Record("agy", "a@example.com", at, old) // the old form: a bare result
	if r := LimitReading(); len(r.Windows) != 0 {
		t.Fatalf("the unbound form was used: %+v", r.Windows)
	}

	old.Origin = originPrint
	usagestore.Record("agy", "a@example.com", at.Add(time.Second), storedUsage{Email: "a@example.com", Res: old})
	if w, ok := windowByUnit(LimitReading(), "gemini:7d"); !ok || w.UsedPct != 30 || !w.ObservedAt.Equal(at.Add(time.Second).Truncate(time.Second)) {
		t.Fatalf("the bound form: %+v ok=%v", w, ok)
	}

	// An entry that says it belongs to another account, stored under this one's epoch.
	publishedUsage.Store(nil)
	usagestore.Record("agy", "a@example.com", at.Add(2*time.Second), storedUsage{Email: "b@example.com", Res: old})
	if r := LimitReading(); len(r.Windows) != 0 {
		t.Fatalf("an entry bound to another account was used: %+v", r.Windows)
	}
}

// A token that names no account cannot attribute anything: the kind is left out, not reported
// as signed out.
func TestLimitReadingTokenWithoutAnAccount(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "")
	if r := LimitReading(); !r.NoIdentity {
		t.Fatalf("reading = %+v, want NoIdentity", r)
	}
}

func TestFailedScrapeAfterAPublishedOneKeepsThePublishedCopy(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	publish("a@example.com", time.Now().Add(-time.Minute), &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 40, ResetsAt: reset}}})
	scrape = func() (*usageResult, error) { return nil, errors.New("tui did not answer") }
	agyUsageJSON(t)
	if _, ok := windowByUnit(LimitReading(), "gemini:7d"); !ok {
		t.Fatal("a failed scrape dropped the published copy")
	}
}
