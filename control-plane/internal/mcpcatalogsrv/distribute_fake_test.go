package mcpcatalogsrv

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func (f *fakeCP) IsTenantAdmin(context.Context, store.Identity, string) bool {
	f.probeMu.Lock()
	defer f.probeMu.Unlock()
	return !f.demoted
}

func (f *fakeCP) DistributeConfirmKey() []byte { return []byte("test confirmation key") }

func (f *fakeCP) AdminMembership(_ context.Context, ident store.Identity, tenantID string) (store.MembershipView, bool, error) {
	if f.noAdminMembership || tenantID != f.tenant.ID {
		return store.MembershipView{}, false, nil
	}
	return store.MembershipView{MembershipID: "m-" + ident.ID, TenantID: tenantID}, true, nil
}

func (f *fakeCP) ProbeInWorkspace(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView,
	judge func(context.Context) ([]byte, bool), answered func(context.Context, AgentAnswer)) bool {
	f.probeMu.Lock()
	f.probedFor = append(f.probedFor, mv.MembershipID)
	f.probeMu.Unlock()
	if f.probe == nil {
		writeAPIErr(w, &APIError{http.StatusConflict, "workspace_not_running", "stopped"})
		return false
	}
	body, ok := judge(r.Context())
	if !ok {
		return false
	}
	f.probeMu.Lock()
	f.probeBodies = append(f.probeBodies, body)
	f.probeMu.Unlock()
	if f.duringProbe != nil {
		f.duringProbe()
	}
	status, resp := f.probe(body)
	answered(r.Context(), AgentAnswer{Status: status, Body: []byte(resp), Complete: !f.cut})
	return true
}

// CreateCatalogDefinition stores d as the CP's adapter does, without the admin form's rules
// (internal/mcpsrv tests those).
func (f *fakeCP) CreateCatalogDefinition(ctx context.Context, t store.Tenant, createdBy string, d TenantCatalogDef) (store.MCPServerRow, *APIError) {
	var targets []string
	if d.Assistant {
		targets = append(targets, "assistant")
	}
	if d.Session {
		targets = append(targets, "session")
	}
	kinds := append([]string(nil), d.Kinds...)
	sort.Strings(kinds)
	auth := "oauth"
	if d.Ref.NoOAuth {
		auth = ""
	}
	now := store.NowTS()
	row := store.MCPServerRow{ID: store.NewID(), TenantID: t.ID, Name: d.Name, Label: d.Label, Transport: "http", URL: d.Ref.URL,
		Targets: strings.Join(targets, ","), Kinds: strings.Join(kinds, ","), Enabled: true, Auth: auth, Catalog: d.Ref,
		Revision: 1, CreatedBy: createdBy, CreatedAt: now, UpdatedAt: now}
	if err := f.st.CreateMCPServer(ctx, row); err != nil {
		if errors.Is(err, store.ErrMCPServerNameTaken) {
			return store.MCPServerRow{}, &APIError{http.StatusConflict, "mcp_name_taken", "taken"}
		}
		return store.MCPServerRow{}, internalErr(err)
	}
	return row, nil
}

func (f *fakeCP) AdoptCatalogDefinition(ctx context.Context, t store.Tenant, id string, revision int64, ref store.MCPServerCatalog) (store.MCPServerRow, *APIError) {
	auth := "oauth"
	if ref.NoOAuth {
		auth = ""
	}
	next, err := f.st.AdoptMCPServerCatalog(ctx, store.MCPServerAdopt{TenantID: t.ID, ID: id, Revision: revision,
		URL: ref.URL, Auth: auth, Catalog: ref, UpdatedAt: store.NowTS()})
	switch {
	case errors.Is(err, store.ErrMCPServerChanged):
		return store.MCPServerRow{}, &APIError{http.StatusConflict, "mcp_changed_meanwhile", "changed"}
	case err != nil:
		return store.MCPServerRow{}, internalErr(err)
	}
	row, _, err := f.st.GetMCPServer(ctx, t.ID, id)
	if err != nil {
		return store.MCPServerRow{}, internalErr(err)
	}
	row.Revision = next
	return row, nil
}
