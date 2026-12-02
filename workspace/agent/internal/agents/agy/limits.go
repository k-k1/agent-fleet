package agy

// agy's quota for the limit history (ADR 0148 decision 5). The scrape is slow (a print-mode call
// or a TUI under a PTY) and HandleUsage holds usageMu across it, so nothing that builds a limit
// snapshot may wait on that lock: the snapshot reads an immutable copy published after each
// successful scrape instead, as copilot does.

import (
	"log"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitepoch"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitobs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagestore"
)

// published is one scrape, bound to what the history needs to attribute it: the Google account
// it was taken under, when, and by which source. It is never modified after it is stored.
type published struct {
	Email string
	At    time.Time
	// Res is a deep copy of the scrape; the cache the chip serves is a different value.
	Res *usageResult
}

var publishedUsage atomic.Pointer[published]

// storedUsage is the form usagestore keeps. The Google account is part of it: an entry without
// one (the form before the history) cannot be attributed to an account, so it is refused.
type storedUsage struct {
	Email string       `json:"email"`
	Res   *usageResult `json:"result"`
}

func cloneUsage(r *usageResult) *usageResult {
	c := *r
	c.Groups = make([]UsageGroup, len(r.Groups))
	for i, g := range r.Groups {
		if g.FiveHour != nil {
			f := *g.FiveHour
			g.FiveHour = &f
		}
		c.Groups[i] = g
	}
	return &c
}

// publish makes a scrape taken under email at at the one the limit snapshot reads, and keeps it
// on disk, but only if the token it ran under is still the signed-in one: gen is the token
// generation (tokenGen) read when the scrape started, and both it and the account are re-read
// under the kind's login lock, so an A, B, A switch cannot publish a scrape of the first A.
// It reports whether the reading was committed; the caller then answers with what is signed in
// now instead. An account that cannot be named (no e-mail in the token) publishes nothing: there
// would be nothing to attribute the windows to.
func publish(email, gen string, at time.Time, res *usageResult) bool {
	if email == "" {
		return false
	}
	cp := cloneUsage(res)
	done := false
	limitepoch.Serialize("agy", func() {
		if accountEmail() != email || tokenGen() != gen {
			return
		}
		publishedUsage.Store(&published{Email: email, At: at, Res: cp})
		usagestore.Record("agy", email, at, storedUsage{Email: email, Res: cp})
		done = true
	})
	return done
}

// loadStored is the reading kept on disk for email, in the account-bound form only.
func loadStored(email string) *published {
	if email == "" {
		return nil
	}
	var s storedUsage
	at, ok := usagestore.Load("agy", email, &s)
	if !ok || s.Email != email || s.Res == nil {
		return nil
	}
	return &published{Email: email, At: at, Res: s.Res}
}

// The fixed group-id table. Both of agy's sources name a group, and not the same way: the print
// JSON says "Gemini Models", the TUI header "GEMINI MODELS". The id is what the CP's unit
// allowlist accepts, so a group missing here is skipped, never invented.
var agyGroupIDs = map[string]string{
	"gemini":         "gemini",
	"claude and gpt": "claude_gpt",
	"gemini 4 argon": "argon",
	"argon":          "argon",
}

var unknownGroups sync.Map

// groupID maps a group's name or panel label to its id. "" means the group is not in the table.
func groupID(label string) string {
	n := strings.ToLower(strings.Join(strings.Fields(label), " "))
	n = strings.TrimSuffix(n, " models")
	if id, ok := agyGroupIDs[n]; ok {
		return id
	}
	// The label is the provider's own text: it is never logged, only the fact.
	if _, seen := unknownGroups.LoadOrStore(n, true); !seen {
		log.Printf("agy usage: a quota group is not in the limit history's table; its windows are not recorded")
	}
	return ""
}

// usedFromRemaining is the panel's remaining percentage as used percentage, to the one decimal
// the panel gives.
func usedFromRemaining(remaining float64) float64 {
	return math.Round((100-remaining)*10) / 10
}

// windowsOf turns a scrape into the history's windows. The values are the scrape's own, never
// adjustGroups': a window past its reset is still what was read then, and rolling it forward
// would send a value nobody observed. A bucket with no reset is a window that never opened;
// there is nothing to attribute it to, so it is not sent.
func windowsOf(p *published) []limitobs.Window {
	approx := p.Res.Origin == originTUI
	var out []limitobs.Window
	seen := map[string]bool{}
	add := func(id, win string, mins int, remaining float64, resets string) {
		at, err := time.Parse(time.RFC3339, resets)
		unit := id + ":" + win
		if err != nil || seen[unit] {
			return
		}
		seen[unit] = true
		out = append(out, limitobs.Window{Unit: unit, UsedPct: usedFromRemaining(remaining), ResetsAt: at.UTC(),
			ResetApprox: approx, WindowMins: mins, ObservedAt: p.At.UTC().Truncate(time.Second)})
	}
	for _, g := range p.Res.Groups {
		id := groupID(g.Label)
		if id == "" {
			continue
		}
		add(id, "7d", weeklyMins, g.RemainingPct, g.ResetsAt)
		if g.FiveHour != nil {
			add(id, "5h", fiveHourMins, g.FiveHour.RemainingPct, g.FiveHour.ResetsAt)
		}
	}
	return out
}

// LimitReading is agy's quota for the limit snapshot. It never waits on usageMu and never
// scrapes: it reads the published copy, or failing that the account-bound reading on disk.
// A copy taken under another account than the one signed in now is not this account's, so the
// reading then holds an epoch and no windows.
func LimitReading() limitobs.Reading {
	r := readLimits()
	// Named before the published copy was read and again after: a switch in between leaves a
	// reading that cannot be attributed to either account, so nothing is reported.
	if !r.NoIdentity && accountEmail() != r.Identity {
		return limitobs.Reading{NoIdentity: true}
	}
	return r
}

func readLimits() limitobs.Reading {
	email := accountEmail()
	if email == "" && SignedIn() {
		// Signed in, but the token names no account: nothing to attribute readings to.
		return limitobs.Reading{NoIdentity: true}
	}
	r := limitobs.Reading{Identity: email, Label: email}
	if email == "" {
		return r
	}
	p := publishedUsage.Load()
	if p == nil || p.Email != email {
		p = loadStored(email)
		if p != nil {
			publishedUsage.CompareAndSwap(nil, p)
		}
	}
	if p == nil || p.Email != email {
		return r
	}
	r.Windows = windowsOf(p)
	return r
}
