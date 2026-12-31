package agents

// Pending peer messages (#1031): a peer message sent while its target waits on its user's
// decision (a question, a plan approval, a permission prompt) waits here and is delivered
// through /input once the user has answered and the turn has ended (sessionx/peer_pending.go).
//
// The files use the held-peer format and helpers (heldpeers.go) under a sibling directory, not
// held-peer/ itself. A held message was already accepted — its injection and fleet-graph rows
// are written and only the runtime has not taken it — and every Managed Resume feeds held-peer/
// straight to the runtime (DeliverHeld, TurnQueue.adoptHeld). A pending message has been
// accepted by nobody: it must reach the session through the whole /input path, and only once
// the blocker is gone, so Resume must never see it. It also serves Terminal (CLI) sessions,
// whose held-peer directories SweepHeld removes.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const pendingSubdir = "pending-peer"

// PendingPeer is one queued peer message. Message is the raw body; the envelope is built when
// it is delivered, like any peer send.
type PendingPeer struct {
	ID        string
	From      string
	Intent    string
	Message   string
	BlockedOn string
	QueuedAt  time.Time
	// Auto: the Agent sent it on its own (a plan review's follow-up), so its delivery is not
	// deliberate and does not start a retired session.
	Auto bool
	// Left: a pause left the text in the input box of a pane. It may have been submitted there since,
	// so the message goes out again only when Left is taken off (the stop saw the text still there).
	Left bool
	seq  uint64
}

func (p PendingPeer) file() heldPeer {
	seq := p.seq
	if seq == 0 {
		seq = heldSeq.Add(1)
	}
	return heldPeer{ID: p.ID, Prompt: p.Message, From: p.From, Intent: p.Intent,
		BlockedOn: p.BlockedOn, QueuedAt: p.QueuedAt, Seq: seq, Auto: p.Auto, Left: p.Left}
}

// PutPendingPeer writes p. Writing it back after a failed delivery keeps its place: the order
// is QueuedAt, then the sequence it was first written with.
func PutPendingPeer(name string, p PendingPeer) error {
	if !heldName(name) || p.ID == "" {
		return errors.New("bad pending peer message")
	}
	b, err := json.Marshal(p.file())
	if err != nil {
		return err
	}
	return writeFileAtomic(spoolFile(pendingSubdir, name, p.ID), b)
}

// PendingPeers returns session name's pending messages, oldest first.
func PendingPeers(name string) []PendingPeer {
	var out []PendingPeer
	for _, hp := range loadSpool(pendingSubdir, name) {
		out = append(out, PendingPeer{ID: hp.ID, From: hp.From, Intent: hp.Intent, Message: hp.Prompt,
			BlockedOn: hp.BlockedOn, QueuedAt: hp.QueuedAt, Auto: hp.Auto, Left: hp.Left, seq: hp.Seq})
	}
	return out
}

// TakePendingPeer removes one message and reports whether this call removed it. The removal is
// the claim: of a delivery and a member's drop racing for the same message, exactly one sees
// true.
func TakePendingPeer(name, id string) bool {
	if !heldName(name) || id == "" {
		return false
	}
	return os.Remove(spoolFile(pendingSubdir, name, id)) == nil
}

// DropPendingPeers discards session name's pending messages (archive, trash, recreate), logging
// each: the sender is not told.
func DropPendingPeers(name, reason string) {
	if !heldName(name) {
		return
	}
	for _, p := range PendingPeers(name) {
		log.Printf("pending peer message: %s: dropped %s from %s queued %s (%s)",
			name, p.ID, p.From, p.QueuedAt.Format(time.RFC3339), reason)
	}
	if err := os.RemoveAll(spoolDir(pendingSubdir, name)); err != nil {
		log.Printf("pending peer message: %s: remove: %v", name, err)
	}
}

// PendingPeerSessions lists the sessions that have a pending-peer directory, for the boot
// sweep and for restarting their deliveries.
func PendingPeerSessions() []string {
	ents, err := os.ReadDir(filepath.Join(heldBase(), pendingSubdir))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() && heldName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

// SweepPendingTemp removes temp files a crash left in name's pending directory.
func SweepPendingTemp(name string) {
	dir := spoolDir(pendingSubdir, name)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if !strings.HasPrefix(f.Name(), ".tmp-") {
			continue
		}
		if fi, err := f.Info(); err == nil && time.Since(fi.ModTime()) > heldTmpGrace {
			os.Remove(filepath.Join(dir, f.Name()))
		}
	}
}

// QueuedPeerTouches reports whether any held or pending input is addressed to, or was sent by, a
// session in members. The stalled-tree watch reads it as "something is still in flight".
// held-peer entries from a non-peer origin (operator, schedule) have no sender and count only for
// their target.
func QueuedPeerTouches(members map[string]bool) bool {
	for _, sub := range []string{heldSubdir, pendingSubdir} {
		ents, err := os.ReadDir(filepath.Join(heldBase(), sub))
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !e.IsDir() || !heldName(e.Name()) {
				continue
			}
			for _, hp := range loadSpool(sub, e.Name()) {
				if members[e.Name()] || hp.From != "" && members[hp.From] {
					return true
				}
			}
		}
	}
	return false
}

// QueuedPeersTo is the peer messages addressed to session name that have not reached it yet,
// from both spools: pending (waiting for the session's user) and held (accepted by a Managed
// queue, not yet handed to the runtime). newest is the latest queue time among them. Held input
// from another origin (operator, schedule, queue) is not a peer message and is not counted.
// The caller serialises against the pending spool's writers (sessionx's pendingTarget lock).
//
// A file or directory that is there but cannot be read counts as one message queued at its
// modification time: read as none, a single failed read would let the Control Plane close a
// run under a message that is still waiting, and its time still bounds how long it counts. One
// whose modification time cannot be read either (the parent lost its search permission) is not
// counted: with no time there is nothing to bound it by, and counted at the time of the read it
// would hold a run open for as long as the permission stays lost. A file that reads but does not
// decode is no message (loadSpool removes it).
//
// A held entry leaves the spool when a Managed driver commits it to the runtime (TurnQueue.Commit).
// On codex, opencode, muse and copilot the session's live state shows the turn only later, so a
// read in between sees neither the entry nor the turn; lcpp, cursor and kiro record a starting
// state their live state reads before the commit, and leave no gap.
func QueuedPeersTo(name string) (n int, newest time.Time) {
	if !heldName(name) {
		return 0, time.Time{}
	}
	add := func(at time.Time) {
		n++
		if at.After(newest) {
			newest = at
		}
	}
	for _, sub := range []string{heldSubdir, pendingSubdir} {
		dir := spoolDir(sub, name)
		ents, err := os.ReadDir(dir)
		if err != nil {
			if fi, serr := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) && serr == nil {
				add(fi.ModTime())
			}
			continue
		}
		for _, e := range ents {
			fn := e.Name()
			if e.IsDir() || strings.HasPrefix(fn, ".") || !strings.HasSuffix(fn, ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, fn))
			if err != nil {
				if fi, ierr := e.Info(); !errors.Is(err, fs.ErrNotExist) && ierr == nil {
					add(fi.ModTime())
				}
				continue
			}
			var hp heldPeer
			if json.Unmarshal(b, &hp) != nil || hp.ID == "" || hp.origin() != OriginPeer {
				continue
			}
			add(hp.QueuedAt)
		}
	}
	return n, newest
}
