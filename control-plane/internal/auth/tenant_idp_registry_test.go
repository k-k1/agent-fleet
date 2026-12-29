package auth

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// oneIdP serves one tenant-defined sign-in method.
type oneIdP struct {
	row    store.TenantIdP
	tenant store.TenantRef
}

func (o *oneIdP) ListActiveTenantIdPs(context.Context) ([]store.TenantIdP, map[string]store.TenantRef, error) {
	return []store.TenantIdP{o.row}, map[string]store.TenantRef{o.row.TenantID: o.tenant}, nil
}

func newOneIdP(kind string) (*oneIdP, *TenantIdPRegistry) {
	o := &oneIdP{
		row: store.TenantIdP{ID: "i1", TenantID: "t1", Name: "sso", Kind: kind, Issuer: "https://idp.example.com",
			ClientID: "c1", SecretEnc: "sealed-1", KeyRef: "k1", SecretRev: "r1", Trust: TrustIssuer,
			AllowedDomains: "old.example", AllowedOrgs: "old-org", Status: "active", UpdatedAt: "2026-01-01T00:00:00Z"},
		tenant: store.TenantRef{Slug: "acme", Name: "Acme"},
	}
	return o, NewTenantIdPRegistry(o, func(_ context.Context, enc, _ string) (string, error) { return "opened " + enc, nil })
}

// refreshed is the provider as a refresh from the store leaves it.
func refreshed(t *testing.T, r *TenantIdPRegistry) LoginProvider {
	t.Helper()
	r.Invalidate()
	p := r.ProviderFor(t.Context(), TenantProviderID("acme", "sso"))
	if p == nil {
		t.Fatal("the method has no provider")
	}
	return p
}

// updated_at has a resolution of one second, so every edit here leaves it as it was.
func TestTenantIdPRegistryRebuildsOnAnEditWithinTheSameSecond(t *testing.T) {
	t.Parallel()
	domainAllowed := func(t *testing.T, p LoginProvider) bool {
		ok, err := p.Allowed(t.Context(), Principal{Email: "dev@new.example"})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for name, tc := range map[string]struct {
		kind string
		edit func(*oneIdP)
		// applied reports that the provider was built from the edited definition.
		applied func(*testing.T, LoginProvider) bool
	}{
		"oidc allowed domains": {TenantIdPKindOIDC, func(o *oneIdP) { o.row.AllowedDomains = "new.example" }, domainAllowed},
		"oidc client id": {TenantIdPKindOIDC, func(o *oneIdP) { o.row.ClientID = "c2" },
			func(_ *testing.T, p LoginProvider) bool { return p.(*OIDCProvider).ClientID == "c2" }},
		"oidc trust": {TenantIdPKindOIDC, func(o *oneIdP) { o.row.Trust = TrustEmailVerified },
			func(_ *testing.T, p LoginProvider) bool { return p.(*OIDCProvider).Trust == TrustEmailVerified }},
		"oidc secret": {TenantIdPKindOIDC, func(o *oneIdP) { o.row.SecretEnc, o.row.SecretRev = "sealed-2", "r2" },
			func(_ *testing.T, p LoginProvider) bool {
				return p.(*OIDCProvider).ClientSecret == "opened sealed-2" && p.(*OIDCProvider).Row.SecretRev == "r2"
			}},
		"github allowed orgs": {TenantIdPKindGitHub, func(o *oneIdP) { o.row.AllowedOrgs = "new-org" },
			func(_ *testing.T, p LoginProvider) bool { return p.(*GitHubProvider).AllowedOrgs[0] == "new-org" }},
		"tenant name": {TenantIdPKindGitHub, func(o *oneIdP) { o.tenant.Name = "Renamed" },
			func(_ *testing.T, p LoginProvider) bool { return strings.HasSuffix(p.Label("en"), "(Renamed)") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o, reg := newOneIdP(tc.kind)
			if tc.applied(t, refreshed(t, reg)) {
				t.Fatal("the first definition must not already read as the edited one")
			}
			tc.edit(o)
			if !tc.applied(t, refreshed(t, reg)) {
				t.Error("the provider still carries the first definition")
			}
		})
	}
}

// A GitHub method's organization answers and an OIDC method's discovery document live in the
// provider: a rebuild without an edit would make a GitHub method's people sign in again.
func TestTenantIdPRegistryKeepsTheProviderWithoutAnEdit(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]func(*oneIdP){
		"nothing written": func(*oneIdP) {},
		"secret re-sealed": func(o *oneIdP) {
			o.row.SecretEnc, o.row.KeyRef = "sealed-1-again", "k2"
		},
		"secret refused": func(o *oneIdP) { o.row.SecretRefusedAt = "2026-01-02T00:00:00Z" },
	} {
		for _, kind := range []string{TenantIdPKindOIDC, TenantIdPKindGitHub} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				o, reg := newOneIdP(kind)
				first := refreshed(t, reg)
				write(o)
				if refreshed(t, reg) != first {
					t.Error("the provider was rebuilt")
				}
			})
		}
	}
}

// A save rebuilds the provider even when it changes no other column: saving again is how an
// administrator makes this process read the issuer's discovery document anew.
func TestTenantIdPRegistryRebuildsOnASaveThatChangesNothingElse(t *testing.T) {
	t.Parallel()
	o, reg := newOneIdP(TenantIdPKindOIDC)
	first := refreshed(t, reg)
	o.row.UpdatedAt = "2026-01-01T00:00:01Z"
	if refreshed(t, reg) == first {
		t.Error("the provider was kept over a save")
	}
}

// Not parallel: it reads the process-wide log.
func TestTenantIdPRegistryWarnsOncePerBrokenDefinition(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	o, reg := newOneIdP(TenantIdPKindOIDC)
	id := TenantProviderID("acme", "sso")
	warnings := func(reason string) int {
		t.Helper()
		reg.Invalidate()
		if reg.ProviderFor(t.Context(), id) != nil {
			t.Fatal("a broken definition has a provider")
		}
		n := 0
		for _, line := range strings.Split(buf.String(), "\n") {
			if strings.Contains(line, "is unusable") && strings.Contains(line, reason) {
				n++
			}
		}
		return n
	}

	o.row.AllowedDomains = ""
	for range 2 {
		if n := warnings("allowed_domains is empty"); n != 1 {
			t.Fatalf("the first broken definition was logged %d times, want 1", n)
		}
	}
	// The second edit has the first one's updated_at.
	o.row.AllowedDomains, o.row.Trust = "old.example", "nonsense"
	for range 2 {
		if n := warnings("trust must be"); n != 1 {
			t.Fatalf("the second broken definition was logged %d times, want 1", n)
		}
	}
}
