package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/releasenotice"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// fakeDist stands in for github.com: it serves the one `releases/latest` redirect and
// counts every hit, so a test can prove the lookup did NOT go out.
type fakeDist struct {
	srv  *httptest.Server
	hits atomic.Int64
}

func newFakeDist(t *testing.T, location string) *fakeDist {
	t.Helper()
	f := &fakeDist{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		if r.URL.Path != "/k-k1/agent-fleet-dist/releases/latest" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// profiledFactory declares a cost profile, as every shipped factory does; the zero
// stubFactory declares none.
type profiledFactory struct {
	stubFactory
	runtimeName string
}

func (f profiledFactory) CostProfile() runtime.CostProfile {
	return runtime.CostProfile{Runtime: f.runtimeName}
}

func (f *fakeDist) cache() *releasenotice.Cache {
	c := releasenotice.New(f.srv.URL, releasenotice.DefaultRepo)
	c.Spawn = func(fn func()) { fn() }
	return c
}

// --- the route -------------------------------------------------------------------------

type releaseNoticeFixture struct {
	mux  *http.ServeMux
	dist *fakeDist
	st   *store.SQL
	mgr  *manager
}

// newReleaseNoticeFixture serves the route table against a fake distribution repository
// that has v0.55.0. buildVersion is restored by the cleanup, so these tests are serial.
func newReleaseNoticeFixture(t *testing.T, current string) *releaseNoticeFixture {
	t.Helper()
	old := buildVersion
	buildVersion = current
	t.Cleanup(func() { buildVersion = old })

	st, mgr, _, _, _ := networkFixture(t)
	mgr.rtFactory = profiledFactory{runtimeName: "local"}
	ctx := context.Background()
	if _, err := st.UpsertIdentity(ctx, "root@acme.co.jp", "root-acme-co-jp", "super_admin"); err != nil {
		t.Fatal(err)
	}
	dist := newFakeDist(t, "/k-k1/agent-fleet-dist/releases/tag/v0.55.0")
	a := releaseNoticeAPI{memberAuth{mgr}, dist.cache()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/admin/release-notice", a.withSuperAdmin(a.noticeGet))
	mux.HandleFunc("PUT /api/admin/release-notice", a.withSuperAdmin(a.noticePut))
	return &releaseNoticeFixture{mux: mux, dist: dist, st: st, mgr: mgr}
}

func (f *releaseNoticeFixture) call(method, email, body string) (int, releaseNoticeWire) {
	r := httptest.NewRequest(method, "/api/admin/release-notice", strings.NewReader(body))
	r.Header.Set("X-Forwarded-Email", email)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, r)
	var w releaseNoticeWire
	_ = json.Unmarshal(rec.Body.Bytes(), &w)
	return rec.Code, w
}

const rnAdmin = "root@acme.co.jp"

func TestReleaseNoticeShowsANewerReleaseToTheDeploymentAdminOnly(t *testing.T) {
	f := newReleaseNoticeFixture(t, "0.54.0")
	for _, email := range []string{"yamada@acme.co.jp", "boss@acme.co.jp"} {
		if code, _ := f.call("GET", email, ""); code != http.StatusForbidden {
			t.Errorf("GET by %s = %d, want 403", email, code)
		}
		if code, _ := f.call("PUT", email, `{"enabled":false}`); code != http.StatusForbidden {
			t.Errorf("PUT by %s = %d, want 403", email, code)
		}
	}
	if f.dist.hits.Load() != 0 {
		t.Fatalf("a refused caller started %d lookups", f.dist.hits.Load())
	}
	code, w := f.call("GET", rnAdmin, "")
	if code != http.StatusOK {
		t.Fatalf("GET by the deployment admin = %d - the refusals above prove nothing", code)
	}
	if !w.Enabled || w.Target != "compose" || w.Current != "0.54.0" || w.Latest != "0.55.0" ||
		w.URL != f.dist.srv.URL+"/k-k1/agent-fleet-dist/releases/tag/v0.55.0" {
		t.Errorf("one release behind = %+v", w)
	}
}

func TestReleaseNoticeIsQuietWhenCurrentOrADevBuild(t *testing.T) {
	for _, cur := range []string{"0.55.0", "0.56.0", "dev"} {
		f := newReleaseNoticeFixture(t, cur)
		code, w := f.call("GET", rnAdmin, "")
		if code != http.StatusOK || w.Latest != "" || w.URL != "" {
			t.Errorf("running %q: %d %+v, want no notice", cur, code, w)
		}
	}
}

// Off means no outbound request at all, not "asked and hid the answer", and it is stored
// and audited. Turning it back on makes the notice appear.
func TestReleaseNoticeSwitchOffStopsTheLookup(t *testing.T) {
	f := newReleaseNoticeFixture(t, "0.54.0")
	code, w := f.call("PUT", rnAdmin, `{"enabled":false}`)
	if code != http.StatusOK || w.Enabled || w.Latest != "" {
		t.Fatalf("PUT off = %d %+v", code, w)
	}
	for i := 0; i < 3; i++ {
		if _, w := f.call("GET", rnAdmin, ""); w.Enabled || w.Latest != "" {
			t.Fatalf("with the switch off: %+v", w)
		}
	}
	if f.dist.hits.Load() != 0 {
		t.Fatalf("lookups with the switch off = %d, want 0", f.dist.hits.Load())
	}
	if v, _ := f.st.GetSetting(context.Background(), releaseNoticeSettingKey); v != "off" {
		t.Errorf("stored = %q, want off", v)
	}
	if code, w := f.call("PUT", rnAdmin, `{"enabled":true}`); code != http.StatusOK || !w.Enabled || w.Latest != "0.55.0" {
		t.Errorf("PUT on = %d %+v, want the notice back", code, w)
	}
}

// A GET that read the switch as on and then lost the race to a PUT turning it off must not
// dial: the refresh re-reads the switch itself. The hook stands in for that PUT, landing
// between the GET's read and the refresh.
func TestReleaseNoticeRefreshRereadsTheSwitchBeforeDialling(t *testing.T) {
	f := newReleaseNoticeFixture(t, "0.54.0")
	racing := f.dist.cache()
	racing.Spawn = func(run func()) {
		if err := f.st.SetSetting(context.Background(), releaseNoticeSettingKey, "off"); err != nil {
			t.Error(err)
		}
		run()
	}
	a := releaseNoticeAPI{memberAuth{f.mgr}, racing}
	w, err := a.noticeNow(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.dist.hits.Load() != 0 {
		t.Fatalf("the refresh dialled %d times after the switch went off", f.dist.hits.Load())
	}
	if w.Latest != "" {
		t.Errorf("answer = %+v, want no notice", w)
	}
	// The vetoed refresh never looked, so turning the switch back on is enough for the
	// next read to start one.
	if err := f.st.SetSetting(context.Background(), releaseNoticeSettingKey, "on"); err != nil {
		t.Fatal(err)
	}
	racing.Spawn = func(run func()) { run() }
	if _, err := a.noticeNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.dist.hits.Load() != 1 {
		t.Errorf("lookups after switching back on = %d, want 1", f.dist.hits.Load())
	}
}

// The refresh runs after the request that started it has been answered, so its check must
// use the refresh's own context: one captured from the request would be cancelled by then
// and veto every lookup.
func TestReleaseNoticeRefreshCheckOutlivesTheRequest(t *testing.T) {
	f := newReleaseNoticeFixture(t, "0.54.0")
	late := f.dist.cache()
	var run func()
	late.Spawn = func(fn func()) { run = fn }
	a := releaseNoticeAPI{memberAuth{f.mgr}, late}
	reqCtx, cancel := context.WithCancel(context.Background())
	if _, err := a.noticeNow(reqCtx); err != nil {
		t.Fatal(err)
	}
	cancel() // the handler has returned
	if run == nil {
		t.Fatal("no refresh was started")
	}
	run()
	if f.dist.hits.Load() != 1 {
		t.Fatalf("lookups = %d after the request ended, want 1", f.dist.hits.Load())
	}
	if w, err := a.noticeNow(context.Background()); err != nil || w.Latest != "0.55.0" {
		t.Errorf("next read = %+v, %v; want 0.55.0", w, err)
	}
}

// A factory that declares no cost profile is not Compose: the notice names an upgrade path,
// and guessing one for a runtime nobody mapped sends the administrator to the wrong runbook.
func TestReleaseNoticeIsQuietForAFactoryWithoutAProfile(t *testing.T) {
	for name, factory := range map[string]runtime.RuntimeFactory{
		"no declaration":    stubFactory{},
		"a name not mapped": profiledFactory{runtimeName: "something-new"},
		"nil factory":       nil,
	} {
		f := newReleaseNoticeFixture(t, "0.54.0")
		f.mgr.rtFactory = factory
		code, w := f.call("GET", rnAdmin, "")
		if code != http.StatusOK || w.Target != "" || w.Latest != "" {
			t.Errorf("%s: %d %+v, want no target and no notice", name, code, w)
		}
		if f.dist.hits.Load() != 0 {
			t.Errorf("%s: %d lookups", name, f.dist.hits.Load())
		}
	}
}

func TestReleaseNoticePutRejectsABodyWithoutTheSwitch(t *testing.T) {
	f := newReleaseNoticeFixture(t, "0.54.0")
	for _, body := range []string{``, `{}`, `{"enabled":"yes"}`} {
		if code, _ := f.call("PUT", rnAdmin, body); code != http.StatusBadRequest {
			t.Errorf("PUT %q = %d, want 400", body, code)
		}
	}
	if v, _ := f.st.GetSetting(context.Background(), releaseNoticeSettingKey); v != "" {
		t.Errorf("a refused body stored %q", v)
	}
}

// Native keeps the launcher's own flow: the notice adds nothing there, and no lookup is made.
func TestReleaseNoticeStaysOffOnNative(t *testing.T) {
	t.Setenv("AF_SELF_LINK", filepath.Join(t.TempDir(), "af"))
	f := newReleaseNoticeFixture(t, "0.54.0")
	code, w := f.call("GET", rnAdmin, "")
	if code != http.StatusOK || w.Latest != "" || w.Target != "" {
		t.Fatalf("native: %d %+v", code, w)
	}
	if f.dist.hits.Load() != 0 {
		t.Fatalf("native made %d lookups", f.dist.hits.Load())
	}
}

func TestReleaseNoticePutIsAudited(t *testing.T) {
	f := newReleaseNoticeFixture(t, "0.54.0")
	if code, _ := f.call("PUT", rnAdmin, `{"enabled":false}`); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	rows, err := f.st.ListAuditByTenant(context.Background(), "", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Action == "release_notice.set" && r.Target == "off" && r.ActorID != "" {
			return
		}
	}
	t.Errorf("no release_notice.set audit row among %+v", rows)
}

// The audit row and the switch are one transaction: a row that cannot be written leaves the
// switch where it was and answers 503 audit_unavailable. (That a switch which cannot be written
// leaves no row is proved at the store: TestSetSettingAuditedRollsTheAuditBackWhenTheSettingFails.)
func TestReleaseNoticePutWritesTheSwitchAndTheAuditRowTogether(t *testing.T) {
	f := newReleaseNoticeFixture(t, "0.54.0")
	ctx := context.Background()
	if err := f.st.InsertAudit(ctx, store.AuditLog{ID: "taken", ActorKind: "admin", Action: "seed", At: store.NowTS()}); err != nil {
		t.Fatal(err)
	}
	f.mgr.store = &auditCollidingStore{Store: f.mgr.store, id: "taken"}
	r := httptest.NewRequest("PUT", "/api/admin/release-notice", strings.NewReader(`{"enabled":false}`))
	r.Header.Set("X-Forwarded-Email", rnAdmin)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, r)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), errCodeAuditUnavailable) {
		t.Fatalf("PUT with the audit row refused = %d %s, want 503 %s", rec.Code, rec.Body, errCodeAuditUnavailable)
	}
	if v, _ := f.st.GetSetting(ctx, releaseNoticeSettingKey); v != "" {
		t.Errorf("the switch moved to %q without its audit row", v)
	}
	rows, err := f.st.ListAuditByTenant(ctx, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Action == "release_notice.set" {
			t.Errorf("an audit row for a change that did not happen: %+v", r)
		}
	}
}

// A fault of the setting itself is a 500, not "audit unavailable".
func TestReleaseNoticePutAnswers500WhenTheSettingCannotBeWritten(t *testing.T) {
	f := newReleaseNoticeFixture(t, "0.54.0")
	f.mgr.store = &failingAuditedStore{Store: f.mgr.store}
	r := httptest.NewRequest("PUT", "/api/admin/release-notice", strings.NewReader(`{"enabled":false}`))
	r.Header.Set("X-Forwarded-Email", rnAdmin)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, r)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), errCodeAuditUnavailable) {
		t.Errorf("PUT with the setting down = %d %s, want 500 and not %s", rec.Code, rec.Body, errCodeAuditUnavailable)
	}
}

type failingAuditedStore struct{ store.Store }

func (failingAuditedStore) SetSettingAudited(context.Context, string, string, store.AuditLog) error {
	return errors.New("settings down")
}

// auditCollidingStore gives the audit row an id that is already taken, so the real store's
// insert fails inside its real transaction.
type auditCollidingStore struct {
	store.Store
	id string
}

func (c *auditCollidingStore) SetSettingAudited(ctx context.Context, key, value string, a store.AuditLog) error {
	a.ID = c.id
	return c.Store.SetSettingAudited(ctx, key, value, a)
}

// The routes as buildMux registers them, not as the fixture above re-registers them: a
// member and a tenant admin are refused on both verbs, and nothing is looked up for them.
func TestReleaseNoticeRegisteredRoutesAreSuperAdminOnly(t *testing.T) {
	st, mgr, _, _, _ := networkFixture(t)
	ctx := context.Background()
	if _, err := st.UpsertIdentity(ctx, "root@acme.co.jp", "root-acme-co-jp", "super_admin"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerReleaseNoticeRoutes(mux, config{mgr: mgr})
	call := func(method, email, body string) int {
		r := httptest.NewRequest(method, "/api/admin/release-notice", strings.NewReader(body))
		r.Header.Set("X-Forwarded-Email", email)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		return rec.Code
	}
	for _, email := range []string{"yamada@acme.co.jp", "boss@acme.co.jp"} {
		if code := call("GET", email, ""); code != http.StatusForbidden {
			t.Errorf("GET by %s = %d, want 403", email, code)
		}
		if code := call("PUT", email, `{"enabled":false}`); code != http.StatusForbidden {
			t.Errorf("PUT by %s = %d, want 403", email, code)
		}
	}
	if v, _ := st.GetSetting(ctx, releaseNoticeSettingKey); v != "" {
		t.Fatalf("a refused caller stored %q", v)
	}
	if code := call("PUT", "root@acme.co.jp", `{"enabled":false}`); code != http.StatusOK {
		t.Fatalf("PUT by the super admin = %d - the refusals above prove nothing", code)
	}
}
