package assistfacts

import (
	"encoding/json"
	"log"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// missingKept is how long a subject that no complete read has confirmed gone keeps its occurrence. A
// query with more matches than it keeps may never say so, and the ledger must not grow for ever.
const missingKept = 30 * 24 * time.Hour

// entry is one subject's occurrence. The ledger holds what a fingerprint of the state cannot: that a
// state ended in between.
type entry struct {
	// Tokens are what held at the last sighting. The occurrence goes on while nothing joins them:
	// one message of three released is no news, a fourth is.
	Tokens  []string `json:"tokens"`
	Version string   `json:"version"`
	Since   string   `json:"since"`
	// Scopes are the reads the subject was seen in. It has ended when it is missing and none of
	// them is open.
	Scopes []string `json:"scopes"`
	// Missing is when it was first not seen, "" while it is.
	Missing string `json:"missing,omitempty"`
}

// version fills Version and Since of facts from the ledger body and answers the ledger to write.
// open holds the scopes that could not tell what they left out.
func version(body string, facts []Fact, open map[string]bool, now time.Time) (string, bool, error) {
	old := map[string]entry{}
	if body != "" {
		if err := json.Unmarshal([]byte(body), &old); err != nil {
			// It does not mend by itself. What was put aside comes back once.
			log.Printf("assistant facts: a ledger is damaged and starts over: %v", err)
			old = map[string]entry{}
		}
	}
	next, changed, ended := make(map[string]entry, len(facts)), false, map[string]bool{}
	for i := range facts {
		f := &facts[i]
		if len(f.tokens) == 0 {
			ended[f.Key] = true
			continue
		}
		slices.Sort(f.tokens)
		slices.Sort(f.scopes)
		e, ok := old[f.Key]
		if !ok || slices.ContainsFunc(f.tokens, func(t string) bool { return !slices.Contains(e.Tokens, t) }) {
			e = entry{Version: store.NewID(), Since: stamp(now)}
		}
		if e.Missing != "" || !slices.Equal(e.Tokens, f.tokens) || !slices.Equal(e.Scopes, f.scopes) {
			e.Tokens, e.Scopes, e.Missing = f.tokens, f.scopes, ""
			changed = true
		}
		f.Version, f.Since = e.Version, e.Since
		next[f.Key] = e
	}
	for k, e := range old {
		if _, told := next[k]; told {
			continue
		}
		if !ended[k] && slices.ContainsFunc(e.Scopes, func(s string) bool { return open[s] }) {
			if e.Missing == "" {
				e.Missing, changed = stamp(now), true
			}
			if t, err := time.Parse(time.RFC3339, e.Missing); err == nil && now.Sub(t) < missingKept {
				next[k] = e
				continue
			}
		}
		changed = true
	}
	if !changed {
		return "", false, nil
	}
	b, err := json.Marshal(next)
	return string(b), true, err
}
