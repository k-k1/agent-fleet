// Package mcpcatalogsrv is the HTTP layer of the MCP catalog (ADR 0150): the member's catalog
// search and the tenant's catalog policy. The Registry and mcporigin clients, the badge and the
// search cache are internal/mcpcatalog; this package reads the tenant's policy, says which
// entries a member may add, and writes the wire.
//
// The catalog is off unless AF_MCP_CATALOG is on (FromEnv). Off, the member routes answer
// mcp_catalog_off and nothing is fetched; a deployment with no egress keeps it off
// (decision 1). The policy routes work either way, so an admin can choose before the catalog
// is switched on.
package mcpcatalogsrv

import (
	"encoding/json"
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

// decodeBody reads one JSON object with no unknown fields and nothing after it.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.More() {
		msg := "invalid body: more than one JSON value"
		if err != nil {
			msg = "invalid body: " + err.Error()
		}
		writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", msg})
		return false
	}
	return true
}
