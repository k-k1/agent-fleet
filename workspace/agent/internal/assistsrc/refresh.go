package assistsrc

// The reads without a press on each source: Refresh and the daily run.

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// What became of one source in a read.
const (
	StatusRead    = "read"
	StatusSkipped = "skipped"
	StatusFailed  = "failed"
	StatusStopped = "stopped"
)

// parallel is how many sources are read at once, so that one that hangs does not hold the rest.
const parallel = 4

// Outcome is what a read did with one source.
type Outcome struct {
	SourceID string `json:"sourceId"`
	Server   string `json:"server"`
	Tool     string `json:"tool"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	// Mark names the stored result this read stands for (Item.Mark), empty where there is none.
	Mark string `json:"-"`
}

// Refresh reads every source that is not stopped, for the member's press on Refresh.
func (s *Service) Refresh(ctx context.Context) ([]Outcome, error) { return s.readAll(ctx, false, nil) }

// Daily is the daily run's read: Refresh without the sources that run only on Refresh. paused is
// the member's pause on what the Assistant starts by itself (ADR 0159 decision 12), asked before
// each source and again right before its tools/call, which a slow server can be long in coming to;
// nil means never paused.
func (s *Service) Daily(ctx context.Context, paused func() bool) ([]Outcome, error) {
	return s.readAll(ctx, true, paused)
}

func (s *Service) readAll(ctx context.Context, daily bool, paused func() bool) ([]Outcome, error) {
	s.syncPlans(ctx, daily, paused)
	servers, err := s.Servers()
	if err != nil {
		servers = nil // readOne says what could not be read
	}
	s.mu.Lock()
	if perr := s.purgeLocked(); perr != nil {
		s.logf("calls that are no longer read could not be removed: %v", perr)
	}
	f, err := s.loadLocked()
	var standing, seated map[string]bool
	if err == nil {
		// Once for the whole read: a place that comes free in it is taken by the next one.
		standing, seated, err = s.seatedLocked(f, servers)
	}
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	f.Sources = slices.DeleteFunc(f.Sources, func(x Source) bool { return !standing[x.ID] })
	out := make([]Outcome, len(f.Sources))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, src := range f.Sources {
		out[i] = Outcome{SourceID: src.ID, Server: src.Server, Tool: src.Tool}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if paused != nil && paused() {
				out[i].Status, out[i].Reason = StatusSkipped, ReasonDailyPaused
				return
			}
			out[i].Status, out[i].Reason, out[i].Mark = s.readOne(ctx, src, daily, paused, !src.Planned || seated[src.ID])
		}()
	}
	wg.Wait()
	return out, nil
}

// readOne reads src, unless it is stopped, not for this kind of run or not due.
func (s *Service) readOne(ctx context.Context, src Source, daily bool, paused func() bool, seated bool) (status, reason, mark string) {
	if src.Stopped != "" {
		return StatusStopped, src.Stopped, ""
	}
	if !s.allowed() {
		return StatusSkipped, ReasonTenantOff, ""
	}
	servers, err := s.Servers()
	if err != nil {
		return StatusSkipped, ReasonFailed, ""
	}
	srv, ok := servers[src.ServerID]
	if !ok {
		// Gone, switched off or signed out. Not stopped: it may come back as it was, and the
		// comparison below then decides.
		return StatusSkipped, ReasonUnavailable, ""
	}
	if daily {
		if why := refreshOnly(srv.Def); why != "" {
			return StatusSkipped, why, ""
		}
	}
	// Compared before anything is sent: a changed server is not even connected to.
	if serverHash(srv.Def) != src.ServerHash {
		return s.unread(s.stop(src, ReasonServer))
	}
	if srv.SignIn != src.SignIn {
		return s.unread(s.stop(src, ReasonSignIn))
	}
	// After the checks above, which say why one without a place is not read.
	if !seated {
		return StatusSkipped, ReasonBusy, ""
	}
	if why, last := s.claim(src); why != "" {
		return StatusSkipped, why, last
	}
	defer s.release(src.ID)

	args, err := dated(src.Args, s.now(), s.Zone())
	if err != nil {
		return s.unread(s.failed(src, ReasonFailed))
	}
	a, err := s.read(ctx, srv, src.Tool, args, func(def json.RawMessage) error {
		b, err := canonical(def)
		if err != nil || digest(b) != src.ToolHash {
			return Failure(ReasonTool)
		}
		// A planned call was checked with the dates of the day it was planned: again with the very
		// arguments that are to be sent.
		if src.Planned && !s.fitsToday(def, args) {
			return Failure(ReasonFailed)
		}
		return allowedMode(toolMode(def), src.ReadOnly)
	}, func(cctx context.Context) error {
		// What can wait first, the registry and the switch as the last look at a file, the Control
		// Plane (paused, of the daily run) last, and after its answer only the count of what was
		// decided here meanwhile. A change of the registry or the sign-in at the moment of that
		// call is not seen (ADR 0159's note).
		decided, err := sendgen.Decisions(cctx) // within the time of the call
		if err != nil {
			return Failure(ReasonBusy)
		}
		// The server may have been long in listing its tools: the call is for the save claimed.
		if !s.stillSaved(src) || !s.stands(src.ID) {
			return Failure(ReasonBusy)
		}
		if err := s.bound(src.ServerID, src.ServerHash, src.SignIn); err != nil {
			return err
		}
		if paused != nil && paused() {
			return Failure(ReasonDailyPaused)
		}
		if !decided.Stayed() {
			return Failure(ReasonBusy)
		}
		return nil
	})
	// The definition or the sign-in may have moved while the call ran: its answer is then not
	// this source's, and a failure is not the server's.
	if moved := s.same(src.ServerID, src.ServerHash, src.SignIn); moved != nil &&
		(err == nil || reasonOf(moved) == ReasonServer || reasonOf(moved) == ReasonSignIn) {
		err = moved
	}
	if err != nil {
		return s.unread(s.ended(ctx, src, reasonOf(err)))
	}
	keyedBy, recs, truncated := records(identity(src.ServerID, src.Tool, src.Args), a)
	res := Result{SourceID: src.ID, SavedAt: src.SavedAt, ReadAt: s.now().Unix(), Text: a.Text,
		Structured: a.Structured, Gen: rand.Text(), KeyedBy: keyedBy, Records: recs, Truncated: truncated}
	kept, err := s.update(src, func(x *Source) error {
		// Under the lock a consent is taken back under: an answer that comes after it is dropped.
		if x.Planned {
			f, err := s.loadLocked()
			if err != nil {
				return err
			}
			servers, err := s.Servers()
			if err != nil {
				return err
			}
			if standing, err := s.standingLocked(f, servers); err != nil || !standing[x.ID] {
				return cmp.Or(err, error(Failure(ReasonBusy)))
			}
		}
		x.Fails, x.Last, x.LastMark = 0, "", res.mark()
		return writeJSONChecked(s.resultPath(x.ID, x.SavedAt), res, func() error {
			_, err := s.current(x.ServerID, x.ServerHash, x.SignIn)
			return err
		})
	})
	var why Failure
	switch {
	case errors.As(err, &why):
		return s.unread(s.ended(ctx, src, string(why)))
	case err != nil:
		s.logf("a result could not be saved: %v", err)
		return StatusFailed, ReasonFailed, ""
	case !kept:
		return StatusSkipped, ReasonBusy, ""
	}
	return StatusRead, "", res.mark()
}

// unread is a status and reason of a read that left no result to name.
func (s *Service) unread(status, reason string) (string, string, string) { return status, reason, "" }

// ended is what a read of src that gave no result leaves behind.
func (s *Service) ended(ctx context.Context, src Source, why string) (string, string) {
	switch why {
	case ReasonTool, ReasonNoTool, ReasonWrites, ReasonUndeclared, ReasonServer, ReasonSignIn:
		return s.stop(src, why)
	case ReasonTenantOff, ReasonUnavailable, ReasonDailyPaused, ReasonBusy:
		return StatusSkipped, why
	}
	if ctx.Err() != nil {
		return StatusSkipped, why // the caller gave up, which says nothing about the server
	}
	return s.failed(src, why)
}

// claim marks src as being read and notes the time, or says why it is not to be read now. For one read
// too recently, last is the mark of what that attempt left.
func (s *Service) claim(src Source) (why, last string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reading[src.ID] {
		return ReasonBusy, ""
	}
	f, err := s.loadLocked()
	if err != nil {
		return ReasonFailed, ""
	}
	i := f.index(src.ID)
	if i < 0 || f.Sources[i].SavedAt != src.SavedAt {
		return ReasonBusy, ""
	}
	now := s.now()
	if last := f.Sources[i].LastRun; last != 0 && now.Sub(time.Unix(0, last)) < minInterval && now.UnixNano() >= last {
		return ReasonTooSoon, f.Sources[i].LastMark
	}
	f.Sources[i].LastRun, f.Sources[i].LastMark = now.UnixNano(), ""
	if err := s.saveLocked(f); err != nil {
		return ReasonFailed, ""
	}
	if s.reading == nil {
		s.reading = map[string]bool{}
	}
	s.reading[src.ID] = true
	return "", ""
}

func (s *Service) release(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.reading, id)
}

// stillSaved reports whether the save of src is still there to be read.
func (s *Service) stillSaved(src Source) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return false
	}
	i := f.index(src.ID)
	return i >= 0 && f.Sources[i].SavedAt == src.SavedAt && f.Sources[i].Stopped == ""
}

// update changes the stored source, unless it was deleted or saved again since src was read.
func (s *Service) update(src Source, change func(*Source) error) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return false, err
	}
	i := f.index(src.ID)
	if i < 0 || f.Sources[i].SavedAt != src.SavedAt {
		return false, nil
	}
	if err := change(&f.Sources[i]); err != nil {
		return false, err
	}
	return true, s.saveLocked(f)
}

// stop ends a source until the member runs it by hand and saves it again, and drops its result.
func (s *Service) stop(src Source, why string) (string, string) {
	if _, err := s.update(src, func(x *Source) error {
		x.Stopped, x.Last = why, why
		s.dropResult(x.ID)
		return nil
	}); err != nil {
		s.logf("a source could not be stopped: %v", err)
	}
	return StatusStopped, why
}

// failed counts a failed call; the fifth in a row pauses the source.
func (s *Service) failed(src Source, why string) (string, string) {
	status, reason := StatusFailed, why
	if _, err := s.update(src, func(x *Source) error {
		x.Fails++
		x.Last = why
		if x.Fails >= maxFailures {
			x.Stopped = ReasonPaused
			status, reason = StatusStopped, ReasonPaused
			s.dropResult(x.ID)
		}
		return nil
	}); err != nil {
		s.logf("a failure could not be counted: %v", err)
	}
	return status, reason
}

// View is a source as the Console shows it. It never holds a result.
type View struct {
	ID       string          `json:"id"`
	ServerID string          `json:"serverId"`
	Server   string          `json:"server"`
	Tool     string          `json:"tool"`
	SavedAt  int64           `json:"savedAt"`
	Args     json.RawMessage `json:"args"`
	// ArgsText is Args as a string, for a browser that would round a long number of it.
	ArgsText string `json:"argsText"`
	ReadOnly bool   `json:"readOnly,omitempty"`
	Stopped  string `json:"stopped,omitempty"`
	Last     string `json:"last,omitempty"`
	LastRun  int64  `json:"lastRun,omitempty"` // unix seconds
	// RefreshOnly is why the source never runs in the daily run.
	RefreshOnly string `json:"refreshOnly,omitempty"`
}

func view(x Source, d mcpreg.ServerDef) View {
	v := View{ID: x.ID, ServerID: x.ServerID, Server: x.Server, Tool: x.Tool, SavedAt: x.SavedAt, Args: x.Args, ArgsText: string(x.Args), ReadOnly: x.ReadOnly,
		Stopped: x.Stopped, Last: x.Last, RefreshOnly: refreshOnly(d)}
	if x.LastRun != 0 {
		v.LastRun = time.Unix(0, x.LastRun).Unix()
	}
	return v
}

// shown is the sources as the Console lists them. A source that was only run by hand shows that
// run's time as its last reading.
func (s *Service) shown(servers map[string]mcpreg.SourceServer) ([]View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	out := []View{}
	for _, x := range f.byHand() {
		v := view(x, servers[x.ServerID].Def)
		if v.LastRun == 0 {
			var r Result
			if b, err := os.ReadFile(s.resultPath(x.ID, x.SavedAt)); err == nil && json.Unmarshal(b, &r) == nil {
				v.LastRun = r.ReadAt
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// List is the saved sources. A source whose server is not there has no RefreshOnly.
func (s *Service) List() ([]View, error) {
	s.mu.Lock()
	f, err := s.loadLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	servers, err := s.Servers()
	if err != nil {
		return nil, err
	}
	out := []View{}
	for _, x := range f.byHand() {
		out = append(out, view(x, servers[x.ServerID].Def))
	}
	return out, nil
}

// Results is the latest result of every source that may still be used: none while the tenant
// switch is off, and none of a source that is stopped or whose server or sign-in changed.
func (s *Service) Results() ([]Result, error) {
	if !s.allowed() {
		return nil, nil
	}
	servers, err := s.Servers()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	usable := func(servers map[string]mcpreg.SourceServer, x Source) bool {
		srv, ok := servers[x.ServerID]
		return x.Stopped == "" && ok && serverHash(srv.Def) == x.ServerHash && srv.SignIn == x.SignIn
	}
	standing, err := s.standingLocked(f, servers)
	if err != nil {
		return nil, err
	}
	var read []Result
	var of []Source
	for _, x := range f.Sources {
		if !standing[x.ID] || !usable(servers, x) {
			continue
		}
		b, err := os.ReadFile(s.resultPath(x.ID, x.SavedAt))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var r Result
		if err := json.Unmarshal(b, &r); err != nil || r.SavedAt != x.SavedAt {
			continue
		}
		read, of = append(read, r), append(of, x)
	}
	// Asked again with the results in hand: reading them takes long enough for a switch or a
	// sign-in to change.
	if servers, err = s.Servers(); err != nil {
		return nil, err
	}
	if !s.allowed() {
		return nil, nil
	}
	if standing, err = s.standingLocked(f, servers); err != nil {
		return nil, err
	}
	var out []Result
	for i, r := range read {
		if standing[of[i].ID] && usable(servers, of[i]) {
			out = append(out, r)
		}
	}
	return out, nil
}
