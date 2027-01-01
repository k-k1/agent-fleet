package assistmain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// hides is what the member put out of sight (ADR 0159 decision 6). What it covers is in no message and
// goes to no model. The view still gets the facts, and draws them apart: the Control Plane takes an
// answer without one of its own for a broken one.
type hides struct {
	Facts []Hidden `json:"facts,omitempty"`
	// Off are the sources turned off, by name.
	Off []string `json:"off,omitempty"`
	// broken: the file is damaged, so everything counts as off, also of a source not known here.
	broken bool
}

// Hidden is one occurrence of a fact: the next one, of another version, is not hidden.
type Hidden struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	// Until is when "Later" ends, empty for "Not needed".
	Until string `json:"until,omitempty"`
}

const (
	maxHidden = 2000
	// fromExtracts names, among sources, the text of the member's sessions.
	fromExtracts = "extracts"
	// fromFact begins the name of a single fact among them (Fact.origin).
	fromFact = "fact:"
	// fromUnknown stands for facts that were not written down.
	fromUnknown = "unknown"
	// maxOrigins bounds the facts in one From: 200 messages have to pass the Control Plane together.
	maxOrigins = 200
)

// The sources of the Control Plane (control-plane/internal/assistfacts).
const (
	sourceWorkItems = "work_items"
	sourceSchedules = "schedules"
	sourceQueues    = "queues"
)

// allSources are those a member can turn off.
var allSources = []string{assistfacts.SourceSessions, assistfacts.SourcePullRequests, assistfacts.SourceWorkingCopies, sourceWorkItems,
	sourceSchedules, sourceQueues, assistfacts.SourceAgents, assistfacts.SourceMCP, assistfacts.SourceCloud}

// sourceOf is the source of a fact, "" for a kind of a newer Control Plane.
func sourceOf(f Fact) string {
	switch f.Kind {
	case assistfacts.KindSession:
		return assistfacts.SourceSessions
	case assistfacts.KindPullRequest:
		return assistfacts.SourcePullRequests
	case assistfacts.KindWorkingCopy:
		return assistfacts.SourceWorkingCopies
	case "work_item":
		return sourceWorkItems
	case "schedule":
		return sourceSchedules
	case "queue":
		return sourceQueues
	case assistfacts.KindSignIn:
		switch f.Provider {
		case "agent":
			return assistfacts.SourceAgents
		case "mcp":
			return assistfacts.SourceMCP
		}
		return assistfacts.SourceCloud
	}
	return ""
}

func (h hides) off(source string) bool { return h.broken || slices.Contains(h.Off, source) }

func (x Hidden) whole() bool {
	_, err := time.Parse(time.RFC3339, x.Until)
	return x.Key != "" && x.Version != "" && (x.Until == "" || err == nil)
}

func (x Hidden) over(now time.Time) bool {
	if x.Until == "" {
		return false
	}
	until, err := time.Parse(time.RFC3339, x.Until)
	return err != nil || !now.Before(until)
}

// covers reports whether f is out of sight.
func (h hides) covers(f Fact, now time.Time) bool {
	return h.off(sourceOf(f)) || h.hidden(f, now)
}

// hidden reports whether the member hid f itself.
func (h hides) hidden(f Fact, now time.Time) bool {
	return slices.ContainsFunc(h.Facts, func(x Hidden) bool {
		return x.Key == f.Key && x.Version == f.Version && !x.over(now)
	})
}

// choices are the sources for the view.
func (h hides) choices() (out []SourceChoice) {
	for _, name := range allSources {
		out = append(out, SourceChoice{Name: name, Off: h.off(name)})
	}
	return out
}

// inSight is facts without what h covers.
func (h hides) inSight(facts []Fact, now time.Time) []Fact {
	out := make([]Fact, 0, len(facts))
	for _, f := range facts {
		if !h.covers(f, now) {
			out = append(out, f)
		}
	}
	return out
}

// among are the hidden ones of facts.
func (h hides) among(facts []Fact, now time.Time) []Hidden {
	out := []Hidden{}
	for _, x := range h.Facts {
		if !x.over(now) && slices.ContainsFunc(facts, func(f Fact) bool { return f.Key == x.Key && f.Version == x.Version }) {
			out = append(out, x)
		}
	}
	return out
}

func asFacts(facts []assistfacts.Fact) []Fact {
	out := make([]Fact, 0, len(facts))
	for _, f := range facts {
		out = append(out, Fact{Fact: f})
	}
	return out
}

// quotes reports whether text of the sessions may go to a model.
func (v Voice) quotes() bool { return !v.NoExtracts && !v.hides.off(assistfacts.SourceSessions) }

// lapsed reports whether text that was made from these sources may not be passed on any more. For nil,
// what an earlier Agent wrote down, that is so once any is off.
func (v Voice) lapsed(from []string) bool {
	if from == nil {
		return v.NoExtracts || len(v.hides.Off) > 0
	}
	return slices.ContainsFunc(from, func(s string) bool { return v.hides.off(s) || s == fromExtracts && !v.quotes() })
}

// origin names one occurrence of a fact in From, short because it is kept with every message.
func origin(key, version string) string {
	sum := sha256.Sum256([]byte(key + "\n" + version))
	return fromFact + hex.EncodeToString(sum[:8])
}

// tells reports whether text made from these can tell of a fact that is hidden now. Only what goes to a
// model by itself asks this: a first prompt stands before the member who presses "Start".
func (h hides) tells(from []string, now time.Time) bool {
	return slices.ContainsFunc(h.Facts, func(x Hidden) bool {
		return !x.over(now) && (from == nil || slices.Contains(from, fromUnknown) || slices.Contains(from, origin(x.Key, x.Version)))
	})
}

// extracts are those of all that may go out, with the sources that what Agent Fleet gave the sessions was
// made from. One of a session that a hidden fact is about stays back, whatever else is about it: it can be
// the very question that was hidden. So does one of a thread whose first prompt was made from a source
// that is off now or from a hidden fact, and one of a session that is only known by sources that are off.
func (v Voice) extracts(all []assistfacts.Extract, facts []Fact, threads []Thread, now time.Time) (out []assistfacts.Extract, from []string) {
	if !v.quotes() {
		return nil, nil
	}
	hidden, off, seen := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, f := range facts {
		for _, s := range f.Sessions {
			switch {
			case v.hides.hidden(f, now):
				hidden[s.Name] = true
			case v.hides.covers(f, now):
				off[s.Name] = true
			default:
				seen[s.Name] = true
			}
		}
	}
	for _, e := range all {
		if hidden[e.Session] || off[e.Session] && !seen[e.Session] {
			continue
		}
		if i := slices.IndexFunc(threads, func(t Thread) bool { return t.Session == e.Session && !t.Gone }); i >= 0 {
			if v.lapsed(threads[i].From) || v.hides.tells(threads[i].From, now) || slices.Contains(threads[i].From, mcpResult) {
				continue
			}
			if threads[i].From == nil {
				from = join(from, everySource())
			}
			from = join(from, threads[i].From)
		}
		out = append(out, e)
	}
	return out, from
}

// bounded is from with the facts taken for not known when they are too many.
func bounded(from []string) []string {
	single := func(s string) bool { return strings.HasPrefix(s, fromFact) }
	n := 0
	for _, s := range from {
		if single(s) {
			n++
		}
	}
	if n <= maxOrigins {
		return from
	}
	return join(slices.DeleteFunc(slices.Clone(from), single), []string{fromUnknown})
}

// everySource stands for text that does not say what it was made from.
func everySource() []string { return append(slices.Clone(allSources), fromExtracts, fromUnknown) }

// stale reports whether something the call was given may not go out any more. quoted: text of a session
// was among it.
func (in material) stale(v Voice, quoted bool, now time.Time) bool {
	if v.lapsed(in.sources(quoted)) || len(v.hides.inSight(in.facts, now)) < len(in.facts) {
		return true
	}
	// Which facts a session is linked with can have changed since, so an extract does not outlive any new
	// hiding.
	return quoted && (slices.ContainsFunc(v.hides.Facts, func(x Hidden) bool { return !slices.Contains(in.hides.Facts, x) }) ||
		slices.ContainsFunc(v.hides.Off, func(s string) bool { return !in.hides.off(s) }))
}

func join(a, b []string) []string {
	for _, s := range b {
		if !slices.Contains(a, s) {
			a = append(a, s)
		}
	}
	return a
}

// sources are those of everything a call was given, and the facts themselves; quoted when text of a
// session was among it.
func (in material) sources(quoted bool) []string {
	out := []string{}
	for _, f := range in.facts {
		if s := sourceOf(f); s != "" {
			out = join(out, []string{s})
		}
		out = join(out, []string{origin(f.Key, f.Version)})
	}
	if quoted {
		out = join(join(out, []string{assistfacts.SourceSessions, fromExtracts}), in.bred)
	}
	return bounded(out)
}

// madeFrom are the sources of a first prompt for f, with those of what a model added to it. The Console
// puts that last, on a line of its own (asst.main.start.advice): the fixed wording can hold the same words.
func (r record) madeFrom(prompt string, f Fact) []string {
	prompt = strings.TrimSpace(prompt)
	var advice string
	from := []string{}
	for _, m := range r.Messages {
		if m.Said == nil {
			continue
		}
		for _, p := range m.Said.Proposals {
			own := strings.TrimSpace(p.Prompt)
			if p.Key != f.Key || own == "" || len(own) < len(advice) || !strings.HasSuffix(prompt, "\n"+own) {
				continue
			}
			if len(own) > len(advice) { // the shorter one is only how this one ends
				advice, from = own, nil
			}
			if m.Said.From == nil {
				from = join(from, everySource())
			}
			from = join(from, m.Said.From)
		}
	}
	return bounded(join([]string{sourceOf(f), origin(f.Key, f.Version)}, from))
}

func (k *Keeper) hidesPath() string { return filepath.Join(filepath.Dir(k.Path()), "hidden.json") }

// readHides takes a damaged file for all sources off: which of them the member turned off is not known,
// and it can be put right in the settings.
func (k *Keeper) readHides() (hides, error) {
	b, err := os.ReadFile(k.hidesPath())
	if errors.Is(err, fs.ErrNotExist) {
		return hides{}, nil
	}
	if err != nil {
		return hides{}, fmt.Errorf("what the member hid could not be read: %w", err)
	}
	var h *hides
	if err = json.Unmarshal(b, &h); err == nil && (h == nil || slices.ContainsFunc(h.Facts, func(x Hidden) bool { return !x.whole() }) || slices.Contains(h.Off, "")) { // null reads as ""
		err = errors.New("it lacks its fields")
	}
	if err != nil {
		log.Printf("assistant: what the member hid is damaged, and all sources are taken for off: %v", err)
		return hides{Off: slices.Clone(allSources), broken: true}, nil
	}
	return *h, nil
}

func (k *Keeper) saveHides(h hides) error {
	defer sendgen.Decide()()
	b, err := json.Marshal(h)
	if err == nil {
		err = fstore.WriteFileAtomic(k.hidesPath(), b, 0o600)
	}
	if err != nil {
		return fmt.Errorf("what the member hid could not be written: %w", err)
	}
	return nil
}

// How long a fact is hidden.
const (
	HideDay    = "day"    // until the member's next day
	HideChange = "change" // until its state changes
	HideNot    = ""       // shown again
)

// Hide puts one occurrence of a fact out of sight or shows it again, and answers all that are hidden.
func (k *Keeper) Hide(key, version, until string) ([]Hidden, error) {
	unlock, err := k.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	h, err := k.readHides()
	if err != nil {
		return nil, err
	}
	now := k.Now()
	h.Facts = slices.DeleteFunc(h.Facts, func(x Hidden) bool { return x.Key == key && x.Version == version || x.over(now) })
	switch until {
	case HideDay:
		next := nextDay(k.localOf(now))
		h.Facts = append(h.Facts, Hidden{Key: key, Version: version, Until: next.UTC().Format(time.RFC3339)})
	case HideChange:
		h.Facts = append(h.Facts, Hidden{Key: key, Version: version})
	}
	h.Facts = h.Facts[max(0, len(h.Facts)-maxHidden):]
	if err := k.saveHides(h); err != nil {
		return nil, err
	}
	return append([]Hidden{}, h.Facts...), nil
}

// nextDay is when the day of at ends in its place. Where a change of the clocks skips midnight, time.Date
// can answer an hour that is still of the day before, and where midnight comes twice, the second one.
func nextDay(at time.Time) time.Time {
	next := time.Date(at.Year(), at.Month(), at.Day()+1, 0, 0, 0, 0, at.Location())
	for next.Day() == at.Day() {
		next = next.Add(30 * time.Minute)
	}
	for before := next.Add(-30 * time.Minute); before.Day() != at.Day(); before = next.Add(-30 * time.Minute) {
		next = before
	}
	return next
}
