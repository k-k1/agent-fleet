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
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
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
	archiveSkipMoving      = "moving"       // a move, a route switch or a retire owns the session
	archiveSkipLive        = "live"         // running (resumed or launched since the preview)
	archiveSkipNeedsMember = "needs_member" // an unanswered exchange or an untaken handoff
	archiveSkipUnverified  = "unverified"   // stop cannot be proven: a paneless runner or a Managed slot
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

// stopUnprovable reports a session whose stop cannot be proven from here, so it is left alone: a
// Terminal slot whose turn can outlive its pane (agents.PanelessRunner), and every Managed slot.
// A Managed slot's work runs in a runtime the Agent only holds a handle to: a halt drops the
// handle without confirming the runtime stopped the turn (OpenCode's abort on its shared serve is
// best effort), and after an Agent crash the registry is empty while such a runtime may still run
// it. Neither the handle nor the meta proves the work ended. A variable so a test can stand in
// for the kind.
var stopUnprovable = func(m session.Meta) bool {
	if m.DriverKind() == session.DriverManaged {
		_, ok := managedRuntimeOf(m.Kind)
		return ok
	}
	pr, ok := AgentOf(m.Kind).(agents.PanelessRunner)
	return ok && pr.RunsWithoutPane(m)
}

// writeArchiveMark is the shelf write; a variable so a test can make it fail.
var writeArchiveMark = updateSessionMetaChecked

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
// process is up (lifegate, ADR 0115 decision 11.1; a managed reconcile and a handoff proposal
// included), so holding it exclusively means no start is in flight and none can begin: "not
// running" read inside it stays true through the shelf mark and the local clean-up, which
// therefore run inside it too. A start that read the meta before the mark is refused by
// reserveLaunch (settledSince), one that reads it after by HandleStartSession, and the resume
// paths that run on their own refuse an archived session.
//
// The held inputs and the graph row are dropped inside the gate too, so a restore, which takes
// the gate exclusively, never has them applied to it (shelf_gate.go). Only the usage-limit
// bookings are cancelled outside it (cancelShelvedBookings), as ArchiveSession does.
func archiveIfStopped(ctx context.Context, name string) archiveStoppedResult {
	return archiveUnderGate(ctx, name, "")
}

// archiveUnderGate is archiveIfStopped, also for the parent that asks for its own child
// (session_archive_child.go); parent is "" for the member's request.
func archiveUnderGate(ctx context.Context, name, parent string) archiveStoppedResult {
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
	reason, err := shelveIfStopped(ctx, name, parent)
	if err == nil && reason == "" {
		dropShelvedInputs(name)
	}
	x.Unlock()
	switch {
	case err != nil:
		return archiveStoppedResult{Name: name, Outcome: archiveOutcomeFailed, Reason: err.Error()}
	case reason != "":
		return skip(reason)
	}
	cancelShelvedBookings(ctx, name)
	return archiveStoppedResult{Name: name, Outcome: archiveOutcomeArchived}
}

// pendingForArchive reports whether the stopped session holds an exchange it was folded on that
// the list has not carried yet: the pending files a hook-driven kind writes, or what the kind's
// ModalReporter peeks at. It only reads. Carrying it is left to the list's stop detection, which
// sees the session still listed, so a check the budget abandons has nothing left to write. A
// variable so a test can make it hang.
var pendingForArchive = func(m session.Meta) bool {
	if status.PendingPayloadPresent(session.UUID(m.Dir, m.Name)) {
		return true
	}
	_, ok := pendingModalCarried(m)
	return ok
}

// inspection is what archiveIfStopped learns about a session before it may mark it.
type inspection struct {
	live bool // running
	owed bool // something the member still has to answer
}

// errInspectTimeout is an inspection the request's budget cut short.
var errInspectTimeout = errors.New("timed out")

// inspectWithin finds out, within ctx, whether m is running and whether it still holds something
// for the member. One bound covers both, since each may wait on tmux or a runtime. Both only
// read, so a check cut short is simply abandoned (it ends on its own deadline) and answered as
// errInspectTimeout: the session is left as it is.
func inspectWithin(ctx context.Context, m session.Meta) (inspection, error) {
	type answer struct {
		in  inspection
		err error
	}
	ch := make(chan answer, 1)
	// Read once: an abandoned check outlives this call, and a test restores the variables.
	probe, pending, await := sessionRunningChecked, pendingForArchive, awaitsMemberCheck
	go func() {
		live, err := probe(m)
		if err != nil || live {
			ch <- answer{inspection{live: live}, err}
			return
		}
		ch <- answer{inspection{owed: pending(m) || await(m)}, nil}
	}()
	select {
	case a := <-ch:
		return a.in, a.err
	case <-ctx.Done():
		return inspection{}, errInspectTimeout
	}
}

// awaitsMemberCheck is awaitsMember; a variable so a test can see when an abandoned check ends.
var awaitsMemberCheck = awaitsMember

// awaitsMember reports whether the stopped session m still holds something the member has to
// answer: a carried exchange not proven expired, a pending question, plan or permission file (readable or not), or
// an untaken handoff. An unreadable handoff file counts as pending.
func awaitsMember(m session.Meta) bool {
	sid := session.UUID(m.Dir, m.Name)
	if status.CarriedOwed(sid) { // never ReadCarried: it deletes an expired one
		return true
	}
	if status.PendingPayloadPresent(sid) {
		return true
	}
	pending, err := handoffPendingChecked(m.Name)
	return pending || err != nil
}

// markWithin writes the shelf mark unless ctx ends first. The meta lock it waits for can be held
// across a tmux call by another operation, so the wait is bounded too: whichever of the write and
// the deadline claims the decision first wins, and a write that gets the lock after the deadline
// writes nothing.
func markWithin(ctx context.Context, name, parent string) (skipped string, err error) {
	const (
		pending int32 = iota
		writing
		abandoned
	)
	var state atomic.Int32
	type answer struct {
		skipped string
		wrote   bool
		err     error
	}
	if ctx.Err() != nil {
		return archiveSkipTimeout, nil
	}
	ch := make(chan answer, 1)
	write := writeArchiveMark // read once, as in inspectWithin
	go func() {
		var a answer
		// A parent's archive is decided with the reservations held still: a child being created
		// would otherwise appear under an archived session.
		if parent != "" {
			spawnInflight.mu.Lock()
			defer spawnInflight.mu.Unlock()
			if spawnInflight.n[name] > 0 || countChildren(name) > 0 {
				a.skipped = archiveSkipChildren
				ch <- a
				return
			}
		}
		_, a.wrote, a.err = write(name, func(cur *session.Meta) bool {
			// The deadline is judged here, with the lock held, not when the waiter notices it:
			// a lock freed just after the deadline must not let the mark through.
			if ctx.Err() != nil || !state.CompareAndSwap(pending, writing) {
				return false
			}
			// Judged once more on the meta the write starts from: a lock or a move set since the
			// read above wins over the archive.
			if a.skipped = archiveSkipReason(*cur); a.skipped != "" {
				return false
			}
			markArchived(cur)
			cur.ArchivedBy = parent
			cur.StopAfterTurnAt = "" // the arm is consumed by folding away, as in ArchiveSession
			return true
		})
		ch <- a
	}()
	var a answer
	select {
	case a = <-ch:
	case <-ctx.Done():
		if state.CompareAndSwap(pending, abandoned) {
			return archiveSkipTimeout, nil
		}
		a = <-ch // the write holds the lock already: it ends without waiting on anyone
	}
	switch {
	case a.err != nil:
		return "", fmt.Errorf("could not shelve the session: %w", a.err)
	case state.Load() != writing && ctx.Err() != nil:
		return archiveSkipTimeout, nil
	case a.skipped != "":
		return a.skipped, nil
	case !a.wrote:
		return archiveSkipNotFound, nil
	}
	return "", nil
}

// shelveIfStopped is the work done under the gate: the meta read again, the inspection, the
// shelf mark, and the clean-up ArchiveSession does around its kill. It answers "" when the
// session was shelved, a skip reason, or an error with nothing written.
func shelveIfStopped(ctx context.Context, name, parent string) (string, error) {
	m, ok := session.ReadMeta(name)
	if !ok {
		return archiveSkipNotFound, nil
	}
	if reason := archiveSkipReason(m); reason != "" {
		return reason, nil
	}
	if parent != "" {
		if reason := childSkipReason(m, parent); reason != "" {
			return reason, nil
		}
	}
	// An unfinished route switch keeps the session's input closed, and a handoff proposal is
	// let through it unserialised: the session is left to the switch.
	if lifegate.HeldReason(name) != "" {
		return archiveSkipMoving, nil
	}
	if stopUnprovable(m) && (parent == "" || !provenStop(m)) {
		if parent != "" && m.DriverKind() == session.DriverManaged && !ManagedAlive(m) {
			return archiveSkipUnfinished, nil
		}
		if parent != "" && ManagedAlive(m) {
			return archiveSkipLive, nil
		}
		return archiveSkipUnverified, nil
	}
	in, err := inspectWithin(ctx, m)
	switch {
	case errors.Is(err, errInspectTimeout):
		return archiveSkipTimeout, nil
	case err != nil:
		return "", fmt.Errorf("could not tell whether the session is running: %w", err)
	case in.live:
		return archiveSkipLive, nil
	case in.owed:
		return archiveSkipNeedsMember, nil
	}
	if parent != "" {
		queued, err := queuedInputFor(name)
		if err != nil {
			return "", fmt.Errorf("could not tell whether input is queued: %w", err)
		}
		if queued {
			return archiveSkipQueued, nil
		}
	}
	if parent != "" && !turnFinished(m) {
		return archiveSkipUnfinished, nil
	}
	if reason, err := markWithin(ctx, name, parent); reason != "" || err != nil {
		return reason, err
	}
	// The clean-up ArchiveSession does before its mark, after the mark here: nothing can start the
	// session while the gate is held, and a session the write skipped keeps its state.
	endRouteTokens(name)
	forgetSessionCaches(name)
	status.Remove(session.UUID(m.Dir, name))
	status.RemoveExit(name)
	return "", nil
}
