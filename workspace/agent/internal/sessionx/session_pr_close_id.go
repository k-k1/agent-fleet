package sessionx

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// The identity of a Bitbucket merge or close, shared by everything that tells one: the watch
// engine, the list poll while the engine's state cannot be read (tellClosesNow) and the PR
// feedback tick. Bitbucket names no close time; the PR's last update stands in for it, and a
// comment moves that. Each teller pins the first one it sees on a cursor or a link of its own, so
// without a shared record two of them would put one close under two once keys.
//
// It is kept apart from the links and from the watch state, because it must hold when the last link
// is gone and while the watch state cannot be read.

// prCloseID is the close in progress of one Bitbucket PR.
type prCloseID struct {
	// State is the notice kind it is for, prMergedNotice or prClosedNotice.
	State string `json:"state"`
	// Version is the once key's version: the PR's last update as the first teller read it.
	Version string `json:"version"`
	// ObservedAt is when the PR was seen closed. An open PR read before it is an older answer, not
	// a reopen.
	ObservedAt time.Time `json:"observed_at"`
}

var prCloseIDs = fstore.JSON[prCloseID](paths.AgentStateDir, "pr-close-id", ".json")

// prCloseIDMu makes choosing a version one step: the list poll and the feedback tick can tell the
// same close at the same time.
var prCloseIDMu sync.Mutex

// prCloseIDKeep is how long a close's identity is kept, as long as the marker of the notification
// put under it (notice.PutOnce): past that neither stops a repeat.
const prCloseIDKeep = 30 * 24 * time.Hour

func prCloseIDKey(provider, key string) string {
	sum := sha256.Sum256([]byte(prSubject(provider, key)))
	return hex.EncodeToString(sum[:])
}

// prCloseVersion is the version a notice of kind about pr goes under, given the one its teller
// holds. It is settled before the notification is put, so a crash between the two leaves the next
// teller the same once key. An error means it could not be read or kept: telling then could tell
// the close twice, so the caller tries again later.
func prCloseVersion(kind, provider, key, version string, pr *branchpr.PR) (string, error) {
	if provider != "bitbucket" || (kind != prMergedNotice && kind != prClosedNotice) {
		return version, nil
	}
	prCloseIDMu.Lock()
	defer prCloseIDMu.Unlock()
	k := prCloseIDKey(provider, key)
	id, found, err := prCloseIDs.Load(k)
	if err != nil && !errors.Is(err, fstore.ErrDamaged) {
		return "", err
	}
	if found && id.State == kind {
		return id.Version, nil
	}
	prunePRCloseIDs(time.Now())
	return version, prCloseIDs.Write(k, prCloseID{State: kind, Version: version, ObservedAt: pr.ObservedAt})
}

// forgetPRClose drops the identity of a close once the PR is seen open again, so that its next
// close is news. Asked on every read of an open PR, not only on a change of a link's state: the
// link that saw the close may be gone.
func forgetPRClose(provider, key string, pr *branchpr.PR) {
	if provider != "bitbucket" || pr == nil || pr.State != "open" {
		return
	}
	prCloseIDMu.Lock()
	defer prCloseIDMu.Unlock()
	k := prCloseIDKey(provider, key)
	id, found := prCloseIDs.Read(k)
	if !found || (!pr.ObservedAt.IsZero() && pr.ObservedAt.Before(id.ObservedAt)) {
		return
	}
	prCloseIDs.Remove(k)
}

// prunePRCloseIDs removes what is past prCloseIDKeep. It runs when a close is recorded, which is
// what makes the directory grow.
func prunePRCloseIDs(now time.Time) {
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
