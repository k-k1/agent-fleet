package store

import (
	"context"
	"errors"
	"testing"
)

func (f oauthSecretFix) method(name, enc, day string) TenantIdP {
	return TenantIdP{ID: NewID(), TenantID: f.tenant, Name: name, Kind: "oidc", Issuer: "https://idp.example.com", ClientID: "c",
		SecretEnc: enc, SecretExpiresOn: day, Trust: "issuer", AllowedDomains: "example.com", Status: "active", CreatedAt: NowTS(), UpdatedAt: NowTS()}
}

func (f oauthSecretFix) create(p TenantIdP) TenantIdP {
	f.t.Helper()
	out, err := f.st.CreateTenantIdP(context.Background(), p)
	return f.stored(out, err)
}

func (f oauthSecretFix) update(p TenantIdP, keep *KeptSecret) TenantIdP {
	f.t.Helper()
	out, err := f.st.UpdateTenantIdP(context.Background(), p, keep)
	return f.stored(out, err)
}

// stored checks that a write returned the row as it is stored.
func (f oauthSecretFix) stored(out TenantIdP, err error) TenantIdP {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
	got, ok, err := f.st.GetTenantIdP(context.Background(), out.TenantID, out.ID)
	if err != nil || !ok || got != out {
		f.t.Fatalf("the write returned %+v, the row is %+v (%v %v)", out, got, ok, err)
	}
	return out
}

func (f oauthSecretFix) listed(until string) []OAuthSecret {
	f.t.Helper()
	l, err := f.st.ListExpiringOAuthSecrets(context.Background(), until)
	if err != nil {
		f.t.Fatal(err)
	}
	return l
}

func (f oauthSecretFix) refuse(p TenantIdP, rev string) {
	f.t.Helper()
	if err := f.st.MarkTenantOAuthSecretRefused(context.Background(), f.tenant, SignInSecret(p.ID), rev, NowTS()); err != nil {
		f.t.Fatal(err)
	}
}

func (f oauthSecretFix) reread(p TenantIdP) TenantIdP {
	f.t.Helper()
	got, ok, err := f.st.GetTenantIdP(context.Background(), p.TenantID, p.ID)
	if err != nil || !ok {
		f.t.Fatalf("row: %v %v", ok, err)
	}
	return got
}

// The client secrets of a tenant's own sign-in methods are listed and told beside those of its
// integration apps (#7002), each method apart and only while it is active.
func TestTellSignInSecret(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newOAuthSecretFix(t, st, 2)
			f.save(f.app("sealed-app", "2027-06-01"), nil)
			one := f.create(f.method("entra", "sealed-1", "2027-06-01"))
			two := f.create(f.method("other", "sealed-2", "2027-06-02"))
			f.create(f.method("undated", "sealed-3", ""))

			l := f.listed("2027-06-01")
			if len(l) != 2 || l[0].Provider != "teams" {
				t.Fatalf("listed %+v", l)
			}
			sec := l[1]
			if sec.Provider != SignInSecret(one.ID) || sec.Name != "entra" || sec.TenantSlug != "sales" || sec.Rev != one.SecretRev || sec.ExpiresOn != "2027-06-01" {
				t.Fatalf("listed %+v", sec)
			}
			tell := func(event string, stage int, sec OAuthSecret) int {
				t.Helper()
				n, err := f.tell(event, stage, sec)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n := tell("a", 1, sec); n != 2 {
				t.Fatalf("told %d", n)
			}
			if n := tell("b", 1, sec); n != 0 {
				t.Fatalf("told again: %d", n)
			}
			if n := tell("c", 1, f.listed("2027-06-02")[2]); n != 2 {
				t.Fatalf("another method: %d", n)
			}
			if n := tell("d", 1, l[0]); n != 2 {
				t.Fatalf("the integration app: %d", n)
			}

			// Nobody signs in with a suspended method, also when it was suspended after the list was read.
			if err := st.SetTenantIdPStatus(ctx, f.tenant, one.ID, "suspended", "", "", NowTS()); err != nil {
				t.Fatal(err)
			}
			if n := tell("e", 2, sec); n != 0 {
				t.Fatalf("a suspended method told %d", n)
			}
			if l := f.listed("2027-06-01"); len(l) != 1 || l[0].Provider != "teams" {
				t.Fatalf("a suspended method is listed: %+v", l)
			}
			if err := st.SetTenantIdPStatus(ctx, f.tenant, one.ID, "active", "x", NowTS(), NowTS()); err != nil {
				t.Fatal(err)
			}
			if n := tell("f", 2, sec); n != 2 {
				t.Fatalf("active again: %d", n)
			}

			// The refusal is told once, about the refused method alone.
			f.refuse(one, "someone-else")
			if p := f.reread(one); p.SecretRefusedAt != "" {
				t.Fatalf("another secret's refusal: %+v", p)
			}
			f.refuse(one, one.SecretRev)
			if p := f.reread(two); p.SecretRefusedAt != "" {
				t.Fatalf("the other method: %+v", p)
			}
			refused, ok, err := st.GetOAuthSecret(ctx, f.tenant, SignInSecret(one.ID))
			if err != nil || !ok || refused.RefusedAt == "" || refused.Rev != one.SecretRev {
				t.Fatalf("refused = %+v %v %v", refused, ok, err)
			}
			if n := tell("g", 1, sec); n != 0 {
				t.Fatalf("what was read before the refusal told %d", n)
			}
			if n := tell("h", 1, refused); n != 2 {
				t.Fatalf("the refusal told %d", n)
			}

			if err := st.DeleteTenantIdP(ctx, f.tenant, one.ID); err != nil {
				t.Fatal(err)
			}
			if n := tell("i", 1, refused); n != 0 {
				t.Fatalf("a deleted method told %d", n)
			}
			if err := st.DeleteTenant(ctx, f.tenant); err != nil {
				t.Fatal(err)
			}
			if n := f.count("tenant_oauth_secret_notice"); n != 0 {
				t.Fatalf("%d records outlive the tenant", n)
			}
		})
	}
}

// A save that names no secret keeps the one stored when it is written, with what is known of it.
func TestUpdateKeepsTheStoredSignInSecret(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newOAuthSecretFix(t, st, 1)
			seen := f.create(f.method("entra", "sealed-1", "2027-06-01"))
			next := seen
			next.SecretEnc, next.SecretExpiresOn = "sealed-2", "2028-06-01"
			current := f.update(next, nil)
			if current.SecretRev == seen.SecretRev || current.SecretRev == "" {
				t.Fatalf("a new secret: %+v", current)
			}
			f.refuse(current, seen.SecretRev)
			f.refuse(current, current.SecretRev)

			stale := seen
			stale.LabelEN = "Sign in"
			got := f.update(stale, &KeptSecret{})
			if got.SecretEnc != "sealed-2" || got.SecretExpiresOn != "2028-06-01" || got.SecretRev != current.SecretRev || got.SecretRefusedAt == "" || got.LabelEN != "Sign in" {
				t.Fatalf("a save that names no secret wrote %+v", got)
			}
			day := "2027-07-01"
			if _, err := st.UpdateTenantIdP(ctx, stale, &KeptSecret{ExpiresOn: &day, Rev: seen.SecretRev}); !errors.Is(err, ErrOAuthSecretChanged) {
				t.Fatalf("a day entered for the replaced secret: %v", err)
			}
			if got = f.update(stale, &KeptSecret{ExpiresOn: &day, Rev: current.SecretRev}); got.SecretExpiresOn != day || got.SecretEnc != "sealed-2" {
				t.Fatalf("a corrected day: %+v", got)
			}

			// What Entra said about one app is not known of another.
			client := got
			client.ClientID = "another"
			if got = f.update(client, &KeptSecret{}); got.SecretRefusedAt != "" || got.SecretRev == current.SecretRev || got.SecretExpiresOn != day {
				t.Fatalf("a corrected client id: %+v", got)
			}
			github := got
			github.Kind, github.Issuer = "github", "https://github.com"
			if got = f.update(github, &KeptSecret{}); got.SecretExpiresOn != "" {
				t.Fatalf("a GitHub app: %+v", got)
			}
			if err := st.DeleteTenantIdP(ctx, f.tenant, seen.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := st.UpdateTenantIdP(ctx, stale, &KeptSecret{}); !errors.Is(err, ErrTenantIdPGone) {
				t.Fatalf("a deleted method: %v", err)
			}
		})
	}
}

// Sealing the secret again loses nothing, and what an older Control Plane replaced alone keeps
// nothing of the old secret.
func TestSignInSecretResealedAndReplacedByAnOlderControlPlane(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newOAuthSecretFix(t, st, 1)
			old := f.create(f.method("entra", "sealed-1", "2027-06-01"))
			f.refuse(old, old.SecretRev)
			if ok, err := st.SwapSealedValue(ctx, "tenant_idp", old.ID, SealedValue{Value: "sealed-1"}, "resealed-1"); err != nil || !ok {
				t.Fatalf("reseal: %v %v", ok, err)
			}
			if ok, err := st.SealPlaintextValue(ctx, "tenant_idp", old.ID, "resealed-1", "resealed-2", "ref"); err != nil || !ok {
				t.Fatalf("seal: %v %v", ok, err)
			}
			if p := f.reread(old); p.SecretEnc != "resealed-2" || p.SecretRev != old.SecretRev || p.SecretExpiresOn != "2027-06-01" || p.SecretRefusedAt == "" {
				t.Fatalf("sealing again lost what is known of the secret: %+v", p)
			}

			if _, err := st.db.ExecContext(ctx, `UPDATE tenant_idp SET secret_enc='sealed-3' WHERE id=?`, old.ID); err != nil {
				t.Fatal(err)
			}
			p := f.reread(old)
			if p.SecretRev == "" || p.SecretRev == old.SecretRev || p.SecretExpiresOn != "" || p.SecretRefusedAt != "" {
				t.Fatalf("the new secret has the old one's: %+v", p)
			}
			if l := f.listed("2099-01-01"); len(l) != 0 {
				t.Fatalf("listed %+v", l)
			}
			f.refuse(p, p.SecretRev)
			if again := f.reread(p); again.SecretRev != p.SecretRev || again.SecretRefusedAt == "" || again.SecretExpiresOn != "" {
				t.Fatalf("its own refusal: %+v", again)
			}
		})
	}
}
