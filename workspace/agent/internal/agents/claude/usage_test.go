package claude

import (
	"encoding/json"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitwire"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestStatusLineCapture(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())

	payload := []byte(`{"model":{"id":"x"},"rate_limits":{` +
		`"five_hour":{"used_percentage":23.5,"resets_at":9999999999},` +
		`"seven_day":{"used_percentage":41.2,"resets_at":9999999998}}}`)
	if !captureFromStatusLine(payload) {
		t.Fatal("expected capture to store rate_limits")
	}
	c, at := readCapturedUsage()
	if c == nil || c.FiveHour == nil || c.FiveHour.UsedPercent != 23.5 || c.FiveHour.ResetsAt != 9999999999 {
		t.Fatalf("five_hour not captured: %+v", c)
	}
	if c.SevenDay == nil || c.SevenDay.UsedPercent != 41.2 {
		t.Fatalf("seven_day not captured: %+v", c)
	}
	if at.IsZero() {
		t.Error("capturedAt not set")
	}

	// A payload without rate_limits must NOT clobber the good capture.
	if captureFromStatusLine([]byte(`{"model":{"id":"x"}}`)) {
		t.Error("payload without rate_limits should not report a capture")
	}
	if c2, _ := readCapturedUsage(); c2 == nil || c2.FiveHour == nil {
		t.Error("good capture was clobbered by an empty payload")
	}
}

func TestAdjustWindow(t *testing.T) {
	now := time.Date(2026, 7, 17, 12, 0, 0, 0, time.UTC)

	// Future reset → percent passes through unchanged.
	fw := adjustWindow(30, 5*60, now.Add(2*time.Hour).Unix(), now)
	if fw.Pct != 30 {
		t.Errorf("future: pct=%v want 30", fw.Pct)
	}
	if rt, _ := time.Parse(time.RFC3339, fw.ResetsAt); !rt.Equal(now.Add(2 * time.Hour)) {
		t.Errorf("future: resetsAt=%v want +2h", fw.ResetsAt)
	}

	// Past reset → zeroed and rolled forward to the next boundary after now.
	pw := adjustWindow(80, 5*60, now.Add(-2*time.Hour).Unix(), now)
	if pw.Pct != 0 {
		t.Errorf("past: pct=%v want 0", pw.Pct)
	}
	if rt, _ := time.Parse(time.RFC3339, pw.ResetsAt); !rt.After(now) {
		t.Errorf("past: resetsAt=%v not after now", pw.ResetsAt)
	}
}

func TestHandleUsage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	// A fresh HOME: usagestore lives under it, and an earlier test's capture kept there would
	// be served as this one's (#3127).
	t.Setenv("HOME", t.TempDir())

	get := func() map[string]any {
		rec := httptest.NewRecorder()
		HandleUsage(rec, httptest.NewRequest(http.MethodGet, "/claude/usage", nil))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("bad json: %v", err)
		}
		return out
	}

	// No capture, no token → chip hidden (ok:false, authed:false).
	if out := get(); out["ok"] != false || out["authed"] != false {
		t.Fatalf("empty: ok=%v authed=%v", out["ok"], out["authed"])
	}

	// A token present → authed:true even before any capture (degraded chip stays).
	writeCreds(t, dir, "tok-123")
	if out := get(); out["ok"] != false || out["authed"] != true {
		t.Fatalf("authed-no-capture: ok=%v authed=%v", out["ok"], out["authed"])
	}

	// After a capture with a future reset → ok:true and the window percent surfaces.
	future := time.Now().Add(3 * time.Hour).Unix()
	captureFromStatusLine([]byte(`{"rate_limits":{"five_hour":{"used_percentage":40,"resets_at":` +
		strconv.FormatInt(future, 10) + `}}}`))
	out := get()
	if out["ok"] != true {
		t.Fatalf("post-capture ok=%v", out["ok"])
	}
	fh, _ := out["fiveHour"].(map[string]any)
	if fh == nil || fh["pct"].(float64) != 40 {
		t.Fatalf("fiveHour not surfaced: %+v", out["fiveHour"])
	}
}

func TestEnsureStatusLine(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	ours := statuslineCmd()

	// No prior statusLine → inject ours (capture-only).
	EnsureStatusLine()
	if got := statusLineCommand(t, dir); got != ours {
		t.Fatalf("inject: got %q want %q", got, ours)
	}

	// Idempotent → unchanged.
	EnsureStatusLine()
	if got := statusLineCommand(t, dir); got != ours {
		t.Fatalf("idempotent: got %q", got)
	}

	// A foreign statusLine → wrapped (ours prefix + --delegate '<original>'), not clobbered.
	writeSettings(map[string]any{"statusLine": map[string]any{"type": "command", "command": "my.sh --x", "padding": float64(2)}})
	EnsureStatusLine()
	got := statusLineCommand(t, dir)
	if want := ours + " --delegate 'my.sh --x'"; got != want {
		t.Fatalf("wrap: got %q want %q", got, want)
	}
	// padding preserved through the wrap.
	if sl, _ := readSettings()["statusLine"].(map[string]any); sl["padding"] != float64(2) {
		t.Errorf("wrap dropped padding: %+v", sl)
	}
	// Wrapping is idempotent (already ours prefix → left alone).
	EnsureStatusLine()
	if got2 := statusLineCommand(t, dir); got2 != got {
		t.Errorf("re-wrap changed command: %q", got2)
	}
}

// An install from a DIFFERENT binary path (dev build, e2e binary, scratchpad copy) is
// still ours: it must be peeled and re-pointed at this exe, never wrapped — wrapping
// re-quotes the whole command each round and grows it exponentially until exec(2)
// rejects it (E2BIG) and capture dies.
func TestEnsureStatusLineRepointsForeignPathInstall(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	ours := statuslineCmd()

	for _, prior := range []string{
		"/tmp/wa statusline",                                  // legacy capture-only, other path
		"/tmp/wa statusline " + captureFlag,                   // flagged, other path
		"/tmp/wa statusline --delegate '/tmp/wa2 statusline'", // nested, both ours
	} {
		writeSettings(map[string]any{"statusLine": map[string]any{"type": "command", "command": prior}})
		EnsureStatusLine()
		if got := statusLineCommand(t, dir); got != ours {
			t.Errorf("prior %q: got %q want %q", prior, got, ours)
		}
	}

	// A user command buried under our layers survives the peel exactly once.
	nested := "/tmp/wa statusline --delegate " + shellQuote(ours+" --delegate "+shellQuote("my.sh --x"))
	writeSettings(map[string]any{"statusLine": map[string]any{"type": "command", "command": nested}})
	EnsureStatusLine()
	if want := ours + " --delegate 'my.sh --x'"; statusLineCommand(t, dir) != want {
		t.Errorf("nested foreign: got %q want %q", statusLineCommand(t, dir), want)
	}

	// The pathological chain this fixes: repeated wrapping never grows the command.
	writeSettings(map[string]any{"statusLine": map[string]any{"type": "command", "command": ours}})
	for i := range 20 {
		t.Setenv("AF_TEST_ROUND", strconv.Itoa(i)) // rounds differ only in that they re-run
		EnsureStatusLine()
	}
	if got := statusLineCommand(t, dir); got != ours {
		t.Errorf("20 rounds: len=%d got %q", len(got), got)
	}
}

// A delegate that would push the command past the exec limit is dropped: capture-only
// beats a command that can't run at all.
func TestEnsureStatusLineDropsOversizeDelegate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	huge := "my.sh " + strings.Repeat("x", maxStatusLineCmd)
	writeSettings(map[string]any{"statusLine": map[string]any{"type": "command", "command": huge}})
	EnsureStatusLine()
	if got := statusLineCommand(t, dir); got != statuslineCmd() {
		t.Errorf("oversize: got %d bytes, want capture-only", len(got))
	}
}

func TestUnwrapOurs(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"/usr/local/bin/workspace-agent statusline", ""},
		{"/usr/local/bin/workspace-agent statusline " + captureFlag, ""},
		{"my.sh --x", "my.sh --x"},                                             // foreign → untouched
		{"/x/wa statusline --delegate 'my.sh --x'", "my.sh --x"},               // one layer
		{"/x/wa statusline --delegate '/y/wa statusline'", ""},                 // ours all the way down
		{"/x/wa statusline --delegate 'a'\\''b'", "a'b"},                       // shellQuote's escape round-trips
		{"/x/wa statusline --unknown-flag", "/x/wa statusline --unknown-flag"}, // unrecognised shape → left alone
		{"/x/wa statusline --delegate 'unterminated", "/x/wa statusline --delegate 'unterminated"},
	}
	for _, c := range cases {
		if got := unwrapOurs(c.in); got != c.want {
			t.Errorf("unwrapOurs(%q) = %q want %q", c.in, got, c.want)
		}
	}
}

func statusLineCommand(t *testing.T, dir string) string {
	t.Helper()
	sl, _ := readSettings()["statusLine"].(map[string]any)
	cmd, _ := sl["command"].(string)
	return cmd
}

func writeCreds(t *testing.T, dir, token string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{"accessToken": token}})
	if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDelegateArg(t *testing.T) {
	if got := delegateArg([]string{"--delegate", "my-script.sh --flag"}); got != "my-script.sh --flag" {
		t.Errorf("delegate: got %q", got)
	}
	if got := delegateArg([]string{}); got != "" {
		t.Errorf("no args: got %q want empty", got)
	}
	if got := delegateArg([]string{"--delegate"}); got != "" {
		t.Errorf("dangling --delegate: got %q want empty", got)
	}
}

// The statusLine we install must never pin a volatile path: settings.json outlives any
// single build of the agent, and claude fails such a command silently — capture stops,
// and the rollforward below then reports a confident, wrong 0%.
func TestStatusLineCmdAvoidsVolatileExe(t *testing.T) {
	installed := filepath.Join(t.TempDir(), "workspace-agent")
	if err := os.WriteFile(installed, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_AGENT_INSTALLED_BIN", installed)
	// The test binary runs from the build cache under the temp dir — the very shape
	// this guards against — so the installed path must win.
	if want := installed + " statusline " + captureFlag; statuslineCmd() != want {
		t.Errorf("statuslineCmd()=%q want %q", statuslineCmd(), want)
	}
}

// A stale window's 0% is an assumption (nothing spent since the capture), not a reading.
// The Console needs to be told which one it has: a fabricated "0%, resets 20:50" is
// indistinguishable from a real one, which is how a dead capture went unnoticed for
// six hours.
func TestAdjustWindowFlagsStale(t *testing.T) {
	now := time.Date(2026, 8, 26, 12, 0, 0, 0, time.UTC)
	if w := adjustWindow(30, 5*60, now.Add(2*time.Hour).Unix(), now); w.Stale {
		t.Error("a window still in the future is a real reading, not stale")
	}
	w := adjustWindow(80, 5*60, now.Add(-2*time.Hour).Unix(), now)
	if !w.Stale || w.Pct != 0 {
		t.Errorf("rolled-forward window: %+v want pct 0 + stale", w)
	}
}

func TestHandleUsageMarksStaleWindow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	writeCreds(t, dir, "tok-123")

	// The incident's shape: a capture whose 5h window expired hours ago (statusLine
	// dead), while the weekly window is still live.
	past := time.Now().Add(-3 * time.Hour).Unix()
	future := time.Now().Add(12 * time.Hour).Unix()
	captureFromStatusLine([]byte(`{"rate_limits":{` +
		`"five_hour":{"used_percentage":17,"resets_at":` + strconv.FormatInt(past, 10) + `},` +
		`"seven_day":{"used_percentage":65,"resets_at":` + strconv.FormatInt(future, 10) + `}}}`))

	rec := httptest.NewRecorder()
	HandleUsage(rec, httptest.NewRequest(http.MethodGet, "/claude/usage", nil))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	fh, _ := out["fiveHour"].(map[string]any)
	if fh == nil || fh["stale"] != true || fh["pct"].(float64) != 0 {
		t.Errorf("expired window must be flagged stale: %+v", out["fiveHour"])
	}
	sd, _ := out["sevenDay"].(map[string]any)
	if sd == nil || sd["stale"] == true || sd["pct"].(float64) != 65 {
		t.Errorf("live window must pass through unflagged: %+v", out["sevenDay"])
	}
}

// The capture file is the claude chip's own persistence; when it is gone (CLAUDE_CONFIG_DIR
// moved, the file cleaned up) the copy kept in usagestore stands in (#3127).
func TestHandleUsageFallsBackToTheStoredCapture(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("HOME", t.TempDir())
	writeCreds(t, dir, "tok-123")
	// The store is keyed by the signed-in account; without one it is not used at all.
	if err := os.WriteFile(claudeJSONPath(), []byte(`{"oauthAccount":{"accountUuid":"acct-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(3 * time.Hour).Unix()
	captureFromStatusLine([]byte(`{"rate_limits":{"five_hour":{"used_percentage":40,"resets_at":` +
		strconv.FormatInt(future, 10) + `}}}`))
	if c, _ := currentCapture(); c == nil {
		t.Fatal("no capture")
	}
	if err := os.Remove(usageCapturePath()); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	HandleUsage(rec, httptest.NewRequest(http.MethodGet, "/claude/usage", nil))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if fh, _ := out["fiveHour"].(map[string]any); out["ok"] != true || fh == nil || fh["pct"].(float64) != 40 {
		t.Fatalf("usage = %+v, want the stored 40%%", out)
	}
}

// The chip response carries the per-window envelope (ADR 0148 decision 1) beside the legacy
// fields: both windows with their own times, the raw values (the expired 5h window is not rolled
// forward into a made-up 0%), and an epoch alone when there is no capture.
func TestHandleUsageCarriesTheLimitsEnvelope(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("HOME", t.TempDir())
	writeCreds(t, dir, "tok-123")
	get := func() map[string]any {
		rec := httptest.NewRecorder()
		HandleUsage(rec, httptest.NewRequest(http.MethodGet, "/claude/usage", nil))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("bad json: %v", err)
		}
		return out
	}
	kind := func(out map[string]any) map[string]any {
		k, _ := out["limits"].(map[string]any)["kinds"].(map[string]any)["claude"].(map[string]any)
		if k == nil {
			t.Fatalf("no claude kind in %+v", out["limits"])
		}
		return k
	}

	empty := kind(get())
	if empty["epoch"] == "" || len(empty["units"].([]any)) != 0 {
		t.Fatalf("no capture: %+v, want an epoch alone", empty)
	}

	past := time.Now().Add(-3 * time.Hour).Unix()
	future := time.Now().Add(12 * time.Hour).Unix()
	captureFromStatusLine([]byte(`{"rate_limits":{` +
		`"five_hour":{"used_percentage":17,"resets_at":` + strconv.FormatInt(past, 10) + `},` +
		`"seven_day":{"used_percentage":65,"resets_at":` + strconv.FormatInt(future, 10) + `}}}`))
	out := get()
	k := kind(out)
	if k["epoch"] != empty["epoch"] {
		t.Fatalf("the epoch moved without a login: %v -> %v", empty["epoch"], k["epoch"])
	}
	byUnit := map[string]map[string]any{}
	for _, x := range k["units"].([]any) {
		m := x.(map[string]any)
		byUnit[m["unit"].(string)] = m
	}
	if byUnit["5h"]["usedPct"] != float64(17) || byUnit["7d"]["usedPct"] != float64(65) || byUnit["5h"]["observedAt"] == nil {
		t.Fatalf("units = %+v, want the raw values with their own times", byUnit)
	}
	// The legacy fields are untouched: the reset notification still reads them.
	if out["limitEpoch"] == nil || out["observedAt"] == nil {
		t.Fatalf("legacy epoch stamp missing: %+v", out)
	}
}

// The identity and the label come from one parse of the account file: the series of one account
// never carries another account's e-mail.
func TestAccountInfoIsOneParse(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	write := func(uuid, email string) {
		if err := os.WriteFile(claudeJSONPath(), []byte(`{"oauthAccount":{"accountUuid":"`+uuid+`","emailAddress":"`+email+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(time.Duration(len(uuid)+len(email)) * time.Hour)
		_ = os.Chtimes(claudeJSONPath(), ts, ts)
	}
	write("uuid-a", "a-person@example.com")
	if id, em := accountInfo(); id != "uuid-a" || em != "a-person@example.com" {
		t.Fatalf("a: %q %q", id, em)
	}
	write("uuid-bb", "b-person@example.org")
	if id, em := accountInfo(); id != "uuid-bb" || em != "b-person@example.org" {
		t.Fatalf("b: %q %q", id, em)
	}
	if r := LimitReading(); r.Identity != "uuid-bb" || r.Label != "b-person@example.org" {
		t.Fatalf("reading = %+v", r)
	}
}

// The account switches while the reading is being built: A's id is read first, B signs in, B's
// capture is read. Nothing may be reported, and no login may be issued for A again after B was
// recognised, or the CP would take A over B.
func TestLimitReadingAcrossASwitchReportsNothingAndIssuesNoLogin(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("HOME", t.TempDir())
	write := func(uuid string, n int) {
		if err := os.WriteFile(claudeJSONPath(), []byte(`{"oauthAccount":{"accountUuid":"`+uuid+`","emailAddress":"`+uuid+`@example.com"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(time.Duration(n) * time.Hour)
		_ = os.Chtimes(claudeJSONPath(), ts, ts)
	}
	write("uuid-a", 1)
	if _, ok := limitwire.Capture("claude", LimitReading, time.Now); !ok {
		t.Fatal("a not recognised")
	}
	// B signs in and is recognised by a first reader.
	write("uuid-bb", 2)
	cb, ok := limitwire.Capture("claude", LimitReading, time.Now)
	if !ok {
		t.Fatal("b not recognised")
	}
	// A late reader: it names b, then the file switches to a, then it finishes (the reverse of
	// the review's order, with the same hazard: the identity it holds is not the file's).
	afterCaptureRead = func() { write("uuid-a", 3) }
	t.Cleanup(func() { afterCaptureRead = nil })
	if c, ok := limitwire.Capture("claude", LimitReading, time.Now); ok {
		t.Fatalf("a reading that straddled a switch was reported: %+v", c.Kind)
	}
	afterCaptureRead = nil
	// The ledger still says b's login is the one the reader issued; nothing re-issued it.
	write("uuid-bb", 4)
	cb2, ok := limitwire.Capture("claude", LimitReading, time.Now)
	if !ok || cb2.Stamp.Epoch != cb.Stamp.Epoch || !cb2.Stamp.Seen.Equal(cb.Stamp.Seen) {
		t.Fatalf("b = %+v then %+v", cb.Stamp, cb2.Stamp)
	}
}
