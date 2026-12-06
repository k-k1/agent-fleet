package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func callAudit(adm adminAPI, query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/api/admin/audit?"+query, nil)
	r.Header.Set("X-Forwarded-Email", "boss@acme.co.jp")
	w := httptest.NewRecorder()
	adm.audit(w, r)
	return w
}

// GET /api/admin/audit?q= searches the whole ledger, and says when the answer was cut at
// the limit: an empty or short list must never read as "never happened" when older rows exist.
func TestAdminAuditSearchReachesOlderRowsAndReportsTruncation(t *testing.T) {
	ctx := context.Background()
	st, adm := poolSlotFixture(t, &slotPoolFactory{})
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 8; i++ {
		action := "fs.write"
		if i == 0 {
			action = "pool.slot_wedged_detected"
		}
		if err := st.InsertAudit(ctx, store.AuditLog{
			ID: fmt.Sprintf("r%d", i), ActorKind: "system", Action: action, Target: "t",
			At: base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
	}
	type reply struct {
		Audit     []map[string]any `json:"audit"`
		Truncated bool             `json:"truncated"`
		Limit     int              `json:"limit"`
	}
	get := func(query string) reply {
		t.Helper()
		w := callAudit(adm, query)
		if w.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", query, w.Code, w.Body.String())
		}
		var out reply
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Without q: only the newest 3 of 8 rows, and the reply says so.
	if r := get("limit=3"); len(r.Audit) != 3 || !r.Truncated || r.Limit != 3 {
		t.Fatalf("plain list = %d rows truncated=%v limit=%d, want 3/true/3", len(r.Audit), r.Truncated, r.Limit)
	}
	// With q: the oldest row is found although 7 newer rows exist, and nothing was cut.
	if r := get("limit=3&q=wedged"); len(r.Audit) != 1 || r.Truncated || r.Audit[0]["id"] != "r0" {
		t.Fatalf("search = %+v truncated=%v, want the oldest row, not truncated", r.Audit, r.Truncated)
	}
	// A search with more matches than the limit is cut off too, newest first.
	if r := get("limit=3&q=fs.write"); len(r.Audit) != 3 || !r.Truncated || r.Limit != 3 || r.Audit[0]["id"] != "r7" {
		t.Fatalf("cut-off search = %+v truncated=%v limit=%d, want the newest 3, truncated", r.Audit, r.Truncated, r.Limit)
	}
	// NUL ends a LIKE pattern early in SQLite and is not text in Postgres: refused up front.
	if w := callAudit(adm, "q=%00never"); w.Code != http.StatusBadRequest {
		t.Fatalf("q with NUL = %d %s, want 400", w.Code, w.Body.String())
	}
	// An exact fit is not truncation.
	if r := get("limit=8"); len(r.Audit) != 8 || r.Truncated {
		t.Fatalf("exact fit = %d rows truncated=%v", len(r.Audit), r.Truncated)
	}
	// A term that matches nothing: empty and not truncated, i.e. it really never happened.
	if r := get("limit=3&q=nope"); len(r.Audit) != 0 || r.Truncated {
		t.Fatalf("no match = %+v truncated=%v", r.Audit, r.Truncated)
	}
}
