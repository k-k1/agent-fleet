package bridge

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// maxQueue bounds the on-disk delivery queue (docs/log/37 §non-delivery and backlog:
// on overflow the oldest go first). The queue only grows while the daemon is down or
// every send is failing, so the bound is a backstop, not a working size.
const maxQueue = 200

// maxAttempts is the bounded-retry limit per queued message; beyond it the
// message is dropped with a log line (fire-and-forget, docs/log/37 contract 4).
const maxAttempts = 5

func queueDir() string { return filepath.Join(paths.AgentStateDir(), "bridge-queue") }

// queued is the on-disk envelope: the message plus its delivery attempt count
// (persisted so retries survive a daemon restart). Delivered tracks, per provider
// name, how many of the message's sub-messages already landed, so a retry resumes
// instead of re-posting from scratch (docs/log/37 de-duplication — see ResumableSender).
type queued struct {
	Message
	Attempts  int            `json:"attempts,omitempty"`
	Delivered map[string]int `json:"delivered,omitempty"`
	// Kinds is the kind each provider gets the message as (messageFor), fixed once a part is out:
	// Delivered counts the parts of that form, and the member can change the events in between.
	Kinds map[string]string `json:"kinds,omitempty"`
}

// Enqueue drops a message into the delivery queue. Safe from ANY process
// (daemon or dying hook shell): one small file write, no locking, no network.
// The error is for information — bridge delivery must never affect the caller (the
// notification outbox especially). Kinds outside the bridged set are ignored
// here so unconfigured deployments accumulate nothing they'd never send.
func Enqueue(m Message) error {
	if !Bridged(m.Kind) {
		return nil
	}
	m.Target = ""
	return enqueueErr(m)
}

// Bridged reports whether Enqueue queues events of kind.
func Bridged(kind string) bool { return eventKeyFor(kind) != "" }

// EnqueueToOnce queues m for the provider named target alone, whatever its event toggles say
// (the member asked for this message on that connection specifically), and at most once per key,
// across restarts: a caller that retries after a crash (its own state not yet updated) finds the
// marker and queues nothing. The caller checks TargetReady first, so a connection that is gone or
// unbound is reported instead of silently skipped. The marker is
// written right after the queue entry, so an error leaves no marker and the caller may retry; a
// second entry this queues has the first one's ID, so the sender drops it.
func EnqueueToOnce(key, target string, m Message) error {
	if target == "" {
		return nil
	}
	marker := sentMarker(key)
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	m.Target, m.ID = target, key
	if err := enqueueErr(m); err != nil {
		return err
	}
	return writeSent(marker)
}

func sentMarker(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(sentDir(), hex.EncodeToString(sum[:])+".sent")
}

func writeSent(marker string) error {
	dir := filepath.Dir(marker)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	pruneSent(dir)
	return os.WriteFile(marker, []byte(time.Now().UTC().Format(time.RFC3339)), 0o600)
}

// doneKey is the marker key of a message the sender is done with. It differs from the message's ID
// because EnqueueToOnce marks that as soon as the entry is queued.
func doneKey(id string) string { return "done:" + id }

// doneUnsaved holds the markers setDone could not write, so that a failing disk does not send the
// next copy as well.
var (
	doneUnsavedMu sync.Mutex
	doneUnsaved   = map[string]bool{}
)

// setDone records that the sender is done with the message id: delivered, or given up.
func setDone(id string) {
	if id == "" {
		return
	}
	marker := sentMarker(doneKey(id))
	if err := writeSent(marker); err != nil {
		log.Printf("bridge: marker of a sent message: %v", err)
		doneUnsavedMu.Lock()
		doneUnsaved[marker] = true
		doneUnsavedMu.Unlock()
	}
}

func isDone(id string) bool {
	marker := sentMarker(doneKey(id))
	if _, err := os.Stat(marker); err == nil {
		return true
	}
	doneUnsavedMu.Lock()
	defer doneUnsavedMu.Unlock()
	return doneUnsaved[marker]
}

// sentDir holds the markers of EnqueueToOnce and of setDone.
func sentDir() string { return filepath.Join(paths.AgentStateDir(), "bridge-sent") }

// sentKeep is how long a marker is kept: far past any retry of the row it guards, which is
// settled within minutes, or reported again only after an hours-long outage. It is also as long as
// package notice remembers that an event was told.
const sentKeep = 30 * 24 * time.Hour

var (
	sentPruneMu sync.Mutex
	sentPruneAt time.Time
)

// pruneSent drops markers past sentKeep, at most once an hour: it is called for every message sent,
// and reads the whole directory.
func pruneSent(dir string) {
	sentPruneMu.Lock()
	defer sentPruneMu.Unlock()
	if time.Since(sentPruneAt) < time.Hour {
		return
	}
	sentPruneAt = time.Now()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-sentKeep)
	for _, e := range ents {
		if info, err := e.Info(); err == nil && !e.IsDir() && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func enqueue(m Message) { _ = enqueueErr(m) }

// enqueueErr is enqueue reporting whether the entry was written.
func enqueueErr(m Message) error {
	if m.CreatedAt == "" {
		m.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	dir := queueDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(queued{Message: m})
	if err != nil {
		return err
	}
	// Zero-padded nanos keep lexicographic order == arrival order; the random
	// suffix disambiguates concurrent writers (hook subprocesses race).
	suf := make([]byte, 4)
	_, _ = rand.Read(suf)
	name := fmt.Sprintf("%020d-%s.json", time.Now().UnixNano(), hex.EncodeToString(suf))
	if err := fstore.WriteFileAtomic(filepath.Join(dir, name), b, 0o600); err != nil {
		return err
	}
	pruneQueue(dir)
	return nil
}

// pruneQueue enforces maxQueue by dropping the oldest entries.
func pruneQueue(dir string) {
	names := queueFiles(dir)
	for i := 0; i <= len(names)-1-maxQueue; i++ {
		_ = os.Remove(filepath.Join(dir, names[i]))
	}
}

// queueFiles lists the queue entries oldest-first.
func queueFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, ent := range entries {
		if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".json") {
			names = append(names, ent.Name())
		}
	}
	sort.Strings(names)
	return names
}

// readQueued loads one queue entry; a corrupt file is removed and skipped.
func readQueued(path string) (queued, bool) {
	var q queued
	b, err := os.ReadFile(path)
	if err != nil {
		return q, false
	}
	if err := json.Unmarshal(b, &q); err != nil {
		log.Printf("bridge: drop corrupt queue entry %s: %v", filepath.Base(path), err)
		_ = os.Remove(path)
		return q, false
	}
	return q, true
}
