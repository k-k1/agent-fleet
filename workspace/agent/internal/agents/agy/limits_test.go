package agy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitobs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitwire"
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
	publish("a@example.com", tokenGen(), at, &usageResult{Origin: originPrint, Groups: groupsAt(r5, r7)})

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
	publish("a@example.com", tokenGen(), at.Add(time.Second), &usageResult{Origin: originTUI, Groups: []UsageGroup{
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
	publish("a@example.com", tokenGen(), at, &usageResult{Origin: originPrint, Groups: []UsageGroup{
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
	publish("a@example.com", tokenGen(), at, res)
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
	publish("a@example.com", tokenGen(), at, &usageResult{Origin: originPrint, Groups: groupsAt(at.Add(time.Hour).UTC().Format(time.RFC3339), at.Add(48*time.Hour).UTC().Format(time.RFC3339))})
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
	publish("a@example.com", tokenGen(), time.Now().Add(-time.Minute), &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 40, ResetsAt: reset}}})
	scrape = func() (*usageResult, error) { return nil, errors.New("tui did not answer") }
	agyUsageJSON(t)
	if _, ok := windowByUnit(LimitReading(), "gemini:7d"); !ok {
		t.Fatal("a failed scrape dropped the published copy")
	}
}

// bump gives the token file a generation of its own: two writes inside one clock tick would
// otherwise share a modification time.
func bump(t *testing.T, n int) {
	t.Helper()
	ts := time.Now().Add(time.Duration(n) * time.Minute)
	if err := os.Chtimes(tokenPath(), ts, ts); err != nil {
		t.Fatal(err)
	}
}

// B's scrape runs while the token goes A -> B -> A: both ends of the scrape name A, but the
// file is not the one the scrape began with. Nothing of it may be published as A's.
func TestScrapeAcrossASwitchAndBackIsDiscarded(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	bump(t, 1)
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	scrape = func() (*usageResult, error) {
		writeToken(t, "b@example.com")
		bump(t, 2)
		res := &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 5, ResetsAt: reset}}} // b's numbers
		writeToken(t, "a@example.com")
		bump(t, 3)
		return res, nil
	}
	out := agyUsageJSON(t)
	if out["ok"] != false || out["error"] == nil {
		t.Fatalf("usage = %+v, want the scrape refused", out)
	}
	if publishedUsage.Load() != nil || loadStored("a@example.com") != nil {
		t.Fatal("a scrape that straddled a switch and back was published as the account's")
	}
}

// The panel names the account it ran under. A TUI reading of another account than the one signed
// in is refused even when the token file never changed.
func TestTUIReadingNamingAnotherAccountIsRefused(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	scrape = func() (*usageResult, error) {
		return &usageResult{Origin: originTUI, Account: "b@example.com",
			Groups: []UsageGroup{{Label: "GEMINI MODELS", RemainingPct: 5, ResetsAt: reset}}}, nil
	}
	if out := agyUsageJSON(t); out["ok"] != false {
		t.Fatalf("usage = %+v, want refused", out)
	}
	if publishedUsage.Load() != nil {
		t.Fatal("a reading naming another account was published")
	}
}

// A valid cache of A and a forced refresh during which the member signs in to B: the answer holds
// B's envelope and nothing of A (neither A's cache nor A's disk entry).
func TestSwitchDuringARefreshServesNothingOfThePreviousAccount(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	bump(t, 1)
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	first := true
	scrape = func() (*usageResult, error) {
		if first {
			first = false
			return &usageResult{Origin: originPrint, Plan: "A-plan", Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 40, ResetsAt: reset}}}, nil
		}
		writeToken(t, "b@example.com")
		bump(t, 2)
		return nil, errors.New("tui did not answer")
	}
	agyUsageJSON(t) // A's valid cache, also stored on disk
	rec := httptest.NewRecorder()
	HandleUsage(rec, httptest.NewRequest(http.MethodGet, "/connections/agy/usage?refresh=1", nil))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["ok"] != false || out["groups"] != nil || out["plan"] != nil {
		t.Fatalf("answer = %+v, want nothing of account a", out)
	}
	k, _ := out["limits"].(map[string]any)["kinds"].(map[string]any)["agy"].(map[string]any)
	if k == nil || len(k["units"].([]any)) != 0 {
		t.Fatalf("limits = %+v, want b's epoch with no units", out["limits"])
	}
}

// The chip's response always carries the keys it had, with `limits` added.
func TestChipResponseKeepsItsKeys(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	scrape = func() (*usageResult, error) {
		return &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 40, ResetsAt: reset}}}, nil
	}
	out := agyUsageJSON(t)
	for _, k := range []string{"ok", "authed", "account", "plan", "groups", "ageSec", "learned", "limits"} {
		if _, ok := out[k]; !ok {
			t.Errorf("key %q is gone: %+v", k, out)
		}
	}
}

// A late fallback read for the account that was signed in a moment ago must not sign it in
// again: the reaper has already recognised b, and a's re-registration would make the CP take a
// over b on the chip's next report.
func TestLateStoredReadOfThePreviousAccountIssuesNoLogin(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	bump(t, 1)
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	if _, ok := limitwire.Capture("agy", LimitReading, time.Now); !ok {
		t.Fatal("a not recognised")
	}
	publish("a@example.com", tokenGen(), time.Now().Add(-time.Minute), &usageResult{Origin: originPrint,
		Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 40, ResetsAt: reset}}})
	writeToken(t, "b@example.com")
	bump(t, 2)
	cb, ok := limitwire.Capture("agy", LimitReading, time.Now) // the reaper recognises b
	if !ok {
		t.Fatal("b not recognised")
	}
	// The failure path of a request that confirmed a before the switch now reads a's stored copy.
	if p := loadStored("a@example.com"); p != nil {
		t.Fatalf("a's copy was served after b was recognised: %+v", p)
	}
	// And a late publish for a (its scrape finished after the switch) is dropped by the re-check.
	publish("a@example.com", tokenGen(), time.Now(), &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 1, ResetsAt: reset}}})
	cb2, ok := limitwire.Capture("agy", LimitReading, time.Now) // the chip reports the same b
	if !ok || cb2.Stamp.Epoch != cb.Stamp.Epoch || !cb2.Stamp.Seen.Equal(cb.Stamp.Seen) {
		t.Fatalf("b was issued a second login: %+v then %+v", cb.Stamp, cb2.Stamp)
	}
	if len(cb2.Kind.Units) != 0 {
		t.Fatalf("a's windows were reported under b: %+v", cb2.Kind.Units)
	}
}

// A sign-in that lands after the post-scrape check and before the commit (A -> B, or A -> B -> A)
// is caught by publish itself: the answer carries nothing of the scrape, nothing is cached or
// published, and the envelope is the current account's.
func TestSwitchBetweenTheCheckAndThePublishIsRefused(t *testing.T) {
	for name, switchTo := range map[string]func(t *testing.T){
		"to b": func(t *testing.T) { writeToken(t, "b@example.com"); bump(t, 2) },
		"to b and back": func(t *testing.T) {
			writeToken(t, "b@example.com")
			bump(t, 2)
			writeToken(t, "a@example.com")
			bump(t, 3)
		},
	} {
		t.Run(name, func(t *testing.T) {
			resetAgyState(t)
			writeToken(t, "a@example.com")
			bump(t, 1)
			reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
			scrape = func() (*usageResult, error) {
				return &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 40, ResetsAt: reset}}}, nil
			}
			beforePublish = func() { switchTo(t) }
			t.Cleanup(func() { beforePublish = nil })
			out := agyUsageJSON(t)
			if out["ok"] != false || out["groups"] != nil {
				t.Fatalf("usage = %+v, want the scrape refused with nothing of it", out)
			}
			if publishedUsage.Load() != nil || loadStored("a@example.com") != nil || usageCached != nil {
				t.Fatal("a scrape a sign-in overtook was committed")
			}
		})
	}
}

// A failed forced refresh serves the cached reading, but not when the account switches between the
// failed scrape and the answer: the cache of a previous account never sits beside the new
// account's envelope.
func TestFailedRefreshDoesNotServeTheCacheOfAnAccountThatSwitchedAway(t *testing.T) {
	resetAgyState(t)
	writeToken(t, "a@example.com")
	bump(t, 1)
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	scrape = func() (*usageResult, error) {
		return &usageResult{Origin: originPrint, Groups: []UsageGroup{{Label: "Gemini Models", RemainingPct: 40, ResetsAt: reset}}}, nil
	}
	if out := agyUsageJSON(t); out["ok"] != true {
		t.Fatalf("priming scrape: %+v", out)
	}
	scrape = func() (*usageResult, error) { return nil, errString("scrape failed") }
	beforePublish = func() { writeToken(t, "b@example.com"); bump(t, 2) }
	t.Cleanup(func() { beforePublish = nil })
	rec := httptest.NewRecorder()
	HandleUsage(rec, httptest.NewRequest(http.MethodGet, "/connections/agy/usage?refresh=1", nil))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["groups"] != nil || out["account"] != nil || out["ok"] != false {
		t.Fatalf("a's cache was served beside b's envelope: %+v", out)
	}
	if out["limits"] == nil {
		t.Fatal("the answer lost its envelope")
	}
}
