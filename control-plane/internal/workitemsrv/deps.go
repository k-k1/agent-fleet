// Package workitemsrv is the work item inbox (docs/log/80, ADR 0061): the saved queries, the cached
// rows and the ledger of the sessions started from them, and the relays to the Workspace Agent, which
// holds the trackers' tokens.
//
// Package main mounts the routes, behind its own checks of who is asking, and keeps the key that
// signs a member's own request (workitems_wiring.go).
package workitemsrv

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Resolved is the caller's Workspace, as package main resolved it.
type Resolved struct {
	RT    runtime.Runtime
	WS    store.Workspace
	Ident store.Identity
	MV    store.MembershipView
}

// CP is what the write-backs need of the Control Plane.
type CP interface {
	// MemberRequestCheck refuses what is not the Console's own request (ADR 0113).
	MemberRequestCheck(r *http.Request) *APIError
	// SignMember is the member-origin mark over the exact body the Agent will receive, and the
	// header it rides in. An empty mark with no error means signing is off.
	SignMember(res *Resolved, method, path string, body []byte) (header, mark string, aerr *APIError)
}

// Auditor is the ledger.
type Auditor interface {
	InsertAudit(context.Context, store.AuditLog) error
}

// API is the handler set.
type API struct {
	store  store.WorkItemStore
	audit  Auditor // may be nil (tests)
	client *http.Client
	cp     CP
}

// New takes the client for Agent calls; audit may be nil.
func New(st store.WorkItemStore, audit Auditor, client *http.Client, cp CP) API {
	return API{store: st, audit: audit, client: client, cp: cp}
}

// FetchInFlight reports whether a background refresh of the membership is still running.
func FetchInFlight(membershipID string) bool {
	_, busy := workItemFetchInFlight.Load(membershipID)
	return busy
}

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
