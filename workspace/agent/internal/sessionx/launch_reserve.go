package sessionx

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/managed"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// errCodeDeleteUnfinished refuses a launch of a session whose folder a delete took without settling
// the session. Not delete_in_progress: waiting does not end it.
const errCodeDeleteUnfinished = "delete_unfinished"

// Every path that starts a process for a session reserves the folder it runs in against a
// working-copy or space delete (gitx.ReserveLaunch) and holds the reservation until the process
// and the meta are published. Without it a delete that decides in between sees no running
// session, moves the folder away and settles the sessions it found, and the launch then runs in a
// folder that is gone (tmux falls back to home without a word) under a meta the delete never saw.

// reserveLaunch reserves the folder m will run in: its Dir, and the Subdir beneath it as stored
// (not Meta.CWD, which falls back to Dir when the Subdir is gone, as it is once a delete has moved
// it away).
//
// src says what is checked again under the gate. nil is a create: the folder, and the Subdir when
// there is one, must exist, since the create read them before a delete that has finished since.
// Otherwise src is the session the launch starts or derives from (a start, a fork's source, the
// slot a recreate replaces), as the caller read it: it is read again, and the launch is refused
// when a delete has settled it since (trashed, or shelved after its folder was moved away), or took
// its folder and could not settle it yet (gitx.LaunchHeldByDelete).
//
// A session of a paused project is refused too (pauseRefusal).
//
// It answers a refusal, with nothing held, or a release to call once the process and the meta are
// published (more than once is safe, and only the first waits for the launch gate).
func reserveLaunch(m session.Meta, src *session.Meta) (release func(), ref *SpawnRefusal) {
	return reserveLaunchIf(m, src, nil)
}

// reserveLaunchIf is reserveLaunch with a last condition: refuse, when not nil, is asked inside the
// launch gate before the folder is reserved, and its refusal is the answer. Nothing can start
// between that answer and the reservation. It must not run git or tmux (gitx.WithLaunchGate).
func reserveLaunchIf(m session.Meta, src *session.Meta, refuse func() *SpawnRefusal) (release func(), ref *SpawnRefusal) {
	return reserveFolder(m, src, refuse, toStart)
}

// reserveInput is reserveLaunch for input to a session that runs. A paused project takes it only
// for a session the member has resumed.
func reserveInput(m session.Meta) (release func(), ref *SpawnRefusal) {
	return reserveFolder(m, &m, nil, toSend)
}

// reserveFor is what a folder is reserved for, which decides what the pause of a project lets
// through.
type reserveFor int

const (
	toStart         reserveFor = iota // nothing while the project is paused
	toStartForPeer                    // the same for a message, which queues behind what a pause left waiting
	toStartByMember                   // a session the member has resumed, for that very request (HandleProjectResume)
	toSend                            // input to a running session the member has resumed
	toReopen                          // the same, by a call that starts the runtime again if it has ended
)

// replacedName is the session whose process a start takes the place of. A recreate reserves without a
// name of its own.
func replacedName(m session.Meta, src *session.Meta) string {
	if m.Name == "" && src != nil {
		return src.Name
	}
	return m.Name
}

func reserveFolder(m session.Meta, src *session.Meta, refuse func() *SpawnRefusal, purpose reserveFor) (release func(), ref *SpawnRefusal) {
	started := func() {}
	cwd := ""
	if m.Subdir != "" {
		cwd = filepath.Join(m.Dir, filepath.FromSlash(m.Subdir))
	}
	gitx.WithLaunchGate(func() {
		if refuse != nil {
			if ref = refuse(); ref != nil {
				return
			}
		}
		if purpose == toStart || purpose == toStartForPeer {
			ref = pauseRefusal(m)
			if ref == nil && purpose == toStartForPeer && peersHeldBack(m) {
				ref = &SpawnRefusal{Status: http.StatusConflict, Code: mcpx.CodeHeldBack,
					Message: "older messages wait there for the user, so a message does not start the session"}
			}
		} else {
			ref = pausedInputRefusal(m)
		}
		if ref == nil && purpose != toSend && stopUnderWay(replacedName(m, src)) {
			ref = refusedByPause(nil, projectx.ErrBusy)
		}
		if ref != nil {
			return
		}
		reserve := func() (func(), bool) { return gitx.ReserveLaunch(m.Name, m.Dir, cwd) }
		if m.SubdirOwned && cwd != "" {
			reserve = func() (func(), bool) { return gitx.ReserveSeatLaunch(m.Name, m.Dir, cwd) }
		}
		rel, ok := reserve()
		if !ok {
			ref = &SpawnRefusal{Status: http.StatusConflict, Code: gitx.ErrCodeDeleteInProgress(),
				Message: "the folder of this session is being deleted, so it was not started"}
			return
		}
		switch {
		case src == nil:
			if !session.DirExists(m.Dir) || (cwd != "" && !session.DirExists(cwd)) {
				rel()
				missing := m.Dir
				if cwd != "" {
					missing = cwd
				}
				ref = &SpawnRefusal{Status: http.StatusBadRequest, Code: "bad_dir",
					Message: "dir does not exist: " + missing}
				return
			}
		// Before settledSince: a session is settled before it is struck off the unfinished delete.
		case gitx.LaunchHeldByDelete(src.Name, m):
			rel()
			ref = &SpawnRefusal{Status: http.StatusConflict, Code: errCodeDeleteUnfinished,
				Message: "the folder of this session was deleted, but the session could not be archived with it, so it was not started; archive it"}
			return
		case settledSince(*src):
			rel()
			ref = &SpawnRefusal{Status: http.StatusConflict, Code: gitx.ErrCodeDeleteInProgress(),
				Message: "the session was deleted or shelved while it was being started, so it was not started"}
			return
		default:
			if ref = subdirGoneRefusal(m); ref != nil {
				rel()
				return
			}
		}
		release = rel
		if purpose != toSend {
			started = noteLaunch(m, src)
		}
	})
	if release == nil {
		return nil, ref
	}
	unreserve := release
	held := func() {
		unreserve()
		started()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			gitx.WithLaunchGate(held)
			if purpose != toSend {
				stopIfPaused(m) // a stop leaves a session alone while it is being started
			}
		})
	}, nil
}

// A Managed kind's reconcile after a boot or a runtime death calls the kind's Resume itself, not
// resumeManagedAs, so it takes its reservation through this seam.
func init() {
	managed.RecordProcessStarted = recordProcessStarted
	managed.ReserveLaunch = func(m session.Meta) (func(), error) {
		release, ref := reserveLaunch(m, &m)
		if ref != nil {
			return nil, &StartRefusalError{ref}
		}
		return release, nil
	}
}

// settledSince reports whether the session snap was read as has been settled by a delete since:
// its meta is gone (a shell / ssm session is trashed with its folder), or it is shelved now and was
// not then. A session that was shelved already is not judged by its folder: a shelved shell whose
// folder was removed by hand starts at home, as it always has. Callers pass the earliest snapshot
// the request read, so a delete that finished before the launch read the meta again is still seen.
func settledSince(snap session.Meta) bool {
	cur, ok := session.ReadMeta(snap.Name)
	if !ok {
		return true
	}
	return cur.Archived && !snap.Archived
}

// persistLaunchedMeta rolls back a start when its meta could not be published. Its caller
// still holds the folder reservation, so a delete cannot race the rollback.
func persistLaunchedMeta(m session.Meta, write func(session.Meta) error) error {
	if err := write(m); err != nil {
		writeErr := fmt.Errorf("could not write the session meta: %w", err)
		if stopErr := stopUnpublishedLaunch(m); stopErr != nil {
			gitx.NoteUnpublishedLaunch(m)
			writeErr = errors.Join(writeErr, fmt.Errorf("could not stop unpublished session %s: %w", m.Name, stopErr))
		}
		log.Printf("launch %s: %v", m.Name, writeErr)
		discardUnpublishedLaunchOf(m)
		return writeErr
	}
	stopIfPaused(m)
	return nil
}

// abandonLaunch stops a session that started but is refused before its meta is published. One that
// will not stop is noted, as after a failed meta write.
func abandonLaunch(m session.Meta) {
	if err := stopUnpublishedLaunch(m); err != nil {
		gitx.NoteUnpublishedLaunch(m)
		log.Printf("launch %s: could not stop the refused session: %v", m.Name, err)
	}
	discardUnpublishedLaunchOf(m)
}

var stopUnpublishedLaunch = func(m session.Meta) error {
	endRouteTokens(m.Name)
	if m.DriverKind() == session.DriverManaged {
		dropManagedRuntime(m)
		if ManagedAlive(m) {
			return errors.New("the managed session is still running")
		}
	} else {
		out, err := EndPane(session.TmuxName(m.Name), paneRefreshCap)
		if err != nil {
			live, probeErr := tmuxx.LiveSessionNamesChecked()
			if probeErr != nil || live[m.Name] {
				return fmt.Errorf("tmux could not stop the session: %w: %s", errors.Join(err, probeErr), out)
			}
		}
	}
	forgetSessionCaches(m.Name)
	return nil
}

// discardUnpublishedLaunchOf is discardUnpublishedLaunch for the kind's registered agent. Every
// path that gives up a launch whose meta was never published calls it, a start that failed
// included.
func discardUnpublishedLaunchOf(m session.Meta) {
	if ag, ok := RegisteredAgent(NormalizeKind(m.Kind)); ok {
		discardUnpublishedLaunch(ag, m)
	}
}

// discardUnpublishedLaunch removes what a launch wrote under its slot when it failed or was
// refused before its meta was saved. A retry allocates a new slug, so nothing would ever read or
// remove those again: claude's point fork leaves a transcript of the user's conversation and a
// first-launch marker (agents.ForkDiscarder), and opencode leaves the conversation in its
// database and the slot's pointer to it (agents.LaunchDiscarder). It does nothing while a pane or
// runtime of the slot may still be alive (a pane that could not be stopped): files under a live
// process are not ours to delete, and the unpublished-pane tracking owns that case. A failure is
// logged only; the request already reports the launch error.
func discardUnpublishedLaunch(ag agents.Agent, m session.Meta) {
	fd, isFork := ag.(agents.ForkDiscarder)
	isFork = isFork && m.ForkFrom != "" // a create or a recreate has no fork state to remove
	ld, isLaunch := ag.(agents.LaunchDiscarder)
	if !isFork && !isLaunch {
		return
	}
	// Same probe as stopUnpublishedLaunch: a tmux that cannot answer counts as alive, because
	// the files must not be deleted from under a pane that may still be running.
	var alive bool
	if m.DriverKind() == session.DriverManaged {
		alive = ManagedAlive(m)
	} else {
		live, err := tmuxx.LiveSessionNamesChecked()
		alive = err != nil || live[m.Name]
	}
	if alive {
		log.Printf("launch %s: not discarding its launch state, the process may still be running", m.Name)
		return
	}
	if isFork {
		if err := fd.DiscardForkLaunch(m); err != nil {
			log.Printf("fork %s: could not discard the launch state of a fork that was never published: %v", m.Name, err)
		}
	}
	if isLaunch {
		if err := ld.DiscardUnpublishedLaunch(m); err != nil {
			log.Printf("launch %s: could not discard the launch state of a launch that was never published: %v", m.Name, err)
		}
	}
}
