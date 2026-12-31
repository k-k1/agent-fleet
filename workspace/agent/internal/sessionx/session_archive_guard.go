package sessionx

// The conditional archive the Console's "Clear finished runs" sends for a run's parent
// (POST /sessions/{name}/archive?unless_run_child=1). The Console archives a run deepest first
// and checks its own list before each parent, but a child restored from the shelf in another tab
// after that check is not seen: archiving the parent then leaves the restored child outside any
// run. The Agent closes that window by asking again under the meta lock, which every restore's
// write also takes (updateSessionMetaChecked), so a restore lands either before the check, and
// the archive is refused, or after the shelf mark.

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// errCodeRunChildListed answers a conditional archive refused because something the run
// started below the session is still on the active list.
const errCodeRunChildListed = "run_child_listed"

// errRunChildListed is a conditional archive refused for a listed run child.
var errRunChildListed = errors.New("a session this run started below it is still listed")

// errRunChildUnknown is a conditional archive refused because the session list could not be read
// whole: a meta that cannot be read may be a listed child, so it is not taken for "none".
var errRunChildUnknown = errors.New("the session list could not be read whole")

// beforeArchiveMark is a test seam: it runs in archiveSession right before the guarded shelf mark,
// outside the meta lock.
var beforeArchiveMark func(name string)

// refuseIfRunChildListed refuses with errRunChildListed when runChildrenListed names anything.
func refuseIfRunChildListed(name string) error {
	kids, err := runChildrenListed(name)
	if err != nil {
		return fmt.Errorf("%w: %w", errRunChildUnknown, err)
	}
	if len(kids) > 0 {
		return fmt.Errorf("%w: %s", errRunChildListed, strings.Join(kids, ", "))
	}
	return nil
}

// runChildrenListed names the sessions the run started below name that are not on the shelf. A
// run's edges are origin=session with origin_session naming the parent, as the session list
// projects them through committed queue moves (projectQueueMove): the raw meta of a moved session
// keeps its launch provenance, so without the projection a child under a moved parent, or a moved
// child, is missed, and a reopened move source is taken for a run child. A member's handoff is not
// part of the run. The walk goes on through archived sessions, so a grandchild restored under an
// archived child still counts.
func runChildrenListed(name string) ([]string, error) {
	metas, unreadable, err := session.ListMetasChecked()
	if err != nil {
		return nil, err
	}
	if len(unreadable) > 0 {
		return nil, fmt.Errorf("unreadable session meta: %s", strings.Join(unreadable, ", "))
	}
	byName := make(map[string]session.Meta, len(metas))
	for _, m := range metas {
		byName[m.Name] = m
	}
	graph := session.NewQueueGraph(byName)
	kids := map[string][]session.Meta{}
	for _, m := range metas {
		p := graph.Project(m)
		if p.Origin == session.OriginSession && p.OriginSession != "" {
			kids[p.OriginSession] = append(kids[p.OriginSession], p)
		}
	}
	var out []string
	seen := map[string]bool{name: true}
	var walk func(string)
	walk = func(n string) {
		for _, c := range kids[n] {
			if seen[c.Name] {
				continue
			}
			seen[c.Name] = true
			if !c.Archived {
				out = append(out, c.Name)
			}
			walk(c.Name)
		}
	}
	walk(name)
	sort.Strings(out)
	return out, nil
}

// writeArchiveGuardErr answers a refused conditional archive: 409 for a listed run child, 503 when
// the list could not be read whole (try again).
func writeArchiveGuardErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errCoordinatorKept) {
		httpx.WriteErr(w, http.StatusConflict, "project_coordinator", err.Error())
		return
	}
	if errors.Is(err, errRunChildListed) {
		httpx.WriteErr(w, http.StatusConflict, errCodeRunChildListed, err.Error())
		return
	}
	httpx.WriteErr(w, http.StatusServiceUnavailable, "session_list_unreadable", "not archived: "+err.Error())
}

// errCoordinatorKept refuses an assistant's archive of a project's coordinator, or of a session that
// is being started as one, which could become it between the look and the stop. An archive ends the role, so
// only the member does it (ADR 0158 decision 9).
var errCoordinatorKept = errors.New("this session is, or was started to be, the coordinator of a project: only the member archives it, from the Console")

func refuseIfCoordinator(name string) error {
	if m, ok := session.ReadMeta(name); ok && refuseForCoordinator(m) != nil {
		return errCoordinatorKept
	}
	return nil
}
