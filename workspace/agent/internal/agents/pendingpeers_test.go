package agents

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQueuedPeerTouches(t *testing.T) {
	dir := t.TempDir()
	old := heldBase
	heldBase = func() string { return dir }
	t.Cleanup(func() { heldBase = old })

	members := map[string]bool{"parent": true, "kid": true}
	if QueuedPeerTouches(members) {
		t.Fatal("empty spools must not touch the tree")
	}
	if err := PutPendingPeer("outsider", PendingPeer{ID: "a", From: "stranger", Message: "x", QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if QueuedPeerTouches(members) {
		t.Fatal("a message between two outsiders must not touch the tree")
	}
	if err := PutPendingPeer("outsider", PendingPeer{ID: "b", From: "kid", Message: "x", QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if !QueuedPeerTouches(members) {
		t.Fatal("a pending message FROM a tree member must touch the tree")
	}
	TakePendingPeer("outsider", "b")
	if err := PutPendingPeer("parent", PendingPeer{ID: "c", From: "stranger", Message: "x", QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if !QueuedPeerTouches(members) {
		t.Fatal("a pending message TO a tree member must touch the tree")
	}
}

func TestQueuedPeersTo(t *testing.T) {
	dir := t.TempDir()
	old := heldBase
	heldBase = func() string { return dir }
	t.Cleanup(func() { heldBase = old })

	if n, newest := QueuedPeersTo("kid"); n != 0 || !newest.IsZero() {
		t.Fatalf("empty spools: got %d, %v", n, newest)
	}
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	if err := PutPendingPeer("kid", PendingPeer{ID: "a", From: "parent", Message: "x", QueuedAt: t0}); err != nil {
		t.Fatal(err)
	}
	// A message the kid sent elsewhere is not addressed to it.
	if err := PutPendingPeer("other", PendingPeer{ID: "b", From: "kid", Message: "x", QueuedAt: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// Held peer input counts with the pending one; held input of another origin does not.
	if !putHeld("kid", TurnInput{ClientMessageID: "c", Prompt: "x", Origin: Origin{Kind: OriginPeer, From: "parent"}, queuedAt: t0.Add(2 * time.Minute)}) {
		t.Fatal("put held peer")
	}
	if !putHeld("kid", TurnInput{ClientMessageID: "d", Prompt: "x", Origin: Origin{Kind: OriginOperator}, queuedAt: t0.Add(5 * time.Minute)}) {
		t.Fatal("put held operator")
	}
	n, newest := QueuedPeersTo("kid")
	if n != 2 || !newest.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("got %d, %v; want 2 peer messages, newest %v", n, newest, t0.Add(2*time.Minute))
	}
}

// A message whose file cannot be read this once still counts, at its modification time: read as
// none, one failed read could close a run under it.
func TestQueuedPeersToCountsAnUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	old := heldBase
	heldBase = func() string { return dir }
	t.Cleanup(func() { heldBase = old })

	if err := PutPendingPeer("kid", PendingPeer{ID: "a", From: "parent", Message: "x", QueuedAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	f := spoolFile(pendingSubdir, "kid", "a")
	mtime := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(f, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(f, 0o600) })
	if _, err := os.ReadFile(f); err == nil {
		t.Skip("the file is readable without permission (root)")
	}
	n, newest := QueuedPeersTo("kid")
	if n != 1 || !newest.Equal(mtime) {
		t.Fatalf("got %d, %v; want 1 at the file's time %v", n, newest, mtime)
	}
}

// #5281: a spool whose modification time cannot be read either (the parent lost its search
// permission) is not counted: there is no time to bound it by, and docs/build/04-agent.md says so.
// Counting it would need a decision on how the Control Plane bounds such a read.
func TestQueuedPeersToCannotSeeASpoolBehindAnUnsearchableParent(t *testing.T) {
	dir := t.TempDir()
	old := heldBase
	heldBase = func() string { return dir }
	t.Cleanup(func() { heldBase = old })

	if err := PutPendingPeer("kid", PendingPeer{ID: "a", From: "parent", Message: "x", QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if n, _ := QueuedPeersTo("kid"); n != 1 {
		t.Fatalf("readable spool: got %d, want 1", n)
	}
	parent := filepath.Join(dir, pendingSubdir)
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(parent, 0o700) })
	if _, err := os.Stat(spoolDir(pendingSubdir, "kid")); err == nil {
		t.Skip("the spool is reachable without permission (root)")
	}
	if n, newest := QueuedPeersTo("kid"); n != 0 || !newest.IsZero() {
		t.Fatalf("got %d, %v; want nothing seen", n, newest)
	}
}
