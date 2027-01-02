package assistsrc

// Which servers the member turned on for the Assistant, what they want from each, and which tools
// that declare nothing they allowed (ADR 0159 decision 7). Kept in a file of its own, so that an
// Agent without it leaves it alone.

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

const (
	maxWords   = 500 // runes
	maxAllowed = 50  // tools of one server
	// maxServerID is well past the ids the registry gives.
	maxServerID = 128
)

// switchEntry is what the member decided about one server. It is kept while the server is off, so
// that turning it on again brings the words back.
type switchEntry struct {
	// On is the consent to read, given for the definition ServerHash names and no other.
	On         bool   `json:"on,omitempty"`
	ServerHash string `json:"serverHash,omitempty"`
	Words      string `json:"words,omitempty"`
	// Allowed maps a tool that declares nothing to the hash of the definition that was allowed.
	Allowed map[string]string `json:"allowed,omitempty"`
	// Vendor is the one the member was shown when turning the server on.
	Vendor Vendor `json:"vendor,omitzero"`
	// Stopped are the tools the member stopped reading.
	Stopped []string `json:"stopped,omitempty"`
	// StoppedNotes is what the plan said of a stopped tool's call, for the member to know it by.
	StoppedNotes map[string]string `json:"stoppedNotes,omitempty"`
	// Epoch counts the withdrawals of the server's consent, ToolEpoch those of one tool's. A
	// planned call holds the count it was made under (mark), so that a withdrawal stored here alone
	// ends it, whatever becomes of the file it is in.
	Epoch     int            `json:"epoch,omitempty"`
	ToolEpoch map[string]int `json:"toolEpoch,omitempty"`
}

// mark is what a planned call of tool has to hold to be of the present consent.
func (e switchEntry) mark(tool string) string {
	return strconv.Itoa(e.Epoch) + "." + strconv.Itoa(e.ToolEpoch[tool])
}

// withdrawTool ends the planned calls of one tool.
func (e *switchEntry) withdrawTool(tool string) {
	// Bounded: past it the whole server starts anew.
	if _, ok := e.ToolEpoch[tool]; !ok && len(e.ToolEpoch) >= 2*maxAllowed {
		e.Epoch++
		e.ToolEpoch = nil
		return
	}
	if e.ToolEpoch == nil {
		e.ToolEpoch = map[string]int{}
	}
	e.ToolEpoch[tool]++
}

type switchFile struct {
	Servers map[string]switchEntry `json:"servers"`
}

// SwitchView is a server as the member turns it on or off.
type SwitchView struct {
	ServerView
	On bool `json:"on"`
	// Changed: the member had turned it on, and the server's definition is no longer that one.
	Changed bool   `json:"changed,omitempty"`
	Words   string `json:"words,omitempty"`
	// Allowed names the tools the member allowed. Whether a definition is still the allowed one is
	// seen when the server is next listed.
	Allowed []string `json:"allowed,omitempty"`
	// VendorChanged: it is on for a vendor that calls would not go to now; nothing of it is read
	// until it is turned on again.
	VendorChanged bool `json:"vendorChanged,omitempty"`
	// Stopped names the tools the member stopped.
	Stopped      []string          `json:"stopped,omitempty"`
	StoppedNotes map[string]string `json:"stoppedNotes,omitempty"`
	Calls        []PlannedView     `json:"calls,omitempty"`
	Plan         string            `json:"plan,omitempty"`
	// PlanEmpty says why the present plan reads nothing; PlanUnusable counts the reading tools the
	// model could not be given, PlanRejected its choices that are not made.
	PlanEmpty    string `json:"planEmpty,omitempty"`
	PlanUnusable int    `json:"planUnusable,omitempty"`
	PlanRejected int    `json:"planRejected,omitempty"`
}

// Errors of the member's own request about a server.
var (
	ErrWords    = errors.New("the text is too long")
	ErrNotOn    = errors.New("the server is not turned on")
	ErrToolFull = errors.New("no more tools can be allowed")
)

func (s *Service) switchPath() string { return filepath.Join(s.Dir, "servers.json") }

// loadSwitchesLocked reads the switches. As for the sources, a file that cannot be read is an
// error: writing over it would drop what the member decided.
func (s *Service) loadSwitchesLocked() (switchFile, error) {
	f := switchFile{}
	b, err := os.ReadFile(s.switchPath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return f, err
	default:
		if err := json.Unmarshal(b, &f); err != nil {
			return f, err
		}
	}
	if f.Servers == nil {
		f.Servers = map[string]switchEntry{}
	}
	return f, nil
}

// empty entries are not kept. A count of withdrawals is: starting it anew would bring back what it
// ended.
func (e switchEntry) empty() bool {
	return !e.On && e.Words == "" && len(e.Allowed) == 0 && len(e.Stopped) == 0 && e.Epoch == 0 && len(e.ToolEpoch) == 0
}

// change applies fn to one server's entry and drops an entry that holds nothing, so that taking
// back what was never given writes nothing. check, when given, is the last look before the file is
// published. Called with s.mu held.
func (s *Service) changeLocked(serverID string, check func() error, fn func(*switchEntry) error) error {
	f, err := s.loadSwitchesLocked()
	if err != nil {
		return err
	}
	e, had := f.Servers[serverID]
	if err := fn(&e); err != nil {
		return err
	}
	switch {
	case !e.empty():
		f.Servers[serverID] = e
	case had:
		delete(f.Servers, serverID)
	default:
		return nil
	}
	return writeJSONChecked(s.switchPath(), f, check)
}

func (s *Service) change(serverID string, check func() error, fn func(*switchEntry) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeLocked(serverID, check, fn)
}

// giving counts the consents in flight for one server and those taken back since.
type giving struct {
	n         int
	takenBack uint64
}

// give is taken before anything that can wait when a consent is given: stands reports, under
// s.mu, that none was taken back since. done must be called.
func (s *Service) give(serverID string) (stands func() bool, done func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.giving == nil {
		s.giving = map[string]*giving{}
	}
	g := s.giving[serverID]
	if g == nil {
		g = &giving{}
		s.giving[serverID] = g
	}
	g.n++
	since := g.takenBack
	return func() bool { return g.takenBack == since }, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if g.n--; g.n == 0 {
			delete(s.giving, serverID)
		}
	}
}

// takeBack is change for a consent taken back: fn counts the withdrawal, which is all it takes.
// The planned calls gone matches are then removed with what they answered; if that fails, the next
// read tries again.
func (s *Service) takeBack(serverID string, fn func(*switchEntry) error, gone func(Source) bool) error {
	// A decision, not only a write: a read holds its call back on the count of decisions, and asks
	// the Control Plane about the pause after its last look at the consent.
	defer sendgen.Decide()()
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.giving[serverID]; g != nil {
		g.takenBack++
	}
	if err := s.changeLocked(serverID, nil, fn); err != nil {
		return err
	}
	if err := s.dropPlannedLocked(serverID, gone); err != nil {
		s.logf("calls that are no longer read could not be removed: %v", err)
	}
	return nil
}

func validServerID(id string) bool { return id != "" && len(id) <= maxServerID }

func switchView(v ServerView, srv mcpreg.SourceServer, e switchEntry) SwitchView {
	bound := e.ServerHash == serverHash(srv.Def)
	out := SwitchView{ServerView: v, On: e.On && bound, Changed: e.On && !bound, Words: e.Words}
	for name := range e.Allowed {
		out.Allowed = append(out.Allowed, name)
	}
	slices.Sort(out.Allowed)
	out.Stopped, out.StoppedNotes = e.Stopped, e.StoppedNotes
	return out
}

// Switches lists the servers that can be turned on, with what the member decided about each.
func (s *Service) Switches() ([]SwitchView, error) {
	all, err := s.Servers()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	f, err := s.loadSwitchesLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	calls, state, counts, err := s.plannedViews(all)
	if err != nil {
		return nil, err
	}
	now, known := s.vendor()
	out := []SwitchView{}
	for _, v := range offered(all) {
		sv := switchView(v, all[v.ID], f.Servers[v.ID])
		sv.VendorChanged = sv.On && known && f.Servers[v.ID].Vendor != now
		if sv.On {
			c := counts[v.ID]
			sv.Calls, sv.Plan = calls[v.ID], state[v.ID]
			sv.PlanEmpty, sv.PlanUnusable, sv.PlanRejected = c.empty, c.unusable, c.rejected
		}
		out = append(out, sv)
	}
	return out, nil
}

// Switch turns a server on or off. On needs listed, the server as the screen named it (what its
// vendor notice was about), and to, the vendor that notice named; off needs nothing, so that it
// works for a server that is gone.
func (s *Service) Switch(serverID string, on bool, listed string, to Vendor) error {
	if !validServerID(serverID) {
		return ErrRequest
	}
	if !on {
		return s.takeBack(serverID, func(e *switchEntry) error {
			if e.On {
				e.On = false
				e.Epoch++
			}
			return nil
		},
			func(Source) bool { return true })
	}
	stands, done := s.give(serverID)
	defer done()
	if !s.allowed() {
		return Failure(ReasonTenantOff)
	}
	srv, err := s.server(serverID)
	if err != nil {
		return err
	}
	if err := parseListing(listed).changed(srv); err != nil {
		return err
	}
	hash := serverHash(srv.Def)
	if now, ok := s.vendor(); !ok || to != now {
		return ErrVendor
	}
	// The tenant switch and the sign-in the screen showed are looked at again as it is stored.
	last := func() error { return s.bound(serverID, hash, srv.SignIn) }
	err = s.change(serverID, last, func(e *switchEntry) error {
		if !stands() {
			return ErrNotOn
		}
		// What was allowed of another definition says nothing about this one.
		if e.ServerHash != hash {
			e.Allowed = nil
		}
		e.On, e.ServerHash, e.Vendor = true, hash, to
		return nil
	})
	if err == nil {
		s.replan(serverID)
	}
	return err
}

// SetWords keeps what the member wants from a server. It goes to a model's vendor with the
// server's tools, so a secret is refused.
func (s *Service) SetWords(serverID, words string) error {
	words = strings.TrimSpace(words)
	if !validServerID(serverID) {
		return ErrRequest
	}
	if utf8.RuneCountInString(words) > maxWords {
		return ErrWords
	}
	if words != "" {
		if s.Problem == nil || s.Problem(words) != "" {
			return ErrSecret
		}
		if _, err := s.server(serverID); err != nil {
			return err
		}
	}
	err := s.change(serverID, nil, func(e *switchEntry) error { e.Words = words; return nil })
	if err == nil {
		s.replan(serverID)
	}
	return err
}

// Allow lets a tool that declares nothing be read, or takes that back. listed is ToolView.Listed:
// what is allowed is the definition the member saw, which the server must still list.
func (s *Service) Allow(ctx context.Context, serverID, tool string, allow bool, listed string) error {
	if !validServerID(serverID) || tool == "" || len(tool) > 200 {
		return ErrRequest
	}
	if !allow {
		err := s.takeBack(serverID, func(e *switchEntry) error {
			if _, ok := e.Allowed[tool]; ok {
				delete(e.Allowed, tool)
				e.withdrawTool(tool)
			}
			return nil
		},
			func(x Source) bool { return x.Tool == tool && x.ReadOnly })
		if err == nil {
			s.replan(serverID)
		}
		return err
	}
	stands, done := s.give(serverID)
	defer done()
	srv, err := s.server(serverID)
	if err != nil {
		return err
	}
	seen := parseListing(listed)
	if err := seen.changed(srv); err != nil {
		return err
	}
	// Before a server is started: it must be on, as it is now.
	hash := serverHash(srv.Def)
	s.mu.Lock()
	f, err := s.loadSwitchesLocked()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if e := f.Servers[serverID]; !e.On || e.ServerHash != hash {
		return ErrNotOn
	}
	toolHash, err := s.undeclaredTool(ctx, srv, tool, seen)
	if err != nil {
		return err
	}
	// The server, its sign-in and the consent may have changed while it was listed.
	err = s.change(serverID, func() error { return s.bound(serverID, hash, srv.SignIn) }, func(e *switchEntry) error {
		if !e.On || e.ServerHash != hash || !stands() {
			return ErrNotOn
		}
		if _, ok := e.Allowed[tool]; !ok && len(e.Allowed) >= maxAllowed {
			return ErrToolFull
		}
		if e.Allowed == nil {
			e.Allowed = map[string]string{}
		}
		e.Allowed[tool] = toolHash
		return nil
	})
	if err == nil {
		s.replan(serverID)
	}
	return err
}

// undeclaredTool lists the server and gives the hash of the tool's definition, if it is the one
// listed and declares nothing.
func (s *Service) undeclaredTool(ctx context.Context, srv mcpreg.SourceServer, tool string, seen listing) (string, error) {
	_, c, done, err := s.session(ctx, srv)
	if err != nil {
		return "", Failure(reasonOf(err))
	}
	defer done()
	def, ok := c.Tool(tool)
	if !ok {
		return "", Failure(ReasonNoTool)
	}
	switch toolMode(def) {
	case ToolWrites:
		return "", Failure(ReasonWrites)
	case ToolReads:
		return "", ErrRequest // nothing to allow
	}
	b, err := canonical(def)
	if err != nil {
		return "", Failure(ReasonFailed)
	}
	hash := digest(b)
	if seen.tool != sealed("tool", hash) {
		return "", Failure(ReasonTool)
	}
	return hash, nil
}
