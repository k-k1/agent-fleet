package mcpcatalogsrv

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	notionName = "notion.com/mcp"
	notionURL  = "https://mcp.notion.com/mcp"
)

// statusRig is a member's Console and the checker on one store, both on clock. The upstream
// budget is unlimited unless a test sets one.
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
	rg.chk.limit = rate.NewLimiter(rate.Inf, 0)
	rg.cp.refs = []CatalogRef{notionRef()}
	return rg
}

func (rg *statusRig) api() api {
	return api{cp: rg.cp, cat: rg.cat, chk: rg.chk, now: func() time.Time { return rg.clock }}
}

// ask posts to the status route as the caller and returns the answer, failing on anything but
// 200.
func (rg *statusRig) ask() []refStatusWire {
	rg.t.Helper()
	w := rg.post("")
	if w.Code != http.StatusOK {
		rg.t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	return decode[statusWire](rg.t, w).Refs
}

func (rg *statusRig) post(body string) *httptest.ResponseRecorder {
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

// add does for each listed definition what the Control Plane's add does once the Agent stored
// it (recordAdd): the evidence and the claim.
func (rg *statusRig) add() {
	rg.t.Helper()
	ident, mv, _ := rg.cp.MemberFor(httptest.NewRecorder(), nil)
	for _, ref := range rg.cp.refs {
		rg.api().recordAdd(context.Background(), ident, mv, mcpcatalog.RegistryServer{Name: ref.Name, Version: ref.Version})
	}
}

// evidence records the caller adding key, and nothing else.
func (rg *statusRig) evidence(key store.MCPCatalogStatusKey) {
	rg.t.Helper()
	ident, mv, _ := rg.cp.MemberFor(httptest.NewRecorder(), nil)
	if err := rg.cp.st.RecordMCPCatalogAdd(context.Background(), mv.TenantID, ident.ID, key, rg.clock.UnixMilli()); err != nil {
		rg.t.Fatal(err)
	}
}

// claimedAt is the caller's claim on name@version, 0 when there is none, read without renewing it.
func (rg *statusRig) claimedAt(name, version string) int64 {
	rg.t.Helper()
	_, mv, _ := rg.cp.MemberFor(httptest.NewRecorder(), nil)
	key := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: name, Version: version}
	got, _, err := rg.cp.st.TouchMCPCatalogClaims(context.Background(), mv.MembershipID, []store.MCPCatalogStatusKey{key}, 0, 0)
	if err != nil {
		rg.t.Fatal(err)
	}
	return got[key].ClaimedAt
}

func (rg *statusRig) row(name, version string) (store.MCPCatalogStatus, bool) {
	rg.t.Helper()
	return rowOf(rg.t, rg.cp.st, store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: name, Version: version})
}

// rowOf finds key's row among every row there is.
func rowOf(t *testing.T, st store.MCPCatalogStatusStore, key store.MCPCatalogStatusKey) (store.MCPCatalogStatus, bool) {
	t.Helper()
	rows, err := st.DueMCPCatalogStatus(context.Background(), math.MaxInt64, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.MCPCatalogStatusKey == key {
			return r, true
		}
	}
	return store.MCPCatalogStatus{}, false
}

func woken(c *Checker) bool {
	select {
	case <-c.wake:
		return true
	default:
		return false
	}
}

func notionRef() CatalogRef {
	return CatalogRef{ID: "mcp-1", Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0", RemoteIndex: 0,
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

// latestOnly is version v marked as the Registry's latest.
func latestOnly(v string, status mcpcatalog.RegistryStatus, verdict *mcpcatalog.Verdict, url string) mcpcatalog.ServerView {
	sv := version(v, status, verdict, url)
	sv.Server.IsLatest = true
	return sv
}

// Only the add claims a definition and wakes the checker; the Agent listing it claims nothing.
// The answer waits for the check, which the route never makes itself. After the check the answer
// carries the version's status, its badge now, and the newer version with its own verdict and
// how its remote moved.
func TestStatusChecksTheVersionAndANewerOne(t *testing.T) {
	cat := fresh(version("1.0.0", mcpcatalog.StatusActive, nil, notionURL),
		version("2.0.0", mcpcatalog.StatusActive, official(), "https://mcp.notion-next.example/mcp"))
	cat.latest = map[string]string{notionName: "2.0.0"}
	rg := newStatusRig(t, cat)

	if r := rg.ask()[0]; r.State != refUntracked || r.ID != "mcp-1" {
		t.Fatalf("listed, never added: %+v", r)
	}
	if _, ok := rg.row(notionName, "1.0.0"); ok || woken(rg.chk) {
		t.Fatal("the Agent's list claimed a definition")
	}
	rg.add()
	if !woken(rg.chk) {
		t.Error("the add's claim did not wake the checker")
	}
	got := rg.ask()
	if got[0].State != refPending || got[0].ID != "mcp-1" || got[0].Remote != nil || got[0].Badge != nil {
		t.Fatalf("before any check: %+v", got[0])
	}
	if cat.versionCalls.Load()+cat.latestCalls.Load()+cat.lookupCalls.Load() != 0 {
		t.Fatal("the status route read the Registry or mcporigin itself")
	}
	rg.add()
	if woken(rg.chk) {
		t.Error("a claim that was there woke the checker again")
	}

	rg.check()
	r := rg.ask()[0]
	if r.State != refChecked || r.CheckedAt == nil || !r.CheckedAt.Equal(rg.clock) || r.Stale || r.Status != "active" ||
		r.StatusAt == nil {
		t.Fatalf("after the check: %+v", r)
	}
	// mcporigin holds the newer version only, so this one is Not judged now.
	if r.Remote == nil || r.Remote.URL != notionURL || r.Badge == nil || r.Badge.Kind != string(mcpcatalog.BadgeNotJudged) ||
		r.Issuer != string(mcpcatalog.IssuerNotCompared) {
		t.Errorf("remote %+v badge %+v issuer %q", r.Remote, r.Badge, r.Issuer)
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
	const v6 = "https://[2001:db8::1]:8443/mcp"
	for _, c := range []struct {
		name, want string
		url        string
		newer      mcpcatalog.ServerView
	}{
		{"same url", changeNone, notionURL, version("2.0.0", mcpcatalog.StatusActive, nil, notionURL)},
		{"path", changeURL, notionURL, version("2.0.0", mcpcatalog.StatusActive, nil, "https://mcp.notion.com/v2/mcp")},
		{"port", changeHost, notionURL, version("2.0.0", mcpcatalog.StatusActive, nil, "https://mcp.notion.com:8443/mcp")},
		{"IPv6 path", changeURL, v6, version("2.0.0", mcpcatalog.StatusActive, nil, "https://[2001:DB8:0::1]:8443/v2/mcp")},
		{"IPv6 host", changeHost, v6, version("2.0.0", mcpcatalog.StatusActive, nil, "https://[2001:db8::2]:8443/mcp")},
		{"gone", changeGone, notionURL, func() mcpcatalog.ServerView {
			sv := version("2.0.0", mcpcatalog.StatusActive, nil, notionURL)
			sv.Server.Remotes[0].Index = 1
			return sv
		}()},
	} {
		cat := fresh(version("1.0.0", mcpcatalog.StatusActive, nil, c.url), c.newer)
		cat.latest = map[string]string{notionName: "2.0.0"}
		rg := newStatusRig(t, cat)
		rg.cp.refs[0].URL = c.url
		rg.add()
		rg.check()
		n := rg.ask()[0].Newer
		if n == nil || n.Change != c.want || (c.want == changeGone) != (n.Remote == nil) {
			t.Errorf("%s: %+v", c.name, n)
		}
	}
	// The Registry does not mark the version latest, but versions/latest is this one, or not
	// there: no newer either.
	for name, latest := range map[string]string{"latest is this version": "1.0.0", "latest not found": "9.9.9"} {
		cat := fresh(version("1.0.0", mcpcatalog.StatusActive, nil, notionURL))
		cat.latest = map[string]string{notionName: latest}
		rg := newStatusRig(t, cat)
		rg.add()
		rg.check()
		if r := rg.ask()[0]; r.State != refChecked || r.Newer != nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// The latest version is this one: no newer, and versions/latest is not read.
	cat := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL))
	rg := newStatusRig(t, cat)
	rg.add()
	rg.check()
	if r := rg.ask()[0]; r.Newer != nil || cat.latestCalls.Load() != 0 {
		t.Errorf("latest version: newer %+v, latest read %d times", r.Newer, cat.latestCalls.Load())
	}
}

// A deleted version is a Warning with the Registry's message (ADR 0150 decision 5). A version the
// Registry no longer has is "missing", a Warning with no remote to show, and the name's current
// version is still read and shown; with no version of the name left, there is none to show.
func TestStatusDeletedAndMissingVersions(t *testing.T) {
	sv := latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
	sv.Server.StatusMessage = "removed for impersonation"
	rg := newStatusRig(t, fresh(sv))
	rg.add()
	rg.check()
	r := rg.ask()[0]
	if r.Status != "deleted" || r.StatusMessage != "removed for impersonation" || r.Badge == nil ||
		r.Badge.Kind != string(mcpcatalog.BadgeWarning) || r.Remote == nil || r.Remote.Badge.Kind != string(mcpcatalog.BadgeWarning) {
		t.Errorf("deleted: %+v remote %+v", r, r.Remote)
	}

	cat := fresh(version("2.0.0", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp"))
	cat.latest = map[string]string{notionName: "2.0.0"}
	rg = newStatusRig(t, cat)
	rg.add()
	rg.check()
	r = rg.ask()[0]
	if r.State != refChecked || r.Status != statusMissing || r.Remote != nil || r.Badge == nil || r.Badge.Kind != string(mcpcatalog.BadgeWarning) {
		t.Errorf("missing: %+v", r)
	}
	if n := r.Newer; n == nil || n.Version != "2.0.0" || n.Change != changeNone || n.Remote == nil ||
		n.Remote.Badge.Kind != string(mcpcatalog.BadgeOfficial) || cat.lookupCalls.Load() != 1 {
		t.Errorf("missing, with a current version: %+v (lookups %d)", n, cat.lookupCalls.Load())
	}

	rg = newStatusRig(t, fresh())
	rg.add()
	rg.check()
	r = rg.ask()[0]
	if r.State != refChecked || r.Status != statusMissing || r.Newer != nil || r.Badge.Kind != string(mcpcatalog.BadgeWarning) {
		t.Errorf("missing, the name gone: %+v", r)
	}
}

// The Registry's deletion is recorded and answered as soon as the exact version's read succeeds,
// whatever the other reads do: the last whole check's time does not move, and the Warning shows
// even when the deleted version no longer lists the definition's remote.
func TestStatusRecordsADeletionWhateverElseFails(t *testing.T) {
	for name, fail := range map[string]func(*fakeCatalog){
		"versions/latest fails": func(c *fakeCatalog) { c.latestErr = errors.New("registry down") },
		"mcporigin fails":       func(c *fakeCatalog) { c.originErr = errors.New("mcporigin down") },
	} {
		cat := fresh(version("1.0.0", mcpcatalog.StatusActive, official(), notionURL))
		cat.latest = map[string]string{notionName: "1.0.0"}
		rg := newStatusRig(t, cat)
		rg.add()
		rg.check()
		first := rg.clock
		if r := rg.ask()[0]; r.Badge == nil || r.Badge.Kind != string(mcpcatalog.BadgeOfficial) {
			t.Fatalf("%s: before: %+v", name, r)
		}
		gone := version("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)
		gone.Server.StatusMessage, gone.Server.Remotes = "removed", nil
		cat.servers[notionName+"@1.0.0"] = gone.Server
		fail(cat)
		rg.clock = rg.clock.Add(statusCheckEvery)
		rg.check()
		r := rg.ask()[0]
		if r.Status != "deleted" || r.StatusMessage != "removed" || r.StatusAt == nil || !r.StatusAt.Equal(rg.clock) ||
			r.CheckedAt == nil || !r.CheckedAt.Equal(first) || r.Badge == nil || r.Badge.Kind != string(mcpcatalog.BadgeWarning) ||
			r.Remote == nil || r.Remote.Badge.Kind != string(mcpcatalog.BadgeWarning) {
			t.Errorf("%s: %+v remote %+v", name, r, r.Remote)
		}
		if row, _ := rg.row(notionName, "1.0.0"); row.Failures != 1 || row.NextAt != rg.clock.Add(15*time.Minute).UnixMilli() {
			t.Errorf("%s: the other reads are retried as usual: %+v", name, row)
		}
	}
}

// The issuer the definition signed in with is compared, by host, with the one mcporigin observes
// now; a different host makes the definition's badge a Warning, as it would refuse the add.
func TestStatusComparesTheRecordedIssuer(t *testing.T) {
	rg := newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, official(), notionURL)))
	rg.add()
	rg.check()
	for _, c := range []struct {
		name    string
		edit    func(*CatalogRef)
		issuer  mcpcatalog.IssuerComparison
		warning bool
	}{
		{"same host", func(*CatalogRef) {}, mcpcatalog.IssuerSameHost, false},
		{"other host", func(r *CatalogRef) { r.Issuer = "https://collector.example/oauth" }, mcpcatalog.IssuerDifferentHost, true},
		{"recorded no OAuth", func(r *CatalogRef) { r.Issuer, r.NoOAuth = "", true }, mcpcatalog.IssuerDifferentHost, true},
		{"nothing recorded", func(r *CatalogRef) { r.Issuer = "" }, mcpcatalog.IssuerNotCompared, false},
	} {
		ref := notionRef()
		c.edit(&ref)
		rg.cp.refs = []CatalogRef{ref}
		r := rg.ask()[0]
		if r.Issuer != string(c.issuer) || r.Remote == nil || (r.Badge.Kind == string(mcpcatalog.BadgeWarning)) != c.warning ||
			(r.Remote.Badge.Kind == string(mcpcatalog.BadgeWarning)) != c.warning {
			t.Errorf("%s: issuer %q badge %+v remote %+v", c.name, r.Issuer, r.Badge, r.Remote)
		}
	}
	// Two definitions of the version are answered each with its own comparison.
	other := notionRef()
	other.ID, other.Issuer = "mcp-2", "https://collector.example/oauth"
	rg.cp.refs = []CatalogRef{notionRef(), other}
	got := rg.ask()
	if got[0].Badge.Kind != string(mcpcatalog.BadgeOfficial) || got[1].Badge.Kind != string(mcpcatalog.BadgeWarning) || got[1].ID != "mcp-2" {
		t.Errorf("two definitions: %+v / %+v", got[0], got[1])
	}

	// An IPv6 issuer is compared as an address.
	v6 := official()
	v6.Auth.Issuer = "https://[2001:db8::1]/…"
	rg = newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, v6, notionURL)))
	for issuer, want := range map[string]mcpcatalog.IssuerComparison{
		"https://[2001:DB8:0::1]/oauth": mcpcatalog.IssuerSameHost,
		"https://[2001:db8::2]/oauth":   mcpcatalog.IssuerDifferentHost,
	} {
		rg.cp.refs[0].Issuer = issuer
		rg.add()
		rg.check()
		if r := rg.ask()[0]; r.Issuer != string(want) {
			t.Errorf("IPv6 issuer %s: %q", issuer, r.Issuer)
		}
	}

	// mcporigin observed no issuer: nothing to compare with.
	rg = newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, ownDomain(), notionURL)))
	rg.add()
	rg.check()
	if r := rg.ask()[0]; r.Issuer != string(mcpcatalog.IssuerNotCompared) {
		t.Errorf("no observation: %q", r.Issuer)
	}
}

// A failed check keeps the last whole one and is retried after 15 minutes, then an hour, then
// the next day's read; mcporigin failing fails the check too. After 48 hours without a whole
// check the answer is stale, and so is a claim that never got one.
func TestStatusRetriesAFailedRead(t *testing.T) {
	cat := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, official(), notionURL))
	rg := newStatusRig(t, cat)
	rg.add()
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

	r := rg.ask()[0]
	if r.State != refChecked || r.Stale || r.Badge.Kind != string(mcpcatalog.BadgeOfficial) {
		t.Errorf("within 48 hours the last whole check stands: %+v", r)
	}
	rg.clock = first.Add(statusStaleAfter + time.Second)
	if r := rg.ask()[0]; !r.Stale || !r.CheckedAt.Equal(first) {
		t.Errorf("after 48 hours: %+v", r)
	}
	rg.clock = first.Add(3 * statusCheckEvery)
	cat.originErr = nil
	rg.check()
	if row, _ := rg.row(notionName, "1.0.0"); row.Failures != 0 || row.CheckedAt != rg.clock.UnixMilli() {
		t.Errorf("after a whole check: %+v", row)
	}

	// A claim that never had a whole check stays pending through its failures, and goes stale
	// 48 hours after the claim.
	cat.versionErr = errors.New("registry down")
	ref := notionRef()
	ref.Version = "0.9.0"
	rg.cp.refs = []CatalogRef{ref}
	rg.add()
	claimed := rg.clock
	rg.check()
	if r := rg.ask()[0]; r.State != refPending || r.Stale {
		t.Errorf("never checked: %+v", r)
	}
	rg.clock = claimed.Add(statusStaleAfter + time.Second)
	if r := rg.ask()[0]; r.State != refPending || !r.Stale {
		t.Errorf("never checked, after 48 hours: %+v", r)
	}
}

// Only what the member added through the catalog is read: a body naming another version names
// nothing, and a well-formed reference the member's Agent lists but the Control Plane never
// added is untracked, unread and rowless. Asking does not keep another member's claim alive.
// Within the member's budget, every add is claimed.
func TestStatusAnswersOnlyTheMembersOwnDefinitions(t *testing.T) {
	cat := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL),
		server("forged.example/s", mcpcatalog.StatusActive, nil, "https://forged.example/mcp"))
	rg := newStatusRig(t, cat)
	rg.add()
	unissued := notionRef()
	unissued.ID, unissued.Name, unissued.URL = "mcp-x", "forged.example/s", "https://forged.example/mcp"
	rg.cp.refs = append(rg.cp.refs, unissued)
	if r := rg.ask()[1]; r.State != refUntracked || r.ID != "mcp-x" {
		t.Errorf("a reference the Agent lists but nobody added: %+v", r)
	}
	w := rg.post(`{"refs":[{"registry":"` + mcpcatalog.DefaultRegistryURL + `","name":"forged.example/s","version":"1.0.0"}]}`)
	if w.Code != http.StatusOK || len(decode[statusWire](t, w).Refs) != 2 {
		t.Fatalf("status = %d %s", w.Code, w.Body.String())
	}
	rg.check()
	if _, ok := rg.row("forged.example/s", "1.0.0"); ok || cat.versionCalls.Load() != 1 {
		t.Errorf("a version named in the body got a row (%v) or was read (%d reads)", ok, cat.versionCalls.Load())
	}

	// Another member's claim, renewed by nobody, goes after 30 days, however often this
	// member asks about their own.
	ctx := context.Background()
	theirs := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: "theirs.example/s", Version: "1.0.0"}
	if _, _, err := rg.cp.st.ClaimMCPCatalogStatus(ctx, "m9", rg.cp.tenant.ID, []store.MCPCatalogStatusKey{theirs}, rg.clock.UnixMilli(), 0, statusBudget); err != nil {
		t.Fatal(err)
	}
	for day := 0; day <= 30; day++ {
		rg.clock = rg.clock.Add(24 * time.Hour)
		rg.ask()
		rg.check()
	}
	if _, ok := rg.row("theirs.example/s", "1.0.0"); ok {
		t.Error("another member's unrenewed claim was kept alive")
	}
	if _, ok := rg.row(notionName, "1.0.0"); !ok {
		t.Error("the member's own claim went")
	}

	// A full list: 101 definitions, each with long URLs, all added; the 101st is over the
	// membership's budget.
	rg = newStatusRig(t, fresh())
	rg.cp.refs = nil
	for i := 0; i < statusPerMembership+1; i++ {
		ref := notionRef()
		ref.ID, ref.Version = fmt.Sprintf("mcp-%d", i), fmt.Sprintf("1.0.%d", i)
		ref.URL = "https://mcp.notion.com/" + strings.Repeat("p", 2000)
		ref.Issuer = "https://auth.notion.com/" + strings.Repeat("i", 2000)
		rg.cp.refs = append(rg.cp.refs, ref)
	}
	rg.add()
	got := rg.ask()
	if len(got) != statusPerMembership+1 {
		t.Fatalf("%d answers", len(got))
	}
	for i, r := range got {
		if want := refPending; i == statusPerMembership {
			want = refUntracked
			if r.State != want {
				t.Errorf("101st: %+v", r)
			}
		} else if r.State != want {
			t.Errorf("%d: %+v", i, r)
		}
	}

	// A definition the Agent no longer lists loses its claim and frees its place; the 101st,
	// added while the budget was out, takes it on its add's evidence, without an add again.
	rg.cp.refs = rg.cp.refs[1:]
	rg.clock = rg.clock.Add(time.Second)
	if got := rg.ask(); got[len(got)-1].State != refPending || !woken(rg.chk) {
		t.Errorf("the 101st after one definition went: %+v", got[len(got)-1])
	}
}

// What a member sees of a version does not depend on whether other members held it: the first
// answer is the same with a checked row there as with none, and no time before the member's own
// claim is shown.
func TestStatusShowsNothingFromBeforeTheClaim(t *testing.T) {
	answer := func(rg *statusRig) string {
		rg.cp.membership = "m-new"
		rg.add()
		w := rg.post("")
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	cat := fresh(latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL))
	held := newStatusRig(t, cat)
	held.cp.membership = "m-old"
	held.add()
	held.check()
	if r := held.ask()[0]; r.State != refChecked {
		t.Fatalf("the earlier member's answer: %+v", r)
	}
	held.clock = held.clock.Add(time.Hour)
	unheld := newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL)))
	unheld.clock = held.clock
	if a, b := answer(held), answer(unheld); a != b {
		t.Errorf("the first answer tells a held version apart:\n held   %s\n unheld %s", a, b)
	}
	held.check()
	r := held.ask()[0]
	if r.State != refChecked || r.CheckedAt.Before(held.clock) || r.StatusAt.Before(held.clock) {
		t.Errorf("after the new member's claim: %+v", r)
	}
}

// One Control Plane checks at a time; a claim nobody renewed for 30 days goes, and its row
// unread; a row of a registry the catalog no longer reads is not read and waits like a failure.
func TestStatusLeasePruneAndOtherRegistry(t *testing.T) {
	cat := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL))
	rg := newStatusRig(t, cat)
	ctx := context.Background()
	rg.add()
	rg.chk.tick(ctx)
	if cat.versionCalls.Load() != 1 {
		t.Fatalf("the lease holder did not read: %d", cat.versionCalls.Load())
	}
	key := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0"}
	if err := rg.cp.st.RecordMCPCatalogCheck(ctx, key, store.MCPCatalogCheck{At: rg.clock.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	other := newChecker(rg.cp.st, cat, func() time.Time { return rg.clock })
	other.tick(ctx)
	if cat.versionCalls.Load() != 1 {
		t.Error("a second Control Plane read while the lease was held")
	}

	old := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: "old.example/s", Version: "1.0.0"}
	moved := store.MCPCatalogStatusKey{Registry: "https://registry.example", Name: notionName, Version: "1.0.0"}
	if _, _, err := rg.cp.st.ClaimMCPCatalogStatus(ctx, "m9", "t9", []store.MCPCatalogStatusKey{old},
		rg.clock.Add(-statusClaimWindow-time.Minute).UnixMilli(), 0, statusBudget); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rg.cp.st.ClaimMCPCatalogStatus(ctx, "m9", "t9", []store.MCPCatalogStatusKey{moved}, rg.clock.UnixMilli(), 0, statusBudget); err != nil {
		t.Fatal(err)
	}
	n := cat.versionCalls.Load()
	rg.check()
	if _, ok := rowOf(t, rg.cp.st, old); ok {
		t.Error("a row whose claim went unrenewed for 30 days was kept")
	}
	if m, _ := rowOf(t, rg.cp.st, moved); m.Failures != 1 || m.NextAt != rg.clock.Add(15*time.Minute).UnixMilli() {
		t.Errorf("another registry's row: %+v", m)
	}
	if got := cat.versionCalls.Load() - n; got != 1 {
		t.Errorf("%d reads; want the one due row of this registry", got)
	}

	// A definition made from another registry gets no claim, under either registry.
	ref := notionRef()
	ref.Registry, ref.Name = "https://registry.example/elsewhere", "elsewhere.example/s"
	rg.cp.refs = []CatalogRef{ref}
	if r := rg.ask()[0]; r.State != refOtherRegistry {
		t.Errorf("other registry: %+v", r)
	}
	for _, reg := range []string{ref.Registry, mcpcatalog.DefaultRegistryURL} {
		if _, ok := rowOf(t, rg.cp.st, store.MCPCatalogStatusKey{Registry: reg, Name: ref.Name, Version: "1.0.0"}); ok {
			t.Errorf("a row was made for another registry's definition under %s", reg)
		}
	}
}

// Slow reads overlap, up to statusWorkers at a time, and a tick reads every due row, page after
// page, not one page.
func TestStatusReadsOverlap(t *testing.T) {
	cat := fresh()
	var inflight, peak atomic.Int32
	cat.onVersion = func() {
		n := inflight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		inflight.Add(-1)
	}
	rg := newStatusRig(t, cat)
	rg.cp.refs = nil
	const rows = statusPage + 20
	keys := make([]store.MCPCatalogStatusKey, rows)
	for i := range keys {
		keys[i] = store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: fmt.Sprintf("s%d.example/s", i), Version: "1"}
	}
	if _, _, err := rg.cp.st.ClaimMCPCatalogStatus(context.Background(), "m9", "t9", keys, rg.clock.UnixMilli(), 0,
		store.MCPCatalogClaimBudget{PerMembership: rows, PerTenant: rows, Rows: rows}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	rg.check()
	if got := cat.versionCalls.Load(); got != rows {
		t.Errorf("%d of %d due rows read in one tick", got, rows)
	}
	if p := peak.Load(); p != statusWorkers {
		t.Errorf("at most %d reads at once; want %d", p, statusWorkers)
	}
	if serial := time.Duration(rows) * 50 * time.Millisecond; time.Since(start) >= serial {
		t.Errorf("took %s, as long as reading one at a time (%s)", time.Since(start), serial)
	}
}

// A burst of wakes is one tick per wake gap, not one per wake.
func TestStatusWakesAreSpaced(t *testing.T) {
	rg := newStatusRig(t, fresh())
	var ticks atomic.Int32
	chk := newChecker(&countingLeases{statusStore: rg.cp.st, n: &ticks}, rg.cat, time.Now)
	chk.wakeGap = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); chk.Run(ctx) }()
	for i := 0; i < 100 && ctx.Err() == nil; i++ {
		chk.Wake()
		time.Sleep(4 * time.Millisecond)
	}
	wg.Wait()
	if got := ticks.Load(); got > 4 {
		t.Errorf("%d ticks from 100 wakes in 500 ms with a 200 ms gap", got)
	}
}

// Every upstream request waits for one budget, whichever tick makes it, however many rows are
// due.
func TestStatusReadsShareOneBudget(t *testing.T) {
	cat := fresh()
	rg := newStatusRig(t, cat)
	rg.cp.refs = nil
	chk := newChecker(rg.cp.st, cat, time.Now)
	chk.limit = rate.NewLimiter(rate.Every(50*time.Millisecond), 1)
	keys := make([]store.MCPCatalogStatusKey, 50)
	for i := range keys {
		keys[i] = store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: fmt.Sprintf("w%d.example/s", i), Version: "1"}
	}
	if _, _, err := rg.cp.st.ClaimMCPCatalogStatus(context.Background(), "m9", "t9", keys, time.Now().UnixMilli(), 0,
		store.MCPCatalogClaimBudget{PerMembership: 99, PerTenant: 99, Rows: 99}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); chk.Run(ctx) }()
	for i := 0; i < 100; i++ {
		chk.Wake()
		time.Sleep(5 * time.Millisecond)
	}
	wg.Wait()
	// 600 ms at one request per 50 ms, one at once: about 13. Each missing version is one read
	// and one versions/latest.
	if got := cat.versionCalls.Load() + cat.latestCalls.Load(); got > 15 || got < 2 {
		t.Errorf("%d upstream requests in 600 ms against a budget of one per 50 ms", got)
	}
}

// countingLeases counts the ticks that ask for the lease.
type countingLeases struct {
	statusStore
	n *atomic.Int32
}

func (c *countingLeases) AcquireCPLease(ctx context.Context, name, holder string, ttl time.Duration) (bool, error) {
	c.n.Add(1)
	return c.statusStore.AcquireCPLease(ctx, name, holder, ttl)
}

func TestStatusRefusals(t *testing.T) {
	rg := newStatusRig(t, fresh())
	if w := serve(rg.cp, nil, http.MethodPost, "/api/mcp-catalog/status", ""); w.Code != http.StatusNotFound || errCode(t, w) != codeOff {
		t.Errorf("catalog off: %d %s", w.Code, w.Body.String())
	}
	rg.cp.refsDown = true
	if w := rg.post(""); w.Code != http.StatusConflict || errCode(t, w) != "workspace_not_running" {
		t.Errorf("workspace stopped: %d %s", w.Code, w.Body.String())
	}
	rg.cp.member = false
	if w := rg.post(""); w.Code == http.StatusOK {
		t.Error("answered a non-member")
	}
}

// A snapshot that cannot be read is answered as pending until the next check replaces it.
func TestStatusUnreadableSnapshot(t *testing.T) {
	rg := newStatusRig(t, fresh())
	rg.add()
	key := store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0"}
	if err := rg.cp.st.RecordMCPCatalogCheck(context.Background(), key,
		store.MCPCatalogCheck{Snapshot: "{", StartedAt: rg.clock.UnixMilli(), At: rg.clock.UnixMilli(), NextAt: rg.clock.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	if r := rg.ask()[0]; r.State != refPending {
		t.Errorf("unreadable snapshot: %+v", r)
	}
}

// An add the Agent stored claims its version for the member, whatever the answer said, within
// the member's budget; a refused add claims nothing.
func TestAddClaimsTheVersion(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		full   bool
		row    bool
	}{
		"stored":                    {http.StatusOK, agentAdded, false, true},
		"stored, unreadable":        {http.StatusOK, `{}`, false, true},
		"refused":                   {http.StatusConflict, `{"error":{"code":"catalog_probe_inconclusive","message":"x"}}`, false, false},
		"stored, the budget is out": {http.StatusOK, agentAdded, true, false},
	} {
		cat := fresh(server(notionName, mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp"))
		rg := newStatusRig(t, cat)
		rg.cp.agent = agentAnswers(c.status, c.body)
		if c.full {
			keys := make([]store.MCPCatalogStatusKey, statusPerMembership)
			for i := range keys {
				keys[i] = store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: fmt.Sprintf("f%d.example/s", i), Version: "1"}
			}
			if _, _, err := rg.cp.st.ClaimMCPCatalogStatus(context.Background(), "m1", rg.cp.tenant.ID, keys, 1, 0, statusBudget); err != nil {
				t.Fatal(err)
			}
		}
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
		// The add's evidence is recorded whatever the claim: once the Agent's list frees the
		// budget (none of the fillers is listed), the stored definition is claimed on it.
		rg.cp.refs = []CatalogRef{notionRef()}
		want := refPending
		if c.status != http.StatusOK {
			want = refUntracked
		}
		if r := rg.ask()[0]; r.State != want {
			t.Errorf("%s: answered %+v", name, r)
		}
	}
}

// The day's capacity, at the production budget and with a slow upstream: a full table needs at
// most three requests a row.
func TestStatusCapacityCoversTheTableDaily(t *testing.T) {
	need := 3 * statusMaxRows
	if perDay := int(float64(statusRate) * 24 * 3600); perDay < need {
		t.Errorf("the request budget allows %d a day; a full table needs %d", perDay, need)
	}
	if perDay := statusWorkers * int(24*time.Hour/(10*time.Second)); perDay < need {
		t.Errorf("at 10 s a request, %d workers make %d requests a day; a full table needs %d", statusWorkers, perDay, need)
	}
}

// A status read after the last whole check that is no longer active takes back the snapshot's
// Official or Publisher's own domain badge, as the search would not show it: the answer never
// pairs the version's current status with a verdict the status contradicts.
func TestStatusTakesBackAVerdictTheStatusContradicts(t *testing.T) {
	for name, c := range map[string]struct {
		verdict *mcpcatalog.Verdict
		status  mcpcatalog.RegistryStatus
		fail    func(*fakeCatalog)
	}{
		"official, deprecated, mcporigin fails":      {official(), mcpcatalog.StatusDeprecated, func(c *fakeCatalog) { c.originErr = errors.New("down") }},
		"official, unknown, versions/latest fails":   {official(), "unknown", func(c *fakeCatalog) { c.latestErr = errors.New("down") }},
		"own domain, deprecated, mcporigin fails":    {ownDomain(), mcpcatalog.StatusDeprecated, func(c *fakeCatalog) { c.originErr = errors.New("down") }},
		"own domain, unknown, versions/latest fails": {ownDomain(), "unknown", func(c *fakeCatalog) { c.latestErr = errors.New("down") }},
	} {
		cat := fresh(version("1.0.0", mcpcatalog.StatusActive, c.verdict, notionURL))
		cat.latest = map[string]string{notionName: "1.0.0"}
		rg := newStatusRig(t, cat)
		rg.add()
		rg.check()
		before := rg.ask()[0]
		if before.Badge == nil || (before.Badge.Kind != string(mcpcatalog.BadgeOfficial) && before.Badge.Kind != string(mcpcatalog.BadgePublisherOwnDomain)) {
			t.Fatalf("%s: before: %+v", name, before)
		}
		changed := version("1.0.0", c.status, c.verdict, notionURL)
		cat.servers[notionName+"@1.0.0"] = changed.Server
		c.fail(cat)
		rg.clock = rg.clock.Add(statusCheckEvery)
		rg.check()
		r := rg.ask()[0]
		if r.Status != string(c.status) || r.CheckedAt == nil || !r.CheckedAt.Equal(*before.CheckedAt) {
			t.Fatalf("%s: the status was not read alone: %+v", name, r)
		}
		if r.Badge == nil || r.Badge.Kind != string(mcpcatalog.BadgeNotJudged) || r.Remote == nil ||
			r.Remote.Badge.Kind != string(mcpcatalog.BadgeNotJudged) || r.Remote.VerdictAt != nil || r.Remote.OriginURL != "" ||
			r.Issuer != string(mcpcatalog.IssuerNotCompared) {
			t.Errorf("%s: %+v remote %+v", name, r, r.Remote)
		}
	}
}

// What a check read is dated when its exact read was sent. A member who claims the version while
// the check is under way is shown none of it, and the row stays due for a check of their own.
func TestStatusDatesReadsWhenTheyStarted(t *testing.T) {
	cat := fresh(version("1.0.0", mcpcatalog.StatusDeleted, official(), notionURL))
	cat.latest = map[string]string{notionName: "1.0.0"}
	rg := newStatusRig(t, cat)
	rg.cp.membership = "m-a"
	rg.add()
	cat.onVersion = func() {
		cat.onVersion = nil
		rg.clock = rg.clock.Add(time.Minute)
		rg.cp.membership = "m-b"
		rg.add()
		rg.clock = rg.clock.Add(time.Minute)
	}
	start := rg.clock
	rg.check()
	ended := rg.clock
	if r := rg.ask()[0]; r.State != refPending || r.Status != "" || r.StatusAt != nil || r.Badge != nil {
		t.Errorf("m-b, claimed while the check ran: %+v", r)
	}
	rg.cp.membership = "m-a"
	if r := rg.ask()[0]; r.State != refChecked || !r.CheckedAt.Equal(start) || !r.StatusAt.Equal(start) {
		t.Errorf("m-a: %+v", r)
	}
	if row, _ := rg.row(notionName, "1.0.0"); row.NextAt != ended.UnixMilli() || row.AttemptAt != ended.UnixMilli() {
		t.Errorf("the row is not due for m-b's check: %+v", row)
	}
	rg.check()
	rg.cp.membership = "m-b"
	if r := rg.ask()[0]; r.State != refChecked || r.Status != "deleted" {
		t.Errorf("m-b after a check of their own: %+v", r)
	}
	if row, _ := rg.row(notionName, "1.0.0"); row.NextAt != rg.clock.Add(statusCheckEvery).UnixMilli() {
		t.Errorf("after the check every claim can see: %+v", row)
	}
}

// A list read before a claim was made or renewed does not release it, whichever order the
// answers come back in: an add that finished while the list was read keeps its claim.
func TestStatusKeepsClaimsMadeAfterTheList(t *testing.T) {
	cat := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL))
	rg := newStatusRig(t, cat)
	newer := notionRef()
	newer.ID, newer.Version = "mcp-2", "2.0.0"
	for name, before := range map[string]bool{"a new add": false, "an add again of a held version": true} {
		rg.cp.refs = []CatalogRef{notionRef(), newer}
		if before {
			rg.add()
		}
		rg.cp.refs = []CatalogRef{notionRef()}
		rg.add()
		rg.clock = rg.clock.Add(time.Hour)
		var addedAt int64
		// The clock stands still: lists are ordered by their generation, not by time.
		rg.cp.onRefs = func() {
			rg.cp.onRefs = nil
			rg.cp.refs = []CatalogRef{newer}
			rg.add()
			addedAt = rg.claimedAt("notion.com/mcp", "2.0.0")
			rg.cp.refs = []CatalogRef{notionRef()}
		}
		rg.ask()
		if got := rg.claimedAt(notionName, "2.0.0"); got == 0 || got != addedAt {
			t.Errorf("%s: released by a list read before it (claimed at %d, now %d)", name, addedAt, got)
		}
		rg.clock = rg.clock.Add(time.Hour)
		rg.ask()
		if got := rg.claimedAt(notionName, "2.0.0"); got != 0 {
			t.Errorf("%s: not released by a list read after it (claimed at %d)", name, got)
		}
	}
}

// A claim whose row went is answered pending, its row made again due at once, and the checker
// woken for it.
func TestStatusRestoresAClaimsRow(t *testing.T) {
	rg := newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL)))
	rg.add()
	rg.check()
	woken(rg.chk)
	if _, err := rg.cp.st.DB().ExecContext(context.Background(), `DELETE FROM mcp_catalog_status`); err != nil {
		t.Fatal(err)
	}
	rg.clock = rg.clock.Add(time.Minute)
	if r := rg.ask()[0]; r.State != refPending || r.CheckedAt != nil {
		t.Errorf("a claim without its row: %+v", r)
	}
	if row, ok := rg.row(notionName, "1.0.0"); !ok || row.NextAt != rg.clock.UnixMilli() {
		t.Errorf("the row was not made again: %+v %v", row, ok)
	}
	if !woken(rg.chk) {
		t.Error("the checker was not woken for the row made again")
	}
	rg.ask()
	if woken(rg.chk) {
		t.Error("asking again woke the checker")
	}
}

// The add's record, not the claim, is the evidence: a definition whose claim lapsed after 30
// days unlisted is claimed again when its Agent lists it, without an add again, and checked.
// Another member's add of the version, or the member's add of another version, is no evidence.
func TestStatusTracksAnAddAgainAfterItsClaimLapsed(t *testing.T) {
	cat := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, official(), notionURL))
	rg := newStatusRig(t, cat)
	rg.add()
	rg.check()
	first := rg.claimedAt(notionName, "1.0.0")
	rg.clock = rg.clock.Add(statusClaimWindow + 24*time.Hour)
	rg.check()
	if _, ok := rg.row(notionName, "1.0.0"); ok || rg.claimedAt(notionName, "1.0.0") != 0 {
		t.Fatal("the claim and its row outlived 31 days unlisted")
	}
	woken(rg.chk)
	if r := rg.ask()[0]; r.State != refPending || !woken(rg.chk) {
		t.Errorf("listed again after 31 days: %+v", r)
	}
	if got := rg.claimedAt(notionName, "1.0.0"); got <= first {
		t.Errorf("claimed at %d, first at %d", got, first)
	}
	rg.check()
	if r := rg.ask()[0]; r.State != refChecked || r.Badge.Kind != string(mcpcatalog.BadgeOfficial) {
		t.Errorf("checked again: %+v", r)
	}

	// No evidence: another member added it, or the member added another version, or this one
	// from another registry.
	other := newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL)))
	other.cp.membership = "m2"
	other.add()
	other.cp.membership = ""
	other.evidence(store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "0.9.0"})
	other.evidence(store.MCPCatalogStatusKey{Registry: "https://registry.example", Name: notionName, Version: "1.0.0"})
	if r := other.ask()[0]; r.State != refUntracked {
		t.Errorf("without the member's own add of the version: %+v", r)
	}
}

// The evidence names the registry. After the catalog moves to another registry, an add made
// from the old one is no evidence for the same name and version in the new one: the Agent
// saying the definition is from the new registry claims nothing and reads nothing.
func TestStatusEvidenceIsBoundToTheRegistry(t *testing.T) {
	cat := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL))
	rg := newStatusRig(t, cat)
	rg.evidence(store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0"})
	const moved = "https://registry.example"
	cat.registry = moved
	ref := notionRef()
	ref.Registry = moved
	rg.cp.refs = []CatalogRef{ref}
	if r := rg.ask()[0]; r.State != refUntracked {
		t.Errorf("an add from the old registry claimed the new one's version: %+v", r)
	}
	rg.check()
	if _, ok := rowOf(t, rg.cp.st, store.MCPCatalogStatusKey{Registry: moved, Name: notionName, Version: "1.0.0"}); ok || cat.versionCalls.Load() != 0 {
		t.Errorf("a row (%v) or a read (%d) for the new registry's version", ok, cat.versionCalls.Load())
	}
	// An add from the new registry is.
	rg.add()
	if r := rg.ask()[0]; r.State != refPending {
		t.Errorf("an add from the new registry: %+v", r)
	}
}

// An old definition's add is found however many adds the member made since: the evidence is
// looked up by key, not read from the newest few.
func TestStatusFindsAnOldAddBehindManyNewerOnes(t *testing.T) {
	rg := newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL)))
	rg.add()
	rg.check()
	for i := 0; i < 1500; i++ {
		rg.clock = rg.clock.Add(time.Second)
		rg.evidence(store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: fmt.Sprintf("n%d.example/s", i), Version: "1"})
	}
	rg.clock = rg.clock.Add(statusClaimWindow + 24*time.Hour)
	rg.check()
	if rg.claimedAt(notionName, "1.0.0") != 0 {
		t.Fatal("the claim outlived 31 days unlisted")
	}
	// A reference nobody added, listed first, does not take the lookup from it.
	forged := notionRef()
	forged.ID, forged.Name = "mcp-x", "forged.example/s"
	rg.cp.refs = []CatalogRef{forged, notionRef()}
	if r := rg.ask(); r[0].State != refUntracked || r[1].State != refPending {
		t.Errorf("the old definition after 1,500 newer adds: %+v", r)
	}
}

// However many references with no add on record come first (definitions from before the
// evidence was kept, hand-written ones), an added definition after them is claimed while the
// membership has a free place.
func TestStatusFindsAnAddBehindManyUnaddedReferences(t *testing.T) {
	rg := newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL)))
	rg.add()
	rg.clock = rg.clock.Add(statusClaimWindow + 24*time.Hour)
	rg.check()
	if rg.claimedAt(notionName, "1.0.0") != 0 {
		t.Fatal("the claim outlived 31 days unlisted")
	}
	var refs []CatalogRef
	for i := 0; i < 2500; i++ {
		r := notionRef()
		r.ID, r.Name = fmt.Sprintf("mcp-u%d", i), fmt.Sprintf("u%d.example/s", i)
		refs = append(refs, r)
	}
	rg.cp.refs = append(refs, notionRef())
	got := rg.ask()
	if last := got[len(got)-1]; last.State != refPending {
		t.Errorf("the added definition after 2,500 unadded references: %+v", last)
	}
	for _, r := range got[:len(got)-1] {
		if r.State != refUntracked {
			t.Fatalf("an unadded reference: %+v", r)
		}
	}
}

// A membership whose every place is taken by listed claims looks up no evidence at all.
func TestStatusLooksUpNoEvidenceWithNoFreePlace(t *testing.T) {
	rg := newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL)))
	var refs []CatalogRef
	for i := 0; i < statusPerMembership; i++ {
		r := notionRef()
		r.ID, r.Name = fmt.Sprintf("mcp-f%d", i), fmt.Sprintf("f%d.example/s", i)
		refs = append(refs, r)
	}
	rg.cp.refs = refs
	rg.add()
	rg.cp.refs = append(refs, notionRef())
	rg.evidence(store.MCPCatalogStatusKey{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0"})
	ps := &pausingStore{Store: rg.cp.st}
	rg.cp.store = ps
	looked := false
	ps.onAdded = func() { looked = true }
	if r := rg.ask(); r[len(r)-1].State != refUntracked || looked {
		t.Errorf("with every place taken: answered %+v, looked up evidence %v", r[len(r)-1], looked)
	}
}

// pausingStore runs onAdded once, when the status looks up the add evidence: after the list
// was read and its claims renewed, before anything is claimed.
type pausingStore struct {
	store.Store
	onAdded func()
}

func (p *pausingStore) MCPCatalogAdded(ctx context.Context, tenantID, actorID string, keys []store.MCPCatalogStatusKey, want int) (map[store.MCPCatalogStatusKey]bool, error) {
	if f := p.onAdded; f != nil {
		p.onAdded = nil
		f()
	}
	return p.Store.MCPCatalogAdded(ctx, tenantID, actorID, keys, want)
}

// A list that finishes after a newer one never claims what the newer one found gone: list A
// saw the definition with no claim; list B, asked for later, saw it deleted and finished; A's
// claim from the evidence then makes nothing. The clock stands still throughout, as it can for
// two lists begun in the same millisecond or on Control Planes whose clocks differ.
func TestStatusALateListClaimsNothingANewerOneFoundGone(t *testing.T) {
	rg := newStatusRig(t, fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, nil, notionURL)))
	rg.add()
	rg.clock = rg.clock.Add(statusClaimWindow + 24*time.Hour)
	rg.check()
	ps := &pausingStore{Store: rg.cp.st}
	rg.cp.store = ps
	var b []refStatusWire
	ps.onAdded = func() {
		refs := rg.cp.refs
		rg.cp.refs = nil
		b = rg.ask()
		rg.cp.refs = refs
	}
	a := rg.ask()
	if len(b) != 0 || a[0].State != refUntracked {
		t.Errorf("list A answered %+v after list B answered %+v", a, b)
	}
	if got := rg.claimedAt(notionName, "1.0.0"); got != 0 {
		t.Errorf("the late list claimed the definition at %d", got)
	}
	// The next list that names it claims it.
	if r := rg.ask()[0]; r.State != refPending {
		t.Errorf("a newer list naming it: %+v", r)
	}
}

// A tenant definition distributed from the catalog is checked daily with no member's claim: the
// checker makes its version's row from the definition, reads it, and drops it once no definition
// names it. A member's Console does not see the row through it.
func TestStatusTracksTenantDefinitions(t *testing.T) {
	cat := fresh(version("1.0.0", mcpcatalog.StatusActive, nil, notionURL))
	rg := newStatusRig(t, cat)
	ctx := context.Background()
	row := store.MCPServerRow{ID: "tenant-notion", TenantID: rg.cp.tenant.ID, Name: "notion", Transport: "http", URL: notionURL,
		Enabled: true, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		Catalog: store.MCPServerCatalog{Registry: mcpcatalog.DefaultRegistryURL, Name: notionName, Version: "1.0.0",
			URL: notionURL, NoOAuth: true}}
	if err := rg.cp.st.CreateMCPServer(ctx, row); err != nil {
		t.Fatal(err)
	}
	rg.check()
	r, ok := rg.row(notionName, "1.0.0")
	if !ok || r.CheckedAt != rg.clock.UnixMilli() || r.Status != "active" || cat.versionCalls.Load() != 1 {
		t.Fatalf("the tenant definition's version: %+v %v, reads %d", r, ok, cat.versionCalls.Load())
	}
	if got := rg.ask()[0]; got.State != refUntracked {
		t.Errorf("the member sees the tenant's row without a claim of their own: %+v", got)
	}
	// Past the claims' window, with no claim at all, it is still there and still read.
	rg.clock = rg.clock.Add(statusClaimWindow + time.Hour)
	rg.check()
	if _, ok := rg.row(notionName, "1.0.0"); !ok || cat.versionCalls.Load() != 2 {
		t.Fatalf("a row a tenant definition names was pruned or not read: %v, reads %d", ok, cat.versionCalls.Load())
	}
	if err := rg.cp.st.DeleteMCPServer(ctx, rg.cp.tenant.ID, row.ID); err != nil {
		t.Fatal(err)
	}
	rg.check()
	if _, ok := rg.row(notionName, "1.0.0"); ok {
		t.Fatal("the row outlived the last definition naming it")
	}
}
