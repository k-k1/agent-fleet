package assistfacts

import (
	"encoding/json"
	"log"
	"reflect"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// missingKept is how long a subject that is no longer seen is remembered. A query with more matches
// than it keeps may never say that an item ended, an older observation of an ended one can turn up
// again, and the ledger must not grow for ever.
const missingKept = 30 * 24 * time.Hour

// entry is one subject's occurrence. The ledger holds what a fingerprint of the state cannot: that a
// state ended in between.
type entry struct {
	// Tokens are what held at the last sighting, none once it ended. The occurrence goes on while
	// nothing joins them: one message of three released is no news, a fourth is.
	Tokens  []string `json:"tokens,omitempty"`
	Version string   `json:"version,omitempty"`
	Since   string   `json:"since,omitempty"`
	// Scopes are the reads the subject was seen in. It has ended when it is missing and none of
	// them is open.
	Scopes []string `json:"scopes,omitempty"`
	// Missing is when it was first not seen, "" while it is.
	Missing string `json:"missing,omitempty"`
	// At is the newest observation told (Fact.at). An older one changes nothing, also after the end.
	At string `json:"at,omitempty"`
	// Gone: a whole read after At did not hold it. Queries refreshed together share one time, so a
	// row as old as At can still turn up in a query that was off.
	Gone bool `json:"gone,omitempty"`
}

// holds reports that nothing in tokens is new to the occurrence.
func (e entry) holds(tokens []string) bool {
	return len(e.Tokens) > 0 && !slices.ContainsFunc(tokens, func(t string) bool { return !slices.Contains(e.Tokens, t) })
}

// expired reports that it has been missing for missingKept.
func (e entry) expired(now time.Time) bool {
	t, err := time.Parse(time.RFC3339, e.Missing)
	return err != nil || now.Sub(t) >= missingKept
}

// version fills Version and Since of facts from the ledger body and answers the ledger to write.
// open holds the scopes that could not tell what they left out. A fact it marks superseded, or
// leaves without reasons, is not to be told.
func version(body string, facts []Fact, open map[string]bool, now time.Time) (string, bool, error) {
	old, changed := map[string]entry{}, false
	if body != "" {
		if err := json.Unmarshal([]byte(body), &old); err != nil {
			// It does not mend by itself. What was put aside comes back once.
			log.Printf("assistant facts: a ledger is damaged and starts over: %v", err)
			old, changed = map[string]entry{}, true
		}
	}
	next := make(map[string]entry, len(facts))
	for i := range facts {
		f := &facts[i]
		slices.Sort(f.tokens)
		slices.Sort(f.scopes)
		e := old[f.Key]
		if f.at != "" && (f.at < e.At || e.Gone && f.at == e.At) {
			switch {
			case len(f.tokens) > 0 && e.holds(f.tokens):
				f.Version, f.Since, f.Seen = e.Version, e.Since, SeenLast
				e.Missing = ""
			case len(e.Tokens) > 0:
				f.superseded = true
				// Nobody sees its state any more, as when it is missing.
				if e.Missing == "" {
					e.Missing = stamp(now)
				}
				if e.expired(now) {
					e.Tokens, e.Version, e.Since = nil, "", ""
				}
			default:
				f.Reasons = nil // it ended after this was observed
			}
			next[f.Key] = e
			continue
		}
		if len(f.tokens) == 0 {
			if f.at != "" {
				next[f.Key] = entry{Scopes: f.scopes, At: f.at}
			}
			continue
		}
		if !e.holds(f.tokens) {
			e = entry{Version: store.NewID(), Since: stamp(now)}
		}
		e.Tokens, e.Scopes, e.Missing, e.At = f.tokens, f.scopes, "", f.at
		f.Version, f.Since = e.Version, e.Since
		next[f.Key] = e
	}
	seen := make(map[string]bool, len(facts))
	for _, f := range facts {
		seen[f.Key] = true
	}
	for k, e := range old {
		if seen[k] {
			continue
		}
		if !slices.ContainsFunc(e.Scopes, func(s string) bool { return open[s] }) {
			if e.At == "" {
				continue
			}
			e.Tokens, e.Version, e.Since = nil, "", ""
			// Not when its queries are only off: nothing says then that it ended.
			e.Gone = e.Gone || slices.ContainsFunc(e.Scopes, func(s string) bool { unsure, read := open[s]; return read && !unsure })
		}
		if e.Missing == "" {
			e.Missing = stamp(now)
		}
		if !e.expired(now) {
			next[k] = e
		}
	}
	if !changed && reflect.DeepEqual(old, next) {
		return "", false, nil
	}
	b, err := json.Marshal(next)
	return string(b), true, err
}
