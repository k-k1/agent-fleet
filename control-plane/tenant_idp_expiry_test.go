package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/auth"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The expiry date of a sign-in method's client secret on save (#7002), with the rules of
// TestTeamsSecretExpiryDate.
func TestTenantIdPSecretExpiryDate(t *testing.T) {
	st := p3Store(t)
	mgr := p4Manager(t, st)
	tn := seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")
	api := newTenantIdPAPI(mgr, nil)
	save := func(id, fields string) (tenantIdPBody, int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"entra","issuer":"https://login.microsoftonline.com/guid/v2.0",
			"client_id":"c","trust":"issuer","allowed_domains":"sub.co.jp"`+fields+`}`))
		r.SetPathValue("slug", "sub")
		r.SetPathValue("id", id)
		r.Header.Set("X-Forwarded-Email", "admin@sub.co.jp")
		w := httptest.NewRecorder()
		api.upsert(w, r)
		var out tenantIdPBody
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out, w.Code
	}
	inDays := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format("2006-01-02") }
	far, near, past := inDays(200), inDays(10), inDays(-10)

	for _, bad := range []string{past, "2027-13-01", "soon"} {
		if _, code := save("", `,"client_secret":"s1","secret_expires_on":"`+bad+`"`); code != http.StatusBadRequest {
			t.Errorf("a new secret expiring %q: %d", bad, code)
		}
	}
	out, code := save("", `,"client_secret":"s1","secret_expires_on":"`+far+`"`)
	if code != http.StatusOK || out.SecretExpiresOn == nil || *out.SecretExpiresOn != far || out.SecretState != "" || out.SecretRev == "" {
		t.Fatalf("create: %d %+v", code, out)
	}
	id, rev := out.ID, out.SecretRev
	if err := st.SetTenantIdPStatus(t.Context(), tn.ID, id, "active", "boss", store.NowTS(), store.NowTS()); err != nil {
		t.Fatal(err)
	}
	if out, _ = save(id, ``); out.SecretExpiresOn == nil || *out.SecretExpiresOn != far || out.SecretRev != rev {
		t.Fatalf("a save without the field: %+v", out)
	}
	if out, _ = save(id, `,"client_secret":"***","secret_rev":"`+rev+`","secret_expires_on":"`+near+`"`); out.SecretState != "soon" || out.SecretRev != rev || out.Status != "active" {
		t.Fatalf("a corrected date: %+v", out)
	}
	for _, r := range []string{`,"secret_rev":"another"`, ``} {
		if _, code := save(id, r+`,"secret_expires_on":"`+far+`"`); code != http.StatusConflict {
			t.Errorf("a date for %q: %d", r, code)
		}
	}
	if err := st.MarkTenantOAuthSecretRefused(t.Context(), tn.ID, store.SignInSecret(id), rev, store.NowTS()); err != nil {
		t.Fatal(err)
	}
	if out, _ = save(id, `,"secret_rev":"`+rev+`","secret_expires_on":"`+past+`"`); out.SecretState != "refused" {
		t.Fatalf("a refused secret that was kept: %+v", out)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.SetPathValue("slug", "sub")
	r.Header.Set("X-Forwarded-Email", "admin@sub.co.jp")
	w := httptest.NewRecorder()
	api.list(w, r)
	if !strings.Contains(w.Body.String(), `"secret_state":"refused"`) || !strings.Contains(w.Body.String(), `"secret_expires_on":"`+past+`"`) {
		t.Fatalf("list: %s", w.Body.String())
	}
	if out, _ = save(id, `,"secret_rev":"`+rev+`","secret_expires_on":""`); out.SecretExpiresOn != nil || out.SecretRev != rev {
		t.Fatalf("a cleared date: %+v", out)
	}
	if out, _ = save(id, `,"client_secret":"s2"`); out.SecretExpiresOn != nil || out.SecretState != "" || out.SecretRev == rev {
		t.Fatalf("a new secret without a date: %+v", out)
	}
	out, code = save(id, `,"kind":"github","allowed_orgs":"acme","client_secret":"s3","secret_expires_on":"`+near+`"`)
	if code != http.StatusOK || out.SecretExpiresOn != nil || out.SecretRev != "" || out.SecretState != "" {
		t.Fatalf("a GitHub app: %d %+v", code, out)
	}
}

// A sign-in, or a link, that Entra refuses because the method's secret has expired tells the tenant's
// administrators once, whatever date was entered. Another refusal tells nobody.
func TestExpiredSignInSecretTellsAdministrators(t *testing.T) {
	idp := newStubIdP(t, &stubIdP{tokenError: "invalid_client"})
	cfg, st := linkTestConfig(t, idp)
	tn := seedGitOAuthTenant(t, st, "sub", "admin@sub.co.jp")
	seedTenantIdP(t, st, tn.ID, "entra", "sub.co.jp", "active")
	rows, tenants, err := st.ListActiveTenantIdPs(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows: %+v %v", rows, err)
	}
	built, err := auth.BuildTenantProvider(rows[0], tenants[tn.ID], "s")
	if err != nil {
		t.Fatal(err)
	}
	// The method as the registry builds it, with the stub in place of Entra.
	p := stubProvider("entra", idp, auth.TrustIssuer)
	p.Row = built.(*auth.OIDCProvider).Row
	cfg.setProviders([]auth.LoginProvider{p})

	me, session := seedSignedIn(t, cfg, st, "yamada@acme.co.jp")
	boss, err := st.EnsureMembership(t.Context(), me.ID, tn.ID, "tenant_admin")
	if err != nil {
		t.Fatal(err)
	}
	notices := func() []store.Notification {
		t.Helper()
		ns, err := st.ListNotifications(t.Context(), boss.ID, "0000", 100)
		if err != nil {
			t.Fatal(err)
		}
		return ns
	}
	login := func() {
		t.Helper()
		state, au := startLogin(t, cfg, "?provider=entra")
		if got := loginErrorOf(t, callback(t, cfg, state, "code", au.Query().Get("state"))); got != "exchange" {
			t.Fatalf("error = %q", got)
		}
	}
	link := func() {
		t.Helper()
		hits := idp.tokenHits
		state := stateCookieOf(t, startLink(t, cfg, session, "?provider=entra"))
		linkCallback(t, cfg, state, session, nonceOf(t, cfg, state))
		if idp.tokenHits != hits+1 {
			t.Fatal("the link did not reach the token endpoint")
		}
	}

	idp.tokenCodes = []int{7000215}
	login()
	link()
	if ns := notices(); len(ns) != 0 {
		t.Fatalf("a wrong secret was told as expired: %+v", ns)
	}
	idp.tokenCodes = []int{7000222}
	login()
	login()
	ns := notices()
	if len(ns) != 1 || ns[0].Kind != "signin-secret-expiry" || ns[0].TargetID != rows[0].ID || ns[0].DisplayName != "entra" ||
		!strings.Contains(ns[0].Payload, `"state":"refused"`) || !strings.Contains(ns[0].Payload, `"tenantSlug":"sub"`) {
		t.Fatalf("notices = %+v", ns)
	}

	// The new secret starts over, and a link tells as a sign-in does.
	row := rows[0]
	row.SecretEnc = "another"
	if row, err = st.UpdateTenantIdP(t.Context(), row, nil); err != nil {
		t.Fatal(err)
	}
	link() // still with the provider built from the old secret
	if ns := notices(); len(ns) != 1 {
		t.Fatalf("a late refusal of the replaced secret: %+v", ns)
	}
	p.Row.SecretRev = row.SecretRev
	link()
	if ns := notices(); len(ns) != 2 {
		t.Fatalf("a link told %d", len(ns))
	}
}
