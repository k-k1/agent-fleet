package mcpsrv

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The per-member daily call limit of a tenant OAuth definition and its revision (ADR 0149
// decision 5, #5631).
func TestAdminUpsertDailyCallLimitAndRevision(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	tn := store.Tenant{ID: "tenant-a", Slug: "a"}
	cp := a.cp.(testCP)
	cp.admin = &tn
	a = NewServerAPI(cp)
	upsert := func(id string, raw string) (*httptest.ResponseRecorder, mcpServerBody) {
		t.Helper()
		method, path := http.MethodPost, "/api/admin/mcp-servers"
		if id != "" {
			method, path = http.MethodPut, path+"/"+id
		}
		r := httptest.NewRequest(method, path, strings.NewReader(raw))
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		a.AdminUpsert(w, r)
		var b mcpServerBody
		_ = json.Unmarshal(w.Body.Bytes(), &b)
		return w, b
	}
	limitOf := func(b mcpServerBody) int64 {
		if b.DailyCallLimit == nil {
			return 0
		}
		return *b.DailyCallLimit
	}
	const oauth = `"tenant_slug":"a","name":"gmail","url":"https://gmailmcp.googleapis.com/mcp/v1","auth":"oauth","targets":{"session":true},"enabled":true`
	w, created := upsert("", `{`+oauth+`,"daily_call_limit":5}`)
	if w.Code != http.StatusOK || limitOf(created) != 5 || created.Revision != 1 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	// A body that leaves the limit out keeps it; every save raises the revision.
	if w, b := upsert(created.ID, `{`+oauth+`,"label":"Mail"}`); w.Code != http.StatusOK || limitOf(b) != 5 || b.Revision != 2 {
		t.Fatalf("an edit without the field: %d %s", w.Code, w.Body)
	}
	if w, b := upsert(created.ID, `{`+oauth+`,"daily_call_limit":0}`); w.Code != http.StatusOK || limitOf(b) != 0 || b.Revision != 3 {
		t.Fatalf("0 clears it: %d %s", w.Code, w.Body)
	}
	for name, raw := range map[string]string{
		"negative":           `{` + oauth + `,"daily_call_limit":-1}`,
		"too large":          `{` + oauth + `,"daily_call_limit":1000000001}`,
		"static (not oauth)": `{"tenant_slug":"a","name":"gmail","url":"https://gmailmcp.googleapis.com/mcp/v1","targets":{"session":true},"enabled":true,"daily_call_limit":3}`,
	} {
		w, _ := upsert(created.ID, raw)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), codeMCPCallLimit) {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w, _ := upsert(created.ID, `{`+oauth+`,"daily_call_limit":1000000000}`); w.Code != http.StatusOK {
		t.Fatalf("the largest limit: %d %s", w.Code, w.Body)
	}
	if w, _ := upsert(created.ID, `{`+oauth+`,"daily_call_limit":7}`); w.Code != http.StatusOK {
		t.Fatalf("set 7: %d %s", w.Code, w.Body)
	}
	// Distributed with the definition, with its revision.
	dist := func() distDef {
		t.Helper()
		rec := httptest.NewRecorder()
		a.Distribute(rec, httptest.NewRequest(http.MethodGet, "/internal/mcp-servers", nil), store.MembershipView{MembershipID: "m1", TenantID: tn.ID})
		var out struct {
			Servers []distDef `json:"servers"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Servers) != 1 {
			t.Fatalf("distribute: %v %s", err, rec.Body)
		}
		return out.Servers[0]
	}
	row, _, _ := a.store.GetMCPServer(ctx, tn.ID, created.ID)
	if d := dist(); d.DailyCallLimit != 7 || d.Revision != row.Revision || d.Revision < 5 {
		t.Fatalf("distributed %+v, stored revision %d", d, row.Revision)
	}
	// Switching to static headers drops the limit, even with the field left out.
	if w, b := upsert(created.ID, `{"tenant_slug":"a","name":"gmail","url":"https://gmailmcp.googleapis.com/mcp/v1","headers":{"X-Key":"v"},"targets":{"session":true},"enabled":true}`); w.Code != http.StatusOK || limitOf(b) != 0 {
		t.Fatalf("to static: %d %s", w.Code, w.Body)
	}
	if row, _, _ := a.store.GetMCPServer(ctx, tn.ID, created.ID); row.DailyCallLimit != 0 {
		t.Fatalf("the stored limit survived the switch: %+v", row)
	}
	// A limit left on a non-OAuth row (edited into the table) is never distributed: the Agent
	// would drop the definition.
	db := a.store.(*store.SQL).DB()
	if _, err := db.ExecContext(ctx, `UPDATE mcp_server SET daily_call_limit=9 WHERE id=?`, created.ID); err != nil {
		t.Fatal(err)
	}
	if d := dist(); d.DailyCallLimit != 0 {
		t.Fatalf("a non-OAuth row's limit was distributed: %+v", d)
	}
}

// A save that keeps the limit leaves the column as it is at the write, so a limit another admin
// saved after this handler read the row is not put back.
func TestUpdateMCPServerKeepsTheDailyCallLimit(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, false)
	row := store.MCPServerRow{ID: "s1", TenantID: "tenant-a", Name: "gmail", Transport: "http", URL: "https://g.example/mcp",
		Auth: "oauth", Targets: "session", Enabled: true, DailyCallLimit: 5, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}
	if err := a.store.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	db := a.store.(*store.SQL).DB()
	if _, err := db.ExecContext(ctx, `UPDATE mcp_server SET daily_call_limit=8 WHERE id='s1'`); err != nil {
		t.Fatal(err)
	}
	row.Label, row.KeepDailyCallLimit = "Mail", true
	if err := a.store.UpdateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1")
	if got.DailyCallLimit != 8 || got.Label != "Mail" || got.Revision != 2 {
		t.Fatalf("%+v", got)
	}
	row.KeepDailyCallLimit, row.DailyCallLimit = false, 3
	if err := a.store.UpdateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := a.store.GetMCPServer(ctx, "tenant-a", "s1"); got.DailyCallLimit != 3 || got.Revision != 3 {
		t.Fatalf("%+v", got)
	}
}

// racingStore runs before ahead of each update: another admin's save landing between the
// handler's read of the row and its write.
type racingStore struct {
	mcpServerStore
	before func()
}

func (s racingStore) UpdateMCPServerSaved(ctx context.Context, row store.MCPServerRow) (store.MCPServerSaved, error) {
	s.before()
	return s.mcpServerStore.UpdateMCPServerSaved(ctx, row)
}

// A client that leaves the limit out saves a row it read as static headers as OAuth, while another
// admin made it OAuth with a limit: the limit stays, and the answer gives what was stored.
func TestAdminUpsertKeepsALimitSetMeanwhile(t *testing.T) {
	a, ctx := newMCPServerAPITest(t, true)
	tn := store.Tenant{ID: "tenant-a", Slug: "a"}
	cp := a.cp.(testCP)
	cp.admin = &tn
	db := a.store.(*store.SQL).DB()
	row := store.MCPServerRow{ID: "s1", TenantID: tn.ID, Name: "gmail", Transport: "http", URL: "https://g.example/mcp",
		Targets: "session", Enabled: true, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}
	if err := a.store.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	a = ServerAPI{cp, racingStore{a.store, func() {
		if _, err := db.ExecContext(ctx, `UPDATE mcp_server SET auth='oauth', daily_call_limit=7, revision=revision+1 WHERE id='s1'`); err != nil {
			t.Fatal(err)
		}
	}}}
	r := httptest.NewRequest(http.MethodPut, "/api/admin/mcp-servers/s1", strings.NewReader(
		`{"tenant_slug":"a","name":"gmail","url":"https://g.example/mcp","auth":"oauth","targets":{"session":true},"enabled":true}`))
	r.SetPathValue("id", "s1")
	w := httptest.NewRecorder()
	a.AdminUpsert(w, r)
	var b mcpServerBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	if b.DailyCallLimit == nil || *b.DailyCallLimit != 7 || b.Revision != 3 {
		t.Fatalf("answer %s, want the limit set meanwhile and revision 3", w.Body)
	}
	if got, _, _ := a.store.GetMCPServer(ctx, tn.ID, "s1"); got.DailyCallLimit != 7 {
		t.Fatalf("stored %+v", got)
	}
}
