package sessionx

// POST /sessions/archive-stopped — archive a confirmed list of sessions, each only while it is
// still stopped (#5354).
//
// The Console previews the stopped sessions of several worktrees and the member confirms a
// selection, but any of them can be resumed between that preview and this request: by the member
// in another tab, a peer message, a usage-limit resume or a watch. The single archive
// (HandleArchiveSession) stops a running session on purpose, so a bulk tidy-up built on it would
// kill the work it was never meant to touch. Here every session is judged again on the Agent,
// under its lifecycle gate, and one that is no longer eligible is skipped and reported, never
// stopped.

import (
	"context"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// archiveStoppedMaxNames bounds one request. The Console sends larger selections in batches.
const archiveStoppedMaxNames = 100

// archiveStoppedBudget bounds the whole request: the Control Plane reads this answer for its
// audit within 30 s (detachedAnswerBudget), and an answer that never arrives records nothing.
// Sessions the budget did not reach are skipped as "timeout", untouched.
var archiveStoppedBudget = 20 * time.Second

// archiveStoppedGateWait bounds the wait for one session's lifecycle gate. A lease held longer
// is an input or a start in progress: the session is skipped as "busy" rather than holding the
// rest of the batch, and the member can run the tidy-up again.
var archiveStoppedGateWait = 2 * time.Second

// Outcomes and skip reasons. The Console keys its wording on them, so they are stable codes.
const (
	archiveOutcomeArchived = "archived"
	archiveOutcomeSkipped  = "skipped"
	archiveOutcomeFailed   = "failed"

	archiveSkipNotFound    = "not_found"
	archiveSkipArchived    = "archived"     // already on the shelf
	archiveSkipLocked      = "locked"       // deletion lock: the member pinned it
	archiveSkipTerminal    = "terminal"     // a shell or SSM login: nothing to keep on the shelf
	archiveSkipMoving      = "moving"       // a move or a retire owns the session
	archiveSkipLive        = "live"         // running (resumed or launched since the preview)
	archiveSkipNeedsMember = "needs_member" // an unanswered exchange or an untaken handoff
	archiveSkipBusy        = "busy"         // an input or a start held the gate past the wait
	archiveSkipTimeout     = "timeout"      // the request's budget ran out before this one
)

// archiveStoppedResult is one session's outcome. Reason is a skip code, or for a failure the
// error text.
type archiveStoppedResult struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

// archiveStoppedAnswer is the whole answer. The counts repeat what Results says, so the Control
// Plane's audit and the Console's toast need not tally it.
type archiveStoppedAnswer struct {
	Results  []archiveStoppedResult `json:"results"`
	Archived int                    `json:"archived"`
	Skipped  int                    `json:"skipped"`
	Failed   int                    `json:"failed"`
}

// sessionRunning is the liveness the archive is decided on: a tmux pane, or a managed runtime
// handle. A variable so tests can make a session run without tmux.
var sessionRunning = func(m session.Meta) bool {
	return tmuxx.HasSession(session.TmuxName(m.Name)) ||
		(m.DriverKind() == session.DriverManaged && ManagedAlive(m))
}

// HandleArchiveStopped (POST /sessions/archive-stopped) takes {"names": [...]} and archives each
// named session that is still stopped and eligible, in order. Always 200 once the body is valid:
// what happened to each session is in the answer.
func HandleArchiveStopped(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Names []string `json:"names"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	names := make([]string, 0, len(req.Names))
	seen := map[string]bool{}
	for _, n := range req.Names {
		if !session.ValidName(n) {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name: "+n)
			return
		}
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		httpx.WriteErr(w, http.StatusBadRequest, "no_names", "names is required")
		return
	}
	if len(names) > archiveStoppedMaxNames {
		httpx.WriteErr(w, http.StatusBadRequest, "too_many_names", "at most 100 sessions per request")
		return
	}
	// Detached from the caller: a browser that goes away must not cut a batch off between a
	// session's shelf write and the clean-up that follows it.
	ctx, cancel := context.WithTimeout(context.Background(), archiveStoppedBudget)
	defer cancel()
	httpx.WriteJSON(w, http.StatusOK, archiveStopped(ctx, names))
}

func archiveStopped(ctx context.Context, names []string) archiveStoppedAnswer {
	out := archiveStoppedAnswer{Results: make([]archiveStoppedResult, 0, len(names))}
	for _, name := range names {
		res := archiveStoppedResult{Name: name, Outcome: archiveOutcomeSkipped, Reason: archiveSkipTimeout}
		if ctx.Err() == nil {
			res = archiveIfStopped(ctx, name)
		}
		switch res.Outcome {
		case archiveOutcomeArchived:
			out.Archived++
		case archiveOutcomeFailed:
			out.Failed++
		default:
			out.Skipped++
		}
		out.Results = append(out.Results, res)
	}
	return out
}

// archiveSkipReason is why m may not be archived by this route, "" when it may. Liveness is not
// judged here: it needs the gate held (archiveIfStopped).
func archiveSkipReason(m session.Meta) string {
	switch {
	case m.Archived:
		return archiveSkipArchived
	case m.Locked:
		return archiveSkipLocked
	case m.Kind == session.KindShell || m.Kind == session.KindSSM:
		return archiveSkipTerminal
	case m.Moving != "" || m.MovedTo != "" || m.RetiredAt != "":
		return archiveSkipMoving
	}
	return ""
}

// archiveIfStopped archives one session if, with its lifecycle gate held exclusively, it is
// stopped and eligible.
//
// Every path that starts a process on a session holds that gate shared from its checks until the
// process is up (lifegate, ADR 0115 decision 11.1). Holding it exclusively therefore means no
// start is in flight and none can begin, so "not running" read inside it stays true until the
// shelf mark is written. A start that read the meta before the mark is then refused by
// reserveLaunch (settledSince), and the resume paths that run on their own (peer delivery,
// usage-limit resume) refuse an archived session.
//
// Only the check and the mark are made under the gate. The clean-up after the mark waits on the
// Control Plane (cancelArchivedResume), and the gate held across it would hold every input to the
// session for as long.
func archiveIfStopped(ctx context.Context, name string) archiveStoppedResult {
	skip := func(reason string) archiveStoppedResult {
		return archiveStoppedResult{Name: name, Outcome: archiveOutcomeSkipped, Reason: reason}
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		return skip(archiveSkipNotFound)
	}
	if reason := archiveSkipReason(m); reason != "" {
		return skip(reason)
	}
	gctx, cancel := context.WithTimeout(ctx, archiveStoppedGateWait)
	x, err := lifegate.Lock(gctx, name)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return skip(archiveSkipTimeout)
		}
		return skip(archiveSkipBusy)
	}
	reason, err := markArchivedIfStopped(name)
	x.Unlock()
	switch {
	case err != nil:
		return archiveStoppedResult{Name: name, Outcome: archiveOutcomeFailed, Reason: err.Error()}
	case reason != "":
		return skip(reason)
	}
	cur, ok := session.ReadMeta(name)
	if !ok {
		cur = m
	}
	settleStoppedArchive(cur)
	return archiveStoppedResult{Name: name, Outcome: archiveOutcomeArchived}
}

// markArchivedIfStopped is the decision under the gate: the meta read again, the running check,
// the sessions that wait for the member, and the shelf mark. It answers a skip reason, or an
// error when the mark could not be written.
func markArchivedIfStopped(name string) (string, error) {
	m, ok := session.ReadMeta(name)
	if !ok {
		return archiveSkipNotFound, nil
	}
	if reason := archiveSkipReason(m); reason != "" {
		return reason, nil
	}
	if sessionRunning(m) {
		return archiveSkipLive, nil
	}
	// The Active view keeps these listed because the member still owes them something; the
	// shelf would hide it.
	if _, carried := status.ReadCarried(session.UUID(m.Dir, m.Name)); carried || handoffPending(name) {
		return archiveSkipNeedsMember, nil
	}
	skipped := ""
	_, wrote, err := updateSessionMetaChecked(name, func(cur *session.Meta) bool {
		// Judged once more on the meta the write starts from: a lock or a move set since the
		// read above wins over the archive.
		if skipped = archiveSkipReason(*cur); skipped != "" {
			return false
		}
		markArchived(cur)
		cur.StopAfterTurnAt = "" // the arm is consumed by folding away, as in ArchiveSession
		return true
	})
	switch {
	case err != nil:
		return "", err
	case skipped != "":
		return skipped, nil
	case !wrote:
		return archiveSkipNotFound, nil
	}
	return "", nil
}

// settleStoppedArchive is the part of ArchiveSession that follows the shelf mark, for a session
// that was not running: nothing to kill, no run to end in the graph.
func settleStoppedArchive(m session.Meta) {
	name := m.Name
	endRouteTokens(name)
	forgetSessionCaches(name)
	status.Remove(session.UUID(m.Dir, name))
	status.RemoveExit(name)
	agents.DropHeld(name, agents.DropArchived)
	dropPendingPeers(name, "archived")
	fleetgraph.RecordArchived(name, true)
	cancelArchivedResume(name)
}
