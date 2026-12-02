package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// The account-label route is refused without a member-origin mark, and the refusal is no-store as
// well: the header is set outside the signature check, not only on an answer.
func TestAccountLabelsRouteRefusalIsNoStore(t *testing.T) {
	w := httptest.NewRecorder()
	buildMux().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/usage/account-labels", nil))
	if w.Code == http.StatusOK {
		t.Fatalf("an unmarked call was answered %d", w.Code)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("refusal %d: Cache-Control = %q, want no-store", w.Code, got)
	}
}
