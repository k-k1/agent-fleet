// Package engineadmin is the admin panel of the self-hosted engines: the switches, the model
// catalogue, the ledger of the model bucket, taking a model in, and the accounts models are
// fetched with.
//
// Package main mounts the routes and decides who may call each (engine_admin_routes.go), except
// that WithIngestAdmin here answers for the routes a granted tenant_admin may use. What the panel
// needs of the Control Plane besides its store is Host.
package engineadmin

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// APIError is the CP's API error shape (package main's apiError). Declared here, not aliased:
// package main's fields are unexported.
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
	// A 5xx body may carry only a fixed message; the log keeps the status and code so the
	// operator sees what was answered (internalErr logs the cause under the same ref).
	if e.Status >= 500 {
		log.Printf("api error %d %s: %q", e.Status, e.Code, e.Message)
	}
	writeJSON(w, e.Status, map[string]any{
		"error": map[string]string{"code": e.Code, "message": e.Message},
	})
}

// beginIrreversible records the request for an action that cannot be undone before it runs
// (store.BeginIrreversible), and answers 503 audit_unavailable when that record cannot be
// written. The caller acts only on ok, and closes the intent exactly once.
func beginIrreversible(w http.ResponseWriter, r *http.Request, st store.AuditStore, e store.AuditLog) (*store.AuditIntent, bool) {
	in, err := store.BeginIrreversible(r.Context(), st, e)
	if err != nil {
		writeAPIErr(w, &APIError{http.StatusServiceUnavailable, "audit_unavailable", "nothing was done: " + err.Error()})
		return nil, false
	}
	return in, true
}
