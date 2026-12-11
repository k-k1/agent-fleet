// Package mcpcatalogsrv is the HTTP layer of the MCP catalog (ADR 0150): the member's catalog
// search and the tenant's catalog policy. The Registry and mcporigin clients, the badge and the
// search cache are internal/mcpcatalog; this package reads the tenant's policy, says which
// entries a member may add, and writes the wire.
//
// The catalog is on unless AF_MCP_CATALOG turns it off (FromEnv). Off, the member routes answer
// mcp_catalog_off and nothing is fetched; a deployment with no egress turns it off
// (decision 1). The policy routes work either way, so an admin can choose before the catalog
// is switched on.
package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// CP is what this package needs from the control plane. The implementation is the adapter in
// control-plane/mcp_wiring.go.
type CP interface {
	Store() store.Store
	// MemberFor resolves the caller's identity and membership in the selected tenant,
	// answering the refusal itself when there is none.
	MemberFor(w http.ResponseWriter, r *http.Request) (store.Identity, store.MembershipView, bool)
	// TenantAdminFor resolves the caller and the tenant by slug and requires an administrator
	// of it, answering the refusal itself.
	TenantAdminFor(w http.ResponseWriter, r *http.Request, slug string) (store.Identity, store.Tenant, bool)
	// AddToWorkspace runs one catalog add in the workspace of membership mv of ident, the
	// resolution the add began with: that membership's workspace and no other, and only while
	// the membership is still the caller's and the workspace runs (the connection test runs
	// there). judge runs after those checks and returns the body to sign, or answers its own
	// refusal and reports false. The body goes to the Agent's POST /mcp-servers/catalog signed
	// with the member-origin mark (ADR 0113), and answered gets the Agent's answer with a context
	// that a client going away does not cancel but the membership's removal does. AddToWorkspace
	// answers every other refusal itself (judge or answered then never run) and reports false.
	AddToWorkspace(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView,
		judge func(ctx context.Context) ([]byte, bool), answered func(ctx context.Context, a AgentAnswer)) bool
	// CatalogRefs reads the catalog references of the definitions in the workspace of
	// membership mv of ident, from its own Agent's list (GET /mcp-servers): the member's
	// definitions made from the catalog, each with the reference its add stored. They are the
	// only references the status answers for, so a member names no version they hold no
	// definition of. Only that membership's workspace, while it runs. CatalogRefs answers its
	// own refusal and reports false.
	CatalogRefs(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView) ([]CatalogRef, bool)
	// ProposeEgress requests host on the egress allowlist as POST /api/egress/propose does: a
	// proposed row at most, never an active one, within the same cap on open requests.
	ProposeEgress(ctx context.Context, ident store.Identity, mv store.MembershipView, host, reason string) (EgressProposal, error)
	// AdminMembership is ident's own membership in tenant tenantID with a workspace of its own,
	// found false when there is none (a platform operator administering a tenant they are not a
	// member of, or a member who never opened a workspace there). It creates nothing.
	AdminMembership(ctx context.Context, ident store.Identity, tenantID string) (store.MembershipView, bool, error)
	// IsTenantAdmin says whether ident administers tenant tenantID now, as TenantAdminFor decides
	// it, without answering the request: a distribution asks again after its connection test.
	IsTenantAdmin(ctx context.Context, ident store.Identity, tenantID string) bool
	// DistributeConfirmKey is the key a distribution's confirmation tokens are signed with: the
	// same on every replica of this Control Plane, and never sent anywhere.
	DistributeConfirmKey() []byte
	// ProbeInWorkspace is AddToWorkspace for the Agent's POST /mcp-servers/catalog/probe: the
	// catalog's connection test in the workspace of membership mv of ident, storing nothing there.
	ProbeInWorkspace(w http.ResponseWriter, r *http.Request, ident store.Identity, mv store.MembershipView,
		judge func(ctx context.Context) ([]byte, bool), answered func(ctx context.Context, a AgentAnswer)) bool
	// CreateCatalogDefinition stores d as a new definition of tenant t, held to the rules of the
	// administrator's MCP server form, and answers the stored row.
	CreateCatalogDefinition(ctx context.Context, t store.Tenant, createdBy string, d TenantCatalogDef) (store.MCPServerRow, *APIError)
	// AdoptCatalogDefinition moves definition id of tenant t, as it was at revision, to ref in
	// place, and answers the stored row.
	AdoptCatalogDefinition(ctx context.Context, t store.Tenant, id string, revision int64, ref store.MCPServerCatalog) (store.MCPServerRow, *APIError)
}

// CatalogRef is one definition's catalog reference, as the member's Agent stored it.
type CatalogRef struct {
	ID          string
	Registry    string
	Name        string
	Version     string
	RemoteIndex int
	URL         string
	Issuer      string
	NoOAuth     bool
}

// AgentAnswer is the Agent's answer to a catalog add.
type AgentAnswer struct {
	Status int
	Body   []byte
	// Complete is false when the body could not be read whole (cut at the bound, or the read
	// failed). After a 2xx the definition is stored all the same.
	Complete bool
}

// APIError carries an HTTP status and machine code, mirroring the CP's apiError as
// internal/tenantsrv's does; the response shape is the contract.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func internalErr(err error) *APIError {
	return &APIError{Status: http.StatusInternalServerError, Code: "internal", Message: errref.Message(errref.Log(err))}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIErr(w http.ResponseWriter, e *APIError) {
	// A 5xx body may carry only a fixed message; the log keeps the status and code.
	if e.Status >= 500 {
		log.Printf("api error %d %s: %q", e.Status, e.Code, e.Message)
	}
	writeJSON(w, e.Status, errorBody{Error: errorDetail{Code: e.Code, Message: e.Message}})
}

// errorBody is the CP's error envelope, {"error":{"code":…,"message":…}}.
type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// maxBodyBytes caps a request body: {"policy": …}, or an add with its header values.
const maxBodyBytes = 1 << 16

// decodeBody reads one JSON object with no unknown fields and nothing after it. The second
// Decode must reach io.EOF: dec.More() alone reports false before a stray "]" or "}", which
// would let a body with trailing garbage through. MaxBytesReader makes an oversized body an
// error instead of a silent cut that could end on a valid object.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		var extra json.RawMessage
		if e := dec.Decode(&extra); !errors.Is(e, io.EOF) {
			err = errors.New("more than one JSON value")
		}
	}
	if err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "invalid body: " + err.Error()})
		return false
	}
	return true
}
