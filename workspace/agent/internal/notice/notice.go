// Package notice is the durable Agent-side notification outbox. One JSON file per
// event survives Workspace restarts until the Control Plane acknowledges it.
package notice

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

type Event struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	SessionName string `json:"sessionName"`
	SessionKind string `json:"sessionKind"`
	// TargetType is what the notification is ABOUT. Empty = "session", which is what
	// every event was until workspace-level ones appeared (arch-residue), so old
	// agents talking to a new Control Plane keep their meaning. Set it explicitly for
	// anything that is not a session: an empty SessionName under the default target
	// produces a notification pointing at a session the Console cannot open.
	TargetType  string         `json:"targetType,omitempty"`
	DisplayName string         `json:"displayName"`
	CreatedAt   string         `json:"createdAt"`
	Payload     map[string]any `json:"payload"`
	// OriginRoot and OriginChild say who started the session (origin.go). Put fills them from
	// the session's metadata when the caller left OriginRoot empty; an event from an older Agent
	// carries neither, and the Control Plane reads that as the member's own, not a child.
	OriginRoot  string `json:"originRoot,omitempty"`
	OriginChild bool   `json:"originChild,omitempty"`
	// NoBridge keeps the event out of the chat bridge: it goes to the notification center only.
	// For an event whose chat delivery is decided elsewhere (a scheduled run that named its own
	// targets, #1560). Not persisted: it only steers Put.
	NoBridge bool `json:"-"`
	// BridgeOnly is the reverse: the chat bridge gets the event and the notification center does
	// not, because it was told in other words. Not persisted either.
	BridgeOnly bool `json:"-"`
	// OnQuestion marks the end of a turn that left a question open (bridge.Message.OnQuestion). Not
	// persisted: only the bridge uses it.
	OnQuestion bool `json:"-"`
	// PlanToken names the plan presentation of a "plan-approval" event for the chat bridge's
	// buttons (bridge.Message.PlanToken). Not persisted: only the bridge uses it.
	PlanToken string `json:"-"`
}

func dir() string { return filepath.Join(paths.AgentStateDir(), "notification-outbox") }

func New(kind, sessionName, sessionKind, displayName string) Event {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return Event{ID: hex.EncodeToString(b), Kind: kind, SessionName: sessionName,
		SessionKind: sessionKind, DisplayName: displayName,
		CreatedAt: time.Now().UTC().Format(time.RFC3339), Payload: map[string]any{}}
}

func Put(e Event) error {
	if e.ID == "" {
		return nil
	}
	if err := os.MkdirAll(dir(), 0o700); err != nil {
		return err
	}
	payload, err := boundPayload(e.Payload)
	if err != nil {
		return err
	}
	if e.OriginRoot == "" && (e.TargetType == "" || e.TargetType == "session") && e.SessionName != "" {
		e.OriginRoot, e.OriginChild = OriginOf(e.SessionName)
	}
	b, err := json.Marshal(struct {
		Event
		Payload json.RawMessage `json:"payload"` // shadows Event.Payload
	}{e, payload})
	if err != nil {
		return err
	}
	if !e.BridgeOnly {
		if err := fstore.WriteFileAtomic(filepath.Join(dir(), e.ID+".json"), b, 0o600); err != nil {
			return err
		}
	}
	// docs/log/37 contract 4: as soon as the outbox write lands, also queue the event for
	// the chat bridge. Enqueue writes a single file (the network side is the daemon's
	// sender) and swallows its error, so a bridge outage structurally cannot take the
	// Console notification down with it.
	if e.NoBridge {
		return nil
	}
	body, _ := e.Payload["body"].(string) // full-text bridge: the answer body (a turn's end only)
	// P2b: the pending AskUserQuestion payload rides the "question" event so an
	// interact-capable provider can render option buttons. Stored as raw JSON.
	var questions json.RawMessage
	if q, ok := e.Payload["questions"].(json.RawMessage); ok {
		questions = q
	}
	bridge.Enqueue(bridge.Message{Kind: e.Kind, SessionName: e.SessionName,
		SessionKind: e.SessionKind, DisplayName: e.DisplayName, CreatedAt: e.CreatedAt,
		Body: body, Questions: questions, PlanToken: e.PlanToken, OnQuestion: e.OnQuestion})
	return nil
}

// PutOnce persists an event only once for a stable source key. The marker is
// separate from the acked outbox file, so a still-open prompt is not re-enqueued
// on every Control Plane poll.
//
// Check, Put and marker run under an exclusive flock: two processes racing on one key
// (claude runs hooks in parallel) would otherwise both pass the check and both deliver.
// The marker is written only after the Put, so a process killed in between leaves no
// marker and the next call delivers — a duplicate at worst, never a lost event. The
// kernel drops the lock with the process, so a kill cannot wedge later calls.
func PutOnce(key string, e Event) error {
	_, err := PutFirst(key, e)
	return err
}

// PutFirst is PutOnce, and whether this call was the one that persisted the event.
func PutFirst(key string, e Event) (first bool, err error) {
	sum := sha256.Sum256([]byte(key))
	markerDir := filepath.Join(paths.AgentStateDir(), "notification-markers")
	if err := os.MkdirAll(markerDir, 0o700); err != nil {
		return false, err
	}
	pruneMarkers(markerDir)
	marker := filepath.Join(markerDir, hex.EncodeToString(sum[:])+".seen")
	// A poll repeats a delivered key; it must not wait for another key's sync to disk.
	if _, err := os.Stat(marker); err == nil {
		return false, nil
	}
	unlock, err := lockMarkers(markerDir)
	if err != nil {
		return false, err
	}
	defer unlock()
	if _, err := os.Stat(marker); err == nil {
		return false, nil
	}
	if beforePutOnce != nil {
		beforePutOnce()
	}
	if err := Put(e); err != nil {
		return false, err
	}
	return true, os.WriteFile(marker, []byte(e.CreatedAt), 0o600)
}

// beforePutOnce is a test seam: it runs after the marker check, before the Put.
var beforePutOnce func()

// lockMarkers takes the exclusive lock every PutOnce shares. One lock file for all
// keys: the critical section is two small file writes, and a per-key lock file would
// need pruning, which cannot be done safely — every caller must lock the same inode,
// so the file is never removed.
func lockMarkers(markerDir string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(markerDir, "putonce.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// Marker pruning: without it the markers grow monotonically (List() prunes only the
// outbox files). 30 days — well past List()'s 7-day event window — so a marker never
// dies while its prompt could still be re-enqueued. Throttled: PutOnce runs on every
// Control Plane poll and a ReadDir each time would be wasteful.
var (
	markerPruneMu sync.Mutex
	markerPruneAt time.Time
)

func pruneMarkers(markerDir string) {
	markerPruneMu.Lock()
	defer markerPruneMu.Unlock()
	now := time.Now()
	if now.Sub(markerPruneAt) < time.Hour {
		return
	}
	markerPruneAt = now
	entries, err := os.ReadDir(markerDir)
	if err != nil {
		return
	}
	cutoff := now.Add(-30 * 24 * time.Hour)
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".seen") {
			continue
		}
		if info, err := ent.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(markerDir, ent.Name()))
		}
	}
}

func List() []Event {
	entries, err := os.ReadDir(dir())
	if err != nil {
		return nil
	}
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	var out []Event
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir(), ent.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		// The payload is decoded raw first, so an entry an older Agent wrote past maxPayloadBytes
		// is listed shrunk instead of being expanded. Listed, it is acked and removed rather than
		// staying queued ahead of the entries after it. A payload that is not an object never
		// decoded into the map, and is still skipped.
		var raw struct {
			Event
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(b, &raw) != nil {
			continue
		}
		e := raw.Event
		if p := bytes.Trim(raw.Payload, " \t\r\n"); len(p) > 0 && string(p) != "null" {
			if p[0] != '{' {
				continue
			}
			// Repaired before it is measured, as Put does: an older file can hold invalid UTF-8,
			// which the decode below would triple past the bound.
			if !utf8.Valid(p) {
				p = repairUTF8(p)
			}
			if len(p) > maxPayloadBytes {
				p = shrinkPayload(p, maxPayloadBytes, maxPayloadValue)
			}
			// UseNumber: the handler encodes this map again, and a float64 would write 1e20 out
			// in full, growing a payload within maxPayloadBytes past the Control Plane's bound.
			// A number in a listed payload is therefore a json.Number.
			dec := json.NewDecoder(bytes.NewReader(p))
			dec.UseNumber()
			if dec.Decode(&e.Payload) != nil {
				continue
			}
		}
		if ts, err := time.Parse(time.RFC3339, e.CreatedAt); err == nil && ts.Before(cutoff) {
			_ = os.Remove(path)
			continue
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	if len(out) > 100 {
		out = out[len(out)-100:]
	}
	return out
}

func Ack(ids []string) {
	for _, id := range ids {
		if id == "" || strings.ContainsAny(id, `/\\`) {
			continue
		}
		_ = os.Remove(filepath.Join(dir(), id+".json"))
	}
}
