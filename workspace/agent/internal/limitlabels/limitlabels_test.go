package limitlabels

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitobs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitwire"
)

// The label is written where a reading is attributed to an account, masked, and served by epoch.
// An account with no e-mail has no entry, and an unmasked e-mail is never in the body.
func TestHandleServesMaskedLabelsByEpoch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	ka, _ := limitwire.KindOf("claude", limitobs.Reading{Identity: "uuid-a", Label: "k1.kami@example.com"}, now)
	kb, _ := limitwire.KindOf("claude", limitobs.Reading{Identity: "uuid-b", Label: "bo@example.org"}, now.Add(time.Minute))
	kc, _ := limitwire.KindOf("codex", limitobs.Reading{Identity: "acct-without-an-email"}, now)
	if ka.Epoch == kb.Epoch {
		t.Fatal("two accounts, one epoch")
	}

	rec := httptest.NewRecorder()
	Handle(rec, httptest.NewRequest(http.MethodGet, "/usage/account-labels", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "kami") || strings.Contains(rec.Body.String(), "bo@") {
		t.Fatalf("an unmasked e-mail is in the body: %s", rec.Body)
	}
	var got Response
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Labels["claude"][ka.Epoch] != "k1***@example.com" || got.Labels["claude"][kb.Epoch] != "b***@example.org" {
		t.Fatalf("labels = %+v", got.Labels)
	}
	if _, ok := got.Labels["codex"][kc.Epoch]; ok {
		t.Fatalf("an account with no e-mail got a label: %+v", got.Labels)
	}
	// The earlier account keeps its label after the member signs in to another one.
	if got.Labels["claude"][ka.Epoch] == "" {
		t.Fatal("the earlier login's label was dropped")
	}
}

// With nothing recognised the body still has the member, as an empty object (never null).
func TestHandleEmptyIsAnObject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	rec := httptest.NewRecorder()
	Handle(rec, httptest.NewRequest(http.MethodGet, "/usage/account-labels", nil))
	if strings.TrimSpace(rec.Body.String()) != `{"labels":{}}` {
		t.Fatalf("body = %s", rec.Body)
	}
}
