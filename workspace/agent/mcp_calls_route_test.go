package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The member's MCP call view is no-store, its refusals included: the CP passes the Agent's
// headers on, and one /api URL answers each member and tenant with their own counts.
func TestMCPCallViewRoutesAreNoStore(t *testing.T) {
	mux := buildMux()
	for _, path := range []string{"/usage/mcp-calls", "/usage/mcp-calls/2027-01-10", "/usage/mcp-calls/bad"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s answered %d: Cache-Control = %q, want no-store", path, w.Code, got)
		}
	}
}
