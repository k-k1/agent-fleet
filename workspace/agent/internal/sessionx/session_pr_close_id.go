package sessionx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// The identity of a Bitbucket merge or close, shared by everything that tells one: the watch
// engine, the list poll while the engine's state cannot be read (tellClosesNow) and the PR
// feedback tick. Bitbucket names no close time; the PR's last update stands in for it, and a
// comment moves that. Each teller pins the first one it sees on a cursor or a link of its own, so
// without a shared record two of them would put one close under two once keys.
//
// It is settled when a closed PR is read, never when a notification is delivered: a delivery can
// run after the PR was seen open again, and would bring the old close back. It is kept apart from
// the links and from the watch state, because it must hold when the last link is gone and while
// the watch state cannot be read.

// prCloseID is the close in progress of one Bitbucket PR.
type prCloseID struct {
	State string `json:"state"` // branchpr.PR.State: "merged" or "closed"
	// Version is the once key's version: the PR's last update as first read.
	Version string `json:"version"`
	// ObservedAt is when that read was sent. An open PR read before it is an older answer, not a
	// reopen.
	ObservedAt time.Time `json:"observed_at"`
	// Legacy marks a close from before there were records (seedPRCloseIDs). It may have been told
	// under several versions, so it has none to share: each teller keeps the one it holds, and the
	// list poll leaves the close to the engine while the watch state cannot be read.
	Legacy bool `json:"legacy,omitempty"`
}

var prCloseIDs = fstore.JSON[prCloseID](paths.AgentStateDir, "pr-close-id", ".json")

// prCloses is what this process knows about the records. Its lock makes settling a version one
// step: the list poll and the feedback tick can read the same close at the same time.
var prCloses struct {
	mu     sync.Mutex
	prs    map[string]prCloseKnown // by record key
	pruned time.Time
	seeded bool // seedPRCloseIDs is done, also by an earlier process
}

// prCloseKnown is what is known about one PR; with it a steady poll touches no file.
type prCloseKnown struct {
	// open is when the newest read that showed the PR open was sent. A record or a closed read
	// older than it is about a close that is over, also when the record could not be removed.
	open  time.Time
	clear bool       // no record is left on disk
	id    *prCloseID // the record on disk, once read or written
}

// prCloseIDKeep is how long a close's identity is kept, as long as the marker of the notification
// put under it (notice.PutOnce): past that neither stops a repeat.
const prCloseIDKeep = 30 * 24 * time.Hour

func prCloseIDKey(subject watch.SubjectID) string {
	sum := sha256.Sum256([]byte(subject))
	return hex.EncodeToString(sum[:])
}

// hasPRCloseID reports whether pr is a closed PR whose close needs a record to be named by.
func hasPRCloseID(subject watch.SubjectID, pr *branchpr.PR) bool {
	return pr != nil && strings.HasPrefix(string(subject), "bitbucket:") && (pr.State == "merged" || pr.State == "closed")
}

// prReadAt is when pr was read; a PR built outside the cache carries no time and counts as read now.
func prReadAt(pr *branchpr.PR) time.Time {
	if pr.ObservedAt.IsZero() {
		return time.Now()
	}
	return pr.ObservedAt
}

// errPRReopened is a closed read older than one that showed the PR open: its close is over.
var errPRReopened = errors.New("the pull request was seen open after this read")

// loadPRCloseLocked is the record of the close pr is in, if there is one. prCloses.mu is held.
func loadPRCloseLocked(k string, pr *branchpr.PR) (id prCloseID, found bool, err error) {
	known := prCloses.prs[k]
	if prReadAt(pr).Before(known.open) {
		return prCloseID{}, false, errPRReopened
	}
	if known.id == nil {
		if id, found, err = prCloseIDs.Load(k); err != nil || !found {
			return prCloseID{}, false, err
		}
		known.id, known.clear = &id, false
		setPRCloseKnownLocked(k, known)
	}
	id = *known.id
	return id, id.State == pr.State && !id.ObservedAt.Before(known.open), nil
}

func setPRCloseKnownLocked(k string, known prCloseKnown) {
	if prCloses.prs == nil {
		prCloses.prs = map[string]prCloseKnown{}
	}
	prCloses.prs[k] = known
}

// writePRCloseLocked records id. It is synced, unlike a Store's own Write: a host crash must not
// leave a told close an empty record.
func writePRCloseLocked(k string, id prCloseID) error {
	b, err := json.Marshal(id)
	if err != nil {
		return err
	}
	if err := agents.WriteFileAtomic(prCloseIDs.Path(k), b, 0o600); err != nil {
		return err
	}
	setPRCloseKnownLocked(k, prCloseKnown{open: prCloses.prs[k].open, id: &id})
	return nil
}

// settlePRClose is the version the close of pr goes under: the one recorded for it, else the one pr
// carries, which it records. The record is written before anything is told under it, so a crash
// between the two leaves the next teller the same once key. errPRReopened means there is nothing
// to tell; on any other error the version could not be read or kept, and telling now could tell the
// close twice.
func settlePRClose(subject watch.SubjectID, pr *branchpr.PR) (string, error) {
	if !hasPRCloseID(subject, pr) {
		return pr.ClosedAt, nil
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	k := prCloseIDKey(subject)
	id, ok, err := loadPRCloseLocked(k, pr)
	if ok && id.Legacy {
		return pr.ClosedAt, nil
	}
	if ok {
		return id.Version, nil
	}
	if err != nil && !errors.Is(err, fstore.ErrDamaged) {
		return "", err
	}
	prunePRCloseIDsLocked(time.Now())
	return pr.ClosedAt, writePRCloseLocked(k, prCloseID{State: pr.State, Version: pr.ClosedAt, ObservedAt: prReadAt(pr)})
}

// prCloseIsOver reports whether pr is a closed read older than one that showed the PR open.
func prCloseIsOver(subject watch.SubjectID, pr *branchpr.PR) bool {
	if !hasPRCloseID(subject, pr) {
		return false
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	return prReadAt(pr).Before(prCloses.prs[prCloseIDKey(subject)].open)
}

// canTellPRCloseNow reports whether the list poll can tell the close of pr while the watch state
// cannot be read. Without a record it can only once the records hold every close the watch state
// had pinned (seedPRCloseIDs): before that, for a close from before it, or with a damaged record,
// the close may have been told under a version nobody can know now.
func canTellPRCloseNow(subject watch.SubjectID, pr *branchpr.PR) bool {
	if !hasPRCloseID(subject, pr) {
		return true
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	id, ok, err := loadPRCloseLocked(prCloseIDKey(subject), pr)
	return err == nil && !(ok && id.Legacy) && (ok || prCloseIDsSeededLocked())
}

// prCloseIDsSeedMark is the file that says the records were seeded.
func prCloseIDsSeedMark() string { return filepath.Join(prCloseIDs.Dir(), "seeded") }

func prCloseIDsSeededLocked() bool {
	if !prCloses.seeded {
		_, err := os.Stat(prCloseIDsSeedMark())
		prCloses.seeded = err == nil
	}
	return prCloses.seeded
}

// seedPRCloseIDs marks, once per workspace, the closes the watch engine pinned before there were
// records as such (prCloseID.Legacy), from its cursors. It does nothing while the watch state cannot be read, and is tried
// again on the next poll when a record cannot be written.
func seedPRCloseIDs(e *watch.Engine) {
	prCloses.mu.Lock()
	done := prCloseIDsSeededLocked()
	prCloses.mu.Unlock()
	if done {
		return
	}
	// Asked without prCloses.mu: the engine's lock is taken before it elsewhere (observePRRead).
	cursors, ok := e.BuiltinCursors()
	if !ok {
		return
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	for subject, raw := range cursors {
		var cur watch.PRCursor
		if json.Unmarshal(raw, &cur) != nil || !hasPRCloseID(subject, &branchpr.PR{State: cur.Closed}) {
			continue
		}
		k := prCloseIDKey(subject)
		if !prCloses.prs[k].open.IsZero() {
			continue
		}
		if _, found, err := prCloseIDs.Load(k); found {
			continue
		} else if err != nil && !errors.Is(err, fstore.ErrDamaged) {
			return
		}
		// No read time: the cursor is older than every read of this process, so any open one ends it.
		if writePRCloseLocked(k, prCloseID{State: cur.Closed, Legacy: true}) != nil {
			return
		}
	}
	prCloses.seeded = agents.WriteFileAtomic(prCloseIDsSeedMark(), nil, 0o600) == nil
}

// forgetPRClose drops the identity of a close once the PR is read open again, so that its next
// close is news. Asked on every read of an open PR, not only on a change of a link's state: the
// link that saw the close may be gone.
func forgetPRClose(subject watch.SubjectID, pr *branchpr.PR) {
	if !strings.HasPrefix(string(subject), "bitbucket:") || pr == nil || pr.State != "open" {
		return
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	k := prCloseIDKey(subject)
	known, at := prCloses.prs[k], prReadAt(pr)
	if at.After(known.open) {
		known.open = at
	}
	if !known.clear {
		id, found, err := prCloseIDs.Load(k)
		if errors.Is(err, fstore.ErrDamaged) || (found && id.ObservedAt.Before(known.open)) {
			err = os.Remove(prCloseIDs.Path(k))
			found = err != nil
		}
		if !found && err == nil {
			known.clear, known.id = true, nil
		}
	}
	setPRCloseKnownLocked(k, known)
}

// prunePRCloseIDsLocked removes what is past prCloseIDKeep, at most once an hour. It runs when a
// close is recorded, which is what makes the directory grow.
func prunePRCloseIDsLocked(now time.Time) {
	if now.Sub(prCloses.pruned) < time.Hour {
		return
	}
	prCloses.pruned = now
	defer func() {
		for k, known := range prCloses.prs {
			if known.clear && now.Sub(known.open) >= prReadsKeep {
				delete(prCloses.prs, k) // no longer polled, and no read that old is still under way
			}
		}
	}()
	entries, err := os.ReadDir(prCloseIDs.Dir())
	if err != nil {
		return
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		if fi, err := ent.Info(); err == nil && now.Sub(fi.ModTime()) >= prCloseIDKeep {
			if os.Remove(filepath.Join(prCloseIDs.Dir(), ent.Name())) != nil {
				continue
			}
			k := strings.TrimSuffix(ent.Name(), ".json")
			if known, ok := prCloses.prs[k]; ok {
				known.id, known.clear = nil, true
				prCloses.prs[k] = known
			}
		}
	}
}

// tellPRClose is sendPRNotice for a teller other than the engine, whose events already carry the
// version of the close (observePRRead).
func tellPRClose(s *session.Session, kind, provider, key string, pr *branchpr.PR) bool {
	version, err := settlePRClose(prSubject(provider, key), pr)
	return err == nil && sendPRNotice(s, kind, provider, key, version, pr)
}
