package store

import (
	"context"
	"testing"
)

// Who is told about a client secret, and how often (#6966): each active administrator of the
// secret's own tenant once per secret, day and notice, for as long as the stored secret is the one
// the notice describes.
func TestTellOAuthSecret(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			tn, err := st.CreateTenant(ctx, "sales", "Sales")
			must(err)
			other, err := st.CreateTenant(ctx, "other", "Other")
			must(err)
			join := func(tenantID, key, role string) string {
				t.Helper()
				id, err := st.UpsertIdentity(ctx, key+"@example.com", key, "")
				must(err)
				m, err := st.EnsureMembership(ctx, id.ID, tenantID, role)
				must(err)
				return m.ID
			}
			admin, second := join(tn.ID, "admin", "tenant_admin"), join(tn.ID, "second", "tenant_admin")
			join(tn.ID, "member", "member")
			gone := join(tn.ID, "gone", "tenant_admin")
			must(st.SetMembershipStatus(ctx, gone, "removed"))
			join(other.ID, "outsider", "tenant_admin")

			var hooked []string
			st.SetNotificationHook(func(n Notification) { hooked = append(hooked, n.MembershipID) })
			defer st.SetNotificationHook(nil)

			put := func(rev, day string) {
				t.Helper()
				must(st.PutTenantGitOAuth(ctx, TenantGitOAuth{ID: "app", TenantID: tn.ID, Provider: "teams", ClientID: "c", SecretEnc: "x",
					DirectoryID: "d", SecretRev: rev, SecretExpiresOn: day, CreatedAt: NowTS(), UpdatedAt: NowTS()}))
			}
			seq := 0
			tell := func(sec OAuthSecret, notice string) int {
				t.Helper()
				seq++
				n, err := st.TellOAuthSecret(ctx, sec, notice, 1_800_000_000_000, Notification{EventID: string(rune('a' + seq)), Kind: "k",
					TargetType: "oauth-app", TargetID: "teams", CreatedAt: NowTS()})
				must(err)
				return n
			}
			secret := func() OAuthSecret {
				t.Helper()
				s, ok, err := st.GetOAuthSecret(ctx, tn.ID, "teams")
				if err != nil || !ok {
					t.Fatalf("secret: %v %v", ok, err)
				}
				return s
			}

			put("", "2027-06-01")
			first := secret()
			if first.TenantSlug != "sales" || first.ExpiresOn != "2027-06-01" {
				t.Fatalf("secret = %+v", first)
			}
			if n := tell(first, "30d"); n != 2 || len(hooked) != 2 {
				t.Fatalf("told %d, hook saw %v; want the two active administrators", n, hooked)
			}
			if n := tell(first, "30d"); n != 0 {
				t.Fatalf("told again: %d", n)
			}
			late := join(tn.ID, "late", "tenant_admin")
			if n := tell(first, "30d"); n != 1 || hooked[2] != late {
				t.Fatalf("an administrator made later: %d %v", n, hooked)
			}
			if n := tell(first, "7d"); n != 3 {
				t.Fatalf("the next notice: %d", n)
			}

			// A corrected day is told again, and what was read before it tells nobody.
			put("", "2027-09-01")
			if n := tell(first, "expired"); n != 0 {
				t.Fatalf("a stale day told %d", n)
			}
			if n := tell(secret(), "30d"); n != 3 {
				t.Fatalf("the corrected day told %d", n)
			}

			// The refusal is about one secret: another one's changes nothing, and a save that keeps
			// the secret keeps it.
			must(st.MarkTenantOAuthSecretRefused(ctx, tn.ID, "teams", "someone-else", "2027-01-01T00:00:00Z"))
			if s := secret(); s.RefusedAt != "" {
				t.Fatalf("another secret's refusal was recorded: %+v", s)
			}
			must(st.MarkTenantOAuthSecretRefused(ctx, tn.ID, "teams", "", "2027-01-01T00:00:00Z"))
			must(st.MarkTenantOAuthSecretRefused(ctx, tn.ID, "teams", "", "2027-01-02T00:00:00Z"))
			if s := secret(); s.RefusedAt != "2027-01-01T00:00:00Z" {
				t.Fatalf("the first refusal is kept: %+v", s)
			}
			if n := tell(secret(), "refused"); n != 3 {
				t.Fatalf("the refusal told %d", n)
			}
			put("", "2027-10-01")
			if s := secret(); s.RefusedAt == "" {
				t.Fatal("a save that keeps the secret lost its refusal")
			}
			if n := tell(secret(), "refused"); n != 0 {
				t.Fatalf("another day told the refusal again: %d", n)
			}
			list := func(until string) int {
				t.Helper()
				l, err := st.ListExpiringOAuthSecrets(ctx, until)
				must(err)
				return len(l)
			}
			if list("2027-01-01") != 1 {
				t.Fatal("a refused secret is listed whatever its day")
			}

			// A new secret starts over.
			old := secret()
			put("rev-2", "2028-01-01")
			if s := secret(); s.RefusedAt != "" || s.Rev != "rev-2" {
				t.Fatalf("new secret = %+v", s)
			}
			if n := tell(old, "refused"); n != 0 {
				t.Fatalf("the replaced secret told %d", n)
			}
			if list("2027-12-31") != 0 || list("2028-01-01") != 1 {
				t.Fatal("listed by its day")
			}
			if n := tell(secret(), "30d"); n != 3 {
				t.Fatalf("the new secret told %d", n)
			}

			rows := func(where string, args ...any) int {
				t.Helper()
				var n int
				must(st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tenant_oauth_secret_notice WHERE `+where, args...).Scan(&n))
				return n
			}
			if n := rows("secret_rev<>'rev-2'"); n != 0 {
				t.Fatalf("%d records of the replaced secret are left", n)
			}
			must(st.DeleteMembership(ctx, second))
			if rows("membership_id=?", second) != 0 || rows("membership_id=?", admin) != 1 {
				t.Fatal("a deleted membership takes its records, and only those")
			}
			_, err = st.db.ExecContext(ctx, `UPDATE tenant SET status='disabled' WHERE id=?`, tn.ID)
			must(err)
			if list("2099-01-01") != 0 {
				t.Fatal("a disabled tenant is not listed")
			}
			if n := tell(OAuthSecret{TenantID: tn.ID, Provider: "teams", Rev: "rev-2", ExpiresOn: "2028-01-01"}, "7d"); n != 0 {
				t.Fatalf("a disabled tenant told %d", n)
			}
			must(st.DeleteTenantGitOAuth(ctx, tn.ID, "teams"))
			if rows("1=1") != 0 {
				t.Fatal("records outlive the app")
			}
		})
	}
}
