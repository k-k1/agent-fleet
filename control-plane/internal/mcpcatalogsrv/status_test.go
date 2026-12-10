package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	notionName = "notion.com/mcp"
	notionURL  = "https://mcp.notion.com/mcp"
)

// statusRig is a member's Console and the checker on one store, both on clock.
type statusRig struct {
	t     *testing.T
	cp    *fakeCP
	cat   *fakeCatalog
	chk   *Checker
	clock time.Time
}

func newStatusRig(t *testing.T, cat *fakeCatalog) *statusRig {
	rg := &statusRig{t: t, cp: newFakeCP(t), cat: cat, clock: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)}
	rg.chk = newChecker(rg.cp.st, cat, func() time.Time { return rg.clock })
	return rg
}

func (rg *statusRig) api() api {
	return api{cp: rg.cp, cat: rg.cat, chk: rg.chk, now: func() time.Time { return rg.clock }}
}

// ask posts refs to the status route and returns the answer, failing on anything but 200.
func (rg *statusRig) ask(refs ...statusRef) []refStatusWire {
	rg.t.Helper()
	w := rg.post(refs)
	if w.Code != http.StatusOK {
		rg.t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	return decode[statusWire](rg.t, w).Refs
}

func (rg *statusRig) post(refs []statusRef) *httptest.ResponseRecorder {
	b, _ := json.Marshal(statusRequest{Refs: refs})
	return rg.postRaw(string(b))
}

func (rg *statusRig) postRaw(body string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/mcp-catalog/status", rg.api().status)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/mcp-catalog/status", strings.NewReader(body)))
	return w
}

func (rg *statusRig) check() {
	rg.t.Helper()
	rg.chk.checkDue(context.Background())
}

func (rg *statusRig) row(name, version string) (store.MCPCatalogStatus, bool) {
	rg.t.Helper()
	key := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: name, Version: version}
	rows, err := rg.cp.st.ReadMCPCatalogStatus(context.Background(), []store.MCPCatalogStatusKey{key})
	if err != nil {
		rg.t.Fatal(err)
	}
	r, ok := rows[key]
	return r, ok
}

func woken(c *Checker) bool {
	select {
	case <-c.wake:
		return true
	default:
		return false
	}
}

func notionRef() statusRef {
	return statusRef{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0", RemoteIndex: 0,
		URL: notionURL, Issuer: "https://mcp.notion.com/t/0123"}
}

// version is a server view of version v of the Notion entry at url, judged by verdict (none when
// nil) as mcporigin's entry for that version.
func version(v string, status mcpcatalog.RegistryStatus, verdict *mcpcatalog.Verdict, url string) mcpcatalog.ServerView {
	sv := server(notionName, status, verdict, url)
	sv.Server.Version = v
	if sv.Origin != nil {
		sv.Origin.Entry.Version = v
	}
	return sv
}

// A Console's first question makes the row and wakes the checker; the answer waits for the
// check, which the route never makes itself. After the check the answer carries the version's
// status, its badge now, and the newer version with its own verdict and how its remote moved.
func TestStatusChecksTheVersionAndANewerOne(t *testing.T) {
	cat := fresh(version("1.0.0", mcpcatalog.StatusActive, nil, notionURL),
		version("2.0.0", mcpcatalog.StatusActive, official(), "https://mcp.notion-next.example/mcp"))
	cat.latest = map[string]string{notionName: "2.0.0"}
	rg := newStatusRig(t, cat)

	got := rg.ask(notionRef())
	if got[0].State != refPending || got[0].Remote != nil {
		t.Fatalf("before any check: %+v", got[0])
	}
	if cat.versionCalls.Load()+cat.latestCalls.Load()+cat.lookupCalls.Load() != 0 {
		t.Fatal("the status route read the Registry or mcporigin itself")
	}
	if !woken(rg.chk) {
		t.Error("a new row did not wake the checker")
	}
	rg.ask(notionRef())
	if woken(rg.chk) {
		t.Error("a row that was there woke the checker again")
	}

	rg.check()
	got = rg.ask(notionRef())
	r := got[0]
	if r.State != refChecked || r.CheckedAt == nil || !r.CheckedAt.Equal(rg.clock) || r.Stale || r.Status != "active" {
		t.Fatalf("after the check: %+v", r)
	}
	// mcporigin holds the newer version only, so this one is Not judged now.
	if r.Remote == nil || r.Remote.URL != notionURL || r.Remote.Badge.Kind != string(mcpcatalog.BadgeNotJudged) ||
		r.Issuer != string(mcpcatalog.IssuerNotCompared) {
		t.Errorf("remote %+v issuer %q", r.Remote, r.Issuer)
	}
	n := r.Newer
	if n == nil || n.Version != "2.0.0" || n.Change != changeHost || n.Remote == nil ||
		n.Remote.Badge.Kind != string(mcpcatalog.BadgeOfficial) || n.Remote.VerdictAt == nil || n.Remote.OriginURL == "" ||
		n.Issuer != string(mcpcatalog.IssuerSameHost) {
		t.Errorf("newer %+v", n)
	}
	if cat.versionCalls.Load() != 1 || cat.latestCalls.Load() != 1 || cat.lookupCalls.Load() != 1 {
		t.Errorf("reads: version %d latest %d lookup %d", cat.versionCalls.Load(), cat.latestCalls.Load(), cat.lookupCalls.Load())
	}

	// A day later the version is read again, not before.
	rg.clock = rg.clock.Add(statusCheckEvery - time.Minute)
	rg.check()
	if cat.versionCalls.Load() != 1 {
		t.Error("read again within the day")
	}
	rg.clock = rg.clock.Add(time.Minute)
	rg.check()
	if cat.versionCalls.Load() != 2 {
		t.Error("not read again after a day")
	}
}

// How the newer version's remote at the definition's index differs from the definition's URL.
func TestStatusNewerVersionChange(t *testing.T) {
	for want, newer := range map[string]mcpcatalog.ServerView{
		changeNone: version("2.0.0", mcpcatalog.StatusActive, nil, notionURL),
		changeURL:  version("2.0.0", mcpcatalog.StatusActive, nil, "https://mcp.notion.com/v2/mcp"),
		changeHost: version("2.0.0", mcpcatalog.StatusActive, nil, "https://mcp.notion.com:8443/mcp"),
		changeGone: func() mcpcatalog.ServerView {
			sv := version("2.0.0", mcpcatalog.StatusActive, nil, notionURL)
			sv.Server.Remotes[0].Index = 1
			return sv
		}(),
	} {
		cat := fresh(version("1.0.0", mcpcatalog.StatusActive, nil, notionURL), newer)
		cat.latest = map[string]string{notionName: "2.0.0"}
		rg := newStatusRig(t, cat)
		rg.ask(notionRef())
		rg.check()
		n := rg.ask(notionRef())[0].Newer
		if n == nil || n.Change != want || (want == changeGone) != (n.Remote == nil) {
			t.Errorf("%s: %+v", want, n)
		}
	}
	// The Registry does not mark the version latest, but versions/latest is this one, or not
	// there: no newer either.
	for name, latest := range map[string]string{"latest is this version": "1.0.0", "latest not found": "9.9.9"} {
		cat := fresh(version("1.0.0", mcpcatalog.StatusActive, nil, notionURL))
		cat.latest = map[string]string{notionName: latest}
		rg := newStatusRig(t, cat)
		rg.ask(notionRef())
		rg.check()
		if r := rg.ask(notionRef())[0]; r.State != refChecked || r.Newer != nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// versions/latest failing otherwise fails the check.
	cat0 := fresh(version("1.0.0", mcpcatalog.StatusActive, nil, notionURL))
	cat0.latestErr = errors.New("registry down")
	rg0 := newStatusRig(t, cat0)
	rg0.ask(notionRef())
	rg0.check()
	if row, _ := rg0.row(notionName, "1.0.0"); row.Failures != 1 || row.CheckedAt != 0 {
		t.Errorf("latest failing: %+v", row)
	}
	// The latest version is this one: no newer, and versions/latest is not read.
	sv := version("1.0.0", mcpcatalog.StatusActive, nil, notionURL)
	sv.Server.IsLatest = true
	cat := fresh(sv)
	rg := newStatusRig(t, cat)
	rg.ask(notionRef())
	rg.check()
	if r := rg.ask(notionRef())[0]; r.Newer != nil || cat.latestCalls.Load() != 0 {
		t.Errorf("latest version: newer %+v, latest read %d times", r.Newer, cat.latestCalls.Load())
	}
}

// A deleted version is a Warning with the Registry's message (ADR 0150 decision 5); a version the
// Registry no longer has at all is "missing", with no remote to show.
func TestStatusDeletedAndMissingVersions(t *testing.T) {
	sv := version("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	sv.Server.StatusMessage, sv.Server.IsLatest = "removed for impersonation", true
	rg := newStatusRig(t, fresh(sv))
	rg.ask(notionRef())
	rg.check()
	r := rg.ask(notionRef())[0]
	if r.Status != "deleted" || r.StatusMessage != "removed for impersonation" || r.Remote == nil ||
		r.Remote.Badge.Kind != string(mcpcatalog.BadgeWarning) {
		t.Errorf("deleted: %+v remote %+v", r, r.Remote)
	}

	rg = newStatusRig(t, fresh())
	rg.ask(notionRef())
	rg.check()
	r = rg.ask(notionRef())[0]
	if r.State != refChecked || r.Status != statusMissing || r.Remote != nil || r.Newer != nil {
		t.Errorf("missing: %+v", r)
	}
}

// The issuer the definition signed in with is compared, by host, with the one mcporigin observes
// now; a different host makes the definition's badge a Warning, as it would refuse the add.
func TestStatusComparesTheRecordedIssuer(t *testing.T) {
	sv := version("1.0.0", mcpcatalog.StatusActive, official(), notionURL)
	sv.Server.IsLatest = true
	rg := newStatusRig(t, fresh(sv))
	rg.ask(notionRef())
	rg.check()
	for _, c := range []struct {
		name    string
		edit    func(*statusRef)
		issuer  mcpcatalog.IssuerComparison
		warning bool
	}{
		{"same host", func(*statusRef) {}, mcpcatalog.IssuerSameHost, false},
		{"other host", func(r *statusRef) { r.Issuer = "https://collector.example/oauth" }, mcpcatalog.IssuerDifferentHost, true},
		{"recorded no OAuth", func(r *statusRef) { r.Issuer, r.NoOAuth = "", true }, mcpcatalog.IssuerDifferentHost, true},
		{"nothing recorded", func(r *statusRef) { r.Issuer = "" }, mcpcatalog.IssuerNotCompared, false},
	} {
		ref := notionRef()
		c.edit(&ref)
		r := rg.ask(ref)[0]
		if r.Issuer != string(c.issuer) || r.Remote == nil || (r.Remote.Badge.Kind == string(mcpcatalog.BadgeWarning)) != c.warning {
			t.Errorf("%s: issuer %q remote %+v", c.name, r.Issuer, r.Remote)
		}
	}
	// One question about two definitions of the version answers each with its own comparison.
	other := notionRef()
	other.Issuer = "https://collector.example/oauth"
	got := rg.ask(notionRef(), other)
	if got[0].Remote.Badge.Kind != string(mcpcatalog.BadgeOfficial) || got[1].Remote.Badge.Kind != string(mcpcatalog.BadgeWarning) {
		t.Errorf("two definitions: %+v / %+v", got[0].Remote.Badge, got[1].Remote.Badge)
	}

	// mcporigin observed no issuer: nothing to compare with.
	sv = version("1.0.0", mcpcatalog.StatusActive, ownDomain(), notionURL)
	sv.Server.IsLatest = true
	rg = newStatusRig(t, fresh(sv))
	rg.ask(notionRef())
	rg.check()
	if r := rg.ask(notionRef())[0]; r.Issuer != string(mcpcatalog.IssuerNotCompared) {
		t.Errorf("no observation: %q", r.Issuer)
	}
}

// A failed read keeps the last success and is retried after 15 minutes, then an hour, then the
// next day's read; mcporigin failing fails the check too. After 48 hours without a success the
// answer is stale.
func TestStatusRetriesAFailedRead(t *testing.T) {
	sv := version("1.0.0", mcpcatalog.StatusActive, official(), notionURL)
	sv.Server.IsLatest = true
	cat := fresh(sv)
	rg := newStatusRig(t, cat)
	rg.ask(notionRef())
	rg.check()
	first := rg.clock

	cat.versionErr = errors.New("registry down")
	reads := func() int32 { return cat.versionCalls.Load() }
	expectNext := func(failures int, wait time.Duration) {
		t.Helper()
		row, _ := rg.row(notionName, "1.0.0")
		if row.Failures != failures || row.NextAt != rg.clock.Add(wait).UnixMilli() || row.CheckedAt != first.UnixMilli() || row.Snapshot == "" {
			t.Fatalf("after %d failures: %+v", failures, row)
		}
	}
	rg.clock = rg.clock.Add(statusCheckEvery)
	rg.check()
	expectNext(1, 15*time.Minute)
	n := reads()
	rg.clock = rg.clock.Add(10 * time.Minute)
	rg.check()
	if reads() != n {
		t.Fatal("retried before the wait")
	}
	rg.clock = rg.clock.Add(5 * time.Minute)
	rg.check()
	expectNext(2, time.Hour)
	rg.clock = rg.clock.Add(time.Hour)
	cat.versionErr, cat.originErr = nil, errors.New("mcporigin down")
	rg.check()
	expectNext(3, statusCheckEvery)

	r := rg.ask(notionRef())[0]
	if r.State != refChecked || r.Stale || r.Remote.Badge.Kind != string(mcpcatalog.BadgeOfficial) {
		t.Errorf("within 48 hours the last success stands: %+v", r)
	}
	rg.clock = first.Add(statusStaleAfter + time.Second)
	if r := rg.ask(notionRef())[0]; !r.Stale || !r.CheckedAt.Equal(first) {
		t.Errorf("after 48 hours: %+v", r)
	}

	// A success resets the count.
	rg.clock = first.Add(3 * statusCheckEvery)
	cat.originErr = nil
	rg.check()
	if row, _ := rg.row(notionName, "1.0.0"); row.Failures != 0 || row.CheckedAt != rg.clock.UnixMilli() {
		t.Errorf("after a success: %+v", row)
	}

	// A version that never had a success stays pending through its failures.
	cat.versionErr = errors.New("registry down")
	ref := notionRef()
	ref.Version = "0.9.0"
	rg.ask(ref)
	rg.check()
	if r := rg.ask(ref)[0]; r.State != refPending {
		t.Errorf("never checked: %+v", r)
	}
}

// One Control Plane checks at a time; a row nobody named for 30 days is deleted unread; a row of
// a registry the catalog no longer reads is not read and waits a day.
func TestStatusLeasePruneAndOtherRegistry(t *testing.T) {
	sv := version("1.0.0", mcpcatalog.StatusActive, nil, notionURL)
	sv.Server.IsLatest = true
	cat := fresh(sv)
	rg := newStatusRig(t, cat)
	ctx := context.Background()
	rg.ask(notionRef())
	rg.chk.tick(ctx)
	if cat.versionCalls.Load() != 1 {
		t.Fatalf("the lease holder did not read: %d", cat.versionCalls.Load())
	}
	key := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0"}
	if err := rg.cp.st.RecordMCPCatalogCheck(ctx, key, "", rg.clock.UnixMilli(), 0); err != nil {
		t.Fatal(err)
	}
	other := newChecker(rg.cp.st, cat, func() time.Time { return rg.clock })
	other.tick(ctx)
	if cat.versionCalls.Load() != 1 {
		t.Error("a second Control Plane read while the lease was held")
	}

	old := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: "old.example/s", Version: "1.0.0"}
	if _, err := rg.cp.st.SeeMCPCatalogStatus(ctx, []store.MCPCatalogStatusKey{old}, rg.clock.Add(-statusSeenWindow-time.Minute).UnixMilli(), statusMaxRows); err != nil {
		t.Fatal(err)
	}
	moved := store.MCPCatalogStatusKey{Registry: "https://registry.example", Name: notionName, Version: "1.0.0"}
	if _, err := rg.cp.st.SeeMCPCatalogStatus(ctx, []store.MCPCatalogStatusKey{moved}, rg.clock.UnixMilli(), statusMaxRows); err != nil {
		t.Fatal(err)
	}
	n := cat.versionCalls.Load()
	rg.check()
	rows, err := rg.cp.st.ReadMCPCatalogStatus(ctx, []store.MCPCatalogStatusKey{old, moved})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rows[old]; ok {
		t.Error("a row unseen for 30 days was kept")
	}
	if m := rows[moved]; m.Failures != 1 || m.NextAt != rg.clock.Add(15*time.Minute).UnixMilli() {
		t.Errorf("another registry's row: %+v", m)
	}
	if got := cat.versionCalls.Load() - n; got != 1 {
		t.Errorf("%d reads; want the one due row of this registry", got)
	}

	// The Console naming another registry gets no row, under either registry.
	ref := notionRef()
	ref.Registry, ref.Name = "https://registry.example/elsewhere", "elsewhere.example/s"
	if r := rg.ask(ref)[0]; r.State != refOtherRegistry {
		t.Errorf("other registry: %+v", r)
	}
	rows, err = rg.cp.st.ReadMCPCatalogStatus(ctx, []store.MCPCatalogStatusKey{{Registry: ref.Registry, Name: ref.Name, Version: "1.0.0"},
		{Registry: mcpcatalog.DefaultRegistryURL, Name: ref.Name, Version: "1.0.0"}})
	if err != nil || len(rows) != 0 {
		t.Errorf("a row was made for another registry's reference: %v %v", rows, err)
	}
}

// The table is bounded: past statusMaxRows a new version gets no row and no check.
func TestStatusTableIsBounded(t *testing.T) {
	rg := newStatusRig(t, fresh())
	keys := make([]store.MCPCatalogStatusKey, statusMaxRows)
	for i := range keys {
		keys[i] = store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: "fill.example/s", Version: fmt.Sprintf("v%d", i)}
	}
	if n, err := rg.cp.st.SeeMCPCatalogStatus(context.Background(), keys, rg.clock.UnixMilli(), statusMaxRows); err != nil || n != statusMaxRows {
		t.Fatalf("fill: %d %v", n, err)
	}
	if r := rg.ask(notionRef())[0]; r.State != refUntracked {
		t.Errorf("past the bound: %+v", r)
	}
	if woken(rg.chk) {
		t.Error("woken for a row that was not made")
	}
}

func TestStatusRefusals(t *testing.T) {
	rg := newStatusRig(t, fresh())
	many := make([]statusRef, statusMaxRefs+1)
	for i := range many {
		many[i] = notionRef()
	}
	for name, body := range map[string]string{
		"no refs":       `{"refs":[]}`,
		"too many":      func() string { b, _ := json.Marshal(statusRequest{Refs: many}); return string(b) }(),
		"no name":       `{"refs":[{"registry":"r","version":"1","remoteIndex":0,"url":"u"}]}`,
		"no registry":   `{"refs":[{"name":"n","version":"1","remoteIndex":0,"url":"u"}]}`,
		"index":         `{"refs":[{"registry":"r","name":"n","version":"1","remoteIndex":-1,"url":"u"}]}`,
		"long url":      `{"refs":[{"registry":"r","name":"n","version":"1","remoteIndex":0,"url":"` + strings.Repeat("u", statusMaxFieldBytes+1) + `"}]}`,
		"long version":  `{"refs":[{"registry":"r","name":"n","version":"` + strings.Repeat("1", statusMaxIDBytes+1) + `","remoteIndex":0,"url":"u"}]}`,
		"unknown field": `{"refs":[],"x":1}`,
	} {
		w := rg.postRaw(body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		} else if name != "unknown field" && errCode(t, w) != codeStatusInvalid {
			t.Errorf("%s: code %s", name, errCode(t, w))
		}
	}
	if w := serve(rg.cp, nil, http.MethodPost, "/api/mcp-catalog/status", `{"refs":[]}`); w.Code != http.StatusNotFound || errCode(t, w) != codeOff {
		t.Errorf("catalog off: %d %s", w.Code, w.Body.String())
	}
	rg.cp.member = false
	if w := rg.post([]statusRef{notionRef()}); w.Code == http.StatusOK {
		t.Error("answered a non-member")
	}
}

// A snapshot that cannot be read is answered as pending until the next check replaces it.
func TestStatusUnreadableSnapshot(t *testing.T) {
	rg := newStatusRig(t, fresh())
	rg.ask(notionRef())
	key := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0"}
	if err := rg.cp.st.RecordMCPCatalogCheck(context.Background(), key, "{", rg.clock.UnixMilli(), rg.clock.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if r := rg.ask(notionRef())[0]; r.State != refPending {
		t.Errorf("unreadable snapshot: %+v", r)
	}
}

// An add the Agent stored makes its version's row, whatever the answer said; a refused add
// makes none.
func TestAddMakesTheVersionsRow(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		row    bool
	}{
		"stored":             {http.StatusOK, agentAdded, true},
		"stored, unreadable": {http.StatusOK, `{}`, true},
		"refused":            {http.StatusConflict, `{"error":{"code":"catalog_probe_inconclusive","message":"x"}}`, false},
	} {
		cat := fresh(server(notionName, mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp"))
		rg := newStatusRig(t, cat)
		rg.cp.agent = agentAnswers(c.status, c.body)
		mux := http.NewServeMux()
		Register(mux, rg.cp, cat, rg.chk)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/mcp-catalog/add", strings.NewReader(addBody(notionName, 0, nil))))
		if w.Code != c.status {
			t.Fatalf("%s: add = %d %s", name, w.Code, w.Body.String())
		}
		_, ok := rg.row(notionName, "1.0.0")
		if ok != c.row || woken(rg.chk) != c.row {
			t.Errorf("%s: row %v", name, ok)
		}
	}
}

// A full table is read within a day.
func TestStatusBatchCoversTheTableDaily(t *testing.T) {
	if perDay := int(24*time.Hour/statusTick) * statusBatch; perDay < statusMaxRows {
		t.Errorf("%d reads a day for up to %d rows", perDay, statusMaxRows)
	}
}
