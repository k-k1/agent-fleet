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
}

var prCloseIDs = fstore.JSON[prCloseID](paths.AgentStateDir, "pr-close-id", ".json")

// prCloses is what this process knows about the records. Its lock makes settling a version one
// step: the list poll and the feedback tick can read the same close at the same time.
var prCloses struct {
	mu sync.Mutex
	// open is, per record key, the newest read that showed the PR open. A record or a closed read
	// older than it is about a close that is over, also when the record could not be removed.
	open   map[string]prOpenRead
	pruned time.Time
}

// prOpenRead is the newest open read of a PR; clear is whether no record is left on disk, so a
// steady poll of an open PR touches no file.
type prOpenRead struct {
	at    time.Time
	clear bool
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

// loadPRCloseLocked is the record of the close pr is in, if there is one. prCloses.mu is held.
func loadPRCloseLocked(k string, pr *branchpr.PR) (prCloseID, bool, error) {
	id, found, err := prCloseIDs.Load(k)
	if err != nil && !errors.Is(err, fstore.ErrDamaged) {
		return prCloseID{}, false, err
	}
	return id, found && id.State == pr.State && !id.ObservedAt.Before(prCloses.open[k].at), nil
}

// settlePRClose is the version the close of pr goes under: the one recorded for it, else version,
// which it records. The record is written before anything is told under it, so a crash between the
// two leaves the next teller the same once key. On an error the version could not be read or kept,
// and telling now could tell the close twice.
func settlePRClose(subject watch.SubjectID, version string, pr *branchpr.PR) (string, error) {
	if !hasPRCloseID(subject, pr) {
		return version, nil
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	k := prCloseIDKey(subject)
	at := prReadAt(pr)
	if at.Before(prCloses.open[k].at) {
		return version, nil // the PR was seen open since: recorded, this would pass for its next close
	}
	id, ok, err := loadPRCloseLocked(k, pr)
	if err != nil || ok {
		return id.Version, err
	}
	prunePRCloseIDsLocked(time.Now())
	b, err := json.Marshal(prCloseID{State: pr.State, Version: version, ObservedAt: at})
	if err != nil {
		return "", err
	}
	// Synced, unlike a Store's own Write: a host crash must not leave a told close an empty record.
	if err := agents.WriteFileAtomic(prCloseIDs.Path(k), b, 0o600); err != nil {
		return "", err
	}
	if r, ok := prCloses.open[k]; ok {
		prCloses.open[k] = prOpenRead{at: r.at}
	}
	return version, nil
}

// nameablePRClose reports whether the list poll can tell the close of pr under the name every other
// teller uses. It cannot when nothing is recorded (told by an Agent from before the records, or the
// record is damaged) while another session's working link already holds the close: it was probably
// told, under a version only the watch state knows.
func nameablePRClose(subject watch.SubjectID, pr *branchpr.PR, holder string, sessions []session.Session) bool {
	if !hasPRCloseID(subject, pr) {
		return true
	}
	prCloses.mu.Lock()
	_, ok, err := loadPRCloseLocked(prCloseIDKey(subject), pr)
	prCloses.mu.Unlock()
	if ok || err != nil {
		return err == nil
	}
	for _, s := range sessions {
		if s.Name == holder {
			continue
		}
		for _, l := range s.Links {
			if prSubject(l.Provider, l.Key) == subject && l.State == pr.State &&
				session.LinkRoleRank(l.Role) >= session.LinkRoleRank(session.LinkWorking) {
				return false
			}
		}
	}
	return true
}

// forgetPRClose drops the identity of a close once the PR is read open again, so that its next
// close is news. Asked on every read of an open PR, not only on a change of a link's state: the
// link that saw the close may be gone.
func forgetPRClose(provider, key string, pr *branchpr.PR) {
	if provider != "bitbucket" || pr == nil || pr.State != "open" {
		return
	}
	prCloses.mu.Lock()
	defer prCloses.mu.Unlock()
	k := prCloseIDKey(prSubject(provider, key))
	r, at := prCloses.open[k], prReadAt(pr)
	if at.After(r.at) {
		r.at = at
	}
	if !r.clear {
		id, found, err := prCloseIDs.Load(k)
		if found && id.ObservedAt.Before(r.at) {
			err = os.Remove(prCloseIDs.Path(k))
			found = err != nil
		}
		r.clear = !found && err == nil
	}
	if prCloses.open == nil {
		prCloses.open = map[string]prOpenRead{}
	}
	prCloses.open[k] = r
}

// prunePRCloseIDsLocked removes what is past prCloseIDKeep, at most once an hour. It runs when a
// close is recorded, which is what makes the directory grow.
func prunePRCloseIDsLocked(now time.Time) {
	if now.Sub(prCloses.pruned) < time.Hour {
		return
	}
	prCloses.pruned = now
	entries, err := os.ReadDir(prCloseIDs.Dir())
	if err != nil {
		return
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		if fi, err := ent.Info(); err == nil && now.Sub(fi.ModTime()) >= prCloseIDKeep {
			_ = os.Remove(filepath.Join(prCloseIDs.Dir(), ent.Name()))
		}
	}
}

// tellPRClose is sendPRNotice for a teller other than the engine, whose events already carry the
// version of the close (observePRRead).
func tellPRClose(s *session.Session, kind, provider, key, extra string, pr *branchpr.PR) bool {
	version, err := settlePRClose(prSubject(provider, key), extra, pr)
	return err == nil && sendPRNotice(s, kind, provider, key, version, pr)
}
