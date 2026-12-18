package store

import (
	"context"
	"testing"
)

func TestSSHIncarnationOpensAndCloses(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		w := homeOpWorkspace(t, st)
		if _, ok, err := st.GetSSHWorkspace(ctx, w.ID); err != nil || ok {
			t.Fatalf("%s: a row before any start: %v %v", name, ok, err)
		}
		// Closing what was never opened is safe.
		if err := st.CloseSSHIncarnation(ctx, w.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := st.BeginSSHIncarnation(ctx, w.ID, w.MembershipID, w.TenantID, "inc-1", 100); err != nil {
			t.Fatal(err)
		}
		got, ok, _ := st.GetSSHWorkspace(ctx, w.ID)
		if !ok || got.Incarnation != "inc-1" || got.StartedAt != 100 || got.MembershipID != w.MembershipID {
			t.Fatalf("%s: after the start: %+v", name, got)
		}
		if err := st.CloseSSHIncarnation(ctx, w.ID); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := st.GetSSHWorkspace(ctx, w.ID); got.Incarnation != "" {
			t.Errorf("%s: admission still open after the close: %+v", name, got)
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
		rec := func(key string, now int64) SSHHostKeyState {
			s, err := st.RecordSSHHostKey(ctx, w.ID, w.MembershipID, w.TenantID, key, now)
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

// A destroyed Workspace starts again with no key on record, and a deleted membership leaves no row.
func TestSSHWorkspaceRowsGoWithTheirOwners(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		w := homeOpWorkspace(t, st)
		if _, err := st.RecordSSHHostKey(ctx, w.ID, w.MembershipID, w.TenantID, "key-A", 1); err != nil {
			t.Fatal(err)
		}
		if err := st.DeleteWorkspace(ctx, w.ID); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, ok, _ := st.GetSSHWorkspace(ctx, w.ID); ok {
			t.Errorf("%s: the row survived the workspace", name)
		}
		// Rows put in directly after the workspace is gone: the membership and tenant sweeps.
		w2 := homeOpWorkspace(t, st)
		if _, err := st.RecordSSHHostKey(ctx, "orphan-ws", w2.MembershipID, w2.TenantID, "key-A", 1); err != nil {
			t.Fatal(err)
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
		if _, ok, _ := st.GetSSHWorkspace(ctx, "orphan-ws"); ok {
			t.Errorf("%s: the row survived the membership", name)
		}
	}
}
