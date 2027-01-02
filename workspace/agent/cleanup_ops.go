package main

// Cleanup operations that bundle-then-remove (docs/log/32): the destructive tidy-up that
// reclaims disk. Each writes a recoverable gz archive (cleanup_archive.go) BEFORE it
// removes anything, so a mistaken cleanup can be restored. Routes:
//   DELETE /sessions/{name}[?stop=1]    → delete_session (trash: archive, then forget meta + delete jsonl)
//   DELETE /repos/{name}/branches/{b}   → delete_branch  (merged only)
//   GET/POST/DELETE /cleanup/archives*  → list / restore / purge the safety net

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cleanupx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionsearch"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagesvc"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/kiro"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// nowUTC is the clock for archive ids; a var so tests can pin it.
var nowUTC = func() time.Time { return time.Now().UTC() }

// idSlug derives a short filesystem-safe slug from a name for the archive id.
func idSlug(name string) string {
	s := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, name)
	if len(s) > 24 {
		s = s[:24]
	}
	if s == "" {
		s = "item"
	}
	return s
}

// handleDeleteSession (DELETE /sessions/{name}) moves a session to the trash (ADR 0101
// decision 1): its meta and transcript jsonl are bundled into a cleanup archive, then removed,
// so the delete is recoverable. A running session is refused unless ?stop=1 asks to stop it
// first. ?reclaim=1 used to choose between this and a delete that skipped the trash; there is
// no such delete any more, so the parameter is accepted and means nothing.
func handleDeleteSession(w http.ResponseWriter, r *http.Request) {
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
	stop := r.URL.Query().Get("stop") == "1" || r.URL.Query().Get("stop") == "true"
	arch, code, err := trashSession(m, stop)
	if err != nil {
		sessionx.WriteTrashErr(w, code, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": name, "archive": arch})
}

// trashSession is the ONE way a session's meta is forgotten (ADR 0101 decision 1). Every
// route that deletes a session comes here: DELETE /sessions/{name}, the old /stop, and the
// shell / ssm sessions of a deleted working copy. The order is the safety:
//
//  1. refuse a locked session (docs/log/45), and a running one unless stop asks to halt it;
//  2. settle the usage ledger up to the final turn (fold-on-delete, docs/log/46 §3-b);
//  3. write the gz archive — if that fails, NOTHING is removed;
//  4. only then remove the transcript, the meta (with its lineage row, ADR 0096 decision 6),
//     the side files, the terminal history and the runtime records.
//
// It never touches the working copy (ADR 0101 decision 3). The managed kinds' ClientMessageID
// ledger stays: a session in the trash can be restored and resumed, so purging the archive is
// what drops it (purgeCleanupArchive). A shell's terminal history goes into the archive only
// while the tenant's history retention is on, and a restore drops it once it is older than that
// retention (restoreTerminalHistory), so the trash does not outlive the tenant's setting.
func trashSession(m session.Meta, stop bool) (string, string, error) {
	return trashSessionIn(m, stop, nil)
}

// trashSessionIn is trashSession for a session trashed because of where it lives (a working-copy
// or space delete): belongs, when set, is asked of the meta as it is read under the name lock and
// again at the point of removal, and a session that no longer belongs (a link it is spelt through
// was re-pointed meanwhile) is left as it is, with an error that wraps gitx.ErrSessionLeftFolder.
func trashSessionIn(m session.Meta, stop bool, belongs func(session.Meta) bool) (string, string, error) {
	// One delete of a name at a time: two in the same second used to race each other's archive
	// (the loser saw the meta gone and purged what it took for its own copy — the only one).
	unlock := lockTrashName(m.Name)
	defer unlock()
	// Re-read under that lock: the caller's meta may be from before a delete that just finished.
	cur, ok := session.ReadMeta(m.Name)
	if !ok {
		return "", "not_found", errors.New("no such session: " + m.Name)
	}
	m = cur
	if belongs != nil && !belongs(m) {
		return "", "not_found", fmt.Errorf("%w: %s", gitx.ErrSessionLeftFolder, m.Name)
	}
	if m.Locked {
		return "", errCodeLocked, errors.New("session is locked against deletion; unlock it first")
	}
	alive := sessionx.SessionAlive(m)
	if alive && !stop {
		return "", sessionx.TrashErrRunning, errors.New("session is running; stop it before deleting")
	}
	settle, err := sessionx.NoteDeletedOfProject(m)
	if err != nil {
		return "", sessionx.TrashErrArchive, err
	}
	deleted := false
	defer func() { settle(deleted) }()
	if alive {
		halted, err := sessionx.HaltSession(m)
		if err != nil {
			return "", sessionx.TrashErrStop, err
		}
		// halt re-merges the on-disk lock, so a lock flipped meanwhile is seen here.
		if halted.Locked {
			return "", errCodeLocked, errors.New("session is locked against deletion; unlock it first")
		}
		m = halted
	}
	// Called after the halt so the final events written on exit are in the transcript first.
	usagesvc.FinalizeSessionUsage(m)
	// What the archive is about to hold. Taken BEFORE reading, so the archive holds at least
	// this much; anything beyond it at removal time was written after, and is not in the gz.
	before := transcriptSizes(m)
	_, prompt, _ := sessionx.UndeliveredProjectPrompt(m) // an error here refuses the archive below
	injected := injectionRecord(m.Name)
	arch, err := archiveSessionForDelete(m, injected)
	if err != nil {
		return "", sessionx.TrashErrArchive, err
	}
	defer releaseTrash(arch)
	if trashAfterArchive != nil {
		trashAfterArchive(m)
	}
	// Checked again at the point of removal, under the meta lock: archiving a large transcript
	// takes a while, and in that time the session may have been locked, resumed (it is running
	// again, or its transcript grew), or deleted by something else. In each case nothing is
	// removed, and the archive just written goes — it would be a stale duplicate.
	abort, left, code, why := false, false, "", ""
	var releaseMeta func()
	sessionx.WithSessionMetaLock(func() {
		cur, ok := session.ReadMeta(m.Name)
		switch {
		case !ok:
			abort, code, why = true, "not_found", "the session was deleted by another request meanwhile"
		case cur.Locked:
			abort, code, why = true, errCodeLocked, "session is locked against deletion; unlock it first"
		case sessionx.SessionAlive(cur) || transcriptGrew(m, before):
			abort, code, why = true, sessionx.TrashErrResumed, "the session was resumed while it was being moved to the trash; nothing was deleted"
		case projectPromptMoved(m, cur, prompt):
			abort, code, why = true, sessionx.TrashErrResumed, "the session's first task was being sent while it was being moved to the trash; nothing was deleted"
		case injectionsMoved(m.Name, injected):
			abort, code, why = true, sessionx.TrashErrResumed, "a prompt was sent into the session while it was being moved to the trash; nothing was deleted"
		default:
			if err := sessionx.PreserveQueueMoveBeforeTrash(cur); err != nil {
				abort, code, why = true, sessionx.TrashErrArchive, err.Error()
				return
			}
			// Asked last, right before the meta goes: the checks above wait for tmux, and a link
			// the session is spelt through can be re-pointed in that time.
			if belongs != nil && !belongs(cur) {
				abort, left, code = true, true, "not_found"
				return
			}
			var err error
			if releaseMeta, err = session.RemoveMetaAndLineage(m.Name); err != nil {
				abort, code, why = true, sessionx.TrashErrArchive, "could not remove the session meta: "+err.Error()
			}
		}
	})
	if abort {
		discardPreparedTrash(arch)
		if left {
			return "", code, fmt.Errorf("%w: %s", gitx.ErrSessionLeftFolder, m.Name)
		}
		return "", code, errors.New(why)
	}
	deleted = true
	defer releaseMeta()
	finishTrashedSession(m)
	return arch, "", nil
}

func discardPreparedTrash(id string) {
	cleanupx.WithCleanupLock(func() {
		root, err := os.OpenRoot(cleanupStoreDir())
		if err != nil {
			return
		}
		defer root.Close()
		removeOwnEntry(root, id)
	})
}

// finishTrashedSession runs only after the meta is gone and the archive can restore it.
func finishTrashedSession(m session.Meta) {
	gitx.ReleaseFromDelete(m.Name) // settled; a restore cannot bring the name back before this returns
	if keepsLocalTranscript(m) {
		slot := session.UUID(m.Dir, m.Name)
		_, _, matched := claude.TranscriptRead(slot)
		for _, p := range append(claude.ConversationLogs(slot), claude.RemovableLogs(slot, matched)...) {
			_ = os.Remove(p)
		}
		// The Agent's backup of the log goes with the session; the archive above carries the
		// conversation from here on (archiveSessionForDelete).
		if err := claude.RemoveTranscriptBackup(session.UUID(m.Dir, m.Name)); err != nil {
			log.Printf("trash %s: could not remove the transcript backup: %v", m.Name, err)
		}
	}
	sessionx.ForgetRuntime(m)
	// The delivery's first-turn ledger survives a stop and goes only with the session.
	status.RemoveFirstTurn(session.UUID(m.Dir, m.Name))
	status.RemoveTurnStart(session.UUID(m.Dir, m.Name))
	sessionsearch.Forget(m.Name) // the trash bundle is now the only copy of its text (ADR 0110)
	removeSessionSideFiles(m.Name)
	removeTerminalHistory(m.Name)
	invalidateCleanupUsage()
}

// removeWithShellTrash prepares every archive before hiding the first meta. A failed removal
// restores the original metas before returning, while their runtime and side files still exist.
// Each prepared archive remains pinned until either rollback or cleanup under its name finishes.
func removeWithShellTrash(shells []session.Meta, belongs func(session.Meta) bool, remove func() error) (failed string, err error) {
	if len(shells) == 0 {
		return "", remove()
	}
	names := make([]string, 0, len(shells))
	for _, m := range shells {
		if !session.ValidName(m.Name) {
			return m.Name, errors.New("invalid terminal session name")
		}
		names = append(names, m.Name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	for _, name := range names {
		unlock := lockTrashName(name)
		defer unlock()
	}

	type preparedShell struct {
		meta     session.Meta
		id       string
		injected []byte
		staged   *session.StagedMeta
	}
	var prepared []preparedShell
	committed := false
	defer func() {
		for _, p := range prepared {
			if p.staged == nil {
				discardPreparedTrash(p.id)
			} else if !committed {
				if rollbackErr := p.staged.Rollback(); rollbackErr != nil {
					err = errors.Join(err, fmt.Errorf("could not put session %s back; restore archive %s: %w", p.meta.Name, p.id, rollbackErr))
					invalidateCleanupUsage()
				} else {
					discardPreparedTrash(p.id)
				}
			} else {
				p.staged.Commit()
				finishTrashedSession(p.meta)
				p.staged.Release()
			}
			releaseTrash(p.id)
		}
	}()

	for _, name := range names {
		m, st := session.ReadMetaState(name)
		if st == session.MetaUnreadable {
			return name, errors.New("could not read the session meta")
		}
		if st == session.MetaAbsent || m.Archived || !belongs(m) {
			continue
		}
		if m.Name != name || (m.Kind != session.KindShell && m.Kind != session.KindSSM) {
			return name, errors.New("session identity changed while preparing its archive")
		}
		if m.Locked || sessionx.SessionAlive(m) {
			return name, errors.New("session is running or locked")
		}
		usagesvc.FinalizeSessionUsage(m)
		injected := injectionRecord(name)
		id, err := archiveSessionForDelete(m, injected)
		if err != nil {
			return name, err
		}
		prepared = append(prepared, preparedShell{meta: m, id: id, injected: injected})
		if trashAfterArchive != nil {
			trashAfterArchive(m)
		}
	}

	sessionx.WithSessionMetaLock(func() {
		for i := range prepared {
			p := &prepared[i]
			cur, st := session.ReadMetaState(p.meta.Name)
			if st == session.MetaAbsent {
				continue
			}
			failed = p.meta.Name
			switch {
			case st == session.MetaUnreadable:
				err = errors.New("could not read the session meta")
			case cur.Archived && !cur.Locked:
				failed = ""
				continue
			case cur.Locked || sessionx.SessionAlive(cur):
				err = errors.New("session is running or locked")
			case !belongs(cur):
				failed = ""
				continue
			case !reflect.DeepEqual(p.meta, cur) || injectionsMoved(cur.Name, p.injected):
				err = errors.New("session changed while preparing its archive; try again")
			default:
				if err = sessionx.PreserveQueueMoveBeforeTrash(cur); err != nil {
					return
				}
				if !belongs(cur) {
					failed = ""
					continue
				}
				var staged session.StagedMeta
				staged, err = stageShellMetaRemoval(cur.Name)
				if err == nil {
					p.staged = &staged
				}
			}
			if err != nil {
				return
			}
			failed = ""
		}
	})
	if err != nil {
		return failed, err
	}
	err = remove()
	committed = err == nil
	return "", err
}

// trashAfterArchive is a test seam: it runs between writing the archive and the final check,
// where a resume or a lock can land. Nil in production.
var trashAfterArchive func(m session.Meta)

// stageShellMetaRemoval lets a test fail one rename after earlier metas have been staged.
var stageShellMetaRemoval = session.StageMetaRemoval

// trashNameLocks serialises trash and archive restore per session name.
var trashNameLocks = struct {
	mu sync.Mutex
	m  map[string]*sync.Mutex
}{m: map[string]*sync.Mutex{}}

func lockTrashName(name string) func() {
	l := sessionTrashLock(name)
	l.Lock()
	return l.Unlock
}

// trashNameBusy is a test seam: lockTrashNames calls it when it is about to wait for name, at
// which point it holds none of its locks. Nil in production.
var trashNameBusy func(name string)

// lockTrashNames takes the locks of all the names at once and holds none while it waits for a
// busy one: a restore answers 409 for a name it finds taken, so a purge of many sessions must
// not keep the others taken for as long as one of them is being trashed or restored.
func lockTrashNames(names []string) func() {
	names = slices.Clone(names)
	slices.Sort(names)
	names = slices.Compact(names) // the locks are not reentrant
	for {
		var held []*sync.Mutex
		release := func() {
			for _, l := range held {
				l.Unlock()
			}
		}
		var busy *sync.Mutex
		for _, name := range names {
			l := sessionTrashLock(name)
			if !l.TryLock() {
				busy = l
				release()
				if trashNameBusy != nil {
					trashNameBusy(name)
				}
				break
			}
			held = append(held, l)
		}
		if busy == nil {
			return release
		}
		busy.Lock()
		busy.Unlock() // only waited for; the next pass takes it with the others
	}
}

func sessionTrashLock(name string) *sync.Mutex {
	trashNameLocks.mu.Lock()
	defer trashNameLocks.mu.Unlock()
	l, ok := trashNameLocks.m[name]
	if !ok {
		l = &sync.Mutex{}
		trashNameLocks.m[name] = l
	}
	return l
}

// keepsLocalTranscript reports whether the session's kind holds its conversation in files the
// trash takes. The kind is read as stored: an empty or unknown kind keeps none, as before.
func keepsLocalTranscript(m session.Meta) bool {
	a, ok := sessionx.RegisteredAgent(m.Kind)
	if !ok {
		return false
	}
	k, ok := a.(agents.LocalTranscriptKeeper)
	return ok && k.KeepsLocalTranscript()
}

// transcriptSizes is the size of each transcript file of a claude session (other kinds keep
// their conversation in their own store, which the trash does not take).
func transcriptSizes(m session.Meta) map[string]int64 {
	out := map[string]int64{}
	if !keepsLocalTranscript(m) {
		return out
	}
	_, _, matched := claude.TranscriptRead(session.UUID(m.Dir, m.Name))
	for _, p := range matched {
		if fi, err := os.Stat(p); err == nil {
			out[p] = fi.Size()
		}
	}
	return out
}

// transcriptGrew reports whether a transcript file appeared or grew since before was taken —
// i.e. whether the conversation has lines the archive does not.
func transcriptGrew(m session.Meta, before map[string]int64) bool {
	for p, size := range transcriptSizes(m) {
		if was, ok := before[p]; !ok || size > was {
			return true
		}
	}
	return false
}

// projectPromptMoved reports whether a delivery of the session's first task began or ended since
// was and archived were read: a restore of the archive would offer a task that was sent, or wait
// for a delivery that is over. The caller holds the
// meta lock, which such a delivery takes.
func projectPromptMoved(was, m session.Meta, archived []byte) bool {
	_, now, err := sessionx.UndeliveredProjectPrompt(m)
	return err != nil || m.ProjectID != "" && m.InitialPromptState != was.InitialPromptState || !bytes.Equal(now, archived)
}

// trashStoppedSession is trashSession for a session that must already be stopped (gitx's
// TrashSession: the shell / ssm sessions of a deleted working copy). A named function rather
// than a closure so git_wiring_test can check the wiring by identity. belongs: trashSessionIn.
func trashStoppedSession(m session.Meta, belongs func(session.Meta) bool) error {
	_, _, err := trashSessionIn(m, false, belongs)
	return err
}

// removeSessionSideFiles drops the per-session side files keyed by session NAME —
// handoff proposals (session-handoffs/), transcript marks (session-marks/), the cached
// answer translations (session-translations/) and the throwaway ~/.af-work/<name>. They are
// annotations about a conversation that is being deleted, or scratch made for it, not part of
// it, so they do not go into the archive and a restore does not bring them back. The exceptions,
// which archiveSessionForDelete carries, are the record of injected prompts and a project's first
// prompt that has not arrived. (Names are never reused — they are random slugs — so the files
// would not resurface on another session; they would only sit on disk for ever.)
func removeSessionSideFiles(name string) {
	sessionx.RemoveHandoffProposals(name)
	sessionx.RemoveSessionMarks(name)
	sessionx.RemoveProjectPrompt(name) // the member's task and the project's instructions
	if err := sessionx.RemoveSessionInjections(name); err != nil {
		log.Printf("trash %s: could not remove the record of injected prompts: %v", name, err)
	}
	removeSessionTranslations(name)
	kiro.ForgetRecorder(name) // the kiro ACP recorder holds every ACP message of the session
	// The throwaway directory ($AF_WORK_DIR) goes too: by definition nothing in it is
	// meant to outlive the session (docs/log/116).
	if wd := paths.SessionWorkDir(name); wd != "" {
		_ = os.RemoveAll(wd)
	}
}

// archiveAfterMatch is a test seam between listing the live logs and reading them, where claude's
// sweep or the backup loop can change them. Nil in production.
var archiveAfterMatch func(m session.Meta)

// archiveLiveReadGate is a test seam between opening a live log and reading it. Nil in production.
var archiveLiveReadGate func(path string)

// readLiveLog reads p through one descriptor and reports the metadata of that same open file.
// stable is false when the file changed during the read (descriptor size/mtime before and after
// differ, or the path now names another file), in which case the pair is not a reliable
// "this content has this age".
func readLiveLog(p string) (data []byte, fi os.FileInfo, stable bool, err error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, nil, false, err
	}
	defer f.Close()
	fi, err = f.Stat()
	if err != nil {
		return nil, nil, false, err
	}
	if archiveLiveReadGate != nil {
		archiveLiveReadGate(p)
	}
	if data, err = io.ReadAll(f); err != nil {
		return nil, nil, false, err
	}
	after, err := f.Stat()
	if err != nil {
		return nil, nil, false, err
	}
	at, perr := os.Stat(p)
	stable = perr == nil && os.SameFile(at, fi) &&
		after.Size() == fi.Size() && after.ModTime().Equal(fi.ModTime()) &&
		int64(len(data)) == fi.Size()
	return data, fi, stable, nil
}

// archiveSessionForDelete bundles a session's meta + jsonl(s) into a cleanup archive
// and returns the archive id. Non-claude transcripts live in the agent's native store
// (codex rollout / opencode sqlite), which we do not reclaim here — the meta is still
// archived so restore brings the row back. injected is the session's injectionRecord: the caller
// reads it, so that what it compares before the removal is what the archive holds.
func archiveSessionForDelete(m session.Meta, injected []byte) (string, error) {
	kept := m
	if m.ProjectID != "" && m.InitialPromptState == session.InitialPromptPending {
		// The delivery ends with the session, so nothing would settle it after a restore.
		kept.InitialPromptState = session.InitialPromptUnknown
	}
	metaJSON := marshalMeta(kept)
	payloads := map[string][]byte{}
	as := cleanupArchivedSession{Name: m.Name, Display: session.Display(m), Kind: m.Kind, Meta: metaJSON}
	if keepsLocalTranscript(m) {
		// Deleting the session removes the Agent's backup of the log, so the archive always holds
		// its bytes (read once, under the backup lock). Where a live log sits at the very path the
		// backup would restore to, the read bytes of both decide who takes that path: the live
		// one only when it is complete and newer, otherwise the backup does and the live file is
		// kept beside it. Nothing is ever dropped on the strength of a check made earlier.
		bk, bkMod, bkDest, hasBackup, err := claude.ArchiveBackup(m)
		if err != nil {
			return "", err
		}
		add := func(i int, src, dest string, b []byte) {
			entry := "sessions/" + idSlug(m.Name) + "/" + jsonlEntryName(i, src)
			payloads[entry] = b
			as.JSONLPaths = append(as.JSONLPaths, dest)
			as.JSONLNames = append(as.JSONLNames, entry)
		}
		off := 0
		if hasBackup {
			off = 1
		}
		liveWon := false
		_, _, matched := claude.TranscriptRead(session.UUID(m.Dir, m.Name))
		if archiveAfterMatch != nil {
			archiveAfterMatch(m)
		}
		for i, p := range matched {
			b, fi, stable, err := readLiveLog(p)
			if errors.Is(err, os.ErrNotExist) {
				continue // removed since it was listed (claude's sweep): the backup snapshot above is in
			}
			if err != nil {
				return "", err // an unreadable log is not an absent one: refuse the delete
			}
			dest := p
			if hasBackup && p == bkDest {
				// The metadata and the bytes must describe one state of one file; a live log that
				// changed while it was read never outranks the backup.
				if stable && fi.ModTime().After(bkMod) && claude.CompleteBytes(b) {
					liveWon = true
				} else {
					dest = p + ".superseded.archived"
				}
			}
			add(i+off, p, dest, b)
		}
		if hasBackup {
			dest := bkDest
			if liveWon {
				dest = bkDest + ".backup.archived"
			}
			add(0, bkDest, dest, bk)
		}
		// The conversations a reset left go with the session too (finishTrashedSession).
		for i, p := range claude.ConversationLogs(session.UUID(m.Dir, m.Name)) {
			if slices.Contains(as.JSONLPaths, p) {
				continue
			}
			b, _, _, err := readLiveLog(p)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			add(off+len(matched)+i, p, p, b)
		}
	}
	// A move target's handover files are part of its conversation (ADR 0115 decision 9), and
	// removeSessionSideFiles is about to delete their directory. They ride in the same payload
	// lists as the jsonl: restore stages each one next to its destination and places it only
	// where nothing exists, so a file that is there by then is kept, and a purge drops them with
	// the tarball. Only handover-*.md travels; other throwaway files in the directory do not.
	if err := addHandoverPayloads(m.Name, &as, payloads); err != nil {
		return "", err
	}
	// A first task that has not arrived is in no conversation yet.
	if src, b, err := sessionx.UndeliveredProjectPrompt(m); err != nil {
		return "", err
	} else if b != nil {
		entry := "sessions/" + idSlug(m.Name) + "/project-prompt.json"
		payloads[entry] = b
		as.JSONLPaths = append(as.JSONLPaths, src)
		as.JSONLNames = append(as.JSONLNames, entry)
	}
	if injected != nil {
		entry := "sessions/" + idSlug(m.Name) + "/injections.json"
		payloads[entry] = injected
		as.JSONLPaths = append(as.JSONLPaths, sessionx.SessionInjectionsPath(m.Name))
		as.JSONLNames = append(as.JSONLNames, entry)
	}
	addTerminalHistoryPayload(m, &as, payloads)
	man := cleanupManifest{
		ID: newCleanupID(nowUTC(), idSlug(m.Name)), At: nowUTC().Format(time.RFC3339),
		Reason: "delete_session", Sessions: []cleanupArchivedSession{as},
	}
	err := cleanupBundleWriter(&man, payloads, true)
	if err != nil && as.History != "" {
		// The history is a convenience: a trash that cannot hold it (a full disk) must still take
		// the session, as it did before histories were carried.
		log.Printf("trash %s: archive with terminal history failed (%v); retrying without it", m.Name, err)
		delete(payloads, as.History)
		as.History, as.HistoryMod = "", ""
		man = cleanupManifest{
			ID: newCleanupID(nowUTC(), idSlug(m.Name)), At: nowUTC().Format(time.RFC3339),
			Reason: "delete_session", Sessions: []cleanupArchivedSession{as},
		}
		err = cleanupBundleWriter(&man, payloads, true)
	}
	if err != nil {
		return "", err
	}
	return man.ID, nil
}

// cleanupBundleWriter is writeCleanupBundle; a var only so a test can fail the first write.
var cleanupBundleWriter = writeCleanupBundle

// addTerminalHistoryPayload carries a trashed shell's terminal history in its archive while the
// tenant keeps history at all (AF_TERMINAL_HISTORY_RETENTION_DAYS > 0). With retention off the
// history stays short-lived and goes with the shell, as before. The history is a convenience, not
// the session's only copy of anything, so a file that cannot be read is logged and left out
// rather than refusing the delete.
func addTerminalHistoryPayload(m session.Meta, as *cleanupArchivedSession, payloads map[string][]byte) {
	if m.Kind != session.KindShell && m.Kind != session.KindSSM {
		return
	}
	retention := terminalHistoryRetention()
	if retention <= 0 {
		return
	}
	// One descriptor decides everything: no symlink is followed (a link would archive some other
	// file for good) and a raced-in FIFO cannot block the delete while the name lock is held.
	f, err := os.OpenFile(terminalHistoryPath(m.Name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("trash %s: terminal history not archived: %v", m.Name, err)
		}
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || time.Since(fi.ModTime()) >= retention {
		return
	}
	b, err := io.ReadAll(io.LimitReader(f, maxCleanupEntryBytes+1))
	if err != nil || len(b) > maxCleanupEntryBytes {
		log.Printf("trash %s: terminal history not archived (read error or too large): %v", m.Name, err)
		return
	}
	if len(b) == 0 {
		return
	}
	entry := "sessions/" + idSlug(m.Name) + "/terminal-history.ansi"
	payloads[entry] = b
	as.History = entry
	as.HistoryMod = fi.ModTime().UTC().Format(time.RFC3339Nano)
}

// injectionRecord is the stored record of the prompts Agent Fleet sent into a session, which marks
// and folds their turns in the chat view; nil when there is none. The prompts themselves are in the
// conversation, so a record that cannot be read is logged and left out rather than refusing the
// delete.
func injectionRecord(name string) []byte {
	b, err := readArchivable(sessionx.SessionInjectionsPath(name))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("trash %s: the record of injected prompts was not read: %v", name, err)
		}
		return nil
	}
	return b
}

// injectionsMoved reports whether a prompt was recorded since archived was read. Some senders
// record only after the prompt was delivered, so its turn can be in the archive without its
// record, and the delete would drop the only copy. The caller holds the meta lock, which a record
// takes. What cannot be read now does not count as a change.
func injectionsMoved(name string, archived []byte) bool {
	now := injectionRecord(name)
	return now != nil && !bytes.Equal(now, archived)
}

// readArchivable reads p, refusing a file a restore could not read back
// (maxCleanupEntryBytes). It never allocates more than the limit plus one byte.
func readArchivable(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxCleanupEntryBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxCleanupEntryBytes {
		return nil, fmt.Errorf("%s is larger than the %d bytes a trash archive can hold; delete or shrink it first", p, maxCleanupEntryBytes)
	}
	return b, nil
}

// addHandoverPayloads adds the session's handover-*.md files to the archive with their
// absolute destinations. A file that vanished since it was listed is skipped; one that cannot
// be read is not, because the delete would then destroy the only copy.
func addHandoverPayloads(name string, as *cleanupArchivedSession, payloads map[string][]byte) error {
	names, err := sessionx.ListHandoverFiles(name)
	if err != nil {
		return err
	}
	dir := paths.SessionWorkDir(name)
	for _, n := range names {
		src := filepath.Join(dir, n)
		b, err := readArchivable(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		entry := "sessions/" + idSlug(name) + "/work/" + n
		payloads[entry] = b
		as.JSONLPaths = append(as.JSONLPaths, src)
		as.JSONLNames = append(as.JSONLNames, entry)
	}
	return nil
}

// handleDeleteBranch (DELETE /repos/{name}/branch?branch=<name>[&remote=1]) deletes a
// MERGED local branch, recording its name+SHA in a cleanup archive first. Unmerged
// branches are refused (git branch -d fails; we never -D) — the commits would be
// orphaned. The branch is a query param, not a path segment, because branch names
// contain "/".
//
// remote=1 additionally removes the branch from origin, and it needs a STRICTER merged
// test of its own, run before anything is deleted:
//
//	`git branch -d` accepts a branch that is merged into its UPSTREAM, not only one merged
//	into HEAD — measured: a pushed, never-merged temp branch deletes locally without a
//	murmur. For a local-only delete that is fine (the commits are still on origin, which is
//	why git allows it), but combined with a push --delete it is precisely how the commits
//	get orphaned — the safety net one step relies on is the thing the next step removes.
//
// So remote=1 additionally requires the branch to be an ancestor of this working copy's
// HEAD, and refuses the whole request otherwise: both sides survive a refusal. The push
// then runs last, because it is the one step nothing here can undo — the gz archive can
// re-create a local ref from its SHA, no archive can re-create a ref on someone else's
// server. A push that fails leaves the local delete standing and is reported in the body
// rather than as an error status.
func handleDeleteBranch(w http.ResponseWriter, r *http.Request) {
	dir, ok := gitx.RepoDirFromPath(w, r)
	if !ok {
		return
	}
	branch := r.URL.Query().Get("branch")
	if strings.TrimSpace(branch) == "" || strings.Contains(branch, "..") {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_branch", "invalid branch name")
		return
	}
	if !gitx.GitBranchExists(dir, branch) {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such branch: "+branch)
		return
	}
	wantRemote := r.URL.Query().Get("remote") == "1" || r.URL.Query().Get("remote") == "true"
	if wantRemote && !gitx.OK(dir, "merge-base", "--is-ancestor", branch, "HEAD") {
		httpx.WriteErr(w, http.StatusConflict, "branch_not_in_head",
			"branch is not contained in this working copy's HEAD; deleting it on origin too would orphan its commits")
		return
	}
	sha := gitx.GitBranchSHA(dir, branch)
	man := cleanupManifest{
		ID: newCleanupID(nowUTC(), idSlug(branch)), At: nowUTC().Format(time.RFC3339),
		Reason:   "delete_branch",
		Branches: []cleanupArchivedBranch{{Repo: r.PathValue("name"), Name: branch, SHA: sha}},
	}
	if err := writeCleanupArchive(&man, nil); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "archive_failed", err.Error())
		return
	}
	// -d (not -D): git refuses if the branch isn't merged, so unmerged work is protected.
	if out, err := gitx.Combined(dir, "branch", "-d", branch); err != nil {
		_, _ = purgeCleanupArchive(man.ID) // nothing was deleted — don't leave a stale archive
		httpx.WriteErr(w, http.StatusConflict, "branch_unmerged",
			"branch is not fully merged; not deleted (push/merge it, or delete in the Console): "+strings.TrimSpace(out))
		return
	}
	// remote / remote_error are always on the wire ("" = the flag was not passed), and the
	// payload stays ONE map literal at the write site: wiremap_golden_test.go goldens the key
	// set by parsing this literal, and a map built up over several statements leaves the
	// response with no coverage at all.
	invalidateCleanupUsage() // the trash just grew
	remote, remoteErr := "", ""
	if wantRemote {
		state, err := deleteRemoteBranch(dir, branch)
		remote = state
		if err != nil {
			remote, remoteErr = "failed", err.Error()
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"deleted": branch, "archive": man.ID, "remote": remote, "remote_error": remoteErr,
	})
}

// remotePushTimeout bounds the one network round trip in this package. GIT_TERMINAL_PROMPT=0
// only stops git asking for a password — an unreachable or slow host still hangs, and this
// handler is called in a loop while a modal waits on it.
const remotePushTimeout = 60 * time.Second

// deleteRemoteBranch removes branch from origin and reports WHICH of the three ordinary
// outcomes happened, because the caller has to tell them apart in what it shows:
//
//	"deleted"  — the remote ref was there and is gone
//	"absent"   — nothing to delete: no origin, or the branch was never pushed. A worktree
//	             branch that stayed local is the common case, and calling that a failure
//	             would put an error in front of the user on the ordinary path.
//	error      — git's own message, verbatim; the credential helper's refusal reads here.
func deleteRemoteBranch(dir, branch string) (string, error) {
	if url, err := gitx.Run(dir, "remote", "get-url", "origin"); err != nil || url == "" {
		return "absent", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), remotePushTimeout)
	defer cancel()
	raw, err := gitx.CmdContext(ctx, dir, "push", "origin", "--delete", branch).CombinedOutput()
	msg := strings.TrimSpace(string(raw))
	if err == nil {
		return "deleted", nil
	}
	if strings.Contains(msg, "remote ref does not exist") {
		return "absent", nil
	}
	if ctx.Err() != nil {
		return "", fmt.Errorf("origin did not answer within %s", remotePushTimeout)
	}
	if msg == "" {
		return "", err
	}
	return "", fmt.Errorf("%s", msg)
}

func handleListCleanupArchives(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"archives": listCleanupArchivesSized()})
}

func handleRestoreCleanupArchive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// restoreCleanupArchive takes the cleanup lock itself, for the meta hand-over only.
	restored, err := restoreCleanupArchive(id)
	if errors.Is(err, errTrashPending) {
		httpx.WriteErr(w, http.StatusConflict, gitx.ErrCodeDeleteInProgress(), err.Error())
		return
	}
	if errors.Is(err, errRestoreStopped) {
		// Not "no such archive": it exists, part of it may be back, and restoring again is
		// what finishes it — the Console says so.
		invalidateCleanupUsage()
		httpx.WriteErr(w, http.StatusConflict, "restore_incomplete", err.Error())
		return
	}
	var conflict *restoreConflict
	if errors.As(err, &conflict) {
		// A deleted worktree that cannot come back as it was without a choice the trash cannot
		// ask for (a new branch name) — the archive's recreate dialog can.
		httpx.WriteErr(w, http.StatusConflict, conflict.code, conflict.msg)
		return
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusNotFound, "restore_failed", err.Error())
		return
	}
	invalidateCleanupUsage() // restored sessions take their cache off the orphan count
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"restored": restored})
}

// handlePurgeOldCleanupArchives (DELETE /cleanup/archives?older_than_days=N) purges every
// archive written more than N days ago — the person-pressed "delete permanently: older ones"
// of the trash tab (ADR 0101 decision 6). There is no automatic expiry (ADR 0097 decisions 2
// and 3); this only saves picking hundreds of rows one by one. Each purge takes the cleanup
// lock on its own, so a long run does not stall the survey or a restore. An archive a restore
// left half done is kept, exactly as the single purge refuses it, and counted as kept.
func handlePurgeOldCleanupArchives(w http.ResponseWriter, r *http.Request) {
	days, err := strconv.Atoi(r.URL.Query().Get("older_than_days"))
	if err != nil || days < 1 {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "older_than_days must be a whole number of days, 1 or more")
		return
	}
	cutoff := nowUTC().Add(-time.Duration(days) * 24 * time.Hour)
	purged, kept := 0, 0
	var bytes int64
	var gone []cleanupManifest
	var archives []cleanupManifest
	root, openErr := os.OpenRoot(cleanupStoreDir())
	if openErr == nil {
		defer root.Close()
		budget := cleanupUsageMaxEntries
		archives = listArchivesIn(root, &budget, false)
	} else if !errors.Is(openErr, fs.ErrNotExist) {
		httpx.WriteErr(w, http.StatusInternalServerError, "purge_failed", openErr.Error())
		return
	}
	for _, m := range archives {
		at, err := time.Parse(time.RFC3339, m.At)
		if err != nil {
			kept++ // no readable date: it cannot be said to be old, so it stays, and says so
			continue
		}
		if !at.Before(cutoff) {
			continue
		}
		var perr error
		var man cleanupManifest
		cleanupx.WithCleanupLock(func() { man, perr = purgeCleanupArchiveIn(root, m.ID) })
		if perr != nil {
			kept++
			continue
		}
		unpinPurged(man)
		gone = append(gone, man)
		purged++
		bytes += m.Bytes
	}
	if openErr == nil {
		sweepStrayRestoreRecords(root)
	}
	dropPurgedLedgers(gone)
	invalidateCleanupUsage()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"purged": purged, "bytes": bytes, "kept": kept})
}

func handlePurgeCleanupArchive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var man cleanupManifest
	root, err := os.OpenRoot(cleanupStoreDir())
	if err == nil {
		defer root.Close()
		cleanupx.WithCleanupLock(func() { man, err = purgeCleanupArchiveIn(root, id) })
		sweepStrayRestoreRecords(root)
	}
	if errors.Is(err, errTrashPending) {
		httpx.WriteErr(w, http.StatusConflict, gitx.ErrCodeDeleteInProgress(), err.Error())
		return
	}
	if errors.Is(err, errRestoreIncomplete) {
		httpx.WriteErr(w, http.StatusConflict, "restore_incomplete", err.Error())
		return
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusNotFound, "purge_failed", err.Error())
		return
	}
	unpinPurged(man)
	dropPurgedLedgers([]cleanupManifest{man})
	invalidateCleanupUsage()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"purged": id})
}

// jsonlEntryName builds a stable tar entry basename for the i-th jsonl of a session.
func jsonlEntryName(i int, path string) string {
	base := path
	if idx := strings.LastIndexByte(base, '/'); idx >= 0 {
		base = base[idx+1:]
	}
	base = strings.TrimSuffix(base, ".jsonl")
	if base == "" {
		base = "transcript"
	}
	return fmt.Sprintf("%02d-%s.jsonl", i, idSlug(base))
}

// marshalMeta serializes a session.Meta for the archive (restore replays it).
func marshalMeta(m session.Meta) string {
	b, _ := json.Marshal(m)
	return string(b)
}
