package codex

import (
	"context"
	"encoding/json"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitobs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitwire"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagestore"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func writeCodexAuth(t *testing.T, account string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".codex")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	auth := `{"auth_mode":"chatgpt","tokens":{"access_token":"t","account_id":"` + account + `"}}`
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(auth), 0o600); err != nil {
		t.Fatal(err)
	}
}

func resetAccountCache(t *testing.T) {
	t.Helper()
	c := &accountUsageCache
	clear := func() {
		c.Lock()
		c.val, c.ok, c.fetched, c.observed, c.account = usage{}, false, time.Time{}, time.Time{}, ""
		c.Unlock()
		accountPublished.Store(nil)
	}
	clear()
	t.Cleanup(clear)
}

// ADR 0111 decision 6 / issue #1962 acceptance: a failed refresh must not make an old value look
// fresh. The cache used to stamp its age from the last ATTEMPT, so a refresh that failed served
// an hour-old reading as "0 seconds old" for the next five minutes.
func TestAccountUsageFailedRefreshKeepsTheOldObservationTime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	writeCodexAuth(t, "a")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	}))
	defer srv.Close()
	old := accountUsageURL
	accountUsageURL = srv.URL
	t.Cleanup(func() { accountUsageURL = old })

	observed := time.Now().Add(-time.Hour).Truncate(time.Second)
	c := &accountUsageCache
	c.Lock()
	c.val = usage{OK: true, FiveHour: &usageWindow{Pct: 40}}
	c.ok, c.observed, c.account = true, observed, "a"
	c.fetched = time.Now().Add(-2 * accountUsageTTL) // due for a refresh
	c.Unlock()

	u, ok := accountUsage(context.Background())
	if !ok || !u.OK {
		t.Fatalf("a failed refresh dropped the cached reading: ok=%v %+v", ok, u)
	}
	if !u.ObservedAt.Equal(observed) {
		t.Errorf("observedAt = %v, want the last real observation %v", u.ObservedAt, observed)
	}
	if u.AgeSec < 3500 {
		t.Errorf("ageSec = %d: a failed refresh made an hour-old reading look fresh", u.AgeSec)
	}
}

// A re-login drops the account view's cache rather than serving the previous account's quota.
func TestAccountUsageCacheIsPerAccount(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	writeCodexAuth(t, "b")
	c := &accountUsageCache
	c.Lock()
	c.val, c.ok, c.observed, c.fetched, c.account = usage{OK: true}, true, time.Now(), time.Now(), "a"
	c.Unlock()
	accountPublished.Store(&accountPub{val: usage{OK: true}, observed: time.Now(), account: "a"})
	if _, ok := peekAccountUsage("a"); !ok {
		t.Fatal("peek lost account a's own reading")
	}
	if _, ok := peekAccountUsage("b"); ok {
		t.Fatal("peek served account a's cache under account b")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	}))
	defer srv.Close()
	old := accountUsageURL
	accountUsageURL = srv.URL
	t.Cleanup(func() { accountUsageURL = old })
	if u, ok := accountUsage(context.Background()); ok || u.OK {
		t.Fatalf("accountUsage served account a's cache under account b: %+v", u)
	}
}

// A window past its reset is rolled forward for the chip, and flagged: its 0% is a guess. The
// snapshot reads the raw values instead.
func TestAdjustWindowFlagsTheRolledWindowAndKeepsTheRawReading(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Minute).Unix()
	w := adjustWindow(97, 300, past, now)
	if !w.Stale || !w.Derived || w.Pct != 0 {
		t.Fatalf("rolled window = %+v, want stale+derived at 0%%", w)
	}
	if w.raw.UsedPercent != 97 || w.raw.ResetsAt != past || w.raw.WindowMinutes != 300 {
		t.Fatalf("raw reading lost: %+v", w.raw)
	}
	if f := adjustWindow(12, 300, now.Add(time.Hour).Unix(), now); f.Stale || f.Derived || f.Pct != 12 {
		t.Fatalf("an open window was flagged: %+v", f)
	}
}

// LimitReading reports the newest real observation per window, with its own time, and the
// recorded values even when the chip would roll them.
func TestLimitReadingReportsRawObservations(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	resetObservedRateLimits()
	t.Cleanup(resetObservedRateLimits)
	t.Cleanup(resetObservedRateLimits)
	writeCodexAuth(t, "a")
	pastReset := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	SetObservedRateLimits(&RateLimitWindow{UsedPercent: 88, WindowMinutes: 300, ResetsAt: pastReset.Unix()}, nil, "plus")

	r := LimitReading()
	if r.Identity != "a" {
		t.Errorf("identity = %q, want the auth.json account id", r.Identity)
	}
	if len(r.Windows) != 1 {
		t.Fatalf("windows = %+v, want the one pushed window", r.Windows)
	}
	w := r.Windows[0]
	if w.Unit != "5h" || w.UsedPct != 88 || !w.ResetsAt.Equal(pastReset) || w.ObservedAt.IsZero() {
		t.Fatalf("window = %+v, want the recorded 88%% with its own reset and an observation time", w)
	}
}

// Review finding (#2017): the snapshot used to take accountUsageCache's lock, which accountUsage
// holds across the HTTP fetch. A hung account endpoint then held up GET /sessions?limits=1 and,
// through it, the reaper's serial sweep. The snapshot must answer from what was published.
func TestLimitReadingDoesNotWaitOnAnAccountFetch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	resetObservedRateLimits()
	t.Cleanup(resetObservedRateLimits)
	t.Cleanup(resetObservedRateLimits)
	writeCodexAuth(t, "a")
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		http.Error(w, "late", http.StatusBadGateway)
	}))
	defer srv.Close()
	defer close(release)
	old := accountUsageURL
	accountUsageURL = srv.URL
	t.Cleanup(func() { accountUsageURL = old })
	reset := time.Now().Add(time.Hour).Unix()
	accountPublished.Store(&accountPub{account: "a", observed: time.Now().Add(-time.Minute),
		val: usage{OK: true, FiveHour: adjustWindow(30, 300, reset, time.Now())}})

	fetching := make(chan struct{})
	go func() {
		close(fetching)
		_, _ = accountUsage(context.Background()) // holds the cache lock until the server answers
	}()
	<-fetching
	time.Sleep(50 * time.Millisecond)

	done := make(chan limitsReading, 1)
	go func() { done <- limitsReading{LimitReading()} }()
	select {
	case got := <-done:
		if len(got.r.Windows) != 1 || got.r.Windows[0].UsedPct != 30 {
			t.Fatalf("reading = %+v, want the published 30%%", got.r)
		}
	case <-time.After(time.Second):
		t.Fatal("LimitReading waited on an account fetch in flight")
	}
}

type limitsReading struct{ r limitobs.Reading }

// A sparse push carries one window; the other keeps the value (and the time) it had. After a
// sign-in to B, a push of B's 5h alone must not turn A's retained 7d into an observation made
// when B's push arrived, in the reading, and so neither on the reaper's path nor on the chip's.
func TestSparsePushDoesNotRestampTheWindowItDidNotCarry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	resetObservedRateLimits()
	t.Cleanup(resetObservedRateLimits)
	writeCodexAuth(t, "a")
	reset5, reset7 := time.Now().Add(2*time.Hour).Unix(), time.Now().Add(72*time.Hour).Unix()
	SetObservedRateLimits(&RateLimitWindow{UsedPercent: 10, WindowMinutes: 300, ResetsAt: reset5},
		&RateLimitWindow{UsedPercent: 20, WindowMinutes: 10080, ResetsAt: reset7}, "plus")
	if c, ok := limitwire.Capture("codex", LimitReading, time.Now); !ok || len(c.Kind.Units) != 2 {
		t.Fatalf("account a's own two windows: %+v ok=%v", c.Kind.Units, ok)
	}
	time.Sleep(20 * time.Millisecond)
	writeCodexAuth(t, "b")
	// B is recognised first, then B's push carries the 5h window only.
	limitwire.Capture("codex", LimitReading, time.Now)
	time.Sleep(20 * time.Millisecond)
	SetObservedRateLimits(&RateLimitWindow{UsedPercent: 1, WindowMinutes: 300, ResetsAt: reset5 + 60}, nil, "")

	// The raw reading keeps each window's own time: the 7d is the one a pushed, before b existed.
	r := LimitReading()
	var w5, w7 limitobs.Window
	for _, w := range r.Windows {
		if w.Unit == "5h" {
			w5 = w
		} else if w.Unit == "7d" {
			w7 = w
		}
	}
	if w5.UsedPct != 1 || w7.Unit == "" || !w7.ObservedAt.Before(w5.ObservedAt.Add(-10*time.Millisecond)) {
		t.Fatalf("windows = %+v: the 7d must keep its own (older) observation time, not the 5h push's", r.Windows)
	}
	c, _ := limitwire.Capture("codex", LimitReading, time.Now)
	for _, u := range c.Kind.Units {
		if u.Unit == "7d" {
			t.Fatalf("a's 7d reached the envelope: %+v", c.Kind.Units)
		}
	}
}

// A quota fetch made with account A's token that completes after B was signed in is neither
// cached nor served, and nothing of it is stored under B.
func TestFetchFinishingAfterASwitchIsNotB(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	resetObservedRateLimits()
	t.Cleanup(resetObservedRateLimits)
	writeCodexAuth(t, "a")
	hold, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(hold)
		<-release // account a's response is parked until b is signed in and recognised
		_, _ = w.Write([]byte(`{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":77,"limit_window_seconds":18000,"reset_at":` +
			strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10) + `}}}`))
	}))
	defer srv.Close()
	old := accountUsageURL
	accountUsageURL = srv.URL
	t.Cleanup(func() { accountUsageURL = old })

	done := make(chan usage, 1)
	go func() { done <- readUsageWith(context.Background()) }()
	<-hold
	writeCodexAuth(t, "b")
	limitwire.Capture("codex", LimitReading, time.Now) // b recognised
	close(release)
	if u := <-done; u.OK {
		t.Fatalf("a's response was served after b signed in: %+v", u)
	}
	if _, ok := peekAccountUsage("a"); ok {
		t.Fatal("a's response was published")
	}
	if r := LimitReading(); len(r.Windows) != 0 {
		t.Fatalf("b's reading holds a's window: %+v", r.Windows)
	}
	var stored storedReading
	if _, ok := usagestore.Load("codex", "b", &stored); ok {
		t.Fatal("a's value was stored as b's fallback")
	}
}

func writeCodexEmailAuth(t *testing.T, email string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".codex")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	auth := `{"auth_mode":"chatgpt","tokens":{"access_token":"t","id_token":"` + jwt(`{"email":"`+email+`"}`) + `"}}`
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(auth), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A login with no account id is told apart by the id_token's e-mail, and the fetch cache, the
// post-fetch check and the stored fallback all use that one identity. A's response released after
// B was recognised must not reach B's envelope, and nothing may be stored under B.
func TestEmailOnlyLoginsAreToldApartAcrossAFetch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	resetObservedRateLimits()
	t.Cleanup(resetObservedRateLimits)
	writeCodexEmailAuth(t, "a@example.com")
	hold, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(hold)
		<-release
		_, _ = w.Write([]byte(`{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":77,"limit_window_seconds":18000,"reset_at":` +
			strconv.FormatInt(time.Now().Add(2*time.Hour).Unix(), 10) + `}}}`))
	}))
	defer srv.Close()
	old := accountUsageURL
	accountUsageURL = srv.URL
	t.Cleanup(func() { accountUsageURL = old })

	limitwire.Capture("codex", LimitReading, time.Now) // a recognised
	done := make(chan usage, 1)
	go func() { done <- readUsageWith(context.Background()) }()
	<-hold
	writeCodexEmailAuth(t, "b@example.com")
	cb, _ := limitwire.Capture("codex", LimitReading, time.Now)
	close(release)
	if u := <-done; u.OK {
		t.Fatalf("a's response was served after b signed in: %+v", u)
	}
	if _, ok := peekAccountUsage("a@example.com"); ok {
		t.Fatal("a's response was published")
	}
	cb2, _ := limitwire.Capture("codex", LimitReading, time.Now)
	if len(cb2.Kind.Units) != 0 || cb2.Stamp.Epoch != cb.Stamp.Epoch {
		t.Fatalf("b's envelope = %+v (stamp %+v then %+v)", cb2.Kind.Units, cb.Stamp, cb2.Stamp)
	}
	var stored storedReading
	if _, ok := usagestore.Load("codex", "b@example.com", &stored); ok {
		t.Fatal("a's value was stored under b")
	}
}

// With no id and no e-mail nothing keys a result, so nothing is fetched.
func TestNoIdentityFetchesNothing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	dir := filepath.Join(os.Getenv("HOME"), ".codex")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"t"}}`), 0o600)
	if _, ok := accountUsage(context.Background()); ok {
		t.Fatal("an unidentifiable login was fetched for")
	}
}

// The chip response's legacy fields carry both windows: after a sparse push that refreshed B's 5h
// only, the older 7d is A's. It is left out of the response, B's 5h is stamped as B's, and the
// envelope has B's 5h alone.
func TestChipResponseLeavesOutAWindowThatPredatesTheLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	resetObservedRateLimits()
	t.Cleanup(resetObservedRateLimits)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusBadGateway) }))
	defer down.Close()
	oldA := accountUsageURL
	accountUsageURL = down.URL
	// The reset-credits call goes to a fixed address: a fresh (empty) cache entry keeps the test off the network.
	resetCreditsCache.Lock()
	resetCreditsCache.fetched, resetCreditsCache.ok = time.Now(), false
	resetCreditsCache.Unlock()
	t.Cleanup(func() {
		accountUsageURL = oldA
		resetCreditsCache.Lock()
		resetCreditsCache.fetched = time.Time{}
		resetCreditsCache.Unlock()
	})

	writeCodexAuth(t, "a")
	reset5, reset7 := time.Now().Add(2*time.Hour).Unix(), time.Now().Add(72*time.Hour).Unix()
	SetObservedRateLimits(&RateLimitWindow{UsedPercent: 10, WindowMinutes: 300, ResetsAt: reset5},
		&RateLimitWindow{UsedPercent: 20, WindowMinutes: 10080, ResetsAt: reset7}, "plus")
	limitwire.Capture("codex", LimitReading, time.Now)
	time.Sleep(20 * time.Millisecond)
	writeCodexAuth(t, "b")
	limitwire.Capture("codex", LimitReading, time.Now)
	time.Sleep(20 * time.Millisecond)
	SetObservedRateLimits(&RateLimitWindow{UsedPercent: 1, WindowMinutes: 300, ResetsAt: reset5 + 60}, nil, "")

	rec := httptest.NewRecorder()
	HandleUsage(rec, httptest.NewRequest(http.MethodGet, "/codex/usage", nil))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["sevenDay"] != nil {
		t.Fatalf("a's 7d was sent under b's stamp: %v", out["sevenDay"])
	}
	if out["fiveHour"] == nil || out["limitEpoch"] == nil {
		t.Fatalf("b's own 5h is not stamped: %+v", out)
	}
	k := out["limits"].(map[string]any)["kinds"].(map[string]any)["codex"].(map[string]any)
	if u, _ := k["units"].([]any); len(u) != 1 {
		t.Fatalf("envelope units = %+v, want b's 5h alone", k["units"])
	}
}

// The same account with an old weekly window (observed 90 minutes ago, not reset) and a fresh 5h:
// the response is stamped by the newest window it keeps, so the current 5h is not aged out by the
// old weekly one.
func TestChipResponseTimeIsNotDraggedBackByAnOlderWindowOfTheSameLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	resetObservedRateLimits()
	t.Cleanup(resetObservedRateLimits)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusBadGateway) }))
	defer down.Close()
	oldA := accountUsageURL
	accountUsageURL = down.URL
	resetCreditsCache.Lock()
	resetCreditsCache.fetched, resetCreditsCache.ok = time.Now(), false
	resetCreditsCache.Unlock()
	t.Cleanup(func() {
		accountUsageURL = oldA
		resetCreditsCache.Lock()
		resetCreditsCache.fetched = time.Time{}
		resetCreditsCache.Unlock()
	})
	writeCodexAuth(t, "a")
	reset5, reset7 := time.Now().Add(2*time.Hour).Unix(), time.Now().Add(72*time.Hour).Unix()
	SetObservedRateLimits(nil, &RateLimitWindow{UsedPercent: 20, WindowMinutes: 10080, ResetsAt: reset7}, "plus")
	observedRateLimits.Lock()
	observedRateLimits.secondaryAt = time.Now().Add(-90 * time.Minute)
	observedRateLimits.Unlock()
	SetObservedRateLimits(&RateLimitWindow{UsedPercent: 97, WindowMinutes: 300, ResetsAt: reset5}, nil, "")

	rec := httptest.NewRecorder()
	HandleUsage(rec, httptest.NewRequest(http.MethodGet, "/codex/usage", nil))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339, out["observedAt"].(string))
	if err != nil || time.Since(at) > time.Minute {
		t.Fatalf("observedAt = %v (%v), want the fresh 5h's time", out["observedAt"], err)
	}
	if out["fiveHour"] == nil || out["limitEpoch"] == nil {
		t.Fatalf("the current 5h is not stamped: %+v", out)
	}
}

// peek is asked under the id the reading was started with: a file that goes A, B, A during the
// read (B in between the naming and the peek) cannot hand B's published cache to A.
func TestPeekIsAskedUnderTheFirstIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetAccountCache(t)
	resetObservedRateLimits()
	t.Cleanup(resetObservedRateLimits)
	writeCodexAuth(t, "a")
	accountPublished.Store(&accountPub{account: "b", observed: time.Now(), val: usage{OK: true,
		FiveHour: &usageWindow{raw: recordedWindow{UsedPercent: 9, WindowMinutes: 300, ResetsAt: time.Now().Add(time.Hour).Unix()}}}})
	limitReadHook = func(stage string) {
		switch stage {
		case "identity":
			writeCodexAuth(t, "b")
		case "peeked":
			writeCodexAuth(t, "a")
		}
	}
	t.Cleanup(func() { limitReadHook = nil })
	if r := LimitReading(); len(r.Windows) != 0 {
		t.Fatalf("b's published cache reached a's reading: %+v", r.Windows)
	}
}
