package egresssrv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func TestEgressPolicy(t *testing.T) {
	t.Parallel()
	p := newEgressPolicy(defaultEgressAllowlist)
	allow := []string{
		"api.anthropic.com",         // exact
		"claude.ai",                 // exact
		"console.anthropic.com",     // suffix .anthropic.com
		"github.com",                // exact + suffix
		"raw.githubusercontent.com", // suffix
		"codeload.github.com",       // suffix .github.com
		"gitlab.com",                // exact
		"registry.npmjs.org",        // exact
		"files.pythonhosted.org",    // exact
		"API.ANTHROPIC.COM",         // case-insensitive
		"api.anthropic.com.",        // trailing FQDN dot
	}
	for _, h := range allow {
		if !p.Allows(h) {
			t.Errorf("expected allow: %s", h)
		}
	}
	deny := []string{"paste.ee", "evil.com", "anthropic.com.attacker.net", "notgithub.com", "notgitlab.com", "pages.gitlab.com", ""}
	for _, h := range deny {
		if p.Allows(h) {
			t.Errorf("expected deny: %s", h)
		}
	}

	// A custom allowlist with a wildcard entry.
	c := newEgressPolicy([]string{"*.internal.example", "one.host", "# comment", ""})
	for _, h := range []string{"a.internal.example", "internal.example", "one.host"} {
		if !c.Allows(h) {
			t.Errorf("custom expected allow: %s", h)
		}
	}
	if c.Allows("two.host") {
		t.Errorf("custom expected deny: two.host")
	}
}

func TestEgressBatcher(t *testing.T) {
	t.Parallel()
	b := newEgressBatcher("", "")
	b.add("api.anthropic.com", true)
	b.add("api.anthropic.com", true)
	b.add("paste.ee", false)
	evs, _ := b.drain()
	got := map[string]egressEvent{}
	for _, e := range evs {
		got[e.Host] = e
	}
	if got["api.anthropic.com"].Count != 2 || !got["api.anthropic.com"].Allowed {
		t.Fatalf("anthropic bucket: %+v", got["api.anthropic.com"])
	}
	if got["paste.ee"].Count != 1 || got["paste.ee"].Allowed {
		t.Fatalf("paste.ee bucket: %+v", got["paste.ee"])
	}
	if evs, d := b.drain(); evs != nil || d != 0 {
		t.Fatalf("drain should be empty after first drain")
	}
}

func TestEgressStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	day := "2026-07-05"
	mustRec := func(host string, allowed bool, n int) {
		if err := st.RecordEgress(ctx, day, host, allowed, n); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	mustRec("api.anthropic.com", true, 3)
	mustRec("api.anthropic.com", true, 2) // upsert += -> 5
	mustRec("paste.ee", false, 4)

	rows, err := st.ListEgress(ctx, "2026-07-01", 100)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	by := map[string]store.EgressStat{}
	for _, e := range rows {
		by[e.Host] = e
	}
	if by["api.anthropic.com"].Allowed != 5 || by["api.anthropic.com"].Blocked != 0 {
		t.Fatalf("anthropic stat: %+v", by["api.anthropic.com"])
	}
	if by["paste.ee"].Blocked != 4 || by["paste.ee"].Allowed != 0 {
		t.Fatalf("paste.ee stat: %+v", by["paste.ee"])
	}
	// Window excludes older days.
	if rows2, _ := st.ListEgress(ctx, "2026-08-01", 100); len(rows2) != 0 {
		t.Fatalf("future window should be empty, got %d", len(rows2))
	}
}

// API.ingest end-to-end: auth gate, aggregation, and a single deduped
// would-block audit row per host.
func TestEgressIngestHandler(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	eg := New(Options{Store: st, Token: "tok", Proxy: "proxy:3128", Dedup: &AuditDedup{}})
	body := `{"events":[{"host":"api.anthropic.com","allowed":true,"count":3},` +
		`{"host":"paste.ee","allowed":false,"count":2},{"host":"paste.ee","allowed":false,"count":1}]}`

	w0 := httptest.NewRecorder()
	eg.Ingest(w0, httptest.NewRequest("POST", "/internal/egress", strings.NewReader(body)))
	if w0.Code != 401 {
		t.Fatalf("unauthorized: want 401 got %d", w0.Code)
	}

	r := httptest.NewRequest("POST", "/internal/egress", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	eg.Ingest(w, r)
	if w.Code != 204 {
		t.Fatalf("authorized: want 204 got %d", w.Code)
	}
	stats, _ := st.ListEgress(ctx, "2000-01-01", 100)
	by := map[string]store.EgressStat{}
	for _, e := range stats {
		by[e.Host] = e
	}
	if by["api.anthropic.com"].Allowed != 3 {
		t.Fatalf("anthropic allowed: %+v", by["api.anthropic.com"])
	}
	if by["paste.ee"].Blocked != 3 {
		t.Fatalf("paste.ee blocked: %+v", by["paste.ee"])
	}
	al, _ := st.ListAuditByTenant(ctx, "", 100)
	n := 0
	for _, a := range al {
		if a.Action == "egress.observe" && a.Target == "paste.ee" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("want 1 deduped egress.observe for paste.ee, got %d", n)
	}
}

func TestAllowlistStore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	add := func(entry, state string) string {
		id := store.NewID()
		if err := st.AddAllowlist(ctx, store.AllowlistEntry{
			ID: id, Entry: entry, State: state, AddedBy: "op@x", AddedAt: store.NowTS(),
		}); err != nil {
			t.Fatalf("add: %v", err)
		}
		return id
	}
	add("registry.internal", "active")
	pid := add("proposed.host", "proposed")

	// EffectiveAllowlist returns only active entries.
	eff, _ := st.EffectiveAllowlist(ctx)
	if len(eff) != 1 || eff[0] != "registry.internal" {
		t.Fatalf("effective: %+v", eff)
	}
	// Approve the proposed one -> now effective.
	if err := st.SetAllowlistState(ctx, pid, "active"); err != nil {
		t.Fatalf("setstate: %v", err)
	}
	eff2, _ := st.EffectiveAllowlist(ctx)
	if len(eff2) != 2 {
		t.Fatalf("effective after approve: %+v", eff2)
	}
	// List filtered by state.
	prop, _ := st.ListAllowlist(ctx, "proposed", 100)
	if len(prop) != 0 {
		t.Fatalf("no proposed should remain, got %d", len(prop))
	}

	// Settings kv.
	if v, _ := st.GetSetting(ctx, "egress_mode"); v != "" {
		t.Fatalf("unset should be empty, got %q", v)
	}
	if err := st.SetSetting(ctx, "egress_mode", "enforce"); err != nil {
		t.Fatalf("setsetting: %v", err)
	}
	if v, _ := st.GetSetting(ctx, "egress_mode"); v != "enforce" {
		t.Fatalf("get after set: %q", v)
	}
	if err := st.SetSetting(ctx, "egress_mode", "log-only"); err != nil { // upsert
		t.Fatalf("upsert: %v", err)
	}
	if v, _ := st.GetSetting(ctx, "egress_mode"); v != "log-only" {
		t.Fatalf("upsert value: %q", v)
	}
}

func TestEffectivePolicyEndpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	_ = st.AddAllowlist(ctx, store.AllowlistEntry{ID: store.NewID(), Entry: "extra.internal", State: "active", AddedAt: store.NowTS()})
	_ = st.SetSetting(ctx, "egress_mode", "enforce")
	eg := New(Options{Store: st, Token: "tok", Proxy: "proxy:3128"})

	entries, enforce := eg.effectivePolicy(ctx)
	if !enforce {
		t.Fatalf("enforce should be true")
	}
	seen := false
	for _, e := range entries {
		if e == "extra.internal" {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("effective policy missing db entry: %+v", entries)
	}
	if len(entries) <= len(defaultEgressAllowlist) {
		t.Fatalf("effective should include defaults + db entry")
	}

	// The proxy-facing endpoint requires the token.
	w0 := httptest.NewRecorder()
	eg.Policy(w0, httptest.NewRequest("GET", "/internal/egress/policy", nil))
	if w0.Code != 401 {
		t.Fatalf("no token: want 401 got %d", w0.Code)
	}
	r := httptest.NewRequest("GET", "/internal/egress/policy", nil)
	r.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	eg.Policy(w, r)
	if w.Code != 200 {
		t.Fatalf("with token: want 200 got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "extra.internal") || !strings.Contains(w.Body.String(), `"enforce":true`) {
		t.Fatalf("policy body: %s", w.Body.String())
	}
}

// The policy the gateway and the own proxy enforce must always admit the Control Plane's
// own hosts: a workspace reaches the CP through the egress path, so an allowlist
// without them cuts every workspace off from its CP the moment the mode is enforce.
func TestEgressPolicyAlwaysAdmitsCPHosts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	_ = st.SetSetting(ctx, "egress_mode", "enforce")
	eg := New(Options{Store: st, Token: "tok", Proxy: "proxy:3128",
		CPURLs: []string{"https://Console.Example.test", "http://af-cp.af.svc.cluster.local:8081"}})

	served := func() (allow []string, enforce bool) {
		t.Helper()
		r := httptest.NewRequest("GET", "/internal/egress/policy", nil)
		r.Header.Set("Authorization", "Bearer tok")
		w := httptest.NewRecorder()
		eg.Policy(w, r)
		var b struct {
			Allowlist []string `json:"allowlist"`
			Enforce   bool     `json:"enforce"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &b) != nil {
			t.Fatalf("policy: %d %s", w.Code, w.Body.String())
		}
		return b.Allowlist, b.Enforce
	}
	check := func(when string) {
		t.Helper()
		allow, enforce := served()
		if !enforce {
			t.Fatalf("%s: enforce should be true", when)
		}
		p := newEgressPolicy(allow)
		for _, h := range []string{"console.example.test", "af-cp.af.svc.cluster.local"} {
			if !p.Allows(h) {
				t.Errorf("%s: the served policy does not admit the CP host %s: %v", when, h, allow)
			}
		}
		// Only the CP's own hosts: enforce is not weakened for their neighbours.
		for _, h := range []string{"other.example.test", "example.test", "x.console.example.test",
			"console.example.test.evil", "evil.cluster.local", "x.af-cp.af.svc.cluster.local"} {
			if p.Allows(h) {
				t.Errorf("%s: the served policy admits %s, which is not a CP host", when, h)
			}
		}
	}
	check("empty admin allowlist")

	// An admin who adds the CP host and then retires it does not take it away.
	id := store.NewID()
	_ = st.AddAllowlist(ctx, store.AllowlistEntry{ID: id, Entry: "console.example.test", State: "active", AddedAt: store.NowTS()})
	if err := st.SetAllowlistState(ctx, id, "retired"); err != nil {
		t.Fatalf("retire: %v", err)
	}
	check("CP host retired by an admin")

	// The admin list shows them as built-in, apart from the product defaults.
	w := httptest.NewRecorder()
	eg.AllowlistList(w, httptest.NewRequest("GET", "/api/admin/egress/allowlist", nil), store.Identity{})
	var lb struct {
		Builtin []string `json:"builtin"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &lb); err != nil {
		t.Fatalf("allowlist list: %v", err)
	}
	if want := []string{"console.example.test", "af-cp.af.svc.cluster.local"}; !slices.Equal(lb.Builtin, want) {
		t.Fatalf("builtin = %v, want %v", lb.Builtin, want)
	}

	// No public base and no internal URL: nothing extra, and no empty entry.
	bare := New(Options{Store: st, Token: "tok", Proxy: "proxy:3128"})
	if hosts := bare.cpHosts(); len(hosts) != 0 {
		t.Fatalf("cpHosts without URLs = %v, want none", hosts)
	}
}

// Only a URL whose host is one plain name or IPv4 address becomes a built-in entry. Anything
// egressallow would read as a suffix ("*.x", ".x") would open every sibling for good, and a
// form the allow file cannot carry (a zone ID, an IPv4-mapped address) would be shown as
// allowed while the gateway drops it, so those are refused and reported instead. An IPv6
// literal is admitted in its canonical bare form (#2754).
func TestCPEgressHostsOnlyExactHosts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name             string
		public, internal string
		want, refused    []string
	}{
		{"trailing FQDN dot", "https://Console.Example.test.", "http://af-cp.af.svc.cluster.local.:8081/",
			[]string{"console.example.test", "af-cp.af.svc.cluster.local"}, nil},
		{"port and path dropped", "https://console.example.test:8443/cp", "",
			[]string{"console.example.test"}, nil},
		{"same host twice", "https://console.example.test", "http://CONSOLE.example.test.:8081",
			[]string{"console.example.test"}, nil},
		{"wildcard host", "https://*.example.test", "", nil, []string{"https://*.example.test"}},
		{"leading dot", "https://.example.test", "", nil, []string{"https://.example.test"}},
		{"IPv6 literal", "https://[2001:DB8:0:0:0:0:0:5]:8443/x", "http://10.0.1.5:8081",
			[]string{"2001:db8::5", "10.0.1.5"}, nil},
		{"IPv6 two spellings", "https://[2001:db8::5]", "http://[2001:0db8::0005]:8081",
			[]string{"2001:db8::5"}, nil},
		{"IPv6 zone ID", "https://[fe80::1%25eth0]", "", nil, []string{"https://[fe80::1%25eth0]"}},
		{"IPv6 IPv4-mapped", "https://[::ffff:10.0.1.5]", "", nil, []string{"https://[::ffff:10.0.1.5]"}},
		{"IPv6 loopback", "https://[::1]", "", nil, []string{"https://[::1]"}},
		{"not http", "ftp://console.example.test", "", nil, []string{"ftp://console.example.test"}},
		{"unset", "", "", nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, refused := CPHosts(c.public, c.internal)
			if !slices.Equal(got, c.want) || !slices.Equal(refused, c.refused) {
				t.Fatalf("CPHosts(%q, %q) = %v, refused %v; want %v, refused %v",
					c.public, c.internal, got, refused, c.want, c.refused)
			}
			p := newEgressPolicy(got)
			for _, h := range got {
				if !p.Allows(h) || !p.Allows(h+".") {
					t.Errorf("%s is not admitted by its own entry", h)
				}
			}
			for _, h := range []string{"other.example.test", "example.test", "x.console.example.test"} {
				if p.Allows(h) {
					t.Errorf("%s admitted by %v", h, got)
				}
			}
		})
	}
}

// A bracketed IPv6 literal is looked up in the same canonical form the built-in CP host
// entry is stored in, so two spellings of one address get the same verdict.
func TestNormalizeEgressHostCanonicalisesIPv6(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://[2001:DB8:0:0:0:0:0:5]:8443/x": "2001:db8::5",
		"[2001:db8::0005]":                      "2001:db8::5",
		"Example.test.":                         "example.test",
	} {
		if got := normalizeEgressHost(in); got != want {
			t.Errorf("normalizeEgressHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// TCP passthrough entries (ADR 0122, addendum 2026-11-05): validated on the way in, kept
// out of the HTTP allowlist the agent writes for Squid, and served in their own field.
func TestNormalizeEgressEntryTCP(t *testing.T) {
	t.Parallel()
	got, aerr := NormalizeEntry(" TCP:Git.Example.com.:22 ")
	if aerr != nil || got != "tcp:git.example.com:22" {
		t.Fatalf("got %q, %v", got, aerr)
	}
	for _, bad := range []string{"tcp:git.example.com:443", "tcp:git.example.com:3128", "tcp:.example.com:22",
		"tcp:git.example.com", "tcp:db.example.com:1000-3100", "tcp:169.254.169.254:80"} {
		if _, aerr := NormalizeEntry(bad); aerr == nil || aerr.Status != 400 {
			t.Errorf("%q accepted: %v", bad, aerr)
		}
	}
}

func TestPolicyEndpointServesTCPEntriesSeparately(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, e := range []string{"extra.internal", "tcp:git.example.com:22", "tcp:db.example.com:11000-11999"} {
		_ = st.AddAllowlist(ctx, store.AllowlistEntry{ID: store.NewID(), Entry: e, State: "active", AddedAt: store.NowTS()})
	}
	eg := New(Options{Store: st, Token: "tok", Proxy: "proxy:3128"})
	r := httptest.NewRequest("GET", "/internal/egress/policy", nil)
	r.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	eg.Policy(w, r)
	var body struct {
		Allowlist []string `json:"allowlist"`
		TCP       []struct {
			Host     string `json:"host"`
			From, To int
		} `json:"tcp"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(body.Allowlist, "extra.internal") {
		t.Errorf("allowlist: %v", body.Allowlist)
	}
	for _, e := range body.Allowlist {
		if strings.HasPrefix(e, "tcp:") {
			t.Errorf("tcp entry in the HTTP allowlist: %q", e)
		}
	}
	if len(body.TCP) != 2 || body.TCP[0].Host != "db.example.com" || body.TCP[0].From != 11000 || body.TCP[0].To != 11999 ||
		body.TCP[1].Host != "git.example.com" || body.TCP[1].From != 22 || body.TCP[1].To != 22 {
		t.Errorf("tcp: %+v (body %s)", body.TCP, w.Body.String())
	}

	// With none, the body has no tcp key: the bytes an older agent was served.
	st2, _ := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp2.db"))
	defer st2.Close()
	_ = st2.Migrate(ctx)
	w2 := httptest.NewRecorder()
	New(Options{Store: st2, Token: "tok", Proxy: "proxy:3128"}).Policy(w2, r)
	if strings.Contains(w2.Body.String(), `"tcp"`) {
		t.Errorf("tcp key without entries: %s", w2.Body.String())
	}
}

// A private tcp: entry stored before the grammar refused it is not shipped, is flagged in
// the admin list, and cannot be activated again.
func TestStoredPrivateTCPEntryIsFlaggedAndNotShipped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	liveID, oldID := store.NewID(), store.NewID()
	for _, e := range []store.AllowlistEntry{
		{ID: liveID, Entry: "tcp:203.0.113.7:2222", State: "active", AddedAt: "2026-01-02T00:00:00Z"},
		{ID: oldID, Entry: "tcp:10.0.0.5:2222", State: "active", AddedAt: "2026-01-01T00:00:00Z"},
	} {
		if err := st.AddAllowlist(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	eg := New(Options{Store: st, Token: "tok", Proxy: "proxy:3128"})

	pr := httptest.NewRequest("GET", "/internal/egress/policy", nil)
	pr.Header.Set("Authorization", "Bearer tok")
	pw := httptest.NewRecorder()
	eg.Policy(pw, pr)
	if strings.Contains(pw.Body.String(), "10.0.0.5") || !strings.Contains(pw.Body.String(), "203.0.113.7") {
		t.Errorf("policy body: %s", pw.Body.String())
	}

	lw := httptest.NewRecorder()
	eg.AllowlistList(lw, httptest.NewRequest("GET", "/api/admin/egress/allowlist", nil), store.Identity{})
	var list struct {
		Allowlist []map[string]any `json:"allowlist"`
	}
	if err := json.Unmarshal(lw.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	flagged := map[string]bool{}
	for _, row := range list.Allowlist {
		_, has := row["invalid_reason"]
		flagged[row["entry"].(string)] = has
	}
	if len(flagged) != 2 || !flagged["tcp:10.0.0.5:2222"] || flagged["tcp:203.0.113.7:2222"] {
		t.Errorf("invalid_reason flags: %v", flagged)
	}

	activate := func(api API, id string) int {
		req := httptest.NewRequest("POST", "/api/admin/egress/allowlist/"+id+"/state", strings.NewReader(`{"state":"active"}`))
		req.SetPathValue("id", id)
		w := httptest.NewRecorder()
		api.AllowlistState(w, req, store.Identity{})
		return w.Code
	}
	if err := st.SetAllowlistState(ctx, oldID, "retired"); err != nil {
		t.Fatal(err)
	}
	if code := activate(eg, oldID); code != 400 {
		t.Errorf("re-activating a private entry: status %d", code)
	}
	if code := activate(eg, liveID); code != 204 {
		t.Errorf("activating a valid entry: status %d", code)
	}

	// The check is by ID, not by a bounded listing: an old row below any list limit is found.
	for i := 0; i < 5100; i++ {
		if err := st.AddAllowlist(ctx, store.AllowlistEntry{ID: store.NewID(), Entry: fmt.Sprintf("h%d.example.com", i),
			State: "retired", AddedAt: "2026-06-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	if code := activate(eg, oldID); code != 400 {
		t.Errorf("re-activating a private entry beyond 5000 newer rows: status %d", code)
	}

	// A lookup failure fails the request instead of letting the transition through.
	failing := New(Options{Store: getFailsStore{st}, Token: "tok", Proxy: "proxy:3128"})
	if code := activate(failing, oldID); code != 500 {
		t.Errorf("lookup failure: status %d, want 500", code)
	}
	if rows, _ := st.ListAllowlist(ctx, "active", 10); len(rows) != 1 || rows[0].ID != liveID {
		t.Errorf("active rows after the refused transitions: %+v", rows)
	}
}

type getFailsStore struct{ store.Store }

func (getFailsStore) GetAllowlist(context.Context, string) (store.AllowlistEntry, bool, error) {
	return store.AllowlistEntry{}, false, errors.New("boom")
}
