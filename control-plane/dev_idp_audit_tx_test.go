package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// devIdPAuditCollider gives the audit row of the per-workspace dev-IdP changes an id that is
// already taken, so the real store's insert fails inside its real transaction.
type devIdPAuditCollider struct {
	store.Store
	id string
	// beforeDelete runs ahead of the delete, to stage a concurrent removal.
	beforeDelete func(ctx context.Context, workspaceID, id string)
}

func (c *devIdPAuditCollider) audit(a store.AuditLog) store.AuditLog {
	if c.id != "" {
		a.ID = c.id
	}
	return a
}

func (c *devIdPAuditCollider) CreateDevIdPPersonaAudited(ctx context.Context, p store.DevIdPPersona, max int, a store.AuditLog) error {
	return c.Store.CreateDevIdPPersonaAudited(ctx, p, max, c.audit(a))
}

func (c *devIdPAuditCollider) DeleteDevIdPPersonaAudited(ctx context.Context, workspaceID, id string, a store.AuditLog) (bool, error) {
	if c.beforeDelete != nil {
		c.beforeDelete(ctx, workspaceID, id)
	}
	return c.Store.DeleteDevIdPPersonaAudited(ctx, workspaceID, id, c.audit(a))
}

func (c *devIdPAuditCollider) ReplaceDevIdPClientAudited(ctx context.Context, cl store.DevIdPClient, a store.AuditLog) error {
	return c.Store.ReplaceDevIdPClientAudited(ctx, cl, c.audit(a))
}

// collideAudits makes every later dev-IdP audit row reuse the id of a row that already exists.
func collideAudits(t *testing.T, d *devIdPTestEnv) *devIdPAuditCollider {
	t.Helper()
	taken := store.AuditLog{ID: store.NewID(), ActorKind: "system", Action: "test.taken", At: store.NowTS()}
	if err := d.mgr.store.InsertAudit(context.Background(), taken); err != nil {
		t.Fatal(err)
	}
	c := &devIdPAuditCollider{Store: d.mgr.store, id: taken.ID}
	d.mgr.store = c
	return c
}

func devIdPAuditCount(t *testing.T, d *devIdPTestEnv, action, detailPrefix string) int {
	t.Helper()
	rows, err := d.mgr.store.ListAuditByTenant(context.Background(), "", 500)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.Action == action && strings.HasPrefix(r.Detail, detailPrefix) {
			n++
		}
	}
	return n
}

// A persona add or removal whose audit row cannot be written is refused with 503 and changes
// nothing: the row and the change share one transaction.
func TestDevIdPPersonaChangeIsRefusedWithItsAuditRow(t *testing.T) {
	t.Parallel()
	d := newDevIdPTestEnv(t)
	d.addPersona(t, "admin", "")
	id := d.personaID(t, "admin")
	collideAudits(t, d)

	wantAuditUnavailable(t, "add", d.personaReq(t, http.MethodPost, personaAPI, `{"handle":"viewer"}`))
	wantAuditUnavailable(t, "remove", d.personaReq(t, http.MethodDelete, personaAPI+"/"+id, ""))

	list, err := d.mgr.store.ListDevIdPPersonas(context.Background(), d.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Handle != "admin" {
		t.Errorf("personas = %+v, want admin alone (nothing was to change)", list)
	}
	if adds, removes := devIdPAuditCount(t, d, "workspace.dev_idp_persona", "add "), devIdPAuditCount(t, d, "workspace.dev_idp_persona", "remove "); adds != 1 || removes != 0 {
		t.Errorf("audit rows add=%d remove=%d, want 1/0", adds, removes)
	}
}

// A persona removed by another request between the handler's read and its delete is a 404,
// and only the removal that happened is recorded.
func TestDevIdPPersonaRemovedConcurrentlyIsRecordedOnce(t *testing.T) {
	t.Parallel()
	d := newDevIdPTestEnv(t)
	d.addPersona(t, "admin", "")
	id := d.personaID(t, "admin")
	real := d.mgr.store
	d.mgr.store = &devIdPAuditCollider{Store: real, beforeDelete: func(ctx context.Context, wsID, id string) {
		a := store.AuditLog{ID: store.NewID(), ActorKind: "user", Action: "workspace.dev_idp_persona", Detail: "remove other", At: store.NowTS()}
		if ok, err := real.DeleteDevIdPPersonaAudited(ctx, wsID, id, a); !ok || err != nil {
			t.Errorf("the concurrent removal = %v %v", ok, err)
		}
	}}
	if rec := d.personaReq(t, http.MethodDelete, personaAPI+"/"+id, ""); rec.Code != http.StatusNotFound {
		t.Errorf("delete that lost the race = %d %s, want 404", rec.Code, rec.Body)
	}
	if n := devIdPAuditCount(t, d, "workspace.dev_idp_persona", "remove "); n != 1 {
		t.Errorf("remove rows = %d, want 1 (the one removal that happened)", n)
	}
}

// A rotation whose audit row cannot be written is refused with 503 and the old pair stays.
func TestDevIdPRotateIsRefusedWithItsAuditRow(t *testing.T) {
	d := newDevIdPTestEnv(t)
	oldID, oldSecret, _ := envCreds(d)
	if oldID == "" {
		t.Fatal("no registration to rotate")
	}
	collideAudits(t, d)
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "https://af.example.com/api/env/ws-settings/dev-idp/rotate", nil))
	wantAuditUnavailable(t, "rotate", rec)
	if id, secret, _ := envCreds(d); id != oldID || secret != oldSecret {
		t.Error("the registration moved although its audit row was refused")
	}
	if n := devIdPAuditCount(t, d, "workspace.dev_idp_rotate", ""); n != 0 {
		t.Errorf("rotate rows = %d, want 0", n)
	}
}

// devIdPWriteFailer fails the three audited dev-IdP writes with a fault that is not the audit's.
type devIdPWriteFailer struct{ store.Store }

var errDevIdPWriteDown = errors.New("dev-idp tables down")

func (devIdPWriteFailer) CreateDevIdPPersonaAudited(context.Context, store.DevIdPPersona, int, store.AuditLog) error {
	return errDevIdPWriteDown
}

func (devIdPWriteFailer) DeleteDevIdPPersonaAudited(context.Context, string, string, store.AuditLog) (bool, error) {
	return false, errDevIdPWriteDown
}

func (devIdPWriteFailer) ReplaceDevIdPClientAudited(context.Context, store.DevIdPClient, store.AuditLog) error {
	return errDevIdPWriteDown
}

// A fault of the change itself is a 500, not "audit unavailable".
func TestDevIdPChangesAnswer500WhenTheWriteFails(t *testing.T) {
	t.Parallel()
	d := newDevIdPTestEnv(t)
	d.addPersona(t, "admin", "")
	id := d.personaID(t, "admin")
	d.mgr.store = devIdPWriteFailer{Store: d.mgr.store}
	rotate := httptest.NewRecorder()
	d.mux.ServeHTTP(rotate, httptest.NewRequest(http.MethodPost, "https://af.example.com/api/env/ws-settings/dev-idp/rotate", nil))
	for what, rec := range map[string]*httptest.ResponseRecorder{
		"add":    d.personaReq(t, http.MethodPost, personaAPI, `{"handle":"viewer"}`),
		"remove": d.personaReq(t, http.MethodDelete, personaAPI+"/"+id, ""),
		"rotate": rotate,
	} {
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), errCodeAuditUnavailable) {
			t.Errorf("%s with the write down = %d %s, want 500 and not %s", what, rec.Code, rec.Body, errCodeAuditUnavailable)
		}
	}
}
