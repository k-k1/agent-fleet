// Package egresssrv is the Control Plane's half of egress control (ADR 0122): the allowlist and its
// mode, the ingestion of what the egress proxy or gateway saw, the raw events with their attribution,
// retention and archive, and the subcommands that run the forward proxy and the gateway's agent.
//
// Package main mounts the routes, behind its own checks of who is asking, and gives the runtimes the
// address recorder reads (egress_wiring.go).
package egresssrv

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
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
