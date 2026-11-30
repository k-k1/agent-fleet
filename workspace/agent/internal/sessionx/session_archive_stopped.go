package sessionx

// POST /sessions/archive-stopped — archive a confirmed list of sessions, each only while it is
// still stopped (#5354).
//
// The Console previews the stopped sessions of several worktrees and the member confirms a
// selection, but any of them can be resumed between that preview and this request: by the member
// in another tab, a peer message, a usage-limit resume, a watch or a managed reconcile. The
// single archive (HandleArchiveSession) stops a running session on purpose, so a bulk tidy-up
// built on it would kill the work it was never meant to touch. Here every session is judged
// again on the Agent, under its lifecycle gate, and one that is no longer eligible is skipped and
// reported, never stopped.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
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

// archiveStoppedMaxBody bounds the body read before the names are counted: 100 slugs of at most
// 40 characters fit in well under 8 KiB.
const archiveStoppedMaxBody = 16 << 10

// archiveStoppedBudget bounds the whole request: the Control Plane reads this answer for its
// audit within 30 s (detachedAnswerBudget), and an answer that never arrives records nothing.
// Half of that leaves room for the one step the budget cannot cut short, the shelf write and
// what runs under the gate after it. Sessions the budget did not reach are skipped as
// "timeout", untouched.
var archiveStoppedBudget = 15 * time.Second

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

// sessionRunningChecked is the liveness the archive is decided on: a tmux pane, or a managed
// runtime handle that is alive. Unlike tmuxx.HasSession, a tmux that could not answer is an
// error, never "not running". A variable so tests can make a session run without tmux.
var sessionRunningChecked = func(m session.Meta) (bool, error) {
	if m.DriverKind() == session.DriverManaged && ManagedAlive(m) {
		return true, nil
	}
	live, err := tmuxx.LiveSessionNamesChecked()
	if err != nil {
		return false, err
	}
	return live[m.Name], nil
}

// writeArchiveMark is the shelf write, and dropArchivedRuntime the managed handle's drop;
// variables so a test can make the write fail and see the drop.
var (
	writeArchiveMark    = updateSessionMetaChecked
	dropArchivedRuntime = dropManagedRuntime
)

// HandleArchiveStopped (POST /sessions/archive-stopped) takes {"names": [...]} and archives each
// named session that is still stopped and eligible, in order. Always 200 once the body is valid:
// what happened to each session is in the answer.
func HandleArchiveStopped(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, archiveStoppedMaxBody))
	if err != nil {
		httpx.WriteErr(w, http.StatusRequestEntityTooLarge, "body_too_large", "the request body is too large")
		return
	}
	var req struct {
		Names []string `json:"names"`
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	// DecodeJSON reads the first JSON value only; a body with anything after it is refused
	// before any session is touched.
	if json.Unmarshal(body, &req) != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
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
		httpx.WriteErr(w, http.StatusBadRequest, "too_many_names", fmt.Sprintf("at most %d sessions per request", archiveStoppedMaxNames))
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
// process is up (lifegate, ADR 0115 decision 11.1; a managed reconcile included), so holding it
// exclusively means no start is in flight and none can begin: "not running" read inside it stays
// true through the shelf mark and the local clean-up, which therefore run inside it too. A start
// that read the meta before the mark is refused by reserveLaunch (settledSince), and the resume
// paths that run on their own refuse an archived session.
//
// What follows the mark outside the gate is what ArchiveSession also does after its mark: the
// held inputs, the graph, and the usage-limit bookings, whose deletes wait on the Control Plane.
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
	reason, err := shelveIfStopped(ctx, name)
	x.Unlock()
	switch {
	case err != nil:
		return archiveStoppedResult{Name: name, Outcome: archiveOutcomeFailed, Reason: err.Error()}
	case reason != "":
		return skip(reason)
	}
	agents.DropHeld(name, agents.DropArchived)
	dropPendingPeers(name, "archived")
	fleetgraph.RecordArchived(name, true)
	cancelArchivedResumeLater(name)
	return archiveStoppedResult{Name: name, Outcome: archiveOutcomeArchived}
}

// errLivenessTimeout is a liveness check the request's budget cut short.
var errLivenessTimeout = errors.New("timed out")

// runningWithin is sessionRunningChecked bounded by ctx. A check cut short is abandoned (it ends
// on tmux's own deadline) and answered as an error: the session is left as it is.
func runningWithin(ctx context.Context, m session.Meta) (bool, error) {
	type answer struct {
		live bool
		err  error
	}
	ch := make(chan answer, 1)
	probe := sessionRunningChecked // read once: an abandoned check outlives this call
	go func() {
		live, err := probe(m)
		ch <- answer{live, err}
	}()
	select {
	case a := <-ch:
		return a.live, a.err
	case <-ctx.Done():
		return false, errLivenessTimeout
	}
}

// awaitsMember reports whether the stopped session m still holds something the member has to
// answer: a carried exchange, a pending question, plan or permission that could not be carried,
// or an untaken handoff. An unreadable handoff file counts as pending.
func awaitsMember(m session.Meta) bool {
	sid := session.UUID(m.Dir, m.Name)
	if _, ok := status.ReadCarried(sid); ok {
		return true
	}
	if q, ok := status.ReadPendingQuestion(sid); ok && len(q) > 0 {
		return true
	}
	if p, ok := status.ReadPendingPlan(sid); ok && strings.TrimSpace(p) != "" {
		return true
	}
	if p, ok := status.ReadPendingPermission(sid); ok && strings.TrimSpace(p) != "" {
		return true
	}
	pending, err := handoffPendingChecked(m.Name)
	return pending || err != nil
}

// shelveIfStopped is the work done under the gate: the meta read again, the running check, the
// exchanges still owed to the member, the shelf mark, and the clean-up ArchiveSession does around
// its kill. It answers "" when the session was shelved, a skip reason, or an error with nothing
// written.
func shelveIfStopped(ctx context.Context, name string) (string, error) {
	m, ok := session.ReadMeta(name)
	if !ok {
		return archiveSkipNotFound, nil
	}
	if reason := archiveSkipReason(m); reason != "" {
		return reason, nil
	}
	live, err := runningWithin(ctx, m)
	switch {
	case errors.Is(err, errLivenessTimeout):
		return archiveSkipTimeout, nil
	case err != nil:
		return "", fmt.Errorf("could not tell whether the session is running: %w", err)
	case live:
		return archiveSkipLive, nil
	}
	// A session that stopped on a question and has not been listed since has it only in its
	// pending payloads: carry it first, as the single archive and the list's first stop detection
	// do, and leave the session listed whether or not that worked.
	PromoteCarriedFor(m)
	if awaitsMember(m) {
		return archiveSkipNeedsMember, nil
	}
	if ctx.Err() != nil {
		return archiveSkipTimeout, nil
	}
	skipped := ""
	cur, wrote, err := writeArchiveMark(name, func(cur *session.Meta) bool {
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
		return "", fmt.Errorf("could not shelve the session: %w", err)
	case skipped != "":
		return skipped, nil
	case !wrote:
		return archiveSkipNotFound, nil
	}
	// The clean-up ArchiveSession does before its mark, after the mark here: nothing can start the
	// session while the gate is held, and a session the write skipped keeps its state. The managed
	// handle goes too, with any input still queued in it (a runtime that died leaves its handle).
	endRouteTokens(name)
	dropArchivedRuntime(cur)
	forgetSessionCaches(name)
	status.Remove(session.UUID(cur.Dir, name))
	status.RemoveExit(name)
	return "", nil
}
