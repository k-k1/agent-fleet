package main

// The trash side of a worktree delete (issue #1042). gitx.PrepareTombstone reads what the delete
// would lose; this file pins it, files it in the cleanup archive, and takes it back out:
// restoring the entry puts the worktree back at its path with its uncommitted work and returns
// the sessions the delete shelved, and purging it drops the pin so gc may collect the commits.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cleanupx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// recordDeletedWorktree pins t's commit and writes its trash entry. It is gitx's
// RecordDeletedWorktree: keep the entry protected until the delete has finished with it.
func recordDeletedWorktree(t gitx.WorktreeTombstone) (func(keep bool), error) {
	now := nowUTC()
	// Named apart from the archive id, which a collision may still suffix while writing; the
	// nanoseconds keep two deletes of the same folder in one second apart.
	t.Ref = gitx.DeletedWorktreeRefPrefix + idSlug(t.Name) + "-" + now.Format("20060102-150405.000000000")
	if err := gitx.PinDeletedWorktree(t); err != nil {
		return nil, err
	}
	man := cleanupManifest{
		ID: newCleanupID(now, idSlug(t.Name)), At: now.Format(time.RFC3339),
		Reason: "delete_worktree", Worktree: &t,
	}
	if err := writeCleanupBundle(&man, nil, true); err != nil {
		gitx.UnpinDeletedWorktree(t)
		return nil, err
	}
	return func(keep bool) {
		if !keep {
			discardPreparedTrash(man.ID)
			gitx.UnpinDeletedWorktree(t)
		}
		releaseTrash(man.ID)
		invalidateCleanupUsage()
	}, nil
}

// latestTombstone is the newest trash entry recording a delete of the worktree at dir, or nil.
func latestTombstone(dir string) *gitx.WorktreeTombstone {
	for _, m := range listCleanupArchives() { // newest first
		if m.Worktree != nil && !trashPending(m.ID) && (filepath.Clean(m.Worktree.Path) == dir || gitx.IsReposEntryPath(m.Worktree.Path, filepath.Base(dir))) {
			t := *m.Worktree
			return &t
		}
	}
	return nil
}

// restoreConflict is a restore the archive itself cannot finish, with the stable code the
// Console localizes; the way forward is the archive's "Recreate working copy", which can ask
// for what is missing (a new branch name).
type restoreConflict struct{ code, msg string }

func (e *restoreConflict) Error() string { return e.msg }

var errCreatorCopyUnidentified = errors.New("could not identify the working copy for creator restore")

// worktreeRestoreChecked is a test seam between a restore's check of the tombstone's path and the
// steps that use it. Nil in production.
var worktreeRestoreChecked func()

// worktreeRestoreRecord is a worktree restore's progress, kept next to its archive from the first
// attempt on. Shelved holds the shelf revision of each session still on the shelf when the
// first attempt began, so a retry after the member shelved one again leaves it on the shelf.
// Unread names the sessions whose meta could not be read yet, and Since is when the first attempt
// began. An unread session that reads again comes back only when it went onto the shelf before
// Since: one shelved at or after it may be the member's own later shelf action, and stays. The
// shelf step is not complete until no unread name is left. Ref is the
// tombstone's pin, unique per delete: a record a purge failed to remove can never stand in for
// a later entry that reuses the id. CreatorRetryID ties an unfinished creator write to the
// recreated working copy.
type worktreeRestoreRecord struct {
	ID             string            `json:"id"`
	Ref            string            `json:"ref"`
	Shelved        map[string]string `json:"shelved"`
	Unread         []string          `json:"unread,omitempty"`
	Since          string            `json:"since,omitempty"`
	Complete       bool              `json:"complete,omitempty"`
	CreatorRetryID string            `json:"creatorRetryId,omitempty"`
}

func worktreeRestoreRecordName(id string) string { return id + ".worktree-restore" }

// Test seams: after the first attempt's shelf scan, after the folder is back and before its
// sessions are, and after the sessions are back and before the record says so. Nil in
// production.
var worktreeRestoreScanned, worktreeRestoreRecreated, worktreeBeforeRestoreComplete func()

// recreateParentChecked is a test seam between a recreate's check of its base clone and the git
// run there. Nil in production.
var recreateParentChecked func()

var writeRestoredWorktreeCreator = gitx.RestoreWorktreeCreator // Test seam for a marker write failure.

// restoreDeletedWorktree puts a deleted worktree back from its tombstone, then takes the
// sessions its delete shelved off the shelf. A folder already back (recreated since) is left
// as it is, unless a previous attempt recorded an unfinished creator write for that copy.
// The progress record lives next to the archive. The caller holds the entry's restore mark
// (markRestoring), which keeps a purge out until this returns.
func restoreDeletedWorktree(trash *os.Root, id string, archive os.FileInfo, t gitx.WorktreeTombstone) error {
	if _, ok := gitx.ResolveRepoDir(t.Name); !ok || !gitx.IsReposEntryPath(t.Path, t.Name) {
		return fmt.Errorf("the worktree %s was not under the repositories folder", t.Name)
	}
	// The path checked just now is the one every step uses: a tombstone a delete through a link
	// wrote holds the physical path, and resolving ~/repos again later could name another disk.
	dir := filepath.Clean(t.Path)
	if worktreeRestoreChecked != nil {
		worktreeRestoreChecked()
	}
	var err error
	// Order: deletion gate, cleanup lock, session meta lock. The gate is held through the shelf
	// work so a new delete cannot shelve again between the folder coming back and its sessions.
	sessionx.WithDeletionGate(func() {
		var record worktreeRestoreRecord
		cleanupx.WithCleanupLock(func() {
			if err = checkRestoreArchive(trash, id, archive); err == nil {
				record, err = loadWorktreeRestoreRecord(trash, id, t)
			}
		})
		if err != nil {
			return
		}
		var recreated bool
		if recreated, err = recreateFromTombstone(dir, t); err != nil {
			return
		}
		creatorErr := restoreTombstoneCreator(trash, dir, t.Creator, recreated, &record)
		if creatorErr != nil {
			if !errors.Is(creatorErr, errCreatorCopyUnidentified) {
				err = creatorErr
				return
			}
			// An unknown ID prevents attribution. The ordinary shelf restore can still finish.
			defer func() { err = errors.Join(creatorErr, err) }()
		}
		if record.Complete {
			return
		}
		if worktreeRestoreRecreated != nil {
			worktreeRestoreRecreated()
		}
		cleanupx.WithCleanupLock(func() {
			// The restore mark keeps a purge out, so the archive is gone here only when something
			// outside the Agent removed it. The folder is back by now, so its sessions still come
			// back as the record read above says; only the progress has nowhere left to go.
			purged := checkRestoreArchive(trash, id, archive) != nil
			if err = restoreShelvedRevisions(dir, t.Shelved, record.Shelved); err != nil {
				return
			}
			if len(record.Unread) > 0 {
				err = fmt.Errorf("%w: could not read session %s", errRestoreStopped, strings.Join(record.Unread, ", "))
				return
			}
			if purged {
				return
			}
			if worktreeBeforeRestoreComplete != nil {
				worktreeBeforeRestoreComplete()
			}
			record.Complete = true
			if creatorErr == nil {
				record.CreatorRetryID = ""
			}
			err = writeRestoreRecord(trash, worktreeRestoreRecordName(id), record)
		})
	})
	return err
}

func restoreTombstoneCreator(trash *os.Root, dir, creator string, recreated bool, record *worktreeRestoreRecord) error {
	if creator == "" || (!recreated && record.CreatorRetryID == "") {
		return nil
	}
	copyID := gitx.WorkingCopyID(dir)
	if !recreated && copyID == "" {
		return fmt.Errorf("%w: %w", errRestoreStopped, errCreatorCopyUnidentified)
	}
	saveRetry := func(copyID string) error {
		record.CreatorRetryID = copyID
		var err error
		cleanupx.WithCleanupLock(func() {
			err = writeRestoreRecord(trash, worktreeRestoreRecordName(record.ID), record)
		})
		return err
	}
	var retryErr error
	if recreated {
		// Journal the copy before publishing its creator so an interrupted write is retryable.
		// If the journal write fails, publishing the creator can still finish the restore.
		if copyID == "" {
			retryErr = errors.New("the working copy could not be identified for retry")
		} else {
			retryErr = saveRetry(copyID)
		}
	}
	if recreated || copyID == record.CreatorRetryID {
		if err := writeRestoredWorktreeCreator(dir, creator); err != nil {
			failed := fmt.Errorf("%w: the working copy is back but its creator record could not be written: %w", errRestoreStopped, err)
			return errors.Join(failed, retryErr)
		}
	}
	// A completed restore skips the shelf step, where an unfinished restore clears the retry.
	if record.Complete && record.CreatorRetryID != "" {
		return saveRetry("")
	}
	return nil
}

// loadWorktreeRestoreRecord reads the progress an earlier attempt left, or records the shelf
// revisions now when this is the first attempt.
func loadWorktreeRestoreRecord(trash *os.Root, id string, t gitx.WorktreeTombstone) (worktreeRestoreRecord, error) {
	var record worktreeRestoreRecord
	name := worktreeRestoreRecordName(id)
	data, err := readArchiveFile(trash, name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// An unreadable meta does not hold the folder back: it stays unread in the record and
		// the restore reports it after putting back everything else.
		// Since is read before the scan: a member's shelf action does not wait for this restore,
		// and one taken while the scan runs must not date from before it.
		since := nowUTC().Format(time.RFC3339)
		shelved, unread, err := shelfRevisionsOf(id, t.Shelved)
		if err != nil {
			return record, err
		}
		if worktreeRestoreScanned != nil {
			worktreeRestoreScanned()
		}
		record = worktreeRestoreRecord{ID: id, Ref: t.Ref, Shelved: shelved, Unread: unread}
		if len(unread) > 0 {
			record.Since = since
		}
		return record, writeRestoreRecord(trash, name, record)
	case err != nil:
		return record, fmt.Errorf("%w: could not read worktree restore progress: %w", errRestoreStopped, err)
	}
	if err := json.Unmarshal(data, &record); err != nil || record.ID != id || record.Shelved == nil {
		return record, fmt.Errorf("%w: invalid worktree restore progress for %s", errRestoreStopped, id)
	}
	if record.Ref != t.Ref {
		// Left by a purged entry that had this id: not this entry's progress.
		if err := trash.Remove(name); err != nil {
			return record, fmt.Errorf("%w: could not drop stale worktree restore progress: %w", errRestoreStopped, err)
		}
		return loadWorktreeRestoreRecord(trash, id, t)
	}
	if len(record.Unread) > 0 {
		for _, n := range record.Unread {
			if !slices.Contains(t.Shelved, n) {
				return record, fmt.Errorf("%w: invalid worktree restore progress for %s", errRestoreStopped, id)
			}
		}
		var unread []string
		for _, n := range record.Unread {
			m, state := session.ReadMetaState(n)
			switch {
			case state == session.MetaUnreadable:
				unread = append(unread, n)
			case state == session.MetaOK && m.Archived && shelvedBefore(m.ArchivedAt, record.Since):
				record.Shelved[n] = m.ShelfRevision
			}
		}
		if len(unread) < len(record.Unread) {
			record.Unread = unread
			if err := writeRestoreRecord(trash, name, record); err != nil {
				return record, err
			}
		}
	}
	return record, nil
}

// shelvedBefore reports whether archivedAt is strictly before since, both RFC 3339. Either one
// missing or unreadable answers false: when in doubt the session stays on the shelf.
func shelvedBefore(archivedAt, since string) bool {
	a, err := time.Parse(time.RFC3339, archivedAt)
	if err != nil {
		return false
	}
	b, err := time.Parse(time.RFC3339, since)
	return err == nil && a.Before(b)
}

// shelfRevisionsOf is the shelf revision of each named session still on the shelf, and the names
// whose meta could not be read. A session that is gone or already off the shelf is left out of
// both, and so never restored by a retry.
func shelfRevisionsOf(id string, names []string) (shelved map[string]string, unread []string, err error) {
	shelved = map[string]string{}
	for _, name := range names {
		if !session.ValidName(name) {
			return nil, nil, fmt.Errorf("archive %s has an invalid shelved session name", id)
		}
		m, state := session.ReadMetaState(name)
		switch {
		case state == session.MetaUnreadable:
			unread = append(unread, name)
		case state == session.MetaOK && m.Archived:
			shelved[name] = m.ShelfRevision
		}
	}
	return shelved, unread, nil
}

// restoreShelvedRevisions takes off the shelf each named session that revisions tracks, still
// carries the tracked revision and still lives in dir. A session shelved again since has a new
// revision and stays; one already back or now in another folder is left alone. dir is back by now, so
// a session its delete never got onto the shelf may start again too.
func restoreShelvedRevisions(dir string, names []string, revisions map[string]string) error {
	gitx.ReleaseRestoredFolder(dir)
	var restoreErr error
	budget, cancel := sessionx.ShelvedRestoreBudget()
	defer cancel()
	for _, name := range names {
		revision, tracked := revisions[name]
		if !tracked {
			continue
		}
		if err := sessionx.RestoreShelvedSession(budget, name, func(m session.Meta) bool {
			return m.ShelfRevision == revision && gitx.SessionLivesIn(m, dir)
		}); err != nil {
			restoreErr = errors.Join(restoreErr, fmt.Errorf("could not restore session %s: %w", name, err))
		}
	}
	if restoreErr != nil {
		return fmt.Errorf("%w: %w", errRestoreStopped, restoreErr)
	}
	return nil
}

func recreateFromTombstone(dir string, t gitx.WorktreeTombstone) (recreated bool, err error) {
	if gitx.DeleteTouches(dir, t.Parent) {
		return false, &restoreConflict{gitx.ErrCodeDeleteInProgress(), "a delete of this working copy or of its base clone is still in progress; try again in a moment"}
	}
	if _, err := os.Lstat(dir); err == nil {
		if gitx.IsGitRepo(dir) {
			return false, nil
		}
		return false, &restoreConflict{errCodeRecreatePathExists, "something that is not a working copy sits at " + t.Name}
	}
	// Asked again after each step that fails: the clone can lose its repository while the
	// restore runs, and git, kept to it, then only says it found nothing.
	gone := func() bool { return !gitx.IsRepositoryHome(t.Parent) }
	missing := &restoreConflict{errCodeRecreateParentMissing, "the working copy " + filepath.Base(t.Parent) + " this worktree came from is gone"}
	if gone() {
		return false, missing
	}
	if recreateParentChecked != nil {
		recreateParentChecked()
	}
	cands := gitx.ResolveRecreate(t.Parent, t.Name, nil, nil, &t)
	if len(cands) == 0 || cands[0].Source != gitx.RecreateDeleted {
		if gone() {
			return false, missing
		}
		return false, &restoreConflict{errCodeRecreateStale, "the commit this worktree was on is no longer in the repository"}
	}
	c := cands[0]
	switch {
	case c.InUse != "":
		return false, &restoreConflict{errCodeBranchInUse, fmt.Sprintf("branch %q is checked out in %s; recreate it from the archive on a new branch", c.Branch, c.InUse)}
	case c.NeedsNewBranch():
		return false, &restoreConflict{errCodeRecreateNeedsNewBranch, "the branch has moved since the delete, or there was none; recreate it from the archive on a new branch"}
	}
	if err := gitx.RecreateWorktreeAt(t.Parent, dir, c, ""); err != nil {
		if gone() {
			return false, missing
		}
		return false, &restoreConflict{errCodeRecreateFailed, err.Error()}
	}
	return true, nil
}
