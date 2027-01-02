package sessionx

// HTTP handlers for the session API: list / create / fork / stop / halt / archive /
// restore / recreate.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/copilot"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudruns"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/imagegen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitsnap"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// LcppLiveModels is lcpp's live-catalog seam: workspace/agent's main package (agent_models.go's
// lcppModels) is the only thing that knows how to reach the chat-engine catalog or a member's
// own llama.cpp connection, and internal/sessionx must not learn the Control Plane exists to
// ask for one — the same reason internal/harness's EngineToken/EngineWindow are func-vars
// rather than direct calls (docs/log/93's own seam). nil until main's init wires it; nil is a
// valid "nothing known yet" answer, matching resolveLiveModel's own handling of an empty
// catalog (docs/log/109).
var LcppLiveModels func(ctx context.Context) []agents.ModelChoice

// The other kinds' live catalogs, read by the create's model check. Behind seams only so a test
// can pin that check's answers: each one shells out to its CLI (copilot starts a whole TUI), which
// a test binary can neither assume nor afford.
var (
	codexModelsFn     = codex.Models
	copilotModelsFn   = copilot.Models
	opencodeModelsFn  = opencode.Models
	opencodeRetiredFn = opencode.Retired
	// The same catalogs for model_check.go: only when known to be whole and current, and what the
	// functions above hold in their caches.
	codexFreshCatalogFn   = codex.FreshCatalog
	codexHeldModelsFn     = codex.HeldModels
	opencodeWholeModelsFn = opencode.WholeModels
	opencodeHeldModelsFn  = opencode.HeldModels
)

// managedRuntimeOf resolves a kind's Managed runtime (agents.ManagedRuntime). The match is
// exact: no NormalizeKind and no AgentOf claude fallback, so an unknown or alternate spelling has
// no runtime and every question below answers false / does nothing.
func managedRuntimeOf(kind string) (agents.ManagedRuntimeOps, bool) {
	a, _ := RegisteredAgent(kind)
	r, ok := a.(agents.ManagedRuntime)
	if !ok {
		return agents.ManagedRuntimeOps{}, false
	}
	return r.ManagedRuntime(), true
}

// ManagedAlive reports a managed session's liveness — the runtime-handle
// counterpart of tmuxx.HasSession (docs/log/27 P2/P3; each kind implements it in its own package).
func ManagedAlive(m session.Meta) bool {
	rt, ok := managedRuntimeOf(m.Kind)
	return ok && rt.Alive(m.Name)
}

// managedBusy reports a managed session has a turn running or queued — the refusal
// condition for an exclusive driver switch (/driver, docs/log/27 §2: a switch always goes
// stop -> drain -> resume, and never happens while busy, which leaves the drain to the
// user waiting for idle).
func managedBusy(m session.Meta) bool {
	rt, ok := managedRuntimeOf(m.Kind)
	return ok && rt.Busy(m.Name)
}

// managedInFlight reports that a managed session's handle holds an entry it took from its queue
// and has not settled (the drivers' ManagedInFlight). Unlike managedBusy, input still queued
// does not count.
func managedInFlight(m session.Meta) bool {
	rt, ok := managedRuntimeOf(m.Kind)
	return ok && rt.InFlight(m.Name)
}

// dropManagedRuntime detaches a managed session from its runtime — the equivalent of the
// tmux kill-session that stop / halt / archive / recreate do: abort the running turn and
// forget the handle. The conversation's source of truth (SQLite / rollout) stays intact,
// so a resume reconnects to it.
func dropManagedRuntime(m session.Meta) {
	if rt, ok := managedRuntimeOf(m.Kind); ok {
		rt.Drop(m.Name)
	}
}

// removeManagedLedger drops the ClientMessageID ledger, discarding the slot's identity with
// it. Only purging a trash archive calls it (through RemoveManagedLedger): halt, archive and
// the trash itself keep it, because each of those can still be resumed.
func removeManagedLedger(m session.Meta, trashed []session.Meta) {
	if p, ok := registeredCap[agents.SlotPurger](m.Kind); ok {
		p.PurgeSlot(m, trashed)
	}
	if rt, ok := managedRuntimeOf(m.Kind); ok {
		rt.RemoveLedger(m.Name)
	}
	agents.PurgeHeld(m.Name)
	agents.Withdrawn.Forget(m.Name)
	dropPendingPeers(m.Name, "purged from the trash")
	// The run rows stay while the session can still be restored from the trash.
	cloudruns.Drop(m.Name)
}

// SessionRows builds the rows of GET /sessions, newest first. It is a list poll in every respect:
// it stamps and archives stopped sessions and records turn ends, links and PR reads, whoever
// calls it. A second reader of the sessions uses it rather than its own walk over the metas, so
// two views cannot name one session differently.
func SessionRows(ctx context.Context) []session.Session {
	metas := map[string]session.Meta{}
	// Read the source's commit marker and the target's ancestry from one metadata snapshot.
	WithSessionMetaLock(func() {
		for _, m := range session.ListMetas() {
			metas[m.Name] = m
		}
	})
	return sessionRows(ctx, metas, tmuxx.LiveSessionNames())
}

// Listing is one checked read of the sessions: the rows, the records they were built from, and the
// names whose record exists and could not be read.
type Listing struct {
	Rows       []session.Session
	Metas      map[string]session.Meta
	Unreadable []string
}

// SessionRowsChecked is SessionRows for a reader that must not take a failed read for "no session"
// or "stopped". It answers an error before the poll has any effect when the records or the running
// tmux sessions cannot be listed.
func SessionRowsChecked(ctx context.Context) (Listing, error) {
	l := Listing{Metas: map[string]session.Meta{}}
	var err error
	WithSessionMetaLock(func() {
		var metas []session.Meta
		metas, l.Unreadable, err = session.ListMetasChecked()
		for _, m := range metas {
			l.Metas[m.Name] = m
		}
	})
	if err != nil {
		return Listing{}, err
	}
	live, err := liveNamesChecked()
	if err != nil {
		return Listing{}, err
	}
	// A running session whose record is unreadable would be listed as an orphan without a record.
	for _, name := range l.Unreadable {
		delete(live, name)
	}
	l.Rows = sessionRows(ctx, l.Metas, live)
	return l, nil
}

// liveNamesChecked is replaced in tests.
var liveNamesChecked = tmuxx.LiveSessionNamesChecked

func sessionRows(ctx context.Context, metas map[string]session.Meta, live map[string]bool) []session.Session {
	queueGraph := session.NewQueueGraph(metas)
	paneFacts := terminalPaneFacts(ctx, metas, live)
	hostname, _ := os.Hostname()
	// A managed session (docs/log/27 P2) has no tmux — the runtime handle decides liveness.
	// A dead daemon or an Agent restart drops the handle, so the session shows as stopped
	// and comes back on reconcile or a resume click; the same rule tui states as "a tmux
	// session exists => it is alive".
	for name, m := range metas {
		if m.DriverKind() == session.DriverManaged && ManagedAlive(m) {
			live[name] = true
		}
	}

	now := time.Now()
	ttl, autoArchive := session.StoppedTTL()
	sessions := []session.Session{}
	tmuxSays := true
	for name, m := range metas {
		if m.Archived {
			continue // hidden from the active list; restorable via the archive modal
		}
		if live[name] {
			// Running: clear any prior stopped mark so resume resets the clock.
			if m.StoppedAt != "" {
				cur, ok := UpdateSessionMeta(name, func(cur *session.Meta) bool {
					if cur.Archived {
						return false
					}
					cur.StoppedAt = ""
					return true
				})
				if !ok {
					continue // deleted or archived since ListMetas above
				}
				m = cur
				// The slot became alive again (ADR 0096 write site ③) — NOT "something
				// cleared StoppedAt", which HandleRestoreSession also does without starting
				// anything (docs/log/101 §101.8). This is the one branch where the clearing
				// really is a resume.
				fleetgraph.RecordRevive(name)
			}
			s := wireSession(m, true)
			if facts, ok := paneFacts[name]; ok {
				applyPaneFacts(&s, facts, hostname)
			}
			fleetgraph.ObserveState(name, s.State) // write site ⑤: the list already computed it
			// decision 13's "became resolvable for the first time" case: a birth row's own
			// conv is usually empty (no conversation exists yet at create time), and for
			// codex/opencode this list poll — not a relaunch drift — is the only place that
			// ever learns it. Piggybacked on the same observation as ObserveState above, so
			// no new polling.
			if conv := fleetGraphResolveConv(m); conv != "" {
				fleetgraph.ObserveConv(name, conv)
			}
			sessions = append(sessions, s)
			continue
		}
		// Stopped (exited): stamp when first noticed, auto-archive once older than the TTL,
		// otherwise keep it listed as resumable.
		tmuxSays = tmuxSays && loseQuestionWithPane(m) // each look can wait for tmux's timeout
		if m.StoppedAt == "" {
			// This is the ONLY point where af first notices the pane is gone, and it covers
			// a workspace stop, a container SIGKILL, a claude crash and a user /exit alike.
			// A session that vanished with a modal open is promoted to a carry-over here
			// (docs/log/75 §75.6.3, trigger 2). It runs before the resume boot hook clears
			// the payload: listing a stopped session always reaches this first.
			PromoteCarriedFor(m)
			cur, ok := UpdateSessionMeta(name, func(cur *session.Meta) bool {
				if cur.Archived {
					return false
				}
				cur.StoppedAt = now.Format(time.RFC3339)
				return true
			})
			if !ok {
				continue // deleted or archived since ListMetas above
			}
			m = cur
			endRouteTokens(name) // the pane ended on its own: its token goes with it
			// The end of a run, AS OBSERVED (write site ②) — this poll is the first thing
			// that noticed the pane is gone, which is not when it actually ended.
			reason, code, signal := "", 0, 0
			if e, ok := status.ReadExit(name); ok && e.Reason != "" && e.Reason != "exited" && e.Reason != "stopped" {
				reason, code, signal = e.Reason, e.Code, e.Signal
			}
			fleetgraph.RecordDeath(name, reason, code, signal)
		} else if t, e := time.Parse(time.RFC3339, m.StoppedAt); e == nil && autoArchive && now.Sub(t) > ttl && !m.Locked {
			// The TTL MOVES the row to the shelf; it never deletes (ADR 0097). Deleting here
			// reclaimed nothing — the transcript jsonl and the per-session side files are keyed
			// off the meta and outlive it — so all it bought was an unrecoverable removal no
			// person asked for, the only one in the product that skipped the gz safety net.
			// Reclaiming is deliberate: delete_session, which bundles before it removes.
			//
			// The deletion lock (docs/log/45) exempts a row from this sweep as well. Archiving
			// is reversible, so the lock does not have to refuse it; it stays here because a
			// pinned row is one the user wants to keep SEEING, and the shelf is out of sight.
			//
			// No worktree removal here (nor on any delete, ADR 0101 decision 3): the session is
			// still restorable, and restoring one whose working copy was deleted underneath it is
			// worse than a worktree left standing.
			// The cleanup survey (session_cleanup.go) proposes those, with a person deciding.
			// The lock is judged again on the meta as it is now: one set since ListMetas above
			// exempts the row just the same. So does a usage-limit resume still booked for it: the
			// list that finds the TTL up can be the Control Plane's own, made to deliver it.
			cur, wrote := archiveExpiredStopped(name, m.StoppedAt, now)
			if wrote {
				// This path does not go through ArchiveSession.
				forgetSessionCaches(name)
				finalizeSessionUsage(cur) // fold into the usage ledger at the same moment as before (docs/log/46 §3-b)
				continue
			}
			if cur.Name == "" || cur.Archived {
				continue // deleted or archived since ListMetas above
			}
			sessions = append(sessions, wireSession(cur, false)) // locked or started meanwhile, or a resume is booked: stays listed
			continue
		}
		sessions = append(sessions, wireSession(m, false))
	}
	pruneOverviewFacts(func(name string) bool { _, ok := metas[name]; return ok })
	// An archived or deleted session is never wired again, so its background period would
	// otherwise stay in the map for the life of the Agent.
	pruneBackgroundSince(func(name string) bool { m, ok := metas[name]; return ok && !m.Archived })
	// Surface ORPHAN sessions: a live claude_* tmux session with no meta. These are
	// invisible to the meta-driven list above, so the auto-namer would reuse their
	// name and HandleCreateSession then fails with "session already running" — a
	// confusing dead end (the session can't be seen or archived). List them so they
	// show up, count toward name uniqueness, and can be attached/archived. We can't
	// recover dir/model without a meta; kind is sniffed from the pane command.
	for name := range live {
		if _, ok := metas[name]; ok {
			continue
		}
		sessions = append(sessions, session.Session{
			Name: name, Tmux: session.TmuxName(name), Kind: PaneKind(name), Repo: name,
			Alive: true, Resumable: true,
		})
	}
	for i := range sessions {
		if m, ok := metas[sessions[i].Name]; ok {
			projectQueueMove(&sessions[i], m, metas, queueGraph)
		}
	}
	noteHeldBack(sessions, metas)
	// Enrich rows from their working copy (worktree flag + branch-drift). One git call
	// per unique dir.
	dirBranch := map[string]string{}
	annotateSessions(sessions, func(dir string) dirInfo {
		b, wt := gitx.GitDirInfo(dir)
		dirBranch[dir] = b
		return dirInfo{branch: b, worktree: wt}
	})
	linkedAt := time.Now()
	linkSessions(sessions, dirBranch, linkedAt)
	settleListedCoordinators(sessions)
	// Stable order: newest first by creation time.
	sortSessionsNewestFirst(sessions)
	return sessions
}

// HandleListSessions returns active and resumable sessions.
func HandleListSessions(w http.ResponseWriter, r *http.Request) {
	// Taken before anything is read: an act after this point carries a mark at or above it, so
	// "the act came after this list" is never missed (session_actmark.go).
	actMark, hasActMark := takeActMark()
	sessions := SessionRows(r.Context())
	// repoJobs and imageJobs are the only channels telling the CP "no session, but the
	// workspace IS busy" (docs/log/78). An import takes minutes to hours while GET polling
	// deliberately does not count as activity, so without this idle-stop kills a running
	// clone / checkout; the image queue dies with the container the same way.
	// The reaper reads this list on every sweep, so it costs no extra request.
	body := map[string]any{
		"sessions": sessions, "repoJobs": repoJobsRunning(), "imageJobs": imageJobsActive(),
		// queueReport says this Agent reports wakers / wakersUnknown on its rows (ADR 0137 §6).
		// wakers is omitted when zero, so without the marker the Control Plane cannot tell
		// "nothing would start this session" from "this Agent does not say".
		"queueReport": queueReportVersion,
		// queueRefs says this Agent composes a delivery's prompt for items that carry a reference
		// and names the session's branch from the single referenced item (ADR 0137 §4). The
		// Control Plane sends a delivery that holds a reference only to an Agent that says so.
		"queueRefs": queueRefsVersion,
		// queueTidy says both that POST /memos/tidy exists and that a delivery may carry a
		// curator item (a message a tidy run derived). The Control Plane sends neither to an
		// Agent that does not say so, and reads the marker with >=.
		"queueTidy": queueTidyVersion,
		// queuePRs says POST /memos/pr-snapshot exists. Without it the Control Plane never asks,
		// and a message that waits for a delivery's PRs keeps waiting.
		"queuePRs": queuePRsVersion,
		// queueDefer says every row carries lastTurnStartAt and POST /memos/defer exists (ADR 0137,
		// addendum 2026-11-19, part B). The Control Plane applies a queue run's hand-back only on a
		// list that says so: without the turn starts it cannot tell a run that went on working.
		"queueDefer": queueDeferVersion,
		// queueSpace says a queue's create may name a space (space: {folder}) and that a queue's
		// dir must be a repository or a worktree (ADR 0137, addendum 2026-11-26). An older Agent
		// ignores the unknown space field and starts in home, so the Control Plane sends a space
		// delivery only to an Agent that says so.
		"queueSpace": queueSpaceVersion,
	}
	// actMark orders this answer against the acts of a person that follow it: a retire sent with
	// ifNoActSince = this value leaves a session such an act touched. Omitted when it could not be
	// made durable, which reads as an Agent that sends none.
	if hasActMark {
		body["actMark"] = actMark
		// actIncarnation names the run of the counter that handed actMark out; the retire sent with
		// that mark must echo it (session_actmark.go).
		body["actIncarnation"] = actMarks.incarnationID()
	}
	// The limit snapshot (ADR 0111 decision 6) rides the same response for the reaper, which
	// asks for it. Other callers (the Console's list, through the CP) do not, and pay nothing.
	if r.URL.Query().Get("limits") == "1" {
		body["limits"] = limitsnap.Cached(time.Now())
	}
	httpx.WriteJSON(w, http.StatusOK, body)
}

// queueReportVersion is the value of the list envelope's queueReport marker.
const queueReportVersion = 1

// queueRefsVersion 2 checks the origin using a forge reference's own page.
const queueRefsVersion = 2

// queueTidyVersion is the value of the list envelope's queueTidy marker.
const queueTidyVersion = 1

// queuePRsVersion is the value of the list envelope's queuePRs marker.
const queuePRsVersion = 1

// queueDeferVersion is the value of the list envelope's queueDefer marker.
const queueDeferVersion = 1

// queueSpaceVersion is the value of the list envelope's queueSpace marker.
const queueSpaceVersion = 1

// HandleSessionCatalog is the sharing inventory. Unlike the ordinary list it
// includes archived rows, but only kinds with a structured transcript. With ?since= it
// answers only what changed after that cursor (catalog_delta.go).
func HandleSessionCatalog(w http.ResponseWriter, r *http.Request) {
	live := tmuxx.LiveSessionNames()
	items := []session.CatalogEntry{}
	for _, m := range session.ListMetas() {
		if !AgentOf(m.Kind).Caps().CanTranscript {
			continue
		}
		alive := live[m.Name]
		if m.DriverKind() == session.DriverManaged {
			alive = ManagedAlive(m)
		}
		items = append(items, catalogEntry(m, alive))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt > items[j].CreatedAt })
	since, asked := r.URL.Query()["since"]
	if !asked {
		httpx.WriteJSON(w, http.StatusOK, session.CatalogResponse{Sessions: items})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, catalogChanges.respond(items, since[0]))
}

// catalogEntry builds a catalog row. Only a live session pays for wireSession, whose State
// (with the rate-limit reinterpretation) is the one field the catalog needs from it; a stopped
// one, most of a long history, is read from its meta alone.
func catalogEntry(m session.Meta, alive bool) session.CatalogEntry {
	e := session.CatalogEntry{Name: m.Name, Kind: m.Kind, Dir: m.Dir, Repo: session.FolderLabel(m),
		WorkingCopyID: gitx.WorkingCopyID(m.Dir), Title: m.Title, Label: m.Label,
		CreatedAt: m.CreatedAt, Alive: alive, Archived: m.Archived}
	if alive {
		e.State = wireSession(m, true).State
	}
	return e
}

// SpaceTarget is CreateReq.Space: an existing space by folder, or a new one by display name.
type SpaceTarget struct {
	Folder string `json:"folder,omitempty"`
	Name   string `json:"name,omitempty"`
	// AllowBusy is the explicit "start here anyway" for an existing space where an AI session is
	// running; without it that launch answers 409 space_busy. A session-spawned create ignores it:
	// its own guard (spawnWorkingCopyCheck, allow_shared_working_copy) decides.
	AllowBusy bool `json:"allow_busy,omitempty"`
	// NewSubdir makes a new folder of that name inside the space in Folder and starts the session
	// there. Only a create another session raised may send it, and only for the space that session
	// runs in (makeSpaceSubdir).
	NewSubdir string `json:"new_subdir,omitempty"`
}

type CreateReq struct {
	// Name is IGNORED: the server auto-allocates a unique slug as the session's
	// identity. Kept in the wire struct only so older clients that still send it
	// don't error. Title is the optional user-facing display name (→ claude --name).
	Name  string `json:"name"`
	Title string `json:"title"`
	Color string `json:"color"` // terminal background hue (hex); SSM host color, else empty
	Dir   string `json:"dir"`
	// Subdir starts the agent in a folder BENEATH the resolved working copy
	// (slash-relative, e.g. "console/src"). Applied last, so it composes with every
	// way Dir gets resolved — plain dir, clone-then-start, worktree-then-start (where
	// it points inside the FRESH worktree). The session's Dir keeps recording the
	// working copy itself; only the launched process starts deeper (Meta.CWD).
	Subdir string `json:"subdir"`
	// AllowSharedWorkingCopy is a session-spawned create's explicit opt-in to run in its
	// PARENT's own live working copy, or in the working copy of one of the parent's own children
	// (ADR 0073 decision 7, amendments 2026-10-07 and 2026-11-29). Honoured only with
	// worktree=false and only for those directories (spawnWorkingCopyCheck); everywhere else it
	// changes nothing, so the spawn_working_copy_busy refusal stays the default.
	AllowSharedWorkingCopy bool `json:"allow_shared_working_copy"`
	// IdempotencyKey dedupes a retried/concurrent create so a client that times out
	// (but whose request the backend actually completed) can't spawn a duplicate on
	// retry. The stdio MCP create_session tool derives it deterministically from the
	// conversation id + launch args, so an LLM re-issuing the same call reproduces the
	// same key. Empty => the server falls back to a report_to-scoped intent fingerprint
	// (createIdempotencyKey); interactive Console launches send neither and aren't deduped.
	IdempotencyKey string `json:"idempotency_key"`
	// IdempotencyDurable keeps the key's outcome on disk until it is looked up or abandoned
	// (session_idempotency.go): the Control Plane's launch from a handoff offer, whose outcome
	// may be asked about days later (issue #2040). Ignored without IdempotencyKey.
	IdempotencyDurable bool   `json:"idempotency_durable"`
	Model              string `json:"model"`
	Effort             string `json:"effort"`
	Mode               string `json:"mode"` // "plan" | "normal"
	// SkipPermissions asks whether to skip tool approvals (docs/log/76). It is three-valued:
	// unset (null) means "follow the per-kind default in Settings > Agents", and the Console
	// only sends it when the user touched the toggle. Folding unset into false would launch
	// even the kinds enabled in settings with approvals on.
	SkipPermissions *bool  `json:"skip_permissions"`
	Kind            string `json:"kind"` // "claude" (default) | "opencode" | "codex" | "shell"
	// Route is the explicit route selection (ADR 0128 decision 3). Absent keeps the kind's own
	// resolution rules. A selection is never ignored: it is refused wherever it cannot be
	// honoured, which today is every kind (no harness implements agents.RouteAdapter yet).
	Route *routes.Selection `json:"route,omitempty"`
	// Driver selects the control route (docs/log/27 §9.2): "" | "tui" (the default, a TUI
	// inside tmux) | "managed" (shared runtime + structured RPC, no pane). Managed launches
	// were opened up in P2 (opencode serve) and P3 (codex app-server); an unsupported kind
	// is rejected explicitly.
	Driver string `json:"driver"`
	// InitialPrompt, when set, is typed into the session once its agent CLI has booted
	// and then submitted (deliverInitialPrompt) — the server-side launch-task delivery an
	// orchestrator (the fleet operator / create_session MCP tool) uses to spawn a session
	// AND hand it the first task in one call. The Console delivers its own launch prompt
	// client-side (open.ts) and leaves this empty.
	InitialPrompt string `json:"initial_prompt"`
	// ReportTo (docs/log/30) links the new session to an assistant conversation and arms a
	// one-shot completion report: the first awaiting-input / abnormal-exit event after
	// launch posts a report message into that conversation. Set by the af_write MCP's
	// create_session (which knows its own conversation id via --conv); Console creates
	// leave it empty.
	ReportTo string `json:"report_to"`
	// StopAfterTurn arms the stop-after-turn (docs/log/85) on the new session, so it folds
	// itself away once it has finished the initial_prompt. Set by the CP scheduler for a
	// schedule with stop_after_run — an unattended fire otherwise leaves its session alive
	// (and its memory held) for the rest of the night.
	//
	// It rides the CREATE rather than a POST that follows, because the arm has to be on disk
	// before the prompt is delivered: an arm set afterwards races that delivery, and a prompt
	// arriving after an arm is exactly what releases it.
	StopAfterTurn bool `json:"stop_after_turn"`
	// SpendCapUSD is the new session's spend budget (#1054). Absent = the user's default
	// (ui-prefs sessionSpendCapUsd); an explicit 0 = no budget, even when a default is set.
	SpendCapUSD *float64 `json:"spend_cap_usd"`
	// Source attributes the initial_prompt injection's origin for the mirror badge
	// (docs/log/38): "schedule" / "schedule-manual" from the CP scheduler; anything else
	// (incl. empty — the operator MCP) records as "operator". Whitelisted server-side.
	Source string `json:"source"`
	// ScheduleID / ScheduleSlot name the scheduled run a CP scheduler create belongs to, as on
	// /input (#1257).
	ScheduleID   string `json:"schedule_id"`
	ScheduleSlot string `json:"schedule_slot"`
	// ScheduleDelivery is the run's own targets and silent sentinel, as on /input (#1560).
	ScheduleDelivery *chatx.ScheduleDelivery `json:"schedule_delivery"`
	// TeamsRun: the Control Plane opened this scheduled run for posts to Teams that the member
	// permitted beforehand (ADR 0154 decision 8).
	TeamsRun bool `json:"teams_run,omitempty"`
	// TeamsSelf: with TeamsRun, the posts go to the member's own chat.
	TeamsSelf bool `json:"teams_self,omitempty"`
	// QueueDelivery is a message queue's fire (ADR 0137 §6), sent by the Control Plane with
	// source=queue. The Agent composes the first prompt from it (session_queue.go); with it,
	// initial_prompt must be empty.
	QueueDelivery *QueueDelivery `json:"queue_delivery,omitempty"`
	// AssistantDraft names the Assistant's proposal the launch dialog was opened from.
	AssistantDraft *DraftRef `json:"assistantDraft,omitempty"`
	// fromMCP carries Meta.FromMCP to the target of a move.
	fromMCP bool
	// managed: a Managed create, which raises the instruction row as sending and sends
	// initial_prompt carrying its id (instr) (#1257). False on the Terminal route.
	managed bool
	instr   string
	// mcp is who sent this create over the CP's /mcp (HandleMCPCreateSession), or nil. Unexported,
	// so no JSON body can set it: the only way to a non-nil value is that route.
	mcp *mcpOrigin
	// chatSource is the chat provider ("discord" / "slack") a bridge "!start" came from. Unexported
	// like mcp, so no JSON body can claim it: the only way to a non-empty value is the bridge's
	// own in-process create (startFromChat).
	chatSource string
	// followed is the id of a start whose first turn is followed to its end (CreateLike), "" for any
	// other. Unexported like mcp.
	followed string
	// name is the slug a move booked for its target before writing the handover file there
	// (ADR 0115 decision 9). Unexported, so no client can name a session: every other create
	// allocates a fresh slug.
	name string
	// Origin / OriginConv record who STARTED this session (docs/log/46 §2-c, ADR 0029 §6) —
	// a different axis from Source (which attributes one injected prompt). The MCP
	// create_session sends "operator" plus its own conversation slug; the Console sends
	// nothing and defaults to "user". Schedule creates are resolved from Source, so the
	// CP scheduler needs no new wire field. Whitelisted server-side (session.ValidOrigin).
	Origin     string `json:"origin"`
	OriginConv string `json:"origin_conv"`
	// OriginSession names the session this create came from (ADR 0073), under two origins:
	//   - origin=session: the parent. The tool has no argument for it — the MCP layer fills it
	//     from its own $AF_SESSION_NAME, the way peer_from is filled, so the model cannot name
	//     a parent it is not.
	//   - origin=user: the session whose handoff PROPOSAL the Console launch was seeded from,
	//     sent with OriginProposal. This one really does arrive from a client, so it is proved
	//     rather than believed. See CreateOrigin.
	OriginSession string `json:"origin_session"`
	// OriginProposal is which of OriginSession's outstanding handoff proposals seeded this
	// launch. It is not stored — it exists so the lineage can be VERIFIED: proposals live in a
	// file named after the session that made them, so a matching id proves that session really
	// proposed this work. Without it, anyone who can reach the Console API could stamp any
	// session as any other session's origin.
	OriginProposal string `json:"origin_proposal"`
	// Optional clone-then-start: when remote_url is set, the repo is cloned
	// (or reused) under ~/repos and its path becomes the session CWD, ignoring dir.
	// RepoName overrides the target folder so two branches of the same repo can
	// be cloned side by side (empty => derived from remote_url, the legacy name).
	RemoteURL string `json:"remote_url"`
	Branch    string `json:"branch"`
	RepoName  string `json:"repo_name"`
	// NewBranch, when set, is created off Branch (the base) right after the clone and
	// switched to, so the session starts on a fresh branch. Empty => no new branch.
	NewBranch string `json:"new_branch"`
	// Worktree switches to worktree-then-start: instead of cloning, spin a git worktree
	// off an EXISTING working copy (Dir = the parent, e.g. the main/develop brainstorming clone)
	// at ~/repos/<repo>@<branch> and use it as CWD. Branch is the base, NewBranch (opt)
	// the fresh branch to create off it. Lets a decided task branch off into its own
	// directory + session without touching the parent. RemoteURL is ignored when set.
	Worktree bool `json:"worktree"`
	// UseExisting (worktree only) checks out an EXISTING branch (Branch) into the
	// worktree instead of creating a new one — the "work on the existing branch" answer
	// to a name collision. NewBranch is ignored; a remote-only branch is DWIM-tracked.
	UseExisting bool `json:"use_existing"`
	// BranchFromOrigin (worktree only) takes Branch from origin, whatever other remote or local ref
	// has that name: the launch is a review of a merge / pull request opened on origin's
	// repository. With UseExisting, Branch is the source branch (gitx.EnsureOriginBranch). A source
	// branch in a fork is no branch of origin; Branch is then the request's head ref
	// (gitx.IsReviewHeadRef) and NewBranch starts at it.
	BranchFromOrigin bool `json:"branch_from_origin,omitempty"`
	// Folder (worktree only) overrides the ~/repos/<repo>@<seg> folder segment so it can
	// diverge from the branch — e.g. an auto branch temp/<x> in a wip-<x> folder. Empty
	// => the folder is derived from the branch name.
	Folder string `json:"folder"`
	// Space runs the session in a space (ADR 0142): ~/spaces/<folder>, a place with no
	// repository. {"folder": "<f>"} names an existing space; no folder makes a new one named
	// "name". It replaces dir, so it is refused together with dir, worktree or remote_url.
	Space *SpaceTarget `json:"space,omitempty"`
	// WorkItem is the item a work-item launch was started for (ADR 0103 decision 8). It is
	// recorded in the meta so a later rename through POST /repos/{name}/branch-name keeps
	// {ref} and the kind. Every other launch leaves it nil.
	WorkItem *session.WorkItemRef `json:"work_item,omitempty"`
	// links / unlinked / workItemState / workItemFacts are a moved session's links and its launch
	// item's state and PR facts (session_move.go), set in-process only: no client can hand a new
	// session links it did not earn.
	links         []session.WorkItemLink
	unlinked      []string
	workItemState string
	workItemFacts *session.PRFacts
	workItemSince string
	// noProbe is a create that runs under a lock and must not wait on the serve (a move's target):
	// a default model is then never judged on the folder (checkRoute).
	noProbe bool
	// subdirOwned carries Meta.SubdirOwned to a session made in the place of another (a move's
	// target, one started from chat). In-process only; a spawn sets it by making the folder.
	subdirOwned bool
	// SSM (kind=ssm) coordinates, resolved and forwarded by the Control Plane from a
	// host bookmark (control-plane/ssm.go). No secrets — SSO login happens in-pane.
	// SSMAlias: the host bookmark's alias (CP disambiguates it with the profile when it
	// collides with another host). Used to default a kind=ssm session's Title to
	// "{alias} @MMDD-HHMM" when the client sent no title.
	SSMAlias     string `json:"ssm_alias"`
	SSMProfile   string `json:"ssm_profile"`
	SSMTarget    string `json:"ssm_target"`
	SSMDocument  string `json:"ssm_document"`
	SSMRegion    string `json:"ssm_region"`
	SSOStartURL  string `json:"sso_start_url"`
	SSORegion    string `json:"sso_region"`
	SSOAccountID string `json:"sso_account_id"`
	SSORoleName  string `json:"sso_role_name"`
	// Role chaining (issue #1109): when SSMRoleARN is set, the sso_* fields above describe
	// the source profile SSMSourceProfile and SSMProfile assumes the role from it.
	SSMSourceProfile   string `json:"ssm_source_profile"`
	SSMRoleARN         string `json:"ssm_role_arn"`
	SSMExternalID      string `json:"ssm_external_id"`
	SSMRoleSessionName string `json:"ssm_role_session_name"`
	SSMDurationSeconds int    `json:"ssm_duration_seconds"`
	// The shared sign-in (ADR 0125) the login source is in, and its token's owner; the Control
	// Plane fills them, and an older one leaves them out (a login of its own).
	SSOSession string `json:"sso_session"`
	SSOOwnerID string `json:"sso_owner_id"`
	// SSMForceLogin: drop this profile's cached login and run `aws sso login` at launch
	// (skip the cached-token short-circuit) so the user re-authenticates. One-shot.
	SSMForceLogin bool `json:"ssm_force_login"`
	// Studio binds the new session to an image studio (ADR 0100 decision 2): written onto the
	// meta BEFORE the launch, so the first turn already sees the studio tools. Only the Console
	// sends it; a session starting another session may not (see HandleCreateSession).
	Studio string `json:"studio,omitempty"`
	// ProjectID and ProjectRepo start the session from a project (ADR 0158), in the base working
	// copy of that folder; ProjectFiles says that attachments follow, so the first prompt waits for
	// them. Only POST /projects/launch takes them: every other create with a project is refused.
	ProjectID    string `json:"project_id,omitempty"`
	ProjectRepo  string `json:"project_repo,omitempty"`
	ProjectFiles bool   `json:"project_files,omitempty"`
	// Coordinator starts the project's coordinator instead, in the project's own folder.
	// CoordinatorReplaces names the current one that the member saw and wants replaced, "" for none.
	Coordinator         bool   `json:"coordinator,omitempty"`
	CoordinatorReplaces string `json:"coordinator_replaces,omitempty"`
	// projectID, projectStill and projectPrompt are what that route checked and composed. Unexported
	// like mcp.
	projectID     string
	underProjects []string // a move's, from its source (session.Meta.UnderProjects)
	// lineage is the unattended parent a move carries to its target (forkLineage).
	lineage       string
	projectStill  func() bool // projectx.Launch.Still
	projectPrompt *projectPrompt
	coordinator   bool
}

// resolveLiveModel turns a picker label or a short, unambiguous family name into
// the exact live catalog slug.  Orchestrators often receive a human request such
// as "terra" rather than the CLI spelling "gpt-5.6-terra"; passing the former to
// Codex defers a simple validation error until after the session has been created.
// An unavailable/ambiguous requested model is rejected before clone/worktree side
// effects.  If the live catalog cannot be read (offline/CLI not installed), retain
// the requested value: the normal launch path remains usable in that degraded mode.
func resolveLiveModel(requested string, choices []agents.ModelChoice) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" || len(choices) == 0 {
		return requested, nil
	}
	matched := agents.MatchModel(requested, choices)
	matches := make([]string, len(matched))
	for i, m := range matched {
		matches[i] = m.ID
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("モデル %q は曖昧です。利用可能なモデルから完全名を指定してください: %s",
			requested, joinModelIDs(matches, modelAmbiguousLimit))
	}
	return "", fmt.Errorf("モデル %q は利用できません。近い候補: %s。"+
		"一覧は起動ダイアログのモデル選択（アシスタントは list_models）で確認してください。",
		requested, joinModelIDs(nearestModels(strings.ToLower(requested), choices), modelSuggestLimit))
}

// retiredModelError is the wording for "the id is right, but the model is no longer
// offered". Only opencode can be in that state (the one kind whose catalog carries a
// status), and without saying so the user keeps re-entering the same id.
func retiredModelError(requested string, choices []agents.ModelChoice) string {
	return fmt.Sprintf("モデル %q は提供終了しています（opencode.ai 側で退役）。近い候補: %s。",
		requested, joinModelIDs(nearestModels(strings.ToLower(requested), choices), modelSuggestLimit))
}

// Rejection messages are read in a Console toast and in a phone notification, so the
// id list has to fit there: the live opencode catalog alone runs to ~60 entries, and
// spelling all of them out pushed the actual reason off the top of the notification
// (measured: an opencode launch-failure notification was filled entirely with model
// names). So name a few ids and say how many were left out — the full list already has a
// home (the launch dialog / list_models).
const (
	modelSuggestLimit   = 5  // unknown model: only the nearest candidates
	modelAmbiguousLimit = 10 // ambiguous: the user picks from these, so show more
)

// joinModelIDs renders at most limit ids, appending how many were dropped.
func joinModelIDs(ids []string, limit int) string {
	if len(ids) <= limit {
		return strings.Join(ids, ", ")
	}
	return fmt.Sprintf("%s（ほか %d 件）", strings.Join(ids[:limit], ", "), len(ids)-limit)
}

// nearestModels reorders the catalog by rough similarity to what was requested, so a
// truncated message names plausible ids rather than whichever ones sort first. The
// scoring is deliberately crude — shared dot/dash/slash tokens, then a longest-common-
// prefix tie-break — because it only has to ORDER the list; resolveLiveModel has
// already decided that nothing here matches. Returns every id (the caller truncates)
// so the "N more" count ("ほか %d 件") stays the size of the real catalog.
func nearestModels(want string, choices []agents.ModelChoice) []string {
	wanted := make(map[string]bool)
	for _, tok := range modelTokens(want) {
		wanted[tok] = true
	}
	type scored struct {
		id             string
		shared, prefix int
	}
	rows := make([]scored, 0, len(choices))
	for _, choice := range choices {
		row := scored{id: choice.ID, prefix: commonPrefixLen(strings.ToLower(choice.ID), want)}
		for _, tok := range modelTokens(choice.ID) {
			if wanted[tok] {
				row.shared++
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].shared != rows[j].shared {
			return rows[i].shared > rows[j].shared
		}
		return rows[i].prefix > rows[j].prefix
	})
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.id)
	}
	return out
}

// modelTokens splits an id into its comparable parts: "opencode-go/glm-5.2" =>
// opencode, go, glm, 5, 2. Everything non-alphanumeric is a separator: each kind spells
// ids with its own mix of / - . _, so splitting them all at the same granularity makes
// them comparable whichever one an id uses.
func modelTokens(id string) []string {
	return strings.FieldsFunc(strings.ToLower(id), func(r rune) bool {
		return !('a' <= r && r <= 'z') && !('0' <= r && r <= '9')
	})
}

// commonPrefixLen is the byte-wise tie-break for nearestModels: among ids sharing the same
// number of tokens, the one matching the requested string for longer is nearer, which puts
// ids on the same billing route first.
func commonPrefixLen(a, b string) int {
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// cleanWorkItemRef trims a launch's work item and bounds it: it lives in the meta file,
// which every session listing reads. nil when there is no key, since {ref} and the kind are
// all a rename wants from it.
func cleanWorkItemRef(in *session.WorkItemRef) *session.WorkItemRef {
	if in == nil || strings.TrimSpace(in.Key) == "" {
		return nil
	}
	// Provider in lower case and a Jira key in upper case, as links are keyed (#3134), so a launch
	// item matches the same item linked any other way. A bare GitHub number is left bare: {ref}
	// renders from it.
	provider := strings.ToLower(clipRunes(strings.TrimSpace(in.Provider), 32))
	key, page := clipRunes(strings.TrimSpace(in.Key), 200), ""
	if provider == "jira" {
		key = strings.ToUpper(key)
	}
	if session.IsForgeLinkProvider(provider) {
		// A forge key carries its host and can be longer than the clip, which would cut off its number.
		if k, ok := session.NormalizeLinkKey(provider, in.Key, ""); ok {
			key, page = k, forgeLaunchPage(provider, k, in.URL)
		}
	}
	out := &session.WorkItemRef{
		Provider: provider,
		Key:      key,
		Title:    clipRunes(strings.TrimSpace(in.Title), 300),
		Type:     clipRunes(strings.TrimSpace(in.Type), 64),
		URL:      page,
	}
	// Only the two known spellings: a reader must not have to guess what an unknown one means.
	switch in.Kind {
	case session.ItemKindPR, session.ItemKindIssue:
		out.Kind = in.Kind
	}
	for _, l := range in.Labels {
		if len(out.Labels) == 30 {
			break
		}
		if l = clipRunes(strings.TrimSpace(l), 64); l != "" {
			out.Labels = append(out.Labels, l)
		}
	}
	return out
}

// maxForgePage bounds a launch item's page. A longer one is dropped whole: cut off, it would name
// another item.
const maxForgePage = 1024

// forgeLaunchPage is the page a launch from a GitLab or Gitea / Forgejo item records: raw without its
// query and fragment, or "" when it is not that item's page under some base path of the key's host.
// Unlike a link made by hand it is not built from the connection. The session was started for the
// item the member was looking at, and a connection replaced since must not turn it into another
// server's item of the same key.
func forgeLaunchPage(provider, key, raw string) string {
	raw = strings.TrimSpace(raw)
	fk, ok := session.ParseForgeLinkKey(provider, key)
	if !ok || raw == "" || len(raw) > maxForgePage {
		return ""
	}
	if _, placed := forgeLinkBase(provider, fk, raw); !placed {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return "https://" + fk.Host + u.EscapedPath()
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// maxScheduleIDRunes bounds a stored schedule id.
const maxScheduleIDRunes = 64

// cleanScheduleID returns the id to store, or "" when it is unusable. A value holding a NUL or
// longer than the limit is dropped whole, never clipped: the Control Plane's DB mirror drops a
// NUL-bearing value whole (PostgreSQL TEXT rejects NUL), so a clipped or NUL-bearing id here
// would show on the live row and vanish on the stopped one.
func cleanScheduleID(id string) string {
	id = strings.TrimSpace(id)
	if strings.ContainsRune(id, 0) || utf8.RuneCountInString(id) > maxScheduleIDRunes {
		return ""
	}
	return id
}

// cleanQueueCategoryID returns the category id to store, or "" when it is unusable, by the same
// rule as cleanScheduleID: dropped whole, never clipped, so the live row and the DB mirror agree.
func cleanQueueCategoryID(id string) string {
	return cleanScheduleID(id)
}

// CreateOrigin resolves a new session's origin (ADR 0029 §6) from the create request.
// Precedence — most specific caller wins:
//  1. an explicit origin field (the af_write MCP's create_session sends "operator" plus
//     the conversation slug it belongs to);
//  2. Source="schedule"/"schedule-manual", which the CP scheduler ALREADY sends for the
//     mirror badge (docs/log/38) — deriving from it keeps the scheduler free of a new field;
//  3. "user" — the Console launch flow, the only path a human drives, and the only one
//     that legitimately arrives unlabeled.
//
// The conversation slug is only meaningful for operator-started sessions ("which operator
// conversation made this expensive purchase"), so it is dropped otherwise. The session name is
// the same idea one axis over (ADR 0073) and it is meaningful under exactly two origins —
// session (the parent that spawned this) and user (the session whose handoff proposal a person
// launched from). Under any other one the request loses it rather than growing a lineage
// nobody can read.
func CreateOrigin(req *CreateReq) (origin, conv, parent string) {
	if req.QueueDelivery != nil {
		// checkQueueCreate cleared the origin fields, so nothing below applies.
		return session.OriginQueue, "", ""
	}
	if req.Origin != "" {
		origin = session.ValidOrigin(req.Origin)
	} else if s := injectionSource(req.Source); s == TurnSourceSchedule || s == TurnSourceScheduleManual {
		origin = session.OriginSchedule
	} else {
		origin = session.OriginUser
	}
	switch origin {
	case session.OriginOperator:
		conv = req.OriginConv
	case session.OriginSession:
		// A create claiming origin=session without naming a parent would produce a child
		// nobody owns: no steering, no budget, and the recursion limit reads it as a root.
		// Degrade to the unlabeled default rather than record that.
		if !session.ValidName(req.OriginSession) {
			return session.OriginUser, "", ""
		}
		parent = req.OriginSession
	case session.OriginUser:
		parent = handoffProposalLineage(req.OriginSession, req.OriginProposal)
	}
	return origin, conv, parent
}

// handoffProposalLineage answers which session's handoff proposal seeded a Console launch —
// "" when the request cannot prove one (ADR 0073 decision 1, amendment 2026-09-10).
//
// The origin stays user and nothing else about the create changes: the session is not a child.
// It does not spend the proposing session's budget, that session cannot steer it or see it in
// list_child_sessions, and it may spawn children of its own — a person opened it, and decision
// 5's re-entry is exactly that. What is recorded is only "this work came from over there".
//
// ⚠️ VERIFIED, not believed. Everywhere else origin_session is resolved from the MCP server's
// own $AF_SESSION_NAME, which no model can write; this pair arrives from a browser, so taken on
// trust it would let anyone who can reach POST /sessions stamp an arbitrary lineage on an
// arbitrary session. The proof costs one small file read, because proposals are stored per
// PROPOSING session (HandoffProposalPath): an id that is on that session's file could only have
// been put there by that session. Naming another session's proposal id fails for the same
// reason — it is not in the file being read.
//
// A proposal already badged as launched still counts. Launching is not consuming: the badge is
// display, discarding is the user's call, and a second session grown from the same proposal has
// the same provenance as the first.
func handoffProposalLineage(from, proposalID string) string {
	from, proposalID = strings.TrimSpace(from), strings.TrimSpace(proposalID)
	if !session.ValidName(from) || proposalID == "" {
		return ""
	}
	list, err := ReadHandoffProposals(from)
	if err != nil {
		return ""
	}
	for _, p := range list {
		if p.ID == proposalID {
			return from
		}
	}
	return ""
}

// HandleCreateSession launches a claude session inside a detached tmux session.
func HandleCreateSession(w http.ResponseWriter, r *http.Request) {
	var req CreateReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	createSession(w, r, req)
}

// createSession is the create after its body is decoded, so a move can create its target
// in-process with the name it booked (CreateReq.name).
func createSession(w http.ResponseWriter, r *http.Request, req CreateReq) {
	c := &createRun{w: w, r: r, req: &req}
	if !c.validateKind() || !c.validateProject() || !c.validateQueue() || !c.validateRoute() || !c.claim() {
		return
	}
	defer c.settleClaim()
	if !c.checkDraft() || !c.refuseStart() {
		return
	}
	// The failure net for the reservations refuseStart took: registered before anything else can
	// refuse, so that no path keeps a place without a session. The slot is a no-op for a create
	// that is not a spawn.
	defer c.slot.release()
	defer func() { c.place.release() }()
	if !c.claimCoordinator() {
		return
	}
	// Held from the space's busy test until the meta is published, or the create gives up.
	defer c.releaseSpaceLaunch()
	defer c.releaseQueueDir()
	defer c.releaseCreated()
	defer c.closeLaunchWatch()
	if !c.validateOptions() || !c.resolveDriver() || !c.checkModel() || !c.checkRoute() || !c.resolveWorkingCopy() || !c.judgeDeferredDefault() || !c.identify() || !c.composeQueue() || !c.joinProject() || !c.checkCoordinatorPlacement() {
		return
	}
	if !c.checkDraft() {
		return
	}
	meta, ok := c.armMeta()
	if !ok {
		return
	}
	c.launch(meta)
}

// deliverInitialPromptFn is deliverInitialPrompt behind a seam. The ordering noteCreateOrigin
// documents — record, THEN deliver — is a requirement, not an incidental line order (ADR 0073
// decision 14), and the only way to observe it from a test is to be the delivery.
var deliverInitialPromptFn = deliverInitialPrompt

// createTurnOrigin is the TurnInput origin of create_session's initial prompt. It follows
// noteCreateOrigin's branches, in the same order, so the driver and the mirror's badge name the
// same origin for the launch task.
func createTurnOrigin(req *CreateReq, spawnParent string) agents.Origin {
	switch {
	case req.mcp != nil:
		return turnOrigin(TurnSourceMCP, "")
	case req.chatSource != "":
		return turnOrigin(req.chatSource, "")
	case req.QueueDelivery != nil:
		return turnOrigin(TurnSourceQueue, "")
	case req.ReportTo != "":
		return turnOrigin(injectionSource(req.Source), "")
	case scheduleInjectionSource(req.Source) != "":
		return turnOrigin(scheduleInjectionSource(req.Source), "")
	case spawnParent != "":
		return turnOrigin(TurnSourceSpawn, spawnParent)
	default:
		return turnOrigin("", "")
	}
}

// delivery is the scheduled run's own delivery (#1560), or nil.
func (req *CreateReq) delivery() *chatx.ScheduleDelivery {
	d := scheduleDeliveryOf(req.Source, req.ScheduleID, req.ScheduleSlot, req.ScheduleDelivery)
	if d != nil {
		d.PromptSum = chatx.PromptSum(req.InitialPrompt) // the launch task as it lands in the transcript
	}
	return d
}

// noteCreateOrigin remembers who a new session's launch task came from, so the mirror can badge
// its first user turn instead of rendering it as something the user typed.
//
// It must run BEFORE either launch path delivers the prompt. The record is matched to the turn
// by text when the turn appears, and delivery is asynchronous on the tui path and immediate on
// the managed one — recording afterwards is a race that loses the badge exactly when the turn
// arrives quickly. (It used to sit after delivery on both paths; ADR 0073 decision 14 moved it,
// which is also what badgeOriginOf's comment was written in anticipation of.)
//
// docs/log/51 Phase 2: the instruction ledger row is raised only for report_to — even with no
// initial_prompt, because the operator may steer the session by hand afterwards. The other two
// branches record provenance only; there is nowhere for them to report to.
func noteCreateOrigin(name string, req *CreateReq, spawnParent, origin string) {
	hasPrompt := strings.TrimSpace(req.InitialPrompt) != ""
	switch {
	case req.projectPrompt != nil:
		if hasPrompt {
			noteProjectPrompt(name, *req.projectPrompt, req.InitialPrompt, req.managed)
		}
	case req.mcp != nil:
		// The same record /mcp-input makes: a badge, and nothing else. No ledger row, no
		// Discord mirror and no fleet-graph arrow (fleetGraphActorFor drops TurnSourceMCP), and
		// ahead of the default branch, which would draw the prompt as the member's own.
		recordInjection(name, req.InitialPrompt, TurnSourceMCP)
	case req.chatSource != "":
		// The bound member typed the launch task in their own chat thread: badge it like a
		// reply from that provider, and draw the same fleet-graph arrow a reply draws.
		recordInjection(name, req.InitialPrompt, req.chatSource)
		if hasPrompt {
			recordFleetGraphInstruct(name, req.chatSource, "", "", req.InitialPrompt)
		}
	case req.QueueDelivery != nil:
		// A queue's fire (ADR 0137 §5): a badge of its own. No ledger row (it reports to no
		// conversation) and no fleet-graph arrow, like /mcp: the member did not type it.
		recordInjection(name, req.InitialPrompt, TurnSourceQueue)
	case req.ReportTo != "" || req.delivery() != nil:
		req.instr = chatx.AddScheduledInstruction(name, req.ReportTo, injectionSource(req.Source), req.delivery(), req.managed)
		recordInjection(name, req.InitialPrompt, injectionSource(req.Source)) // orchestrated start (docs/log/30 ② / docs/log/38)
		if hasPrompt {
			recordFleetGraphInstruct(name, injectionSource(req.Source), req.ReportTo, "", req.InitialPrompt)
		}
	case scheduleInjectionSource(req.Source) != "":
		// A session created by a schedule with reporting off: no ledger row, but remember
		// where the first prompt came from — otherwise that turn loses its badge (docs/log/38).
		recordInjection(name, req.InitialPrompt, scheduleInjectionSource(req.Source))
		if hasPrompt {
			recordFleetGraphInstruct(name, scheduleInjectionSource(req.Source), "", "", req.InitialPrompt)
		}
	case spawnParent != "":
		// A child another session started (ADR 0073). Its create carries no report_to, so
		// without this the launch task — envelope and all — renders as the user's own input.
		//
		// No fleet-graph InstructEvent here: the parent→child edge is already the BirthEvent
		// itself (origin=session, originSession=parent — recordFleetGraphBirth), and the
		// view draws it as a "spawn" arrow (ArrowVariant). An InstructEvent alongside it
		// would draw the same handoff twice.
		recordInjection(name, req.InitialPrompt, TurnSourceSpawn)
	default:
		// The ordinary Console launch (or one seeded from a handoff proposal): no
		// report_to, no schedule tag, not a spawn. No mirror badge either — it genuinely
		// is the user's own instruction — but the fleet graph still needs the arrow, or
		// the session's very first turn has no visible cause (ActorId "user", decision 4).
		// Restricted to origin=user/handoff: an operator/MCP call that simply chose not
		// to set report_to is NOT a person, and must not be drawn as one.
		if hasPrompt && (origin == session.OriginUser || origin == session.OriginHandoff) {
			fleetgraph.RecordInstruct("user", name, "", req.InitialPrompt)
		}
	}
}

// HandleIdempotencyLookup lets a client that lost the create response (a mid-launch
// timeout) find out what became of its request without risking a duplicate: it returns
// 200 + the created session once done, 202 while still launching, or 404 if no such
// create is (or is still) on record. The stdio MCP create_session tool polls this to
// reconcile a timed-out POST instead of retrying it. GET /sessions-idempotency/{key}.
//
// A durable key (session_idempotency.go) is also answered from its record on disk: 404
// not_created once it was abandoned or refused, 503 create_outcome_unknown when the record
// cannot be read or its create was cut off by a restart. A plain miss, or a key only reserved,
// stays not_found, which proves nothing: a create may not have begun yet. Only abandon turns a
// reserved key into a guarantee.
func HandleIdempotencyLookup(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	e, ok := createLedger.lookup(key)
	if !ok || e.state == createReserved {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no create on record for this key")
		return
	}
	writeCreateState(w, key, e)
}

// HandleIdempotencyReserve records a durable key before its create is sent (issue #2040), so
// that abandon may later answer "not created" for it. The answer names the key, which is how
// the caller tells this Agent from one without the route.
// POST /sessions-idempotency/{key}/reserve.
func HandleIdempotencyReserve(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if strings.TrimSpace(key) == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_key", "an idempotency key is required")
		return
	}
	if err := createLedger.reserve(key); err != nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "create_outcome_unknown", "the key could not be recorded")
		return
	}
	w.Header().Set(createKeyHeader, key)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"status": "reserved"})
}

// HandleIdempotencyAbandon is the lookup that settles a reserved key (issue #2040): when no
// create under it began, it records the key as abandoned, so a create under it that arrives
// later is refused (create_abandoned) and the 404 not_created it answers is a guarantee. A
// create that already began is reported as the lookup would; a key with no record at all is
// unknown (503), since an Agent that kept no record may have created under it.
// POST /sessions-idempotency/{key}/abandon.
func HandleIdempotencyAbandon(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if strings.TrimSpace(key) == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_key", "an idempotency key is required")
		return
	}
	writeCreateState(w, key, createLedger.abandon(key))
}

// createNotCreated is the 404 not_created answer. Refused is what the create under the key was
// answered when it was a queue delivery and the refusal can be kept.
type createNotCreated struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Refused *refusedCreate `json:"refused,omitempty"`
}

func writeCreateState(w http.ResponseWriter, key string, e createLedgerEntry) {
	w.Header().Set(createKeyHeader, key)
	switch e.state {
	case createDone:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(e.body)
	case createInflight:
		httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"status": "creating"})
	case createAbandoned, createRefused:
		ans := createNotCreated{Refused: e.refusal}
		ans.Error.Code, ans.Error.Message = "not_created", "no session was or will be created under this key"
		httpx.WriteJSON(w, http.StatusNotFound, ans)
	default:
		httpx.WriteErr(w, http.StatusServiceUnavailable, "create_outcome_unknown", "the outcome of the create under this key is unknown")
	}
}

// createKeyHeader and createOutcomeHeader are how a create's own answer names its key and
// outcome. A gateway or proxy between the caller and the Agent answers errors of its own
// (a 504 with a JSON body, say), and those must not read as "nothing was created".
const (
	createKeyHeader     = "X-AF-Create-Key"
	createOutcomeHeader = "X-AF-Create-Outcome"
)

// createOutcomeWriter stamps the answer of a create that owns its key: created for a 2xx,
// refused for anything else — the handler wrote an error and the ledger drops the key.
type createOutcomeWriter struct {
	http.ResponseWriter
	key   string
	wrote bool
	// keep is set for a queue delivery's create, whose refusal may be kept with its key
	// (refusedCreate.answered): refusal then holds a 400 or 409 body, up to refusedCreateBodyMax.
	// status is the answer's.
	keep    bool
	status  int
	refusal bytes.Buffer
}

// refusedCreateBodyMax bounds the refusal body the outcome writer holds in memory. It is what the
// Control Plane reads of a create's answer (memoQueueRunner.create), so a refusal it could read there
// is kept here too: a bad_model message lists catalogue ids, whose length nothing bounds. A longer
// body is cut, does not parse, and is recorded as a refusal without its answer.
const refusedCreateBodyMax = 1 << 20

func (c *createOutcomeWriter) WriteHeader(status int) {
	if !c.wrote {
		c.wrote, c.status = true, status
		outcome := "refused"
		if status >= 200 && status < 300 {
			outcome = "created"
		}
		c.Header().Set(createKeyHeader, c.key)
		c.Header().Set(createOutcomeHeader, outcome)
	}
	c.ResponseWriter.WriteHeader(status)
}

func (c *createOutcomeWriter) Write(b []byte) (int, error) {
	if !c.wrote {
		c.WriteHeader(http.StatusOK)
	}
	if c.keep && (c.status == http.StatusBadRequest || c.status == http.StatusConflict) {
		c.refusal.Write(b[:min(len(b), refusedCreateBodyMax-c.refusal.Len())])
	}
	return c.ResponseWriter.Write(b)
}

// HandleForkSession forks a session's conversation into a NEW session of the same
// kind (POST /sessions/{name}/fork). The fork shares the source's history up to now
// but then diverges independently — each CLI's native fork copies the conversation,
// leaving the source running/intact (claude --fork-session / opencode --session
// --fork / codex fork). The per-kind source id comes from agents.Forker; the fork's
// first launch (via ForkFrom) materializes the copy, and later launches resume it.
//
// An optional body `{"at": "<anchorId>"}` narrows it to a POINT fork (docs/log/55): the new
// session gets the history up to — but not including — that turn, so the user can retake
// it. The anchor is a transcript.Turn.AnchorID the mirror handed out; the kind's
// ForkAtResolver validates it and translates it into that engine's inclusivity. No body
// (or no `at`) keeps the original whole-conversation behaviour, so old clients are
// unaffected.
func HandleForkSession(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	// The body is optional: an empty one (the pre-docs/log/55 clients, and the "fork the
	// whole thing" path) decodes to EOF, which is not an error here. Anything else that
	// fails to parse IS one — silently forking the whole conversation because a typo'd
	// body was ignored is exactly the outcome §55 refuses to produce.
	var req struct {
		At string `json:"at"`
		// include=true carries over this message and the answer it got (continue from there).
		// The default (false) stops just before this message, so it can be retyped.
		Include bool `json:"include"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid fork request body")
		return
	}
	req.At = strings.TrimSpace(req.At)
	src, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "no_session", "session not found: "+name)
		return
	}
	ag := AgentOf(src.Kind)
	forker, canFork := ag.(agents.Forker)
	if !canFork || !ag.Caps().CanFork {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeForkUnsupportedKind, "this session type does not support forking")
		return
	}
	// The fork launches a new process of this kind: refuse it, with the reason, while its CLI is
	// missing, before anything is created.
	if ref := startRefusal(src.Kind); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	// A fork is a new session of the kind: refused while the member has switched the kind off.
	if status, code, msg := switchRefusal(NormalizeKind(src.Kind)); status != 0 {
		httpx.WriteErr(w, status, code, msg)
		return
	}
	// A fork inherits the selection (ADR 0128 decision 13) and is checked again like a create:
	// the connection may have expired or been revoked since the source was made.
	if ref := checkRouteLive(r.Context(), src.Kind, src.Route, src.Model, src.DriverKind()); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	// A fork is a new launch, judged by the credential policy like a create (ADR 0138 D12).
	// A fork has its working folder already, so a default model the folder proves is judged here,
	// before anything is created.
	policyRef, judged, deferred := judgeNewLaunch(src.Kind, src.Route, src)
	var check agents.LaunchCheck
	if deferred {
		policyRef, judged, check = deferredDefaultRefusal(src.Kind, src)
	}
	if policyRef != nil {
		httpx.WriteErr(w, policyRef.Status, policyRef.Code, policyRef.Message)
		return
	}
	// "Does point-forking exist at all" depends only on the request, so answer it before
	// looking at the conversation's state. Later on, an `at` sent to an unsupported kind
	// would come back with an unrelated reason such as "no conversation to fork yet",
	// making a design mistake in the flow look like a state problem.
	// Whether the launch route (managed or CLI) fits is the kind's business: the condition
	// differs per kind (opencode/codex need the runtime API, claude only has a TUI), so
	// demanding managed here would reject claude forever. The resolver answers that with
	// ErrForkAtRoute.
	resolver, hasResolver := ag.(agents.ForkAtResolver)
	if req.At != "" && (!hasResolver || !ag.Caps().CanForkAt) {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeForkAtUnsupported,
			"this session type cannot fork at a past message")
		return
	}
	if !session.DirExists(src.Dir) {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeForkMissingDir, "cannot fork: the working folder does not exist")
		return
	}
	// Resolve the fork point before ForkSource. No resolver depends on ForkSource's result
	// (each reads the conversation itself), so the order is free, and answering here first
	// gives a more concrete reason: telling a TUI session on the wrong launch route "there
	// is no conversation to fork yet" only makes the user add more conversation, and it
	// never starts working.
	// Stop when this fails: "asked for a point, got the whole conversation forked" arrives
	// with plausible-looking history, so the user cannot notice the breakage.
	var forkAt, pinned string
	if req.At != "" {
		var at string
		var err error
		if p, ok := ag.(agents.ForkAtPinner); ok {
			at, pinned, err = p.ResolveForkAtPinned(src, agents.ForkPoint{Anchor: req.At, Include: req.Include})
		} else {
			at, err = resolver.ResolveForkAt(src, agents.ForkPoint{Anchor: req.At, Include: req.Include})
		}
		if err != nil {
			code := errCodeForkBadAnchor
			if errors.Is(err, agents.ErrForkAtRoute) {
				code = errCodeForkAtUnsupported // the launch route, not the fork point, is the problem
			}
			httpx.WriteErr(w, http.StatusBadRequest, code, err.Error())
			return
		}
		forkAt = at
	}
	forkFrom, err := forker.ForkSource(src)
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "not_resumable", err.Error())
		return
	}
	// The point was resolved against `pinned`; forking another conversation with it (or, for a
	// point that means "everything", forking one the user did not look at) is refused.
	if pinned != "" && forkFrom != pinned {
		httpx.WriteErr(w, http.StatusConflict, errCodeForkBadAnchor,
			"the conversation changed while the fork point was being resolved; pick the message again")
		return
	}
	if checker, ok := ag.(agents.ForkSourceChecker); ok {
		if err := checker.CheckForkSource(src, forkFrom); err != nil {
			httpx.WriteErr(w, http.StatusBadRequest, "not_resumable", err.Error())
			return
		}
	}
	forkName := allocSessionName(src.Dir)
	title, _ := CleanTitle(forkTitle(src))
	// The driver is inherited: forking a managed session stays managed (copied through the
	// runtime's fork API, docs/log/27 P2), while tui keeps the CLI fork launch.
	meta := forkMeta(src, forkName, title, forkFrom, forkAt)
	// A fork is a launch of its own: it records what it starts on now (ADR 0138 D11), the
	// resolution the policy judged when it judged one.
	meta.LaunchRoute, check = judgedOr(judged, check, meta)

	if ag.Caps().UsesLabel {
		meta.Label = sessionLabelFor(src.Dir, title, meta.Name)
	}
	// At the handoff, the credential must still be the one the policy judged above.
	if ref := handoffRefusal(meta); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	// Held until the meta is written (reserveLaunch).
	releaseLaunch, lref := reserveLaunch(meta, &src)
	if lref != nil {
		httpx.WriteErr(w, lref.Status, lref.Code, lref.Message)
		return
	}
	defer releaseLaunch()
	// The Control Plane judged the fork on its own count; this judges it against the launches
	// only the Agent sees.
	claim, qref := claimSessionPlace(meta.Kind, meta.Name, true)
	if qref != nil {
		httpx.WriteErr(w, qref.Status, qref.Code, qref.Message)
		return
	}
	defer claim.release()
	if meta.DriverKind() == session.DriverManaged {
		d, ok := driverOf(meta)
		if !ok {
			httpx.WriteErr(w, http.StatusNotImplemented, "driver_unavailable",
				msgDriverUnavailable)
			return
		}
		if err := forgetFinishedStop(meta.Name, false); err != nil {
			httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", err.Error())
			return
		}
		if _, err := mcpx.StartManagedSession(d, meta); err != nil {
			discardUnpublishedLaunch(ag, meta)
			writeRuntimeErr(w, err)
			return
		}
		if ref := confirmLaunchRecord(&meta, check); ref != nil {
			abandonLaunch(meta) // discards the launch state too
			httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
			return
		}
	} else if err := startSessionTmux(meta, false); err != nil {
		discardUnpublishedLaunch(ag, meta)
		writeTmuxLaunchErr(w, err)
		return
	}
	stampLaunchRoot(&meta) // the process is up; the meta written is the one that names its root
	// A failed write discards the launch state too (persistLaunchedMeta).
	if err := persistLaunchedMeta(meta, session.WriteMetaChecked); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, errCodeMetaWriteFailed, err.Error())
		return
	}
	copyProjectInjection(src.Name, meta.Name)
	recordFleetGraphBirth(meta)
	httpx.WriteJSON(w, http.StatusCreated, wireSession(meta, true))
}

// HandleStopSession is the old name of "delete this session": it stops the session if it is
// running and moves it to the trash (ADR 0101 decision 1). The name stays so a Console older
// than the Agent still lands in the trash; a current Console sends DELETE /sessions/{name}?stop=1,
// which is the same thing. Stopping WITHOUT losing the row is /halt.
//
// It never touches the working copy (ADR 0101 decision 3): until then a delete that left a
// clean worktree without sessions removed it on the way out, so a session restored from the
// trash could come back to a folder that was gone.
func HandleStopSession(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	tn := session.TmuxName(name)
	meta, hadMeta := session.ReadMeta(name)
	live := tmuxx.HasSession(tn)
	if !live && !hadMeta {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	if !hadMeta {
		// A pane with no meta (an orphan) has nothing to put in the trash: end it, that is all.
		endRouteTokens(name)
		if out, err := EndPane(tn, paneRefreshCap); err != nil {
			httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", fmt.Sprintf("%v: %s", err, out))
			return
		}
		fleetgraph.RecordDeath(name, "", 0, 0)
		removeTerminalHistory(name)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"stopped": name})
		return
	}
	arch, code, err := trashSession(meta, true)
	if err != nil {
		WriteTrashErr(w, code, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"stopped": name, "deleted": name, "archive": arch})
}

// Error codes of TrashSession besides the shared errCodeLocked. Stable strings the Console
// maps (ERR_TEXT); session_running is the one handleDeleteSession has always returned.
const (
	TrashErrRunning = "session_running"
	// TrashErrResumed: the session came back to life (or its transcript grew) while it was
	// being moved to the trash, so nothing was deleted. Its own code, not session_running: a
	// Console that answers session_running by stopping and retrying must not stop a session
	// someone just resumed.
	TrashErrResumed = "session_resumed"
	TrashErrArchive = "archive_failed"
	TrashErrStop    = "tmux_failed"
)

// WriteTrashErr turns TrashSession's error code into the HTTP answer.
func WriteTrashErr(w http.ResponseWriter, code string, err error) {
	status := http.StatusInternalServerError
	switch code {
	case errCodeLocked:
		status = http.StatusForbidden
	case TrashErrRunning, TrashErrResumed:
		status = http.StatusConflict
	case "not_found":
		status = http.StatusNotFound
	}
	httpx.WriteErr(w, status, code, err.Error())
}

// HaltSession is haltSessionMeta for package main: stop a running session into the stopped,
// resumable state and return the meta as written. Deleting with ?stop=1 stops through it, so
// a delete folds a live session away by exactly the steps halt uses (the carry-over promoted
// first, agy given its graceful quit).
//
// It does NOT promote the carry-over (docs/log/75 P5): promoting is what tells a person "this
// session is waiting for your answer", and the session is about to go to the trash — the
// notice would point at a session that is gone.
func HaltSession(m session.Meta) (session.Meta, error) { return haltSession(m, false, false) }

// HaltSessionForRepoDelete keeps the halt button's resumable row and waits for
// any per-session Managed child to exit before the working copy is snapshotted.
func HaltSessionForRepoDelete(ctx context.Context, m session.Meta) error {
	// Give the child's graceful stop and forced termination a chance to run,
	// while keeping a delete bounded if the OS cannot reap it.
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	if _, err := haltSessionMeta(m); err != nil {
		return err
	}
	if err := agents.WaitManagedChildren(ctx, m.Name); err != nil {
		return fmt.Errorf("could not confirm the Managed child exited: %w", err)
	}
	return nil
}

// ForgetRuntime drops what the Agent holds in memory and in status files for a session it is
// about to forget: the managed handle, the live-state and exit records, the carried-over
// question. Called by the trash after the session's archive is written.
func ForgetRuntime(m session.Meta) {
	sid := session.UUID(m.Dir, m.Name)
	endRouteTokens(m.Name)
	dropManagedRuntime(m)
	agents.DropHeld(m.Name, agents.DropTrashed)
	dropPendingPeers(m.Name, "moved to the trash")
	status.Remove(sid)
	status.RemoveExit(m.Name)
	status.RemoveCarried(sid)
	status.RemoveRestoreNotes(sid)
	forgetSessionCaches(m.Name)
	forgetInputState(m.Name)
}

// forgetSessionCaches drops the per-name read caches (folded file list, priced spend) of a
// session being folded away by delete, archive or recreate. Both are rebuilt from the
// transcript on the next read, so a restore loses nothing; left in place the spend map would
// grow by one entry per session for the Agent's lifetime. Halt does not call it: a halted
// session is resumed in place and its entries are still valid. Each forget takes only its own
// mutex, briefly, so it nests under no other lock.
func forgetSessionCaches(name string) {
	forgetSessionFiles(name)
	forgetSpend(name)
	forgetSends(name)
	forgetTypedInput(name)
}

// RemoveManagedLedger is removeManagedLedger for package main. The trash keeps the ledger (a
// session in it can be restored and resumed); purging the archive is what drops it.
//
// trashed are the sessions the remaining trash archives hold (see agents.SlotPurger).
func RemoveManagedLedger(m session.Meta, trashed []session.Meta) { removeManagedLedger(m, trashed) }

// HandleHaltSession stops a RUNNING session into the stopped (resumable) state: it
// kills the live tmux but KEEPS the meta visible (Archived stays false), so the row
// stays listed and the user can resume it later (claude --resume). This is the
// button counterpart of quitting in the terminal — distinct from /stop (the old name of
// delete: it moves the session to the trash) and /archive (which hides it).
// An optional JSON body {"disarm_report":true} additionally cancels a pending
// one-shot operator report (docs/log/30) — sent by the MCP stop_session tool, whose stop
// means "instruction cancelled"; the Console halt sends no body and keeps the arm.
func HandleHaltSession(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	var body struct {
		DisarmReport bool `json:"disarm_report"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body) // body is optional (Console sends none)
	done, ref := admitRunHalt(m, scheduledRunAt(r))
	if ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	defer done()
	if body.DisarmReport {
		// Disarm even when the session turns out to be already stopped below: the
		// operator's intent (cancel the instruction) does not depend on liveness.
		chatx.DisarmSessionReport(name)
	}
	m, err := haltProving(m)
	if body.DisarmReport {
		// The operator withdrew its instructions, so its prompts held for the next start go
		// too (#1257); peer messages and scheduled prompts stay. After the halt, so the live
		// queue cannot start one of them in between.
		agents.DropHeldOrigin(name, agents.OriginOperator, agents.DropWithdrawn)
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wireSession(m, false))
}

// haltSessionMeta is the halt itself, without the HTTP shell: kill the live pane (or drop the
// managed handle) and leave the meta listed and resumable. It returns the meta as written.
//
// Extracted so the "stop after this turn" arm (session_stop_after_turn.go, docs/log/85) folds a
// session away through THIS path rather than growing a second one. Every step below is
// ordering that was learned the hard way — the carry-over promoted before the process that
// holds the interaction dies, the bridge disconnected before the pane goes, agy given its
// graceful quit — and a second folding path silently misses them (ADR 0055 decision 12).
func haltSessionMeta(m session.Meta) (session.Meta, error) { return haltSession(m, true, false) }

// haltSession is haltSessionMeta with the carry-over promotion made optional: true for every
// halt that leaves a resumable row behind, false only for a delete (HaltSession). prove lets the
// stop record that it found the session finished; only haltProving, which holds the gate, sets it.
func haltSession(m session.Meta, promote, prove bool) (session.Meta, error) {
	name := m.Name
	// First, and also for a session that is already stopped: a token of a pane that ended by
	// itself may still be within its lifetime.
	endRouteTokens(name)
	forgetTypedBox(name)   // what was typed and not sent goes with the process
	conversationUnsaved(m) // the stop is one of the times a held change is written
	if m.DriverKind() == session.DriverManaged {
		// Promote the carry-over BEFORE DropHandle (docs/log/75 P5): a pending Interaction
		// lives only inside the runtime handle and is gone the moment it is dropped —
		// calling later finds ManagedAlive false and gets nothing.
		if promote {
			PromoteCarriedFor(m)
		}
		finished := prove && idleAtHalt(m) // before the handle and the record go
		alive := ManagedAlive(m)
		// halt on managed means dropping the runtime handle; the daemon is shared, so it
		// keeps running. The meta stays, so the row reads as stopped (resumable) — the same
		// semantics as tui's kill-session. DropHandle aborts the running turn.
		dropManagedRuntime(m)
		status.Remove(session.UUID(m.Dir, name))
		fleetgraph.RecordDeath(name, "", 0, 0) // halt: a deliberate stop, same as write site ②
		return stampHalted(m, finished, !alive), nil
	}
	tn := session.TmuxName(name)
	if !tmuxx.HasSession(tn) {
		return clearStopArm(m), nil // already stopped — nothing to do
	}
	// Best-effort: disconnect any active Remote Control bridge before killing the
	// pane, so a later resume's autoconnect registers fresh under the current
	// title instead of resuming the stale one (see disconnectRemoteControl).
	disconnectRemoteControl(name, m)
	// Promote the carry-over BEFORE killing the pane (docs/log/75 P5). claude's pending
	// state is the on-disk pending-* files and can still be read later, but kiro's approval
	// panel exists only as text in the pane and is gone after kill-session. Promoting is
	// idempotent for claude, and the status.Remove below does not erase the carry-over.
	if promote {
		PromoteCarriedFor(m)
	}
	finished := prove && idleAtHalt(m) // before the pane and the record go
	// Kinds that only flush their resume state on a graceful exit (agy) get a
	// chance to quit on their own; true = the pane already ended, skip the kill.
	stopped := false
	if gs, ok := AgentOf(m.Kind).(agents.GracefulStopper); ok {
		stopped = gs.GracefulStop(m)
	}
	if !stopped {
		if out, err := EndPane(tn, paneRefreshCap); err != nil {
			return m, fmt.Errorf("%v: %s", err, out)
		}
	}
	status.Remove(session.UUID(m.Dir, name))
	// Stamp StoppedAt now so the prune TTL starts here (HandleListSessions would
	// otherwise stamp it on the next poll; doing it here keeps the wire consistent).
	fleetgraph.RecordDeath(name, "", 0, 0) // halt: a deliberate stop, same as write site ②
	return stampHalted(m, finished, false), nil
}

// stampHalted records a halt on the meta as it is on disk now, not on m: m was read before a
// kill / GracefulStop / DropHandle that can take seconds, and writing it back would roll back
// whatever changed meanwhile — a deletion lock among them (issue #950). A stop also consumes
// the arm whoever pressed it (docs/log/85): left on disk it would ride through the resume and
// fold the session away again at the end of a turn nobody armed. m, stamped the same way, is
// what comes back when the meta is gone (deleted meanwhile — nothing to write).
//
// finished records the proof of a finished turn; keep carries the proof of the stop before over to
// this one, for a stop that found nothing running to look at.
func stampHalted(m session.Meta, finished, keep bool) session.Meta {
	defer invalidateOverviewFacts(m.Name)
	agents.NotePrompt(m.Name, time.Time{}) // before the arm is cleared (setRunStopArm)
	stoppedAt := time.Now().Format(time.RFC3339)
	halt := func(cur *session.Meta) bool {
		proved := finished || (keep && cur.FinishedStopAt != "" && cur.FinishedStopAt == cur.StoppedAt)
		cur.StoppedAt = stoppedAt
		cur.FinishedStopAt = ""
		if proved {
			cur.FinishedStopAt = stoppedAt
		}
		cur.StopAfterTurnAt = ""
		return true
	}
	if cur, ok := UpdateSessionMeta(m.Name, halt); ok {
		return cur
	}
	halt(&m)
	return m
}

// markArchived puts m on the shelf. A row that is already archived keeps its date: archiving
// twice must not push back the removal of its ~/.af-work folder.
func markArchived(m *session.Meta) {
	if !m.Archived {
		m.ShelfRevision = rand.Text()
	}
	if !m.Archived || m.ArchivedAt == "" {
		m.ArchivedAt = time.Now().UTC().Format(time.RFC3339)
	}
	m.Archived = true
	agents.NotePrompt(m.Name, time.Time{}) // a restore begins anew
	m.CoordinatorKey = ""                  // a restore does not reinstate a coordinator
}

// clearArchived takes m off the shelf; the date goes with it so a later archive starts a new
// week.
func clearArchived(m *session.Meta) {
	m.Archived = false
	m.ArchivedAt = ""
	m.ShelfRevision = ""
}

// HandleArchiveSession hides a session from the active list but KEEPS its meta (and
// jsonl), so it can be restored later. Kills the live tmux session if any. This is
// the non-destructive counterpart to delete (which moves the session to the trash).
func HandleArchiveSession(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	var guard func() error
	switch v, set := r.URL.Query()["unless_run_child"]; {
	case !set:
	case len(v) == 1 && v[0] == "1":
		guard = func() error { return refuseIfRunChildListed(name) }
	default:
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "unless_run_child takes the value 1")
		return
	}
	if r.URL.Query().Get("unless_coordinator") == "1" {
		// Held to the end: a first prompt delivered meanwhile could make it the coordinator after
		// the look, and the archive would stop its work before it is refused.
		unlock, ok := moveOpLock(name)
		if !ok {
			httpx.WriteErr(w, http.StatusConflict, "project_prompt_busy", "this session is being moved, or its first prompt is being sent")
			return
		}
		defer unlock()
		others := guard
		guard = func() error {
			if err := refuseIfCoordinator(name); err != nil || others == nil {
				return err
			}
			return others()
		}
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	// Asked once before anything is folded away, so the common refusal stops nothing and promotes
	// nothing; archiveSession asks again under the meta lock, which is what makes it hold.
	if guard != nil {
		if err := guard(); err != nil {
			writeArchiveGuardErr(w, err)
			return
		}
	}
	if err := archiveSession(m, guard); err != nil {
		if errors.Is(err, errRunChildListed) || errors.Is(err, errRunChildUnknown) || errors.Is(err, errCoordinatorKept) {
			writeArchiveGuardErr(w, err)
			return
		}
		httpx.WriteErr(w, http.StatusInternalServerError, errCodeMetaWriteFailed, "could not shelve the session: "+err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"archived": name})
}

// ArchiveSession is the archive itself, without the HTTP shell: fold the session away
// (killing a live pane or dropping the managed handle) and move it to the shelf. Deleting a
// working copy calls it too, for the stopped AI sessions that lived in it (ADR 0101
// decision 4): the working copy goes, the conversation stays on the shelf.
func ArchiveSession(m session.Meta) error { return archiveSession(m, nil) }

// ArchiveSessionIf is ArchiveSession with archiveSession's guard, for a working-copy delete.
func ArchiveSessionIf(m session.Meta, guard func() error) error { return archiveSession(m, guard) }

// archiveSession is ArchiveSession with a guard: when guard is not nil it is asked under the meta
// lock right before the shelf mark, and an error from it writes nothing and is returned as is.
// What the guard reads is then ordered against every meta write, a restore's included. The
// fold-away before the mark has already run by then; callers ask the guard once beforehand too.
func archiveSession(m session.Meta, guard func() error) error {
	name := m.Name
	// Captured BEFORE the kill below: HandleListSessions (write site ②) never sees this
	// session again once it is archived (`if m.Archived { continue }`), so this is the
	// ONLY chance to record that a run actually ended here. Skipping it for an
	// already-stopped session avoids a second death on top of the one list already wrote.
	tn := session.TmuxName(name)
	wasAlive := tmuxx.HasSession(tn) || (m.DriverKind() == session.DriverManaged && ManagedAlive(m))
	// Promote the carry-over BEFORE killing the pane (docs/log/75 P5, ADR 0055 decision 12).
	// Archiving, like halt, folds a session away while it may still hold a pending modal,
	// and cursor's ACP request, kiro's approval panel and a managed Interaction all live
	// only inside the process: called after kill-session / DropHandle it gets nothing, and
	// the question is lost silently.
	PromoteCarriedFor(m)
	endRouteTokens(name)
	if tmuxx.HasSession(tn) {
		_, _ = EndPane(tn, paneRefreshCap)
	}
	dropManagedRuntime(m) // managed: drop the runtime handle instead of a pane
	forgetSessionCaches(name)
	status.Remove(session.UUID(m.Dir, name))
	status.RemoveExit(name)
	if wasAlive {
		fleetgraph.RecordDeath(name, "", 0, 0) // write site ④, part 1: end the run being folded away
	}
	// The mark and the clean-up after it hold the gate, so a restore lands before both or after
	// both (shelf_gate.go).
	lease := enterForShelf(name)
	if beforeArchiveMark != nil {
		beforeArchiveMark(name)
	}
	// Written onto the meta as it is now: m is a snapshot (a working-copy delete passes one from
	// ListMetas), and writing it back would roll back a lock set meanwhile — or bring back a
	// session deleted meanwhile.
	var refused error
	_, wrote, err := updateSessionMetaChecked(name, func(cur *session.Meta) bool {
		if guard != nil {
			if refused = guard(); refused != nil {
				return false
			}
		}
		markArchived(cur)
		// Archiving folds the session away too, so it consumes the stop-after-turn arm for the
		// same reason halt does (docs/log/85): an arm surviving into the restore would stop the
		// session again at the end of a turn nobody armed.
		cur.StopAfterTurnAt = ""
		return true
	})
	if !wrote {
		lease.Release()
		if refused != nil {
			return refused
		}
		return err
	}
	dropShelvedInputs(name)
	lease.Release()
	// Last, outside the gate: the Control Plane's delete can take its timeout, and a restore that
	// lands meanwhile must not have its inputs dropped or its graph row overwritten by this archive.
	cancelArchivedResume(name)
	return nil
}

// HandleRestoreSession brings an archived session back into the active list as a
// stopped session (the user clicks it to resume). The conversation (jsonl) is intact.
func HandleRestoreSession(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	m, ok, err := restoreSession(r.Context(), name, nil)
	if errors.Is(err, errRestoreGate) {
		writeRestoreBusy(w)
		return
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, errCodeMetaWriteFailed, "could not restore the session: "+err.Error())
		return
	}
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wireSession(m, false))
}

// RestoreSession takes a session off the shelf without the HTTP shell.
func RestoreSession(name string) (session.Meta, bool) {
	m, ok, _ := restoreSession(context.Background(), name, nil)
	return m, ok
}

// ShelvedRestoreBudget is the one wait a working-copy restore spends on its sessions' gates, shared
// by all of them (RestoreShelvedSession). Its caller holds the deletion gate and the cleanup lock,
// which every other delete and lock in the workspace waits for, so the wait must not grow with the
// number of sessions.
func ShelvedRestoreBudget() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), shelvedRestoreGateWait)
}

// RestoreShelvedSession rechecks the folder and shelf state under the meta lock. budget comes from
// ShelvedRestoreBudget: the session's gate is waited for only while it lasts, and once it has run
// out only a free gate is taken (lifegate.Lock takes a free gate without looking at its context).
// A session that no longer qualifies is skipped before any wait, and so is one someone else
// restored while this one waited; one whose gate stayed held is an error, which the caller reports
// as an incomplete restore to run again.
func RestoreShelvedSession(budget context.Context, name string, belongs func(session.Meta) bool) error {
	gone := func() bool {
		m, st := session.ReadMetaState(name)
		return st == session.MetaAbsent || st == session.MetaOK && (!m.Archived || !belongs(m))
	}
	if gone() {
		return nil
	}
	_, _, err := restoreSessionLocked(func() (*lifegate.Exclusive, error) { return lifegate.Lock(budget, name) }, name, belongs)
	if errors.Is(err, errRestoreGate) && gone() {
		return nil
	}
	return err
}

// errRestoreGate is a restore that could not take the session's lifecycle gate in time.
var errRestoreGate = errors.New("the session's lifecycle gate could not be taken")

// restoreSession takes the session off the shelf with its lifecycle gate held exclusively, so an
// archive's mark and its clean-up are either both before it or both after it (shelf_gate.go).
func restoreSession(ctx context.Context, name string, belongs func(session.Meta) bool) (session.Meta, bool, error) {
	return restoreSessionLocked(func() (*lifegate.Exclusive, error) { return lockForRestore(ctx, name) }, name, belongs)
}

// restoreSessionLocked is restoreSession with the way the gate is taken given by the caller.
func restoreSessionLocked(lock func() (*lifegate.Exclusive, error), name string, belongs func(session.Meta) bool) (session.Meta, bool, error) {
	x, err := lock()
	if err != nil {
		return session.Meta{}, false, fmt.Errorf("%w: %w", errRestoreGate, err)
	}
	defer x.Unlock()
	// Under the meta lock, on the meta as it is now: a lock set, or a delete, since the read
	// above must not be rolled back (ADR 0101).
	m, ok, err := updateSessionMetaChecked(name, func(m *session.Meta) bool {
		if belongs != nil && (!m.Archived || !belongs(*m)) {
			return false
		}
		gitx.ReleaseFromDelete(name)
		clearArchived(m)
		if m.ArchivedBy != "" { // the member takes it back, and its parent does not archive it again
			m.ArchivedBy, m.ArchiveKept = "", true
		}
		m.StoppedAt = "" // re-stamped on next list, resetting the prune clock
		return true
	})
	if !ok {
		return m, false, err
	}
	// Restore only un-hides the row (§101.8: it never starts anything — the caller answers a
	// STOPPED session). RecordRevive belongs to the branch in HandleListSessions that observes
	// the slot actually come back alive.
	fleetgraph.RecordArchived(name, false)
	return m, true, nil
}

// sortSessionsNewestFirst orders newest first. CreatedAt has one-second precision and the
// queue starts several sessions per tick, so Name breaks ties; without it equal keys come
// back in gather order, which differs between polls.
func sortSessionsNewestFirst(sessions []session.Session) {
	sort.SliceStable(sessions, func(i, j int) bool {
		return sessionBefore(sessions[i].CreatedAt, sessions[i].Name, sessions[j].CreatedAt, sessions[j].Name)
	})
}

func sessionBefore(created, name, otherCreated, otherName string) bool {
	if created != otherCreated {
		return created > otherCreated
	}
	return name < otherName
}

// HandleListArchived keeps the Console's unpaged restore list when no limit or cursor is supplied.
func HandleListArchived(w http.ResponseWriter, r *http.Request) {
	after, limit, err := archivePageArgs(r.URL.Query())
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	sessions, next := archivedRows(after, limit)
	// Echo the limit even on the last page so the caller can distinguish an
	// older Agent that silently ignored the search and pagination parameters.
	if next != "" {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"sessions": sessions, "limit": limit, "nextCursor": next})
		return
	}
	if limit > 0 {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"sessions": sessions, "limit": limit})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

// HandleRecreateSession starts a fresh session in the slot while PRESERVING the old
// one: the old session is archived (hidden from the active list but kept + restorable,
// its jsonl intact), NOT discarded, and a new session (fresh slug/sid, same
// title/dir/model/kind) is minted and pre-launched live. Allocating a new slug (hence
// a new sid) rather than reusing the old id lets the fresh session survive detached
// until the browser attaches (a reused id would exit first), so we pre-launch here
// like create — which lets the Console open it straight into chat. Non-destructive:
// the past conversation stays recoverable from the archive. Returns the new (alive)
// session.
func HandleRecreateSession(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	lease, ok := enterSessionGate(w, r, name)
	if !ok {
		return
	}
	defer lease.Release()
	m, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	if ref := refuseForCoordinator(m); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	// Before the old identity is archived and killed: a recreate whose CLI is missing would only
	// fail after destroying the running session.
	if ref := startRefusal(m.Kind); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	// The new slot is a new session of the kind: refused while the member has switched the kind
	// off, before the old identity is archived.
	if status, code, msg := switchRefusal(NormalizeKind(m.Kind)); status != 0 {
		httpx.WriteErr(w, status, code, msg)
		return
	}
	// The slot keeps its explicit selection, and a selection that no longer holds is found here,
	// not after the old identity is archived and killed.
	if ref := checkRouteLive(r.Context(), m.Kind, m.Route, m.Model, m.DriverKind()); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	// The new slot is a new launch: the credential policy judges it like a create, before the old
	// identity is archived and killed.
	// The slot's folder is known, so a default model it proves is judged here too: a probe that
	// times out must refuse before the old pane is stopped, never after.
	policyRef, judged, deferred := judgeNewLaunch(m.Kind, m.Route, m)
	var check agents.LaunchCheck
	if deferred {
		policyRef, judged, check = deferredDefaultRefusal(m.Kind, m)
	}
	if policyRef != nil {
		httpx.WriteErr(w, policyRef.Status, policyRef.Code, policyRef.Message)
		return
	}
	// The new slot runs where the old one did. Reserved before the old one is stopped and
	// archived, and held until the new meta is written (reserveLaunch): a delete deciding in
	// between would find neither slot, and one that has decided refuses the recreate while the
	// old slot is still as it was. The reservation carries no name: what starts under it is the
	// successor, which a spawn that knows the old slot does not know (spawnCopyLaunchRefusal).
	successor := m
	successor.Name = ""
	releaseLaunch, lref := reserveLaunch(successor, &m)
	if lref != nil {
		httpx.WriteErr(w, lref.Status, lref.Code, lref.Message)
		return
	}
	defer releaseLaunch()
	// The old slot stops before the successor runs; the place under the member's limit is held so
	// that no other start takes it. Never refused: the member asked.
	quotaPlace, _ := claimSessionPlace(m.Kind, m.Name, false)
	defer quotaPlace.release()
	// Archive the old identity: kill its tmux, clear the live status cache, hide it from
	// the active list. Keep the meta + jsonl (and any captured resume id) so it restores.
	// Captured BEFORE the kill below, same reason as HandleArchiveSession: once Archived is
	// true, HandleListSessions never looks at this name again, so this is the only chance
	// to record that the run actually ended.
	tn := session.TmuxName(name)
	wasAlive := tmuxx.HasSession(tn) || (m.DriverKind() == session.DriverManaged && ManagedAlive(m))
	// Promote the carry-over BEFORE killing the pane (docs/log/75 P5, ADR 0055 decision 12).
	// Recreating also folds the old session away, and a pending question / approval request
	// does not survive kill-session / DropHandle — calling later gets nothing.
	PromoteCarriedFor(m)
	endRouteTokens(m.Name)
	if tmuxx.HasSession(tn) {
		_, _ = EndPane(tn, paneRefreshCap)
	}
	dropManagedRuntime(m) // managed: drop the runtime handle instead of a pane
	forgetSessionCaches(m.Name)
	status.Remove(session.UUID(m.Dir, m.Name))
	status.RemoveExit(m.Name)
	if wasAlive {
		fleetgraph.RecordDeath(m.Name, "", 0, 0) // write site ④, part 1: end the run being folded away
	}
	// Onto the meta as it is now, not m: the kill above takes seconds, and m written back would
	// roll back a lock set meanwhile (issue #950). Gone meanwhile = deleted, and a recreate of a
	// deleted session would bring its slot back, so stop here.
	// The shelf is provisional until the successor launches: the old slot's usage-limit booking
	// is left alone until then.
	// wasShelved is read on the meta being written, not on m: a recreate of a slot that was on the
	// shelf already must not put it on the active list when its successor fails.
	wasShelved := false
	_, shelf, wrote, err := shelveProvisionally(m.Name, func(cur *session.Meta) bool {
		wasShelved = cur.Archived
		markArchived(cur)
		return true
	})
	defer unmarkShelvedProvisionally(m.Name, shelf) // an exit that neither confirms nor rolls back
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, errCodeMetaWriteFailed, "could not shelve the old session: "+err.Error())
		return
	}
	if !wrote {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	// The held inputs of the old slot stay on disk until the successor has launched: a failed
	// launch puts the slot back on the active list, and its next start delivers them.
	dropPendingPeers(m.Name, "recreated: the old session is archived")
	fleetgraph.RecordArchived(m.Name, true) // write site ④, part 2: AFTER the death above, never before

	// Fresh identity, same slot. No ForkFrom — recreate means "start empty", not
	// "re-copy the fork source". The driver is inherited: a slot created managed is
	// recreated managed (docs/log/27 P2).
	place := sessionPlaceOf(m.Dir, m.Subdir)
	newMeta := session.Meta{
		Name: allocSessionName(m.Dir), Dir: m.Dir, Subdir: m.Subdir, SubdirOwned: m.SubdirOwned, Model: m.Model, Effort: m.Effort, Mode: m.Mode,
		Kind: m.Kind, Driver: m.Driver, Route: m.Route.Clone(), SkipPermissions: m.SkipPermissions, SpendCapUSD: m.SpendCapUSD,
		MuseContributorMode: m.MuseContributorMode, Title: m.Title, Color: m.Color, Place: place, Repo: repoName(place, m.Dir), Branch: gitx.GitCurrentBranch(m.Dir),
		CreatedAt: time.Now().Format(time.RFC3339), SSM: m.SSM,
		// recreate means "make the same slot again, empty", so the origin is inherited (ADR 0029 §6).
		Origin: session.OriginOf(m), OriginConv: m.OriginConv, OriginSession: m.OriginSession,
		ChildStarts: m.ChildStarts, ArchiveKept: m.ArchiveKept, RepositorySessionOf: m.RepositorySessionOf,
		// The same slot keeps its studio (ADR 0100 decision 2); rebindStudioOnRecreate below moves
		// the studio's own `session` over, or drops this copy when it cannot.
		Studio: m.Studio, ProjectID: m.ProjectID, UnderProjects: projectsAbove(m),
	}
	session.CarryWorkItems(&newMeta, m)
	if AgentOf(newMeta.Kind).Caps().UsesLabel {
		newMeta.Label = sessionLabelFor(newMeta.Dir, newMeta.Title, newMeta.Name)
	}
	// The new slot is a new launch, recorded on what it starts on now (ADR 0138 D11).
	newMeta.LaunchRoute, check = judgedOr(judged, check, newMeta)
	// The new slot takes the studio over before it launches, for the same reason as a create;
	// a launch that fails hands it back to the old slot.
	rebindStudioOnRecreate(&newMeta, m.Name)
	if r, ok := repositoryBlocks.Read(m.Name); ok && newMeta.RepositorySessionOf != "" {
		if err := repositoryBlocks.Write(newMeta.Name, r); err != nil {
			log.Printf("keep the role text of %s: %v", newMeta.Name, err)
		}
	}
	writeFailure := func(ref SpawnRefusal) {
		if newMeta.Studio != "" && imagegen.BindStudioSession != nil {
			_, _ = imagegen.BindStudioSession(newMeta.Studio, m.Name, newMeta.Name)
		}
		// A slot that was on the shelf before the recreate stays there: the failure is not a reason
		// to list it again. The deferred unmark releases the recreate's hold on the shelf.
		if wasShelved {
			httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
			return
		}
		if err := unshelveProvisionally(m.Name, shelf); err != nil {
			ref.Message += fmt.Sprintf("\nCould not automatically restore the old session %s: %v. Open Archived sessions (the shelf) and choose Restore for the old session.", m.Name, err)
		}
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
	}
	// At the handoff, the credential must still be the one the policy judged before the archive.
	if ref := handoffRefusal(newMeta); ref != nil {
		writeFailure(SpawnRefusal{ref.Status, ref.Code, ref.Message})
		return
	}
	quotaPlace.named(newMeta.Name) // the old slot is gone: once it runs, the successor is counted once
	if newMeta.DriverKind() == session.DriverManaged {
		d, ok := driverOf(newMeta)
		if !ok {
			writeFailure(SpawnRefusal{http.StatusNotImplemented, "driver_unavailable", msgDriverUnavailable})
			return
		}
		if _, err := mcpx.StartManagedSession(d, newMeta); err != nil {
			discardUnpublishedLaunchOf(newMeta)
			writeFailure(runtimeFailure(err))
			return
		}
		if ref := confirmLaunchRecord(&newMeta, check); ref != nil {
			abandonLaunch(newMeta)
			writeFailure(SpawnRefusal{ref.Status, ref.Code, ref.Message})
			return
		}
	} else if err := launchTmuxFn(newMeta, false); err != nil {
		discardUnpublishedLaunchOf(newMeta)
		writeFailure(tmuxLaunchFailure(err))
		return
	}
	stampLaunchRoot(&newMeta) // the new slot's process is up; its meta names the root it entered
	if err := persistLaunchedMeta(newMeta, session.WriteMetaChecked); err != nil {
		writeFailure(SpawnRefusal{http.StatusInternalServerError, errCodeMetaWriteFailed, err.Error()})
		return
	}
	recordFleetGraphBirth(newMeta)
	handOverSpawnLineage(m.Name)
	// Only now that the old slot stays on the shelf: a failed launch above takes it off again,
	// with its usage-limit booking intact.
	confirmProvisionalShelf(m.Name, shelf)
	agents.DropHeld(m.Name, agents.DropRecreated)
	httpx.WriteJSON(w, http.StatusOK, wireSession(newMeta, true))
}

// unarchiveAfterFailedRecreate puts the old slot back on the active list when the successor
// never launched, so a launch failure does not silently drop it. On the meta as it is now: the
// failed launch took seconds, and a lock set meanwhile must survive (issue #950).
func unarchiveAfterFailedRecreate(name string) error {
	_, wrote, err := updateSessionMetaChecked(name, func(cur *session.Meta) bool {
		clearArchived(cur)
		return true
	})
	if wrote {
		fleetgraph.RecordArchived(name, false)
	}
	return err
}

// forkSids is the ancestry a fork of src records: src's own, then src. The whole chain, not
// just the parent — a fork of a fork carries the grandparent's pasted paths too
// (session.Meta.ForkSids).
func forkSids(src session.Meta) []string {
	return append(slices.Clone(src.ForkSids), session.UUID(src.Dir, src.Name))
}

// forkMeta is the meta a fork of src starts with. Its own function so what a fork records —
// the ancestry the cache orphan scan relies on above all — can be checked without driving a
// real fork, which needs a real source conversation.
func forkMeta(src session.Meta, forkName, title, forkFrom, forkAt string) session.Meta {
	now := time.Now()
	place := sessionPlaceOf(src.Dir, src.Subdir)
	fork := session.Meta{
		Name: forkName, Dir: src.Dir, Subdir: src.Subdir, SubdirOwned: src.SubdirOwned, Model: src.Model, Effort: src.Effort, Mode: src.Mode,
		Kind: src.Kind, Driver: src.Driver, Title: title, SkipPermissions: src.SkipPermissions,
		MuseContributorMode: src.MuseContributorMode,
		// Same kind, so the selection is inherited (ADR 0128 decision 13); HandleForkSession has
		// re-validated it before this meta is built.
		Route: src.Route.Clone(),
		// The budget value carries over, the hit does not: the fork's spend starts from the
		// instant it was made, to the sub-second (SpendFrom), so it has spent nothing yet.
		SpendCapUSD: src.SpendCapUSD, SpendFrom: now.Format(time.RFC3339Nano),
		Place:     place,
		Repo:      repoName(place, src.Dir),
		Branch:    gitx.GitCurrentBranch(src.Dir),
		CreatedAt: now.Format(time.RFC3339), ForkFrom: forkFrom, ForkAt: forkAt,
		ForkSids: forkSids(src),
		// Studio is deliberately NOT inherited: one studio has one session, and a fork bound to
		// the same studio would be a second writer of its draft (ADR 0100 decision 2).
		// A session grown from a handoff has origin=handoff (ADR 0029 §6). Inheriting the
		// source's origin would blend it into "sessions a human opened" and hide the spend
		// handoffs add. The originating conversation IS inherited from the parent, so a
		// handoff from an operator-started session stays traceable in the same chain.
		// OriginSession rides along only for a source in an unattended chain (forkLineage):
		// forking a child keeps the lineage, so the successor still cannot spawn, while its
		// origin=handoff keeps it out of the parent's steering set. Forking a session a person
		// launched from a handoff proposal inherits nothing — see forkLineage.
		Origin: session.OriginHandoff, OriginConv: src.OriginConv, OriginSession: forkLineage(src),
		// The copied conversation started them, and its member has not written to it since.
		ChildStarts: src.ChildStarts,
		// No second block: the copied conversation holds what the source had (ADR 0158 decision 9).
		ProjectID: src.ProjectID, UnderProjects: projectsAbove(src),
		// The copied conversation holds what the source was told.
		FromMCP: src.FromMCP,
	}
	// The fork works in the same working copy, so it renames the same branch for the same item,
	// and is on the same tickets and PRs.
	session.CarryWorkItems(&fork, src)
	return fork
}
