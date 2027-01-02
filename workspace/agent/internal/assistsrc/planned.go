package assistsrc

// Reads that follow the reading plan (ADR 0159 decision 7). A planned call is stored as a Source,
// so the read, the results and the records are those of a saved source. It has a file of its own:
// an Agent without the switches must not read one.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// maxPlannedCalls is how many planned calls of all servers are read, each server's first ones
// before any server's second.
const maxPlannedCalls = 10

var (
	// joinEdits is how long after the member's last change of a server its plan is made, so that
	// changes made one after another make one call.
	joinEdits = 3 * time.Second
	// planTimeout bounds one plan made by itself after a change.
	planTimeout = 5 * time.Minute
	// planWait is how often a press looks whether the plan being made is there.
	planWait = 500 * time.Millisecond
)

// Vendor is whose model the server's tools, the member's words and what is read go to.
type Vendor struct {
	Kind  string `json:"kind"`
	Route string `json:"route"`
}

func (v Vendor) whole() bool { return v.Kind != "" && v.Route != "" }

// ErrVendor: the vendor the member was shown is not the one a call would go to.
var ErrVendor = errors.New("the model's vendor is not the one that was shown")

// What the screen says of a server's plan, "" when there is nothing to say.
const (
	PlanStatePlanning = "planning"
	PlanStateGuard    = string(PlanLate)
	PlanStateToday    = string(PlanDone)
	PlanStateFailed   = "failed"
	PlanStateUnfit    = "unfit"
)

// Why a plan has no calls.
const (
	EmptyChoseNone  = "chose_none"
	EmptyNoReadTool = "no_read_tool"
	EmptyUnusable   = "unusable"
)

// planCounts is what a stored plan says of itself beside its calls.
type planCounts struct {
	empty              string
	unusable, rejected int
}

func countsOf(p ServerPlan) planCounts {
	c := planCounts{unusable: p.Unusable, rejected: p.Rejected}
	switch {
	case len(p.Calls) > 0 || p.Rule < planRule:
	case p.Usable > 0:
		c.empty = EmptyChoseNone
	case p.Unusable > 0:
		c.empty = EmptyUnusable
	default:
		c.empty = EmptyNoReadTool
	}
	return c
}

// vendor is where a call would go now; ok is false while that cannot be told.
func (s *Service) vendor() (Vendor, bool) {
	if s.Vendor == nil {
		return Vendor{}, false
	}
	v, ok := s.Vendor()
	return v, ok && v.whole()
}

func (s *Service) plannedPath() string { return filepath.Join(s.Dir, "planned.json") }

// standingLocked are the ids of the sources of f that may be read and used now. A planned one needs
// to be a call of its server's present plan, the server on as it was planned, the vendor of the
// plan and of the consent to be the one in use (unknown is not), its tool neither stopped nor, for
// one that declares nothing, taken back, and a place among the first maxPlannedCalls. A call that
// is stopped, or whose server is not in servers as it was planned, takes no place: it is not read,
// and readOne says why. One saved by hand is replaced for good once its server has had a plan.
func (s *Service) standingLocked(f file, servers map[string]mcpreg.SourceServer) (map[string]bool, error) {
	out, _, err := s.seatedLocked(f, servers)
	return out, err
}

// seatedLocked is standingLocked with the planned calls that hold one of the places: only those
// may be sent.
func (s *Service) seatedLocked(f file, servers map[string]mcpreg.SourceServer) (out, seated map[string]bool, _ error) {
	switches, err := s.loadSwitchesLocked()
	if err != nil {
		return nil, nil, err
	}
	plans, err := s.loadPlansLocked()
	if err != nil {
		return nil, nil, err
	}
	now, known := s.vendor()
	out, seated = map[string]bool{}, map[string]bool{}
	var planned []Source
	for _, x := range f.Sources {
		e := switches.Servers[x.ServerID]
		if !x.Planned {
			if _, has := plans.Servers[x.ServerID]; !has {
				out[x.ID] = true
			}
			continue
		}
		plan := plans.Servers[x.ServerID]
		switch {
		case !e.On || e.ServerHash != x.ServerHash || slices.Contains(e.Stopped, x.Tool) || x.Consent != e.mark(x.Tool):
		case !known || e.Vendor != now || plan.Vendor != now || x.Vendor != now:
		case plan.ServerHash != x.ServerHash || plan.SignIn != x.SignIn || !slices.ContainsFunc(plan.Calls, x.is):
		case x.ReadOnly && e.Allowed[x.Tool] != x.ToolHash:
		default:
			planned = append(planned, x)
		}
	}
	slices.SortStableFunc(planned, func(a, b Source) int {
		return cmp.Or(cmp.Compare(a.Order, b.Order), strings.Compare(a.ServerID, b.ServerID))
	})
	places := maxPlannedCalls
	for _, x := range planned {
		srv, ok := servers[x.ServerID]
		switch {
		case x.Stopped != "" || !ok || serverHash(srv.Def) != x.ServerHash || srv.SignIn != x.SignIn:
			out[x.ID] = true
		case places > 0:
			out[x.ID], seated[x.ID] = true, true
			places--
		}
	}
	return out, seated, nil
}

func (s *Service) stands(id string) bool {
	servers, err := s.Servers()
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return false
	}
	ok, err := s.standingLocked(f, servers)
	return err == nil && ok[id]
}

// is reports whether the planned source x is the call c.
func (x Source) is(c PlannedCall) bool {
	return x.Tool == c.Tool && bytes.Equal(x.Args, c.Args) && x.ToolHash == c.ToolHash && x.ReadOnly == c.ReadOnly
}

// syncPlannedLocked makes the planned sources of serverID those of plan that the member lets be
// read. A call that did not change keeps its save, and with it its record keys and its state. It
// is also what repairs a file that was left behind the plan.
func (s *Service) syncPlannedLocked(serverID, name string, e switchEntry, plan ServerPlan) error {
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	var had, rest []Source
	for _, x := range f.Sources {
		if x.Planned && x.ServerID == serverID {
			had = append(had, x)
		} else {
			rest = append(rest, x)
		}
	}
	for i, c := range plan.Calls {
		if !e.On || slices.Contains(e.Stopped, c.Tool) || c.ReadOnly && e.Allowed[c.Tool] != c.ToolHash {
			continue
		}
		src := Source{ID: newID(), ServerID: serverID, Server: name, Tool: c.Tool, Args: c.Args, ReadOnly: c.ReadOnly,
			SavedAt: s.now().UnixNano(), ServerHash: plan.ServerHash, SignIn: plan.SignIn, ToolHash: c.ToolHash,
			Planned: true, Vendor: plan.Vendor, Consent: e.mark(c.Tool)}
		if j := slices.IndexFunc(had, func(x Source) bool {
			return x.is(c) && x.ServerHash == plan.ServerHash && x.SignIn == plan.SignIn && x.Vendor == plan.Vendor && x.Consent == e.mark(c.Tool)
		}); j >= 0 {
			src = had[j]
			had = slices.Delete(had, j, j+1)
		}
		src.Order = i
		rest = append(rest, src)
	}
	f.Sources = rest
	if err := s.saveLocked(f); err != nil {
		return err
	}
	for _, x := range had {
		s.dropResult(x.ID)
	}
	return nil
}

// dropPlannedLocked forgets the planned calls of a server that gone matches, with what they
// answered. A read in flight then has nowhere to put its answer, and a consent given again starts
// from a new one.
func (s *Service) dropPlannedLocked(serverID string, gone func(Source) bool) error {
	f, err := s.loadLocked()
	if err != nil {
		return err
	}
	var dropped []string
	f.Sources = slices.DeleteFunc(f.Sources, func(x Source) bool {
		if !x.Planned || x.ServerID != serverID || !gone(x) {
			return false
		}
		dropped = append(dropped, x.ID)
		return true
	})
	if len(dropped) == 0 {
		return nil
	}
	if err := s.saveLocked(f); err != nil {
		return err
	}
	for _, id := range dropped {
		s.dropResult(id)
	}
	return nil
}

// planJob is the plan of one server that the member's changes asked for.
type planJob struct {
	timer *time.Timer
	asked int64
}

// replan plans serverID shortly, joining the changes made until then.
func (s *Service) replan(serverID string) { s.replanAsked(serverID, s.now().UnixNano()) }

// replanAsked is replan for what the member asked at asked.
func (s *Service) replanAsked(serverID string, asked int64) {
	if s.Write == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jobs == nil {
		s.jobs = map[string]*planJob{}
	}
	if j := s.jobs[serverID]; j != nil && j.timer.Stop() {
		j.asked = max(j.asked, asked)
		j.timer.Reset(joinEdits)
		return
	}
	j := &planJob{asked: asked}
	s.jobs[serverID] = j
	j.timer = time.AfterFunc(joinEdits, func() {
		s.mu.Lock()
		latest, asked := s.jobs[serverID] == j, j.asked
		if latest {
			delete(s.jobs, serverID)
		}
		s.mu.Unlock()
		if !latest {
			return // a later change has its own
		}
		ctx, cancel := context.WithTimeout(context.Background(), planTimeout)
		defer cancel()
		if s.planNow(ctx, serverID, true, asked, nil) {
			s.replanAsked(serverID, asked) // the one being made may not have this change
		}
	})
}

// planNow makes the plan of one server if it has to, and keeps what the screen says of it.
// busy is true when another plan of the server was being made, so this one was not.
func (s *Service) planNow(ctx context.Context, serverID string, byMember bool, asked int64, paused func() bool) (busy bool) {
	s.mu.Lock()
	_, pending := s.jobs[serverID]
	s.mu.Unlock()
	// Not of settings the member is still changing.
	if s.Write == nil || !byMember && pending {
		return false
	}
	language := ""
	if s.Language != nil {
		language = s.Language()
	}
	outcome, err := s.Plan(ctx, PlanRequest{ServerID: serverID, ByMember: byMember, Asked: asked, Language: language, Paused: paused, Write: s.Write(byMember)})
	state := ""
	var why Failure
	switch {
	case errors.As(err, &why) && why == ReasonBusy:
		return true
	case errors.Is(err, ErrNotOn), errors.Is(err, ErrStale), errors.As(err, &why) && why == ReasonDailyPaused:
		return false
	case err != nil:
		s.logf("the plan of a server was not made: %v", err)
		state = PlanStateFailed
		if errors.Is(err, errPlanUnfit) {
			state = PlanStateUnfit
		}
	case outcome == PlanLate:
		state = PlanStateGuard
	case outcome == PlanDone:
		state = PlanStateToday
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.planState == nil {
		s.planState = map[string]string{}
	}
	s.planState[serverID] = state
	return false
}

// syncPlans brings the plans of the servers that are on up to date before a read: a changed tool or
// sign-in makes a new one, at most once a day by itself. daily leaves out the servers that are read
// only on Refresh, which are not to be started. For a press (not daily), a server without a plan, or
// with an empty one of an earlier rule, is planned as the member's own doing, and a plan being made
// is waited for, so that the read that follows has it.
func (s *Service) syncPlans(ctx context.Context, daily bool, paused func() bool) {
	if s.Write == nil || !s.allowed() {
		return
	}
	servers, err := s.Servers()
	if err != nil {
		return
	}
	s.mu.Lock()
	f, err := s.loadSwitchesLocked()
	s.mu.Unlock()
	if err != nil {
		s.logf("the switches could not be read: %v", err)
		return
	}
	s.mu.Lock()
	plans, err := s.loadPlansLocked()
	s.mu.Unlock()
	if err != nil {
		s.logf("the plans could not be read: %v", err)
		return
	}
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for _, id := range slices.Sorted(maps.Keys(f.Servers)) {
		srv, ok := servers[id]
		if !f.Servers[id].On || !ok || daily && refreshOnly(srv.Def) != "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			plan, has := plans.Servers[id]
			byMember := !daily && (!has || len(plan.Calls) == 0 && plan.Rule < planRule)
			for s.planNow(ctx, id, byMember, 0, paused) && !daily {
				select {
				case <-ctx.Done():
					return
				case <-time.After(planWait):
				}
			}
		}()
	}
	wg.Wait()
}

// HasWork reports whether there is anything to read: a source saved by hand or a server turned on.
func (s *Service) HasWork() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return false, err
	}
	switches, err := s.loadSwitchesLocked()
	if err != nil {
		return false, err
	}
	on := func(e switchEntry) bool { return e.On }
	return len(f.Sources) > 0 || slices.ContainsFunc(slices.Collect(maps.Values(switches.Servers)), on), nil
}

// StopTool stops the reading of one tool of a server, which is then not planned again, or lets it
// be planned again.
func (s *Service) StopTool(serverID, tool string, stop bool) error {
	if !validServerID(serverID) || tool == "" || len(tool) > 200 {
		return ErrRequest
	}
	set := func(e *switchEntry) error {
		has := slices.Contains(e.Stopped, tool)
		switch {
		case stop && !has && len(e.Stopped) >= maxAllowed:
			return ErrToolFull
		case stop && !has:
			e.Stopped = append(e.Stopped, tool)
			// The plan made next has nothing of this tool, so its line is kept here.
			plans, err := s.loadPlansLocked()
			if err != nil {
				return err
			}
			for _, c := range plans.Servers[serverID].Calls {
				if c.Tool == tool && c.Note != "" {
					if e.StoppedNotes == nil {
						e.StoppedNotes = map[string]string{}
					}
					e.StoppedNotes[tool] = c.Note
					break
				}
			}
			e.withdrawTool(tool)
			slices.Sort(e.Stopped)
		case !stop:
			e.Stopped = slices.DeleteFunc(e.Stopped, func(x string) bool { return x == tool })
			delete(e.StoppedNotes, tool)
		}
		return nil
	}
	var err error
	if stop {
		// Only of a server there is: nothing is kept about a name that is none.
		if _, err := s.server(serverID); err != nil {
			return err
		}
		err = s.takeBack(serverID, set, func(x Source) bool { return x.Tool == tool })
	} else {
		err = s.change(serverID, nil, set)
	}
	if err == nil {
		s.replan(serverID)
	}
	return err
}

// PlannedView is one call of a server's plan as the member sees it.
type PlannedView struct {
	Tool string `json:"tool"`
	// ArgsText is the arguments as the Agent holds them, placeholders unfilled.
	ArgsText string `json:"argsText"`
	// Note is the model's one line about the call.
	Note    string `json:"note,omitempty"`
	LastRun int64  `json:"lastRun,omitempty"` // unix seconds
	Last    string `json:"last,omitempty"`
	Stopped string `json:"stopped,omitempty"`
	// Waiting: it is not read now, for the limit of calls in all or for a consent that is not there.
	Waiting bool `json:"waiting,omitempty"`
}

// plannedViews are the planned calls of every server.
func (s *Service) plannedViews(servers map[string]mcpreg.SourceServer) (map[string][]PlannedView, map[string]string, map[string]planCounts, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, nil, nil, err
	}
	plans, err := s.loadPlansLocked()
	if err != nil {
		return nil, nil, nil, err
	}
	standing, err := s.standingLocked(f, servers)
	if err != nil {
		return nil, nil, nil, err
	}
	slices.SortStableFunc(f.Sources, func(a, b Source) int { return cmp.Compare(a.Order, b.Order) })
	out := map[string][]PlannedView{}
	for _, x := range f.Sources {
		if !x.Planned {
			continue
		}
		v := PlannedView{Tool: x.Tool, ArgsText: string(x.Args), Last: x.Last, Stopped: x.Stopped, Waiting: !standing[x.ID]}
		for _, c := range plans.Servers[x.ServerID].Calls {
			if c.Tool == x.Tool && bytes.Equal(c.Args, x.Args) {
				v.Note = c.Note
			}
		}
		if x.LastRun != 0 {
			v.LastRun = time.Unix(0, x.LastRun).Unix()
		}
		out[x.ServerID] = append(out[x.ServerID], v)
	}
	state := maps.Clone(s.planState)
	if state == nil {
		state = map[string]string{}
	}
	for id := range s.jobs {
		state[id] = PlanStatePlanning
	}
	for id := range s.planning {
		state[id] = PlanStatePlanning
	}
	counts := map[string]planCounts{}
	for id, p := range plans.Servers {
		// Only of a plan made for the server as it is now.
		if srv, ok := servers[id]; ok && p.ServerHash == serverHash(srv.Def) && p.SignIn == srv.SignIn {
			counts[id] = countsOf(p)
		}
	}
	return out, state, counts, nil
}

// fitsToday reports whether args, as they are about to be sent, fit the input schema of the tool's definition.
func (s *Service) fitsToday(def json.RawMessage, args json.RawMessage) bool {
	var d struct {
		InputSchema json.RawMessage `json:"inputSchema"`
	}
	if json.Unmarshal(def, &d) != nil {
		return false
	}
	t := planTool{InputSchema: d.InputSchema}
	return t.compile() && fits(t, args)
}

// purgeLocked removes planned calls whose consent was withdrawn and that are still there.
func (s *Service) purgeLocked() error {
	switches, err := s.loadSwitchesLocked()
	if err != nil {
		return err
	}
	for id, e := range switches.Servers {
		if err := s.dropPlannedLocked(id, func(x Source) bool { return x.Consent != e.mark(x.Tool) }); err != nil {
			return err
		}
	}
	return nil
}
