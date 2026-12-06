// Package agy integrates Google's Antigravity CLI (`agy`) as the fourth agent
// kind (docs/log/32, ADR 0008). This file owns the quota scrape (Track C): agy has
// no structured usage query, so we drive the TUI under a PTY (the shared
// agents.Flow plumbing), send /usage, and parse the quota panel. Launch / auth /
// status live in this package's other files (Track A).
package agy

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitwire"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagewin"
)

// The /usage panel is model-group based (ADR 0008, measured): two pools ("GEMINI
// MODELS" and "CLAUDE AND GPT MODELS") that each show REMAINING percentage
// bars and a "Refreshes in 167h 27m" line ("Quota available" at 100%). Starter
// shows one "Weekly Limit" bar per group; paid tiers (AI Pro, measured, docs/log/32
// D-4) add a "Five Hour Limit" bar — 2 groups × 2 limits = the AgyCard's four
// gauges. The scrape is the Console's only source for the remaining-quota % display.

// UsageLimit is one remaining-quota bar within a group ("Five Hour Limit").
type UsageLimit struct {
	RemainingPct float64 `json:"remainingPct"` // 0–100, remaining (not used)
	ResetsAt     string  `json:"resetsAt,omitempty"`
	// Stale: the reset has passed since the scrape, so RemainingPct describes the previous
	// window and says nothing about this one. It is left as scraped (not zeroed: remaining
	// 0 would claim the quota is spent, 100 that it is untouched) and the reader shows unknown.
	Stale bool `json:"stale,omitempty"`
}

// UsageGroup is one model-group pool as shown by /usage. The flat fields carry
// the weekly limit (the only one Starter has — wire shape kept from M1);
// FiveHour is present on tiers whose panel shows the extra bar.
type UsageGroup struct {
	Label        string      `json:"label"`            // section header, e.g. "GEMINI MODELS"
	Models       string      `json:"models,omitempty"` // "Gemini Flash, Gemini Pro"
	RemainingPct float64     `json:"remainingPct"`     // weekly remaining
	ResetsAt     string      `json:"resetsAt,omitempty"`
	Stale        bool        `json:"stale,omitempty"` // the weekly limit; see UsageLimit.Stale
	FiveHour     *UsageLimit `json:"fiveHour,omitempty"`
}

type usageResult struct {
	Account string       `json:"account,omitempty"`
	Plan    string       `json:"plan,omitempty"`
	Groups  []UsageGroup `json:"groups"`
	// Origin is which source answered: originPrint (exact reset instants) or originTUI (the
	// panel's "Refreshes in", resolved to minutes). Kept for the limit history, which matches a
	// window to its past by reset and must know how exact the reset is.
	Origin string `json:"origin,omitempty"`
}

// The scrape's two sources.
const (
	originPrint = "print"
	originTUI   = "tui"
)

// Spawning the TUI costs seconds; /usage output changes slowly, so cache it and
// let the Console force a refresh explicitly (?refresh=1).
const usageCacheTTL = 5 * time.Minute

var (
	usageMu     sync.Mutex
	usageCached *usageResult
	usageAt     time.Time
	// usageEmail is the account usageCached was scraped under. A cache of another account is
	// never served: after a sign-in to a different Google account the next request scrapes again.
	usageEmail string
)

// tokenPath is where agy persists its OAuth token when no keyring exists
// (ADR 0008: plaintext under home — also on the fs denylist).
func tokenPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

// TokenPath exposes the token file location for the assistant chat's isolated
// HOME, which shares ONLY the login via a symlink to this file (chatAgyHome).
func TokenPath() string { return tokenPath() }

// SignedIn reports whether agy has a persisted OAuth token. The docs/log/32 contract
// pairs this with `agy models` for status; token presence is enough for the
// usage endpoint's cheap authed gate.
func SignedIn() bool {
	fi, err := os.Stat(tokenPath())
	return err == nil && !fi.IsDir()
}

var (
	emailMu   sync.Mutex
	emailLast string
)

// accountEmail names the signed-in Google account from the token file's id_token_email, for
// usagestore's account check. A file that exists but does not parse keeps the last answer, so
// one torn read is not taken for a sign-in to another account.
func accountEmail() string {
	emailMu.Lock()
	defer emailMu.Unlock()
	b, err := os.ReadFile(tokenPath())
	if errors.Is(err, fs.ErrNotExist) {
		emailLast = ""
		return ""
	}
	if err != nil {
		return emailLast
	}
	var f struct {
		Email string `json:"id_token_email"`
	}
	if json.Unmarshal(b, &f) != nil {
		return emailLast
	}
	emailLast = f.Email
	return emailLast
}

// LearnedLimit is a model quota the Agent learned from a failed call, not one /usage lists
// (a model can draw on a pool the panel omits). It is in memory only, so it is gone after an
// Agent restart and the next failed call re-learns it.
type LearnedLimit struct {
	Model    string `json:"model"`           // "" is the CLI's default model
	Label    string `json:"label,omitempty"` // display name when the catalog knows the id
	ResetsAt string `json:"resetsAt"`
}

// LearnedWindows is wired by the Agent to routehealth's table (routehealth imports this
// package, so the dependency cannot point the other way). Nil means nothing is learned.
var LearnedWindows func(now time.Time) []LearnedWindow

// LearnedWindow is the wiring's view of one parked model.
type LearnedWindow struct {
	Model string
	Until time.Time
}

// learnedLimits returns the live learned limits for the usage payload. A reset already past
// is dropped even if the source still holds it.
func learnedLimits(now time.Time) []LearnedLimit {
	out := []LearnedLimit{} // always an array on the wire, never null
	if LearnedWindows == nil {
		return out
	}
	for _, w := range LearnedWindows(now) {
		if !w.Until.After(now) {
			continue
		}
		l := LearnedLimit{Model: w.Model, ResetsAt: w.Until.UTC().Format(time.RFC3339)}
		if w.Model != "" {
			l.Label = modelLabel(w.Model)
		}
		out = append(out, l)
	}
	return out
}

// HandleUsage serves GET /connections/agy/usage for the Console's AgyCard.
// Always 200 with {ok, authed, …} so the card can degrade in place.
func HandleUsage(w http.ResponseWriter, r *http.Request) {
	if !SignedIn() {
		signedOut := map[string]any{"ok": false, "authed": false}
		if l := limitsSnapshot(); l != nil {
			signedOut["limits"] = l
		}
		httpx.WriteJSON(w, http.StatusOK, signedOut)
		return
	}
	learned := learnedLimits(time.Now())
	usageMu.Lock()
	defer usageMu.Unlock()
	gen, acct := tokenGen(), accountEmail()
	if usageCached != nil && usageEmail != acct {
		usageCached, usageAt, usageEmail = nil, time.Time{}, ""
	}
	if usageCached == nil || time.Since(usageAt) > usageCacheTTL || r.URL.Query().Get("refresh") != "" {
		res, err := scrape()
		at := time.Now()
		// The scrape takes seconds to a minute. The token file is read again when it is over, and
		// both its identity and its generation (modification time and size) must be what they
		// were at the start: an account that was switched away and back (A, B, A) leaves the same
		// e-mail but not the same generation, and the TUI also names the account it ran under.
		// The reading is committed (published copy, then the cache) only by publish, which
		// repeats the check under the login lock; anything that came back from a changed account
		// is discarded whole, and so is the cache of the account that was current before.
		changed := accountEmail() != acct || tokenGen() != gen
		if !changed && err == nil && res.Origin == originTUI && res.Account != "" && !strings.EqualFold(res.Account, acct) {
			res, err = nil, errString("agy panel named another account than the one signed in")
		}
		if beforePublish != nil {
			beforePublish()
		}
		if !changed && err == nil && acct != "" && !publish(acct, gen, at, res) {
			changed = true
		}
		if changed {
			usageCached, usageAt, usageEmail = nil, time.Time{}, ""
			res, err = nil, errString("agy account changed during the scrape")
			acct, gen = accountEmail(), tokenGen()
		}
		if err != nil {
			failed := map[string]any{"ok": false, "authed": true, "error": err.Error(), "learned": learned}
			// A failed scrape is checked like a successful one: whoever is signed in now (and the
			// token generation) decides which cache may stand in. The old cache of another
			// account, or of another token generation, is dropped here.
			if now, g := accountEmail(), tokenGen(); now != acct || g != gen {
				usageCached, usageAt, usageEmail = nil, time.Time{}, ""
				acct, gen = now, g
			}
			// Serve the stale cache alongside the error so a transient scrape
			// failure doesn't blank an already-shown gauge. Right after an Agent restart there
			// is no cache yet, so the reading stored before the restart stands in; only one
			// that belongs to the account signed in now is ever used.
			if usageCached == nil {
				if p := loadStored(acct); p != nil {
					usageCached, usageAt, usageEmail = p.Res, p.At, p.Email
				}
			}
			// The envelope is captured first and the account is checked again after it: the
			// cache is shown only when the account and token the envelope was made under are
			// still the ones it belongs to, so the two halves of the answer never name two accounts.
			l := limitsSnapshot()
			if usageCached != nil && (accountEmail() != usageEmail || tokenGen() != gen) {
				usageCached, usageAt, usageEmail = nil, time.Time{}, ""
			}
			if usageCached != nil {
				failed["ok"] = true
				failed["account"], failed["plan"], failed["groups"] = usageCached.Account, usageCached.Plan, adjustGroups(usageCached.Groups, time.Now())
				failed["ageSec"] = int(time.Since(usageAt).Seconds())
			}
			if l != nil {
				failed["limits"] = l
			}
			httpx.WriteJSON(w, http.StatusOK, failed)
			return
		}
		usageCached, usageAt, usageEmail = res, at, acct
	}
	served := map[string]any{
		"ok":      true,
		"authed":  true,
		"account": usageCached.Account,
		"plan":    usageCached.Plan,
		"groups":  adjustGroups(usageCached.Groups, time.Now()),
		"ageSec":  int(time.Since(usageAt).Seconds()),
		"learned": learned,
	}
	if l := limitsSnapshot(); l != nil {
		served["limits"] = l
	}
	httpx.WriteJSON(w, http.StatusOK, served)
}

// limitsSnapshot is the per-window envelope (ADR 0148 decision 1) for a chip response, or nil
// when agy's account cannot be named. Every answer carries it, a signed-out one and a failed
// scrape included: an epoch alone is what clears the previous account's values on the CP. It
// reads the published copy, never usageMu. The handler adds it to each map itself so the wire
// map golden keeps seeing every key the response has.
func limitsSnapshot() *limitwire.Snapshot {
	if c, ok := limitwire.Capture("agy", LimitReading, time.Now); ok {
		return c.Snapshot("agy")
	}
	return nil
}

// tokenGen is the token file's generation: its modification time and size. A new sign-in, a
// refresh or a switch rewrites the file, so a scrape that straddles one sees two values even
// when the account's e-mail is the same at both ends.
func tokenGen() string {
	fi, err := os.Stat(tokenPath())
	if err != nil {
		return ""
	}
	return fi.ModTime().UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatInt(fi.Size(), 10)
}

// The windows' lengths, for rolling a stale reset forward (the panel only gives "Refreshes in").
const (
	fiveHourMins = 5 * 60
	weeklyMins   = 7 * 24 * 60
)

// adjustGroups applies the shared stale-window rule (usagewin.Adjust) to a copy of the cached
// groups. resetsAt is the scrape time plus "Refreshes in", so a cache served after a failed
// scrape, or just a long TTL, can carry an instant that has since passed. A limit with no
// reset ("Quota available") has nothing to expire.
func adjustGroups(groups []UsageGroup, now time.Time) []UsageGroup {
	out := make([]UsageGroup, len(groups))
	for i, g := range groups {
		g.ResetsAt, g.Stale = adjustReset(g.ResetsAt, weeklyMins, now)
		if g.FiveHour != nil {
			f := *g.FiveHour
			f.ResetsAt, f.Stale = adjustReset(f.ResetsAt, fiveHourMins, now)
			g.FiveHour = &f
		}
		out[i] = g
	}
	return out
}

func adjustReset(iso string, windowMins int, now time.Time) (string, bool) {
	at, err := time.Parse(time.RFC3339, iso)
	if err != nil {
		return iso, false
	}
	_, reset, stale := usagewin.Adjust(0, windowMins, at, now)
	return reset.UTC().Format(time.RFC3339), stale
}

var (
	// trustRe (the workspace-trust screen) is built from the question text in trustprompt.go.
	readyRe = regexp.MustCompile(`\? for shortcuts`)
	// The quota panel's footer — once it renders, both group sections are on screen.
	panelRe = regexp.MustCompile(`esc Close`)
	// Startup-header identity line: "k1.example@gmail.com (Antigravity Starter
	// Quota)". The plan suffix fills in asynchronously ~10s after startup, so a
	// normal scrape usually finishes before it renders — parsed best-effort only.
	planRe = regexp.MustCompile(`(\S+@\S+)\s+\(([^)]+)\)`)
	// The panel's own account line (no plan there).
	accountRe = regexp.MustCompile(`Account:\s*(\S+@\S+)`)
	// Section header, e.g. "GEMINI MODELS" / "CLAUDE AND GPT MODELS".
	groupRe = regexp.MustCompile(`(?m)^\s*([A-Z][A-Z0-9 /&+.-]* MODELS)\s*$`)
	// Limit sub-header within a group ("Weekly Limit" / "Five Hour Limit" —
	// the latter appears on paid tiers, docs/log/32 D-4).
	limitRe   = regexp.MustCompile(`(?m)^\s*(Weekly|Five Hour) Limit\s*$`)
	modelsRe  = regexp.MustCompile(`Models within this group:\s*([^\n]+)`)
	pctRe     = regexp.MustCompile(`\]\s*(\d+(?:\.\d+)?)%`)
	refreshRe = regexp.MustCompile(`Refreshes in\s*([0-9dhm ]+)`)
	durPartRe = regexp.MustCompile(`(\d+)\s*([dhm])`)
)

// scrapeUsage runs the agy TUI in a scratch dir, drives it to the /usage panel,
// and parses the group pools. The scratch dir keeps the workspace-trust prompt
// away from real working copies, and is pre-trusted so the prompt never renders
// (our own empty dir — nothing to trust but itself); answering it interactively
// is only the fallback, same as scrapeContext.
// scrape is scrapeUsage; a var only so a test can stand in for the TUI.
// beforePublish is a test seam between the post-scrape check and the commit: the window in which
// a sign-in would otherwise slip past the check.
var beforePublish func()

var scrape = scrapeUsage

// scrapeUsage prefers print mode (`agy -p /usage --output-format json`: structured, ~5 s, no
// PTY) and falls back to driving the TUI, so an agy build without that command keeps working.
func scrapeUsage() (*usageResult, error) {
	if res, err := queryUsageJSON(); err == nil {
		res.Origin = originPrint
		return res, nil
	}
	res, err := scrapeUsageTUI()
	if res != nil {
		res.Origin = originTUI
	}
	return res, err
}

// usageJSONTimeout bounds the print-mode call; it measured ~5 s, most of it agy's own startup.
const usageJSONTimeout = 45 * time.Second

// printUsage is the print-mode envelope's /usage payload (measured on agy 1.5.13). Buckets are
// keyed by window, not by position, because a group may carry only one (Argon is weekly only).
type printUsage struct {
	Command struct {
		Data struct {
			Groups []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					Window            string   `json:"window"`             // "weekly" | "5h"
					RemainingFraction *float64 `json:"remaining_fraction"` // nil = field absent, not 0%
					ResetTime         string   `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func queryUsageJSON() (*usageResult, error) {
	dir := filepath.Join(os.TempDir(), "af-agy-usage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	EnsureWorkspaceTrusted(dir)
	enforceTelemetryOff()
	ctx, cancel := context.WithTimeout(context.Background(), usageJSONTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agy", "-p", "/usage", "--output-format", "json")
	cmd.Dir = dir
	cmd.Env = Env(os.Environ())
	// A grandchild that inherited stdout would keep Output waiting after the kill.
	cmd.WaitDelay = 3 * time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseUsageJSON(out)
}

func parseUsageJSON(b []byte) (*usageResult, error) {
	var env printUsage
	if err := json.Unmarshal(b, &env); err != nil {
		return nil, err
	}
	res := &usageResult{Account: accountEmail()}
	for _, g := range env.Command.Data.Groups {
		ug := UsageGroup{Label: g.Name, RemainingPct: -1}
		if _, models, ok := strings.Cut(g.Description, "Models within this group:"); ok {
			ug.Models = strings.TrimSpace(models)
		}
		for _, bk := range g.Buckets {
			// An absent or out-of-range fraction is a changed schema, not an empty wallet: fail
			// so the TUI fallback answers instead of caching a made-up 0%.
			if bk.RemainingFraction == nil || *bk.RemainingFraction < 0 || *bk.RemainingFraction > 1 {
				return nil, errString("usage json: bad remaining_fraction in " + g.Name)
			}
			pct := math.Round(*bk.RemainingFraction*1000) / 10 // one decimal, like the panel's precision
			// A window never opened comes back as the Unix epoch; that is "no reset", not 1970.
			// Any other unreadable value is an error: adjustGroups cannot expire what it cannot parse.
			t, err := time.Parse(time.RFC3339, bk.ResetTime)
			if err != nil {
				return nil, errString("usage json: bad reset_time in " + g.Name)
			}
			resets := ""
			if t.Unix() > 0 {
				resets = t.UTC().Format(time.RFC3339)
			}
			switch bk.Window {
			case "weekly":
				ug.RemainingPct, ug.ResetsAt = pct, resets
			case "5h":
				ug.FiveHour = &UsageLimit{RemainingPct: pct, ResetsAt: resets}
			}
		}
		// Every group must carry its weekly bucket: dropping one would promote the next group to
		// "first" (the chip and the route-switch target read groups[0] as the default pool).
		if ug.RemainingPct < 0 {
			return nil, errString("usage json: no weekly bucket in " + g.Name)
		}
		res.Groups = append(res.Groups, ug)
	}
	if len(res.Groups) == 0 {
		return nil, errString("no quota groups in /usage json")
	}
	return res, nil
}

func scrapeUsageTUI() (*usageResult, error) {
	dir := filepath.Join(os.TempDir(), "af-agy-usage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	EnsureWorkspaceTrusted(dir)
	enforceTelemetryOff() // launch-time re-pin, same as BuildLaunch
	cmd := exec.Command("agy")
	cmd.Dir = dir
	cmd.Env = Env(append(os.Environ(), "TERM=xterm-256color"))
	f, err := agents.StartFlow(cmd)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// With trust granted beforehand this screen never appears, and even when it does, never
	// blind-press Enter: which row is selected by default changes upstream (trustprompt.go).
	if m := f.WaitFor(regexp.MustCompile(trustRe.String()+`|`+readyRe.String()), 25*time.Second); m == "" {
		return nil, errString("agy did not reach the prompt (timeout)")
	} else if trustRe.MatchString(m) {
		if err := answerTrustPrompt(f); err != nil {
			return nil, err
		}
		if f.WaitFor(readyRe, 20*time.Second) == "" {
			return nil, errString("agy did not reach the prompt after trust")
		}
	}
	// Type the slash command, then Enter as a separate keystroke (same Ink quirk
	// as the claude auth flow: a combined write drops the carriage return).
	if _, err := f.Ptmx.Write([]byte("/usage")); err != nil {
		return nil, err
	}
	time.Sleep(400 * time.Millisecond)
	if _, err := f.Ptmx.Write([]byte("\r")); err != nil {
		return nil, err
	}
	if f.WaitFor(panelRe, 20*time.Second) == "" {
		return nil, errString("usage panel did not render")
	}
	// One extra beat so the final full frame lands in the buffer before parsing.
	time.Sleep(500 * time.Millisecond)
	return parseUsage(f.Clean())
}

// parseUsage extracts the group pools from the cleaned PTY output. The TUI
// redraws constantly, so only the text from the LAST panel render is parsed.
func parseUsage(out string) (*usageResult, error) {
	res := &usageResult{}
	// Identity (email + plan) renders in the STARTUP header, which the
	// last-panel cut below discards — grab it from the full buffer first.
	if m := planRe.FindStringSubmatch(out); m != nil {
		res.Account, res.Plan = m[1], m[2]
	}
	if i := strings.LastIndex(out, "Models & Quota"); i >= 0 {
		out = out[i:]
	}
	if res.Account == "" {
		if m := accountRe.FindStringSubmatch(out); m != nil {
			res.Account = m[1]
		}
	}
	heads := groupRe.FindAllStringSubmatchIndex(out, -1)
	for i, h := range heads {
		sec := out[h[1]:]
		if i+1 < len(heads) {
			sec = out[h[1]:heads[i+1][0]]
		}
		g := UsageGroup{Label: strings.TrimSpace(out[h[2]:h[3]]), RemainingPct: -1}
		if m := modelsRe.FindStringSubmatch(sec); m != nil {
			g.Models = strings.TrimSpace(m[1])
		}
		// Split the section on its limit sub-headers. Starter has "Weekly Limit"
		// only; paid tiers add "Five Hour Limit" (docs/log/32 D-4). A panel with no
		// sub-headers at all (defensive: layout drift) falls back to treating the
		// whole section as the weekly limit.
		lims := limitRe.FindAllStringSubmatchIndex(sec, -1)
		if len(lims) == 0 {
			lims = [][]int{{0, 0, 0, 0}}
		}
		for j, lm := range lims {
			sub := sec[lm[1]:]
			if j+1 < len(lims) {
				sub = sec[lm[1]:lims[j+1][0]]
			}
			pct := -1.0
			if m := pctRe.FindStringSubmatch(sub); m != nil {
				pct, _ = strconv.ParseFloat(m[1], 64)
			}
			if pct < 0 {
				continue
			}
			var resets string
			if m := refreshRe.FindStringSubmatch(sub); m != nil {
				if d := parseRefreshDur(m[1]); d > 0 {
					resets = time.Now().Add(d).UTC().Format(time.RFC3339)
				}
			}
			if strings.TrimSpace(sec[lm[2]:lm[3]]) == "Five Hour" {
				g.FiveHour = &UsageLimit{RemainingPct: pct, ResetsAt: resets}
			} else {
				g.RemainingPct, g.ResetsAt = pct, resets
			}
		}
		if g.RemainingPct >= 0 {
			res.Groups = append(res.Groups, g)
		} else if g.FiveHour != nil {
			// Dropping it would promote the next group to groups[0], the default-model pool.
			return nil, errString("usage panel: group " + g.Label + " has no weekly limit")
		}
	}
	if len(res.Groups) == 0 {
		return nil, errString("no quota groups found in /usage output")
	}
	return res, nil
}

// parseRefreshDur turns "167h 27m" (optionally with a d part) into a Duration.
func parseRefreshDur(s string) time.Duration {
	var d time.Duration
	for _, m := range durPartRe.FindAllStringSubmatch(s, -1) {
		n, _ := strconv.Atoi(m[1])
		switch m[2] {
		case "d":
			d += time.Duration(n) * 24 * time.Hour
		case "h":
			d += time.Duration(n) * time.Hour
		case "m":
			d += time.Duration(n) * time.Minute
		}
	}
	return d
}

type errString string

func (e errString) Error() string { return string(e) }
