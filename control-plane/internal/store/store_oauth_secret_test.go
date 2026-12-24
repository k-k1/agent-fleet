package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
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

			put := func(enc, day string) {
				t.Helper()
				must(st.PutTenantGitOAuth(ctx, TenantGitOAuth{ID: "app", TenantID: tn.ID, Provider: "teams", ClientID: "c", SecretEnc: enc,
					DirectoryID: "d", SecretExpiresOn: day, CreatedAt: NowTS(), UpdatedAt: NowTS()}))
			}
			seq := 0
			tell := func(sec OAuthSecret, stage int) int {
				t.Helper()
				seq++
				n, err := st.TellOAuthSecret(ctx, sec, stage, 1_800_000_000_000, Notification{EventID: string(rune('a' + seq)), Kind: "k",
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

			put("sealed-1", "2027-06-01")
			first := secret()
			if first.TenantSlug != "sales" || first.ExpiresOn != "2027-06-01" {
				t.Fatalf("secret = %+v", first)
			}
			if n := tell(first, 1); n != 2 || len(hooked) != 2 {
				t.Fatalf("told %d, hook saw %v; want the two active administrators", n, hooked)
			}
			if n := tell(first, 1); n != 0 {
				t.Fatalf("told again: %d", n)
			}
			late := join(tn.ID, "late", "tenant_admin")
			if n := tell(first, 1); n != 1 || hooked[2] != late {
				t.Fatalf("an administrator made later: %d %v", n, hooked)
			}
			if n := tell(first, 2); n != 3 {
				t.Fatalf("the next notice: %d", n)
			}
			// A sweep that read the clock before the boundary and writes after the other one.
			if n := tell(first, 1); n != 0 {
				t.Fatalf("an earlier notice after a later one told %d", n)
			}

			// A corrected day is told again, and what was read before it tells nobody.
			put("sealed-1", "2027-09-01")
			if n := tell(first, 3); n != 0 {
				t.Fatalf("a stale day told %d", n)
			}
			if n := tell(secret(), 1); n != 3 {
				t.Fatalf("the corrected day told %d", n)
			}

			// The refusal is about one secret: another one's changes nothing, and a save that keeps
			// the secret keeps it.
			must(st.MarkTenantOAuthSecretRefused(ctx, tn.ID, "teams", "someone-else", "2027-01-01T00:00:00Z"))
			if s := secret(); s.RefusedAt != "" {
				t.Fatalf("another secret's refusal was recorded: %+v", s)
			}
			must(st.MarkTenantOAuthSecretRefused(ctx, tn.ID, "teams", first.Rev, "2027-01-01T00:00:00Z"))
			must(st.MarkTenantOAuthSecretRefused(ctx, tn.ID, "teams", first.Rev, "2027-01-02T00:00:00Z"))
			if s := secret(); s.RefusedAt != "2027-01-01T00:00:00Z" {
				t.Fatalf("the first refusal is kept: %+v", s)
			}
			if n := tell(secret(), 1); n != 3 {
				t.Fatalf("the refusal told %d", n)
			}
			put("sealed-1", "2027-10-01")
			if s := secret(); s.RefusedAt == "" {
				t.Fatal("a save that keeps the secret lost its refusal")
			}
			if n := tell(secret(), 1); n != 0 {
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
			put("sealed-2", "2028-01-01")
			if s := secret(); s.RefusedAt != "" || s.Rev == old.Rev || s.Rev == "" {
				t.Fatalf("new secret = %+v", s)
			}
			if n := tell(old, 1); n != 0 {
				t.Fatalf("the replaced secret told %d", n)
			}
			if list("2027-12-31") != 0 || list("2028-01-01") != 1 {
				t.Fatal("listed by its day")
			}
			if n := tell(secret(), 1); n != 3 {
				t.Fatalf("the new secret told %d", n)
			}

			rows := func(where string, args ...any) int {
				t.Helper()
				var n int
				must(st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tenant_oauth_secret_notice WHERE `+where, args...).Scan(&n))
				return n
			}
			must(st.DeleteMembership(ctx, second))
			if rows("membership_id=?", second) != 0 || rows("membership_id=?", admin) == 0 {
				t.Fatal("a deleted membership takes its records, and only those")
			}
			now := secret()
			_, err = st.db.ExecContext(ctx, `UPDATE tenant SET status='disabled' WHERE id=?`, tn.ID)
			must(err)
			if list("2099-01-01") != 0 {
				t.Fatal("a disabled tenant is not listed")
			}
			if n := tell(now, 2); n != 0 {
				t.Fatalf("a disabled tenant told %d", n)
			}
			must(st.DeleteTenant(ctx, tn.ID))
			if rows("1=1") != 0 {
				t.Fatal("records outlive the tenant")
			}
		})
	}
}

type oauthSecretFix struct {
	t      *testing.T
	st     *SQL
	tenant string
	admins []string
}

func newOAuthSecretFix(t *testing.T, st *SQL, admins int) oauthSecretFix {
	t.Helper()
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	f := oauthSecretFix{t: t, st: st, tenant: tn.ID}
	for i := range admins {
		key := fmt.Sprintf("admin%d", i)
		id, err := st.UpsertIdentity(ctx, key+"@example.com", key, "")
		if err != nil {
			t.Fatal(err)
		}
		m, err := st.EnsureMembership(ctx, id.ID, tn.ID, "tenant_admin")
		if err != nil {
			t.Fatal(err)
		}
		f.admins = append(f.admins, m.ID)
	}
	return f
}

func (f oauthSecretFix) app(enc, day string) TenantGitOAuth {
	return TenantGitOAuth{ID: NewID(), TenantID: f.tenant, Provider: "teams", ClientID: "c", DirectoryID: "d",
		SecretEnc: enc, SecretExpiresOn: day, CreatedAt: NowTS(), UpdatedAt: NowTS()}
}

// saveOld writes the app as a Control Plane from before migration 0216 does.
func (f oauthSecretFix) saveOld(enc string) {
	f.t.Helper()
	if _, err := f.st.db.ExecContext(context.Background(), `INSERT INTO tenant_git_oauth(id, tenant_id, provider, client_id, secret_enc, key_ref, updated_by, created_at, updated_at)
		VALUES('old-row',?,'teams','c',?,'','','t','t')
		ON CONFLICT(tenant_id, provider) DO UPDATE SET client_id=excluded.client_id, secret_enc=excluded.secret_enc, key_ref=excluded.key_ref`, f.tenant, enc); err != nil {
		f.t.Fatal(err)
	}
}

func (f oauthSecretFix) save(g TenantGitOAuth, keep *KeptSecret) TenantGitOAuth {
	f.t.Helper()
	out, err := f.st.SaveTenantGitOAuth(context.Background(), g, keep)
	if err != nil {
		f.t.Fatal(err)
	}
	got, _, err := f.st.GetTenantGitOAuth(context.Background(), f.tenant, "teams")
	if err != nil {
		f.t.Fatal(err)
	}
	if got != out {
		f.t.Fatalf("the save returned %+v, the row is %+v", out, got)
	}
	return out
}

func (f oauthSecretFix) secret() OAuthSecret {
	f.t.Helper()
	s, ok, err := f.st.GetOAuthSecret(context.Background(), f.tenant, "teams")
	if err != nil || !ok {
		f.t.Fatalf("secret: %v %v", ok, err)
	}
	return s
}

func (f oauthSecretFix) tell(event string, stage int, sec OAuthSecret) (int, error) {
	return f.st.TellOAuthSecret(context.Background(), sec, stage, 1_800_000_000_000,
		Notification{EventID: event, Kind: "k", TargetType: "oauth-app", TargetID: "teams", CreatedAt: NowTS()})
}

func (f oauthSecretFix) count(table string) int {
	f.t.Helper()
	var n int
	if err := f.st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// A save that keeps the secret keeps the one stored when it is written, with what is known of it.
func TestSaveKeepsTheStoredOAuthSecret(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			f := newOAuthSecretFix(t, st, 1)
			ctx := context.Background()
			if _, err := st.SaveTenantGitOAuth(ctx, f.app("", ""), &KeptSecret{}); !errors.Is(err, ErrOAuthSecretRequired) {
				t.Fatalf("nothing to keep: %v", err)
			}
			seen := f.save(f.app("sealed-1", "2027-06-01"), nil)
			current := f.save(f.app("sealed-2", "2028-06-01"), nil)

			stale := f.app("sealed-1", "2027-06-01")
			stale.ScopeGroups = "teams_post"
			got := f.save(stale, &KeptSecret{})
			if got.SecretEnc != "sealed-2" || got.SecretExpiresOn != "2028-06-01" || got.SecretRev != current.SecretRev || got.ScopeGroups != "teams_post" {
				t.Fatalf("a save that names no secret wrote %+v", got)
			}
			day := "2027-07-01"
			if _, err := st.SaveTenantGitOAuth(ctx, f.app("", ""), &KeptSecret{ExpiresOn: &day, Rev: seen.SecretRev}); !errors.Is(err, ErrOAuthSecretChanged) {
				t.Fatalf("a day entered for the replaced secret: %v", err)
			}
			if got = f.save(f.app("", ""), &KeptSecret{ExpiresOn: &day, Rev: current.SecretRev}); got.SecretExpiresOn != day || got.SecretEnc != "sealed-2" {
				t.Fatalf("a corrected day: %+v", got)
			}
			other := f.app("", "")
			other.ClientID = "another"
			if _, err := st.SaveTenantGitOAuth(ctx, other, &KeptSecret{}); !errors.Is(err, ErrOAuthSecretOtherApp) {
				t.Fatalf("the secret of another app: %v", err)
			}
		})
	}
}

// A Control Plane from before migration 0216 replaces the secret and knows none of its columns:
// nothing of the old secret may count for the new one. Sealing the same secret again is no new one.
func TestOAuthSecretWrittenByAnOlderControlPlane(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			f := newOAuthSecretFix(t, st, 1)
			ctx := context.Background()
			old := f.save(f.app("sealed-1", "2027-06-01"), nil)
			if err := st.MarkTenantOAuthSecretRefused(ctx, f.tenant, "teams", old.SecretRev, NowTS()); err != nil {
				t.Fatal(err)
			}

			if ok, err := st.SwapSealedValue(ctx, "tenant_git_oauth", old.ID, SealedValue{Value: "sealed-1"}, "resealed-1"); err != nil || !ok {
				t.Fatalf("reseal: %v %v", ok, err)
			}
			if ok, err := st.SealPlaintextValue(ctx, "tenant_git_oauth", old.ID, "resealed-1", "resealed-2", "ref"); err != nil || !ok {
				t.Fatalf("seal: %v %v", ok, err)
			}
			if s := f.secret(); s.Rev != old.SecretRev || s.ExpiresOn != "2027-06-01" || s.RefusedAt == "" {
				t.Fatalf("sealing again lost what is known of the secret: %+v", s)
			}

			f.saveOld("sealed-2")
			second := f.secret()
			if second.Rev == old.SecretRev || second.Rev == "" || second.ExpiresOn != "" || second.RefusedAt != "" {
				t.Fatalf("the new secret has the old one's: %+v", second)
			}
			if l, err := st.ListExpiringOAuthSecrets(ctx, "2099-01-01"); err != nil || len(l) != 0 {
				t.Fatalf("listed %+v %v", l, err)
			}
			if err := st.MarkTenantOAuthSecretRefused(ctx, f.tenant, "teams", old.SecretRev, NowTS()); err != nil {
				t.Fatal(err)
			}
			if s := f.secret(); s.RefusedAt != "" {
				t.Fatalf("a late refusal of the old secret: %+v", s)
			}
			f.saveOld("sealed-3")
			if err := st.MarkTenantOAuthSecretRefused(ctx, f.tenant, "teams", second.Rev, NowTS()); err != nil {
				t.Fatal(err)
			}
			third := f.secret()
			if third.RefusedAt != "" {
				t.Fatalf("a late refusal of the second secret: %+v", third)
			}
			if err := st.MarkTenantOAuthSecretRefused(ctx, f.tenant, "teams", third.Rev, NowTS()); err != nil {
				t.Fatal(err)
			}
			if s := f.secret(); s.RefusedAt == "" || s.ExpiresOn != "" {
				t.Fatalf("its own refusal: %+v", s)
			}
		})
	}
}

// Sealing a secret again does not lose a refusal under way, also when the secret has no rev of its
// own yet or the row still carries another secret's.
func TestResealKeepsTheOAuthSecretsRev(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			f := newOAuthSecretFix(t, st, 1)
			ctx := context.Background()
			reseal := func(id, from, to string) {
				t.Helper()
				if ok, err := st.SwapSealedValue(ctx, "tenant_git_oauth", id, SealedValue{Value: from}, to); err != nil || !ok {
					t.Fatalf("reseal: %v %v", ok, err)
				}
			}
			f.saveOld("sealed-1")
			before := f.secret()
			reseal("old-row", "sealed-1", "resealed-1")
			if s := f.secret(); s != before {
				t.Fatalf("a secret without a rev of its own: %+v, was %+v", s, before)
			}
			if err := st.MarkTenantOAuthSecretRefused(ctx, f.tenant, "teams", before.Rev, NowTS()); err != nil {
				t.Fatal(err)
			}
			if s := f.secret(); s.RefusedAt == "" {
				t.Fatal("the refusal under way was lost")
			}
			f.saveOld("sealed-2")
			before = f.secret()
			reseal("old-row", "sealed-2", "resealed-2")
			if s := f.secret(); s != before || s.RefusedAt != "" {
				t.Fatalf("a row with another secret's state: %+v, was %+v", s, before)
			}
		})
	}
}

// Without a master key secret_enc is the secret itself, and a rev is returned by the API: it must
// not be something a guess of the secret can be checked against.
func TestOAuthSecretRevSaysNothingAboutTheSecret(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			f := newOAuthSecretFix(t, st, 1)
			f.saveOld("plain")
			digest := encSum("plain")
			if rev := f.secret().Rev; rev == "" || rev == digest || rev == unboundRev("another-row", "plain") {
				t.Fatalf("rev of an older row = %q", rev)
			}
			first := f.save(f.app("plain-2", ""), nil).SecretRev
			f.save(f.app("plain-3", ""), nil)
			if again := f.save(f.app("plain-2", ""), nil).SecretRev; first == encSum("plain-2") || first == again {
				t.Fatalf("revs of the same secret: %q %q", first, again)
			}
		})
	}
}

// Without a master key the same value stored for another app is the same secret_enc. What was known
// under the first app does not count for it, whichever Control Plane wrote it.
func TestOAuthSecretStateStaysWithItsApp(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			f := newOAuthSecretFix(t, st, 1)
			ctx := context.Background()
			refuse := func(rev string) {
				t.Helper()
				if err := st.MarkTenantOAuthSecretRefused(ctx, f.tenant, "teams", rev, NowTS()); err != nil {
					t.Fatal(err)
				}
			}
			clean := func(what, oldRev string) {
				t.Helper()
				refuse(oldRev) // an answer to the old app that comes late
				if s := f.secret(); s.Rev == oldRev || s.RefusedAt != "" {
					t.Fatalf("%s has the old one's state: %+v", what, s)
				}
			}
			first := f.save(f.app("plain", "2027-06-01"), nil)
			refuse(first.SecretRev)
			client := f.app("plain", "")
			client.ClientID = "another"
			second := f.save(client, nil)
			clean("another client id", first.SecretRev)
			directory := client
			directory.DirectoryID = "another"
			third := f.save(directory, nil)
			clean("another directory", second.SecretRev)
			f.saveOld("plain") // client c again
			clean("an app written by an older Control Plane", third.SecretRev)
		})
	}
}

// Several Control Planes tell at once: each administrator has one notice.
func TestTellOAuthSecretConcurrently(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			f := newOAuthSecretFix(t, st, 3)
			f.save(f.app("sealed-1", "2027-06-01"), nil)
			sec := f.secret()
			var wg sync.WaitGroup
			errs := make([]error, 6)
			start := make(chan struct{})
			for i := range errs {
				wg.Go(func() {
					<-start
					_, errs[i] = f.tell(fmt.Sprintf("e%d", i), 1, sec)
				})
			}
			close(start)
			wg.Wait()
			if err := errors.Join(errs...); err != nil {
				t.Fatal(err)
			}
			if n := f.count("notification"); n != 3 {
				t.Fatalf("%d notices for 3 administrators", n)
			}
		})
	}
}

// A notice that cannot be filed leaves no record that it was.
func TestTellOAuthSecretRollsBackTheRecord(t *testing.T) {
	for name, st := range inboxStores(t) {
		t.Run(name, func(t *testing.T) {
			f := newOAuthSecretFix(t, st, 2)
			f.save(f.app("sealed-1", "2027-06-01"), nil)
			exec := func(qs ...string) {
				t.Helper()
				for _, q := range qs {
					if _, err := st.db.ExecContext(context.Background(), q); err != nil {
						t.Fatal(err)
					}
				}
			}
			drop := `DROP TRIGGER notice_fail`
			if name == "postgres" {
				exec(`CREATE FUNCTION notice_fail() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'down'; END $$ LANGUAGE plpgsql`,
					`CREATE TRIGGER notice_fail BEFORE INSERT ON notification FOR EACH ROW EXECUTE FUNCTION notice_fail()`)
				drop += ` ON notification`
			} else {
				exec(`CREATE TRIGGER notice_fail BEFORE INSERT ON notification BEGIN SELECT RAISE(ABORT,'down'); END`)
			}
			if n, err := f.tell("e1", 1, f.secret()); err == nil || n != 0 {
				t.Fatalf("told %d, %v", n, err)
			}
			if n := f.count("tenant_oauth_secret_notice"); n != 0 {
				t.Fatalf("%d records without a notice", n)
			}
			exec(drop)
			if n, err := f.tell("e2", 1, f.secret()); err != nil || n != 2 {
				t.Fatalf("tried again: %d %v", n, err)
			}
		})
	}
}

// DeleteTenant deletes the records of who was told before it reaches the app. A save or a removal
// of the app that waited for those records while holding the app would close a cycle.
func TestOAuthAppWritesDoNotWaitForNoticeRecords(t *testing.T) {
	st, ok := inboxStores(t)["postgres"]
	if !ok {
		t.Skip("needs Postgres")
	}
	f := newOAuthSecretFix(t, st, 1)
	f.save(f.app("sealed-1", "2027-06-01"), nil)
	if _, err := f.tell("e1", 1, f.secret()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if n, err := affected(tx.ExecContext(ctx, `DELETE FROM tenant_oauth_secret_notice WHERE tenant_id=?`, f.tenant)); err != nil || !n {
		t.Fatalf("hold the records: %v %v", n, err)
	}
	if _, err := st.SaveTenantGitOAuth(ctx, f.app("sealed-2", "2028-06-01"), nil); err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := st.DeleteTenantGitOAuth(ctx, f.tenant, "teams"); err != nil {
		t.Fatalf("remove: %v", err)
	}
}
