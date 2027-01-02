// Package notice is the durable Agent-side notification outbox. One JSON file per
// event survives Workspace restarts until the Control Plane acknowledges it.
package notice

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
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
	// OriginProject is the project's name when OriginRoot is project. Put fills it with the two above.
	OriginProject string `json:"originProject,omitempty"`
	// PushUntil (RFC3339) is the instant after which the event must not reach a phone; it still
	// belongs in the notification center. Empty sets no such limit.
	PushUntil string `json:"pushUntil,omitempty"`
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
	// bridgeID and questionID are bridge.Message's ID and QuestionID. PutOnce and PutTurnEnd set them,
	// from their keys; without them the bridge message goes by the event's ID.
	bridgeID, questionID string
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
	payload, cut, err := boundPayload(e.Payload)
	if err != nil {
		return err
	}
	switch {
	case e.OriginRoot != "":
	case e.TargetType == OriginRootAssistant:
		e.OriginRoot = OriginRootAssistant
	case (e.TargetType == "" || e.TargetType == "session") && e.SessionName != "":
		o := OriginOf(e.SessionName)
		e.OriginRoot, e.OriginChild, e.OriginProject = o.Root, o.Child, o.Project
	}
	f := outboxFile{Event: e, Payload: payload}
	bridged := !e.NoBridge && bridge.Bridged(e.Kind)
	if bridged {
		f.Bridge = &bridge.Message{ID: e.bridgeID, QuestionID: e.questionID, Kind: e.Kind,
			SessionName: e.SessionName, SessionKind: e.SessionKind, DisplayName: e.DisplayName,
			CreatedAt: e.CreatedAt, PlanToken: e.PlanToken, OnQuestion: e.OnQuestion}
		if f.Bridge.ID == "" {
			f.Bridge.ID = e.ID
		}
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	outbox := ""
	if !e.BridgeOnly {
		outbox = filepath.Join(dir(), e.ID+".json")
		if err := fstore.WriteFileAtomic(outbox, b, 0o600); err != nil {
			return err
		}
	}
	// docs/log/37 contract 4: as soon as the outbox write lands, also queue the event for
	// the chat bridge. Enqueue writes a single file (the network side is the daemon's
	// sender) and its error is not returned, so a bridge outage structurally cannot take the
	// Console notification down with it. Only an event for the bridge alone returns it: nothing was told.
	if !bridged {
		return nil
	}
	m := *f.Bridge
	m.Body, _ = e.Payload["body"].(string) // full-text bridge: the answer body (a turn's end only)
	// P2b: the pending AskUserQuestion payload rides the "question" event so an
	// interact-capable provider can render option buttons. Stored as raw JSON.
	if q, ok := e.Payload["questions"].(json.RawMessage); ok {
		m.Questions = q
	}
	if err := bridge.Enqueue(m); err != nil {
		if herr := hold(m, outbox, cut); herr != nil {
			err = errors.Join(err, herr)
			if e.BridgeOnly {
				return err
			}
			log.Printf("notification %s for %s is lost on the chat bridge: %v", e.Kind, e.SessionName, err)
		}
	}
	return nil
}

// outboxFile is an event on disk. Bridge is its chat message, for RequeueHeld; Body and Questions are
// left out of it, being in the payload. List does not return it. A held event that is no link to its
// outbox file has the whole message in Bridge and no payload.
type outboxFile struct {
	Event
	Payload json.RawMessage `json:"payload,omitempty"` // shadows Event.Payload
	Bridge  *bridge.Message `json:"bridge,omitempty"`
}

// heldExt names, in the outbox directory, an event the chat bridge could not queue. List and Ack do
// not look at it, so it outlives the Control Plane's ack.
const heldExt = ".bridge"

// hold keeps m for RequeueHeld. outbox is the event's outbox file, "" without one. A link to it needs
// no space, and a full disk is what mostly fails the queue's write. cut says that the payload there was
// shortened: then the whole message is worth a file of its own first, and the link is what is left
// when no disk space holds it. It is not put into the outbox file, whose write must not fail for it.
func hold(m bridge.Message, outbox string, cut bool) error {
	sum := sha256.Sum256([]byte(m.ID))
	held := filepath.Join(dir(), hex.EncodeToString(sum[:])+heldExt)
	link := func() error {
		if outbox == "" {
			return errors.New("no outbox file")
		}
		return os.Link(outbox, held)
	}
	if !cut && link() == nil {
		return nil
	}
	b, err := json.Marshal(outboxFile{Bridge: &m})
	if err != nil {
		return err
	}
	err = fstore.WriteFileAtomic(held, b, 0o600)
	if err != nil && cut {
		return link()
	}
	return err
}

// maxHeld bounds the held events, oldest dropped first, as the bridge bounds its queue.
const maxHeld = 200

// RequeueHeld queues for the chat bridge, oldest first, the events that Put could not queue. A copy
// whose file cannot be removed afterwards is queued again; it has the same ID, so the sender drops it.
func RequeueHeld() {
	entries, err := os.ReadDir(dir())
	if err != nil {
		return
	}
	type heldFile struct {
		path string
		at   time.Time
	}
	var held []heldFile
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), heldExt) {
			continue
		}
		if info, err := ent.Info(); err == nil {
			held = append(held, heldFile{filepath.Join(dir(), ent.Name()), info.ModTime()})
		}
	}
	sort.Slice(held, func(i, j int) bool { return held[i].at.Before(held[j].at) })
	for len(held) > maxHeld {
		_ = os.Remove(held[0].path)
		held = held[1:]
	}
	for _, h := range held {
		b, err := os.ReadFile(h.path)
		if err != nil {
			continue
		}
		var f outboxFile
		if json.Unmarshal(b, &f) != nil || f.Bridge == nil {
			_ = os.Remove(h.path)
			continue
		}
		m := *f.Bridge
		if f.Payload != nil {
			var p struct {
				Body      any             `json:"body"`
				Questions json.RawMessage `json:"questions"`
				Truncated bool            `json:"payloadTruncated"`
			}
			_ = json.Unmarshal(f.Payload, &p)
			m.Body, _ = p.Body.(string)
			if !p.Truncated { // a shortened list has no options to make buttons of
				m.Questions = p.Questions
			}
		}
		if bridge.Enqueue(m) != nil {
			return // the next one would fail as well
		}
		_ = os.Remove(h.path)
	}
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
//
// The chat bridge sends one message per key even while the marker cannot be written.
func PutOnce(key string, e Event) error {
	return withMarker(key, func() error {
		e.bridgeID = key
		if err := Put(e); err != nil {
			return err
		}
		return mark(key, e)
	})
}

// PutTurnEnd tells, once per endKey, a turn that ended with a question open. If the question was
// not told under questionKey yet, q tells both; otherwise the notification center has it and only
// the chat bridge gets ended, for the turn's text. Both markers are looked at and written under one
// lock with the event between them, so PutOnce's rule holds here too: a duplicate at worst, never a
// lost event. An error means that nothing was told, not even the question.
func PutTurnEnd(endKey, questionKey string, q, ended Event) error {
	return withMarker(endKey, func() error {
		told := marked(questionKey)
		e := q
		if told {
			e = ended
		} else {
			// The marker may be what is missing: the bridge knows by this ID whether it told the question.
			e.questionID = questionKey
		}
		e.bridgeID, e.BridgeOnly, e.OnQuestion = endKey, told, true
		if err := Put(e); err != nil {
			if !told {
				return err
			}
			// The caller must not tell the end in other words beside the question. Without a marker,
			// the next call for this end tells it.
			log.Printf("turn end of %s is not told on the chat bridge: %v", e.SessionName, err)
			return nil
		}
		// Told: a marker that cannot be written must not make the caller tell it in other words.
		err := mark(endKey, e)
		if !told {
			err = errors.Join(err, mark(questionKey, e))
		}
		if err != nil {
			log.Printf("notification marker for %s: %v", e.SessionName, err)
		}
		return nil
	})
}

func markerPath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(paths.AgentStateDir(), "notification-markers", hex.EncodeToString(sum[:])+".seen")
}

func mark(key string, e Event) error {
	return os.WriteFile(markerPath(key), []byte(e.CreatedAt), 0o600)
}

// marked reports whether key's event was told. A marker that cannot be read does not count.
func marked(key string) bool {
	_, err := os.ReadFile(markerPath(key))
	return err == nil
}

// withMarker runs tell under the markers' lock unless key's event was told.
func withMarker(key string, tell func() error) error {
	markerDir := filepath.Dir(markerPath(key))
	if err := os.MkdirAll(markerDir, 0o700); err != nil {
		return err
	}
	pruneMarkers(markerDir)
	// A poll repeats a delivered key; it must not wait for another key's sync to disk.
	if marked(key) {
		return nil
	}
	unlock, err := lockMarkers(markerDir)
	if err != nil {
		return err
	}
	defer unlock()
	if marked(key) {
		return nil
	}
	if beforePutOnce != nil {
		beforePutOnce()
	}
	return tell()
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
