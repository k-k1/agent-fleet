package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestMemoRunLimitAdminSettings(t *testing.T) {
	st, mgr, member, tenant := destroyFixture(t, &destroyingFactory{})
	mem, ok, err := st.GetMembership(t.Context(), member.ID, tenant.ID)
	if err != nil || !ok {
		t.Fatalf("membership: %v", err)
	}
	admin := newAdminAPI(mgr)
	putMember := func(body string) *httptest.ResponseRecorder {
		r := adminRequest(http.MethodPut, "/api/admin/user-limits", body)
		w := httptest.NewRecorder()
		admin.setUserLimit(w, r)
		return w
	}
	expectCapacity := func(want int) {
		t.Helper()
		if err := st.MemoRead(t.Context(), mem.ID, func(rd store.MemoWaitOps) error {
			c, err := rd.MemoRunCapacity("")
			if err == nil && (c.Open != 0 || c.Limit != want) {
				t.Errorf("empty queue capacity = %+v, want 0 / %d", c, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	expectCapacity(4)
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"memo_run_limit":7}`, 7},
		{`{"max_sessions":15}`, 7},
	} {
		w := putLimits(mgr, tenant.Slug, tc.body)
		got := decode[struct {
			Limit int `json:"memo_run_limit"`
		}](t, w)
		if w.Code != http.StatusOK || got.Limit != tc.want {
			t.Fatalf("PUT tenant limits (%s): %d %s", tc.body, w.Code, w.Body.String())
		}
		expectCapacity(tc.want)
	}
	memberBody := fmt.Sprintf(`"tenant_slug":%q,"user_key":%q`, tenant.Slug, member.UserKey)
	expectMember := func(settings string, raw, effective int) {
		t.Helper()
		w := putMember("{" + memberBody + "," + settings + "}")
		if w.Code != http.StatusOK {
			t.Fatalf("PUT member limits: %d %s", w.Code, w.Body.String())
		}
		got := decode[struct {
			Override  *int `json:"memo_run_limit"`
			Effective int  `json:"memo_run_limit_effective"`
		}](t, w)
		if got.Override == nil || *got.Override != raw || got.Effective != effective {
			t.Fatalf("PUT member limits: %s, want override %d effective %d", w.Body.String(), raw, effective)
		}
		expectCapacity(effective)
	}
	expectMember(`"memo_run_limit":10`, 10, 10)
	expectMember(`"max_sessions":13`, 10, 10)
	// MCP and other quota users don't pass a memo override.
	if err := st.PutUserLimit(t.Context(), mem.ID, store.UserQuota{MaxSessions: 14}); err != nil {
		t.Fatal(err)
	}
	expectCapacity(10)
	expectMember(`"memo_run_limit":0`, 0, 7)
	for _, invalid := range []int{-1, 11} {
		limit := fmt.Sprintf(`"memo_run_limit":%d`, invalid)
		for _, w := range []*httptest.ResponseRecorder{putLimits(mgr, tenant.Slug, "{"+limit+"}"), putMember("{" + memberBody + "," + limit + "}")} {
			if w.Code != http.StatusBadRequest || decode[errResp](t, w).Error.Code != "bad_memo_run_limit" {
				t.Fatalf("invalid limit %d: %d %s", invalid, w.Code, w.Body.String())
			}
		}
	}
	expectCapacity(7)

	r := adminRequest(http.MethodGet, "/api/admin/tenants/sales/members", "")
	r.SetPathValue("slug", tenant.Slug)
	w := httptest.NewRecorder()
	admin.listMembers(w, r)
	got := decode[struct {
		Members []struct {
			UserKey   string `json:"user_key"`
			Effective int    `json:"memo_run_limit_effective"`
			Default   int    `json:"memo_run_limit_default"`
		} `json:"members"`
	}](t, w)
	found := false
	for _, row := range got.Members {
		if row.UserKey == member.UserKey {
			found = row.Default == 7 && row.Effective == 7
		}
	}
	if w.Code != http.StatusOK || !found {
		t.Fatalf("GET members: %d %s, want the inherited limit 7", w.Code, w.Body.String())
	}
	audit := strings.Join(auditActions(t, st, tenant), "\n")
	if !strings.Contains(audit, "tenant.limits:memo_run_limit=7") || !strings.Contains(audit, "memo_run_limit=10") || !strings.Contains(audit, "memo_run_limit=0") {
		t.Fatalf("missing limit audit entries:\n%s", audit)
	}
}
