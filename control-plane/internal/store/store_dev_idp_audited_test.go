package store

import (
	"context"
	"errors"
	"testing"
)

const devIdPTestAction = "test.dev_idp"

// devIdPTestAudit is a fresh audit row for the *Audited dev-IdP calls.
func devIdPTestAudit() AuditLog {
	return AuditLog{ID: NewID(), ActorKind: "user", ActorID: "u", Action: devIdPTestAction, At: NowTS()}
}

// devIdPTestAuditWithID is the same row with a fixed id, so a second use collides.
func devIdPTestAuditWithID(id string) AuditLog {
	a := devIdPTestAudit()
	a.ID = id
	return a
}

func devIdPAuditRows(t *testing.T, st *SQL) int {
	t.Helper()
	rows, err := st.ListAuditByTenant(context.Background(), "", 500)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.Action == devIdPTestAction {
			n++
		}
	}
	return n
}

// Both dialects: a persona and its audit row land together or not at all, and a refused create
// leaves no row.
func TestCreateDevIdPPersonaAuditedIsAtomic(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		ws := homeOpWorkspace(t, st)
		p := DevIdPPersona{ID: "p1", WorkspaceID: ws.ID, Handle: "admin", CreatedAt: 1}
		if err := st.CreateDevIdPPersonaAudited(ctx, p, 2, devIdPTestAuditWithID("dup")); err != nil {
			t.Fatalf("%s: create: %v", name, err)
		}
		q := DevIdPPersona{ID: "p2", WorkspaceID: ws.ID, Handle: "viewer", CreatedAt: 1}
		if err := st.CreateDevIdPPersonaAudited(ctx, q, 2, devIdPTestAuditWithID("dup")); !errors.Is(err, ErrAuditWrite) {
			t.Fatalf("%s: a refused audit row = %v, want ErrAuditWrite", name, err)
		}
		if _, ok, _ := st.GetDevIdPPersona(ctx, ws.ID, "p2"); ok {
			t.Errorf("%s: the persona was stored although its audit row was refused", name)
		}
		dup := p
		dup.ID = "p3"
		if err := st.CreateDevIdPPersonaAudited(ctx, dup, 2, devIdPTestAudit()); !errors.Is(err, ErrDevIdPPersonaExists) {
			t.Fatalf("%s: duplicate handle = %v", name, err)
		}
		if err := st.CreateDevIdPPersonaAudited(ctx, q, 1, devIdPTestAudit()); !errors.Is(err, ErrDevIdPPersonaLimit) {
			t.Fatalf("%s: over the limit = %v", name, err)
		}
		if n := devIdPAuditRows(t, st); n != 1 {
			t.Errorf("%s: audit rows = %d, want 1 (refused creates record nothing)", name, n)
		}
	}
}

// Both dialects: a removal and its audit row land together, and removing nothing records nothing.
func TestDeleteDevIdPPersonaAuditedIsAtomic(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		ws := homeOpWorkspace(t, st)
		p := DevIdPPersona{ID: "p1", WorkspaceID: ws.ID, Handle: "admin", CreatedAt: 1}
		if err := st.CreateDevIdPPersonaAudited(ctx, p, 5, devIdPTestAuditWithID("dup")); err != nil {
			t.Fatalf("%s: create: %v", name, err)
		}
		ok, err := st.DeleteDevIdPPersonaAudited(ctx, ws.ID, "p1", devIdPTestAuditWithID("dup"))
		if ok || !errors.Is(err, ErrAuditWrite) {
			t.Fatalf("%s: a refused audit row = %v %v, want false and ErrAuditWrite", name, ok, err)
		}
		if _, found, _ := st.GetDevIdPPersona(ctx, ws.ID, "p1"); !found {
			t.Errorf("%s: the persona was removed although its audit row was refused", name)
		}
		if ok, err := st.DeleteDevIdPPersonaAudited(ctx, ws.ID, "p1", devIdPTestAudit()); !ok || err != nil {
			t.Fatalf("%s: delete = %v %v", name, ok, err)
		}
		if ok, err := st.DeleteDevIdPPersonaAudited(ctx, ws.ID, "p1", devIdPTestAudit()); ok || err != nil {
			t.Fatalf("%s: delete twice = %v %v, want false and no error", name, ok, err)
		}
		if n := devIdPAuditRows(t, st); n != 2 {
			t.Errorf("%s: audit rows = %d, want 2 (one create, one removal)", name, n)
		}
	}
}

// Both dialects: a rotation whose audit row is refused keeps the old registration.
func TestReplaceDevIdPClientAuditedIsAtomic(t *testing.T) {
	ctx := context.Background()
	for name, st := range homeOpStores(t) {
		ws := homeOpWorkspace(t, st)
		c := DevIdPClient{WorkspaceID: ws.ID, MembershipID: ws.MembershipID, ClientID: "afdev-a", SecretEnc: "s1", CreatedAt: 1}
		if err := st.ReplaceDevIdPClientAudited(ctx, c, devIdPTestAuditWithID("dup")); err != nil {
			t.Fatalf("%s: replace: %v", name, err)
		}
		c.ClientID, c.SecretEnc = "afdev-b", "s2"
		if err := st.ReplaceDevIdPClientAudited(ctx, c, devIdPTestAuditWithID("dup")); !errors.Is(err, ErrAuditWrite) {
			t.Fatalf("%s: a refused audit row = %v, want ErrAuditWrite", name, err)
		}
		got, ok, _ := st.GetDevIdPClient(ctx, ws.ID)
		if !ok || got.ClientID != "afdev-a" || got.SecretEnc != "s1" {
			t.Errorf("%s: the registration moved to %+v although its audit row was refused", name, got)
		}
		// A fault in the registration itself (another workspace already holds the client id)
		// rolls the audit row back and is not reported as an audit fault.
		other := homeOpWorkspace(t, st)
		taken := DevIdPClient{WorkspaceID: other.ID, MembershipID: other.MembershipID, ClientID: "afdev-a", SecretEnc: "s3", CreatedAt: 1}
		if err := st.ReplaceDevIdPClientAudited(ctx, taken, devIdPTestAudit()); err == nil || errors.Is(err, ErrAuditWrite) {
			t.Fatalf("%s: a refused registration = %v, want a non-audit failure", name, err)
		}
		if _, ok, _ := st.GetDevIdPClient(ctx, other.ID); ok {
			t.Errorf("%s: the refused registration was stored", name)
		}
		if n := devIdPAuditRows(t, st); n != 1 {
			t.Errorf("%s: audit rows = %d, want 1 (refused writes record nothing)", name, n)
		}
	}
}
