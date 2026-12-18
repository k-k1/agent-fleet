package store

import (
	"context"
	"errors"
	"testing"
)

func TestSSHIncarnationOpensAndCloses(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		w := homeOpWorkspace(t, st)
		if _, ok, err := st.GetSSHWorkspace(ctx, w.ID); err != nil || ok {
			t.Fatalf("%s: a row before any start: %v %v", name, ok, err)
		}
		// Closing what was never opened is safe, and closes nothing.
		if closed, err := st.CloseSSHIncarnation(ctx, w.ID); err != nil || closed != "" {
			t.Fatalf("%s: %q %v", name, closed, err)
		}
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-1", 100); err != nil {
			t.Fatal(err)
		}
		got, ok, _ := st.GetSSHWorkspace(ctx, w.ID)
		if !ok || got.Incarnation != "inc-1" || got.StartedAt != 100 || got.MembershipID != w.MembershipID {
			t.Fatalf("%s: after the start: %+v", name, got)
		}
		if closed, err := st.CloseSSHIncarnation(ctx, w.ID); err != nil || closed != "inc-1" {
			t.Fatalf("%s: closed %q, %v; want inc-1", name, closed, err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.Incarnation != "" {
			t.Errorf("%s: admission still open after the close: %+v", name, got)
		}
		// Closed again: nothing to close the second time.
		if closed, _ := st.CloseSSHIncarnation(ctx, w.ID); closed != "" {
			t.Errorf("%s: a second close reported %q", name, closed)
		}
		// A stop that failed puts its incarnation back, while admission is still closed.
		if err := st.ReopenSSHIncarnation(ctx, w.ID, "inc-1"); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.Incarnation != "inc-1" {
			t.Errorf("%s: the reopen did not put the incarnation back: %+v", name, got)
		}
		if _, err := st.CloseSSHIncarnation(ctx, w.ID); err != nil {
			t.Fatal(err)
		}
		// A new start is a new incarnation.
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-2", 200); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.Incarnation != "inc-2" || got.StartedAt != 200 {
			t.Errorf("%s: the second start: %+v", name, got)
		}
	}
}

func TestSSHHostKeyIsHeldWhenItChanges(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		w := homeOpWorkspace(t, st)
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-1", 5); err != nil {
			t.Fatal(err)
		}
		rec := func(key string, now int64) SSHHostKeyState {
			s, err := st.RecordSSHHostKey(ctx, w.ID, "inc-1", key, now)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return s
		}
		if rec("key-A", 10) != SSHHostKeyTrusted {
			t.Fatalf("%s: the first key is not trusted", name)
		}
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-1", 20); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.HostKey != "key-A" {
			t.Errorf("%s: a start dropped the host key: %+v", name, got)
		}
		if rec("key-A", 30) != SSHHostKeyTrusted {
			t.Errorf("%s: the same key again is not trusted", name)
		}
		if rec("key-B", 40) != SSHHostKeyHeld {
			t.Fatalf("%s: a different key was not held", name)
		}
		got, _, _ := st.GetSSHWorkspace(ctx, w.ID)
		if got.HostKey != "key-A" || got.PendingHostKey != "key-B" || got.HostKeyChangedAt != 40 {
			t.Errorf("%s: after the held key: %+v", name, got)
		}
		// It stays held, and the trusted key is not replaced by being reported again.
		if rec("key-B", 50) != SSHHostKeyHeld {
			t.Errorf("%s: a held key became trusted by being repeated", name)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.HostKey != "key-A" || got.HostKeyChangedAt != 40 {
			t.Errorf("%s: repeating the pending key moved the record: %+v", name, got)
		}
		// Approval has to name the key that is pending.
		if ok, err := st.ApproveSSHHostKey(ctx, w.ID, "key-C", 60); err != nil || ok {
			t.Errorf("%s: approved a key that is not pending: %v %v", name, ok, err)
		}
		if ok, err := st.ApproveSSHHostKey(ctx, w.ID, "key-B", 60); err != nil || !ok {
			t.Fatalf("%s: the rotation: %v %v", name, ok, err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.HostKey != "key-B" || got.PendingHostKey != "" {
			t.Errorf("%s: after the rotation: %+v", name, got)
		}
		if rec("key-B", 70) != SSHHostKeyTrusted {
			t.Errorf("%s: the approved key is not trusted", name)
		}
		// The old key coming back is held in its turn.
		if rec("key-A", 80) != SSHHostKeyHeld {
			t.Errorf("%s: the replaced key was trusted again without approval", name)
		}
		// Back to the trusted key: nothing is pending.
		rec("key-B", 90)
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.PendingHostKey != "" {
			t.Errorf("%s: a pending key survived the trusted one returning: %+v", name, got)
		}
	}
}

// A report for an earlier start, for a Workspace that is gone, or for one that is not open
// writes nothing, and a failed start takes back only its own incarnation.
func TestSSHHostKeyReportsForTheWrongIncarnationChangeNothing(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		w := homeOpWorkspace(t, st)
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-1", 1); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RecordSSHHostKey(ctx, w.ID, "inc-1", "key-A", 2); err != nil {
			t.Fatal(err)
		}
		// The next start; an answer from the earlier one arrives late with another key.
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-2", 3); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RecordSSHHostKey(ctx, w.ID, "inc-1", "key-OLD", 4); !errors.Is(err, ErrSSHStaleIncarnation) {
			t.Errorf("%s: a late report: %v, want ErrSSHStaleIncarnation", name, err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.HostKey != "key-A" || got.PendingHostKey != "" {
			t.Errorf("%s: a late report changed the record: %+v", name, got)
		}
		// A closed workspace takes no report, and an empty incarnation matches nothing.
		if _, err := st.CloseSSHIncarnation(ctx, w.ID); err != nil {
			t.Fatal(err)
		}
		for _, inc := range []string{"inc-2", ""} {
			if _, err := st.RecordSSHHostKey(ctx, w.ID, inc, "key-B", 5); !errors.Is(err, ErrSSHStaleIncarnation) {
				t.Errorf("%s: a report for %q on a closed workspace: %v", name, inc, err)
			}
		}
		// No row at all: nothing is created by a report, or by a start for a Workspace that is gone.
		if _, err := st.RecordSSHHostKey(ctx, "no-such-ws", "inc-1", "key-A", 6); !errors.Is(err, ErrSSHStaleIncarnation) {
			t.Errorf("%s: a report for a Workspace with no row: %v", name, err)
		}
		if err := st.BeginSSHIncarnation(ctx, "no-such-ws", w.MembershipID, w.TenantID, "inc-1", 6); !errors.Is(err, ErrSSHWorkspaceGone) {
			t.Fatalf("%s: a start for a Workspace that is not there: %v, want ErrSSHWorkspaceGone", name, err)
		}
		if _, ok, _ := st.GetSSHWorkspace(ctx, "no-such-ws"); ok {
			t.Errorf("%s: a row was made for a Workspace that does not exist", name)
		}
		// A stop that failed puts its incarnation back, but never over a start that came after.
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-2", 7); err != nil {
			t.Fatal(err)
		}
		if closed, _ := st.CloseSSHIncarnation(ctx, w.ID); closed != "inc-2" {
			t.Fatalf("%s: closed %q", name, closed)
		}
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-newer", 8); err != nil {
			t.Fatal(err)
		}
		if err := st.ReopenSSHIncarnation(ctx, w.ID, "inc-2"); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.Incarnation != "inc-newer" {
			t.Errorf("%s: a late reopen overwrote a newer start: %+v", name, got)
		}
		// A failed start closes its own incarnation and nothing newer.
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-3", 7); err != nil {
			t.Fatal(err)
		}
		if err := st.CloseSSHIncarnationIf(ctx, w.ID, "inc-2"); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.Incarnation != "inc-3" {
			t.Errorf("%s: an old start's close took the newer start's incarnation: %+v", name, got)
		}
		if err := st.CloseSSHIncarnationIf(ctx, w.ID, "inc-3"); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.Incarnation != "" {
			t.Errorf("%s: a start could not take back its own incarnation: %+v", name, got)
		}
	}
}

// A destroyed Workspace starts again with no key on record, and a deleted membership or tenant
// leaves no row.
func TestSSHWorkspaceRowsGoWithTheirOwners(t *testing.T) {
	ctx := context.Background()
	exists := func(st *SQL, id string) bool {
		_, ok, err := st.GetSSHWorkspace(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for name, st := range homeOpStores(t) {
		w := homeOpWorkspace(t, st)
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-1", 1); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RecordSSHHostKey(ctx, w.ID, "inc-1", "key-A", 1); err != nil {
			t.Fatal(err)
		}
		if !exists(st, w.ID) {
			t.Fatalf("%s: no row to delete", name)
		}
		if err := st.DeleteWorkspace(ctx, w.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if exists(st, w.ID) {
			t.Errorf("%s: the row survived the workspace", name)
		}

		// Rows put in directly, as a late write would leave them, for the two sweeps.
		w2 := homeOpWorkspace(t, st)
		for _, q := range []string{`INSERT INTO ssh_workspace(workspace_id, membership_id, tenant_id) VALUES('orphan-m', ?, ?)`} {
			if _, err := st.db.ExecContext(ctx, q, w2.MembershipID, w2.TenantID); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.DeleteWorkspace(ctx, w2.ID); err != nil {
			t.Fatal(err)
		}
		if err := st.SetMembershipStatus(ctx, w2.MembershipID, "inactive"); err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteMembership(ctx, w2.MembershipID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if exists(st, "orphan-m") {
			t.Errorf("%s: the row survived the membership", name)
		}

		tn, err := st.CreateTenant(ctx, "gone-"+NewID()[:6], "Gone")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx, `INSERT INTO ssh_workspace(workspace_id, membership_id, tenant_id) VALUES('orphan-t', 'ghost', ?)`, tn.ID); err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteTenant(ctx, tn.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if exists(st, "orphan-t") {
			t.Errorf("%s: the row survived the tenant", name)
		}
	}
}

// A start racing the delete of its Workspace leaves no row behind: the delete takes the parent's
// lock first and the start waits for it. Postgres only: SQLite has one writer.
func TestSSHStartRacingAWorkspaceDeleteLeavesNoRow(t *testing.T) {
	st := pgOnlySSH(t)
	ctx := context.Background()
	w := homeOpWorkspace(t, st)
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// What the delete does, held open before it commits.
	if err := lockWorkspace(ctx, tx, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM ssh_workspace WHERE workspace_id=?`, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM workspace WHERE id=?`, w.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-1", 1) }()
	waitBlockedBy(t, st, backendPID(t, tx))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrSSHWorkspaceGone) {
		t.Fatalf("the start after the delete: %v, want ErrSSHWorkspaceGone", err)
	}
	if _, ok, err := st.GetSSHWorkspace(ctx, w.ID); ok || err != nil {
		t.Errorf("a row was left behind (%v, %v)", ok, err)
	}
}
