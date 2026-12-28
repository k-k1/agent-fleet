package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// identityRaceStore opens a migrated Postgres, or skips: SQLite serialises writers, so the
// races below exist on Postgres only.
func identityRaceStore(t *testing.T) *SQL {
	t.Helper()
	dsn, ok := migratedPostgres(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run the Postgres race tests")
	}
	st, err := OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// invited invites the person to one fixed tenant and returns the identity.
func invited(st *SQL, email, key string) (Identity, error) {
	ctx := context.Background()
	tn, ok, err := st.GetTenantBySlug(ctx, "inviting")
	if err == nil && !ok {
		_, _ = st.CreateTenant(ctx, "inviting", "Inviting") // a concurrent caller may win this
		tn, _, err = st.GetTenantBySlug(ctx, "inviting")
	}
	if err != nil {
		return Identity{}, err
	}
	ident, _, err := st.Invite(ctx, email, key, tn.ID, "member")
	return ident, err
}

// lockWaiters counts this database's sessions that wait for another transaction to end.
func lockWaiters(t *testing.T, st *SQL) int {
	t.Helper()
	var n int
	if err := st.db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM pg_locks l
		JOIN pg_stat_activity a ON a.pid=l.pid
		WHERE NOT l.granted AND l.locktype='transactionid' AND a.datname=current_database()`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type inviteResult struct {
	ident Identity
	err   error
}

// startInvite runs one invite in the background and returns once it either waits for a lock
// (as the want-th waiter) or has finished.
func startInvite(t *testing.T, st *SQL, want int, email, key, tenantID string) <-chan inviteResult {
	t.Helper()
	done := make(chan inviteResult, 1)
	go func() {
		ident, _, err := st.Invite(context.Background(), email, key, tenantID, "member")
		done <- inviteResult{ident, err}
	}()
	for deadline := time.Now().Add(30 * time.Second); len(done) == 0 && lockWaiters(t, st) < want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the invite neither finished nor waited for a lock")
		}
	}
	return done
}

// Two tenants invite one new user key at once, the first by key only and the second with an
// address. The second must not slip in between the first one's identity and its membership: it
// would be accepted and its address dropped. A lock on the first tenant's row, which the
// foreign key of its membership needs, parks the first invite exactly there.
func TestInviteByAnotherTenantBetweenIdentityAndMembership(t *testing.T) {
	st := identityRaceStore(t)
	ctx := context.Background()
	const key, email = "newbie-key", "newbie@example.com"
	byKey, err := st.CreateTenant(ctx, "by-key", "By key")
	if err != nil {
		t.Fatal(err)
	}
	withEmail, err := st.CreateTenant(ctx, "with-email", "With email")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT id FROM tenant WHERE id=? FOR UPDATE`, byKey.ID); err != nil {
		t.Fatal(err)
	}
	first := startInvite(t, st, 1, "", key, byKey.ID)
	if len(first) != 0 {
		t.Fatalf("the first invite was not parked: %+v", <-first)
	}
	// Visible now, the identity would look unheld to an invite that finishes before the first
	// one takes the row lock.
	if row, ok, err := st.GetIdentityByUserKey(ctx, key); err != nil || ok {
		t.Errorf("identity %+v is visible before its membership (%v)", row, err)
	}
	second := startInvite(t, st, 2, email, key, withEmail.ID)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	a, b := <-first, <-second
	if a.err != nil || a.ident.UserKey != key {
		t.Errorf("invite by key = %+v, %v, want it to succeed", a.ident, a.err)
	}
	if !errors.Is(b.err, ErrIdentityInOtherTenant) {
		t.Errorf("invite with an address = %+v, %v, want ErrIdentityInOtherTenant", b.ident, b.err)
	}
	if _, ok, err := st.GetMembership(ctx, a.ident.ID, withEmail.ID); err != nil || ok {
		t.Errorf("the refused invite left a membership: %v %v", ok, err)
	}
}

// The other order: the address arrives first, so the invite by key joins an identity that has
// it, and both succeed with nothing dropped.
func TestInviteByKeyWaitsForTheInviteWithAnAddress(t *testing.T) {
	st := identityRaceStore(t)
	ctx := context.Background()
	const key, email = "newbie-key", "newbie@example.com"
	byKey, _ := st.CreateTenant(ctx, "by-key", "By key")
	withEmail, err := st.CreateTenant(ctx, "with-email", "With email")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT id FROM tenant WHERE id=? FOR UPDATE`, withEmail.ID); err != nil {
		t.Fatal(err)
	}
	first := startInvite(t, st, 1, email, key, withEmail.ID)
	second := startInvite(t, st, 2, "", key, byKey.ID)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	a, b := <-first, <-second
	if a.err != nil || b.err != nil || a.ident.ID != b.ident.ID || a.ident.Email != email || b.ident.Email != email {
		t.Errorf("invites = %+v and %+v, want one identity with the address", a, b)
	}
}

// Another person's login puts an address on the placeholder an invite has just chosen. The
// invite must not add that person to the roster; it starts over and gets a key of its own.
func TestInviteLosesThePlaceholderToAnotherPerson(t *testing.T) {
	st := identityRaceStore(t)
	ctx := context.Background()
	placeholder, err := st.UpsertIdentity(ctx, "", "a-b-x", "")
	if err != nil {
		t.Fatal(err)
	}
	tn, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE identity SET email='a.b@x' WHERE user_key='a-b-x'`); err != nil {
		t.Fatal(err)
	}
	done := startInvite(t, st, 1, "a-b@x", "a-b-x", tn.ID)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.ident.ID == placeholder.ID || got.ident.Email != "a-b@x" {
		t.Errorf("invite = %+v, %v, want an identity of its own", got.ident, got.err)
	}
	if _, ok, err := st.GetMembership(ctx, placeholder.ID, tn.ID); err != nil || ok {
		t.Errorf("the other person is on the roster: %v %v", ok, err)
	}
}

// Somebody deletes a removed membership for good while an administrator re-invites the person.
// The delete's transaction still shows the row to the invite's read and holds its lock, so the
// invite's update waits and then finds no row. The invite must add a new membership instead of
// reporting the deleted one as restored.
func TestReinviteWhileTheMembershipIsDeleted(t *testing.T) {
	st := identityRaceStore(t)
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	for name, invite := range map[string]func(Identity) (MemberInvite, error){
		"by address": func(id Identity) (MemberInvite, error) {
			_, inv, err := st.Invite(ctx, id.Email, id.UserKey, tn.ID, "member")
			return inv, err
		},
		"by identity": func(id Identity) (MemberInvite, error) {
			return st.InviteMember(ctx, id.ID, tn.ID, "member")
		},
	} {
		t.Run(name, func(t *testing.T) {
			key := strings.ReplaceAll(name, " ", "-")
			ident, old, err := st.Invite(ctx, key+"@example.com", key, tn.ID, "tenant_admin")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SetMembershipStatus(ctx, old.Membership.ID, "inactive"); err != nil {
				t.Fatal(err)
			}
			tx, err := st.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := st.deleteMembershipTx(ctx, tx, old.Membership.ID); err != nil {
				t.Fatal(err)
			}
			type result struct {
				inv MemberInvite
				err error
			}
			done := make(chan result, 1)
			go func() {
				inv, err := invite(ident)
				done <- result{inv, err}
			}()
			for deadline := time.Now().Add(30 * time.Second); lockWaiters(t, st) == 0; time.Sleep(5 * time.Millisecond) {
				if len(done) != 0 {
					t.Fatalf("the invite did not wait for the delete: %+v", <-done)
				}
				if time.Now().After(deadline) {
					t.Fatal("the invite neither finished nor waited for a lock")
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			got := <-done
			if got.err != nil {
				t.Fatal(got.err)
			}
			if got.inv.Existed || got.inv.PrevStatus != "" || got.inv.PrevRole != "" {
				t.Errorf("invite = %+v, want a brand-new membership", got.inv)
			}
			m, ok, err := st.GetMembership(ctx, ident.ID, tn.ID)
			if err != nil || !ok {
				t.Fatalf("no membership after a successful invite: ok=%v err=%v", ok, err)
			}
			if m != got.inv.Membership || m.ID == old.Membership.ID || m.Role != "member" || m.Status != "active" {
				t.Errorf("membership = %+v, invite answered %+v, want a new active member", m, got.inv.Membership)
			}
		})
	}
}

// An administrator invites a person while that person's own login joins them to the same tenant.
// A trigger parks whichever of the two inserts first, after it has read that there is no
// membership; the other one then has to wait for it and find its row. If the login did not take
// the identity's lock, its insert would hold the unique index entry while the foreign key check
// waits for the invite, and Postgres would end one of them with a deadlock error.
func TestInviteWhileTheLoginJoinsTheTenant(t *testing.T) {
	st := identityRaceStore(t)
	ctx := context.Background()
	tn, err := st.CreateTenant(ctx, "sales", "Sales")
	if err != nil {
		t.Fatal(err)
	}
	// Each side joins with its own role, so the trigger can park one of them only.
	const inviteRole, loginRole = "tenant_admin", "member"
	for _, stmt := range []string{
		`CREATE TABLE join_gate(role TEXT PRIMARY KEY)`,
		fmt.Sprintf(`CREATE FUNCTION join_gate() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN
		 IF EXISTS (SELECT 1 FROM join_gate g WHERE g.role = NEW.role) THEN
		  PERFORM pg_advisory_xact_lock(hashtext('%s'));
		 END IF;
		 RETURN NEW; END$$`, tn.ID),
		`CREATE TRIGGER join_gate BEFORE INSERT ON membership FOR EACH ROW EXECUTE FUNCTION join_gate()`,
	} {
		if _, err := st.db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	atGate := func(t *testing.T) int {
		t.Helper()
		var n int
		if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_locks
			WHERE NOT granted AND locktype='advisory' AND objid::bigint = (hashtext(?)::bigint & 4294967295)
			AND database = (SELECT oid FROM pg_database WHERE datname=current_database())`, tn.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	type result struct {
		m       Membership
		existed bool
		prev    string
		err     error
	}
	invites := map[string]func(Identity) (MemberInvite, error){
		"by address": func(id Identity) (MemberInvite, error) {
			_, inv, err := st.Invite(ctx, id.Email, id.UserKey, tn.ID, inviteRole)
			return inv, err
		},
		"by identity": func(id Identity) (MemberInvite, error) {
			return st.InviteMember(ctx, id.ID, tn.ID, inviteRole)
		},
	}
	for name, invite := range invites {
		for _, inviteFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/invite first=%v", name, inviteFirst), func(t *testing.T) {
				key := fmt.Sprintf("%s-%v", strings.ReplaceAll(name, " ", "-"), inviteFirst)
				ident, err := st.UpsertIdentity(ctx, key+"@example.com", key, "")
				if err != nil {
					t.Fatal(err)
				}
				doInvite := func() result {
					inv, err := invite(ident)
					return result{inv.Membership, inv.Existed, inv.PrevStatus, err}
				}
				doLogin := func() result {
					m, err := st.EnsureMembership(ctx, ident.ID, tn.ID, loginRole)
					return result{m: m, err: err}
				}
				first, second, firstRole := doLogin, doInvite, loginRole
				if inviteFirst {
					first, second, firstRole = doInvite, doLogin, inviteRole
				}
				if _, err := st.db.ExecContext(ctx, `DELETE FROM join_gate`); err != nil {
					t.Fatal(err)
				}
				if _, err := st.db.ExecContext(ctx, `INSERT INTO join_gate(role) VALUES(?)`, firstRole); err != nil {
					t.Fatal(err)
				}
				gate, err := st.db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Rollback()
				if _, err := gate.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext(?))`, tn.ID); err != nil {
					t.Fatal(err)
				}
				// start returns once do waits as waiting reports it.
				start := func(who string, do func() result, waiting func(*testing.T) int) <-chan result {
					done := make(chan result, 1)
					go func() { done <- do() }()
					for deadline := time.Now().Add(30 * time.Second); waiting(t) == 0; time.Sleep(5 * time.Millisecond) {
						if len(done) != 0 {
							t.Fatalf("the %s did not wait: %+v", who, <-done)
						}
						if time.Now().After(deadline) {
							t.Fatalf("the %s neither finished nor waited", who)
						}
					}
					return done
				}
				a := start("first join", first, atGate)
				b := start("second join", second, func(t *testing.T) int { return lockWaiters(t, st) })
				if err := gate.Rollback(); err != nil {
					t.Fatal(err)
				}
				ra, rb := <-a, <-b
				if ra.err != nil || rb.err != nil {
					t.Fatalf("first join: %v, second join: %v, want both to succeed", ra.err, rb.err)
				}
				m, ok, err := st.GetMembership(ctx, ident.ID, tn.ID)
				if err != nil || !ok {
					t.Fatalf("no membership: ok=%v err=%v", ok, err)
				}
				if m.Role != firstRole || m.Status != "active" || ra.m != m || rb.m != m {
					t.Errorf("membership = %+v, first answered %+v, second %+v, want the first one's", m, ra.m, rb.m)
				}
				inv := rb
				if inviteFirst {
					inv = ra
				}
				if inv.existed == inviteFirst || (!inviteFirst && inv.prev != "active") {
					t.Errorf("invite = %+v, want existed=%v", inv, !inviteFirst)
				}
			})
		}
	}
}

// A refused invite leaves no identity behind: a placeholder without a membership would look
// free to any later invite.
func TestRefusedInviteLeavesNoIdentity(t *testing.T) {
	for name, st := range guardStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if _, _, err := st.Invite(ctx, "", "newbie-key", "no-such-tenant", "member"); err == nil {
				t.Fatal("an invite to a missing tenant succeeded")
			}
			if row, ok, err := st.GetIdentityByUserKey(ctx, "newbie-key"); err != nil || ok {
				t.Errorf("the refused invite left %+v, %v", row, err)
			}
		})
	}
}

// identityRace runs call n times at once for one new person per round and requires every
// call to succeed with the same identity, carrying the address.
func identityRace(t *testing.T, st *SQL, call func(i int, email, key string) (Identity, error)) {
	t.Helper()
	const rounds, n = 100, 10
	for round := range rounds {
		email := fmt.Sprintf("race-%d@example.com", round)
		key := fmt.Sprintf("race-%d-example-com", round)
		ids := make([]Identity, n)
		errs := make([]error, n)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				ids[i], errs[i] = call(i, email, key)
			}()
		}
		close(start)
		wg.Wait()
		for i := range n {
			if errs[i] != nil {
				t.Fatalf("round %d: call %d: %v", round, i, errs[i])
			}
			if ids[i].ID == "" || ids[i].ID != ids[0].ID || ids[i].UserKey != key || ids[i].Email != email {
				t.Fatalf("round %d: call %d = %+v, call 0 = %+v", round, i, ids[i], ids[0])
			}
		}
	}
}

func TestUpsertIdentityConcurrentSamePerson(t *testing.T) {
	st := identityRaceStore(t)
	identityRace(t, st, func(_ int, email, key string) (Identity, error) {
		return st.UpsertIdentity(context.Background(), email, key, "")
	})
}

func TestInviteIdentityConcurrentSamePerson(t *testing.T) {
	st := identityRaceStore(t)
	identityRace(t, st, func(_ int, email, key string) (Identity, error) {
		return invited(st, email, key)
	})
}

// Two people whose addresses reduce to one key ("a.b@x", "a-b@x") must end up as two
// identities even when their first logins overlap: sharing one means sharing its workspace.
func TestIdentityConcurrentKeyCollision(t *testing.T) {
	st := identityRaceStore(t)
	ctx := context.Background()
	calls := map[string]func(email, key string) (Identity, error){
		"upsert": func(email, key string) (Identity, error) { return st.UpsertIdentity(ctx, email, key, "") },
		"invite": func(email, key string) (Identity, error) { return invited(st, email, key) },
	}
	// Both people also race for the address-less row an invite by key leaves behind.
	calls["claim"] = calls["upsert"]
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			for round := range 100 {
				key := fmt.Sprintf("%s-%d-x", name, round)
				if name == "claim" {
					if _, err := st.UpsertIdentity(ctx, "", key, ""); err != nil {
						t.Fatal(err)
					}
				}
				emails := []string{fmt.Sprintf("%s.%d@x", name, round), fmt.Sprintf("%s-%d@x", name, round)}
				got := make([]Identity, 8)
				errs := make([]error, len(got))
				start := make(chan struct{})
				var wg sync.WaitGroup
				for i := range got {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						got[i], errs[i] = call(emails[i%2], key)
					}()
				}
				close(start)
				wg.Wait()
				for i := range got {
					if errs[i] != nil || got[i].Email != emails[i%2] || got[i].ID != got[i%2].ID {
						t.Fatalf("round %d: call %d for %s = %+v, %v", round, i, emails[i%2], got[i], errs[i])
					}
				}
				if got[0].ID == got[1].ID {
					t.Fatalf("round %d: both people got identity %+v", round, got[0])
				}
			}
		})
	}
}

// One person claims an address-less invite row while another one's login is about to. The
// second must notice, take a key of its own, and be reported as a new account. The row lock
// fixes the order: the login has read the empty address and its UPDATE waits.
func TestLoginLosesTheInviteRowToAnotherPerson(t *testing.T) {
	st := identityRaceStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	placeholder, err := st.UpsertIdentity(ctx, "", "a-b-x", "")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var xid string
	if err := tx.QueryRowContext(ctx, `SELECT pg_current_xact_id()::text`).Scan(&xid); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE identity SET email='a.b@x' WHERE user_key='a-b-x'`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		ident Identity
		isNew bool
		err   error
	}
	done := make(chan result, 1)
	go func() {
		ident, isNew, err := st.createIdentityForLogin(ctx, "a-b@x", "a-b-x", "")
		done <- result{ident, isNew, err}
	}()
	for waiting := 0; waiting == 0; time.Sleep(5 * time.Millisecond) {
		if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_locks
			WHERE NOT granted AND locktype='transactionid' AND transactionid::text=?`, xid).Scan(&waiting); err != nil {
			t.Fatalf("the login never waited for the row: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.ident.ID == placeholder.ID || got.ident.Email != "a-b@x" || !got.isNew {
		t.Errorf("login = %+v isNew=%v err=%v, want a new identity of its own", got.ident, got.isNew, got.err)
	}
	if row, _, err := st.GetIdentityByUserKey(ctx, "a-b-x"); err != nil || row.ID != placeholder.ID || row.Email != "a.b@x" {
		t.Errorf("invite row = %+v, %v, want it to stay with a.b@x", row, err)
	}
	// Without a rival, claiming an invite row is not a new account.
	if _, err := st.UpsertIdentity(ctx, "", "c-x", ""); err != nil {
		t.Fatal(err)
	}
	if ident, isNew, err := st.createIdentityForLogin(ctx, "c@x", "c-x", ""); err != nil || isNew || ident.UserKey != "c-x" {
		t.Errorf("claim = %+v isNew=%v err=%v, want the invite row and no new account", ident, isNew, err)
	}
}

// The interleaving itself, on every run: a row for the key appears after the caller chose
// the key and before its insert runs.
func TestIdentityRowAppearsDuringTheInsert(t *testing.T) {
	const key, email = "raced-key", "raced@example.com"
	calls := map[string]func(*SQL) (Identity, error){
		"upsert": func(st *SQL) (Identity, error) {
			return st.UpsertIdentity(context.Background(), email, key, "")
		},
		"invite": func(st *SQL) (Identity, error) {
			return invited(st, email, key)
		},
	}
	for name, call := range calls {
		for _, tc := range []struct {
			rowEmail  string
			same      bool   // the caller ends up on the row that appeared
			rowAfter  string // that row's address afterwards, for upsert
			rowInvite string // and for invite, which never writes an address
		}{
			{email, true, email, email},
			{"", true, email, ""},
			{"other@example.com", false, "other@example.com", "other@example.com"},
		} {
			t.Run(fmt.Sprintf("%s/row=%q", name, tc.rowEmail), func(t *testing.T) {
				ctx := context.Background()
				st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { st.Close() })
				if _, err := st.db.ExecContext(ctx, `CREATE TRIGGER raced BEFORE INSERT ON identity
					WHEN NEW.id <> 'winner' AND NOT EXISTS (SELECT 1 FROM identity WHERE id='winner') BEGIN
					  INSERT INTO identity(id, email, user_key) VALUES('winner', '`+tc.rowEmail+`', '`+key+`');
					END`); err != nil {
					t.Fatal(err)
				}
				got, err := call(st)
				if err != nil {
					t.Fatal(err)
				}
				want := tc.rowAfter
				if name == "invite" {
					want = tc.rowInvite
				}
				if (got.ID == "winner") != tc.same {
					t.Errorf("got %+v, want the row that appeared: %v", got, tc.same)
				}
				if !tc.same && got.Email != email {
					t.Errorf("own identity = %+v, want the address %s", got, email)
				}
				row, _, err := st.GetIdentityByUserKey(ctx, key)
				if err != nil || row.ID != "winner" || row.Email != want {
					t.Errorf("row that appeared = %+v, %v, want the address %q", row, err, want)
				}
			})
		}
	}
}

// An address-less row for the key appears while another key holds the address. Taking that
// row would accept an invite the address had already refused.
func TestIdentityHeldAddressStaysRefusedWhenARowAppears(t *testing.T) {
	const key, email = "raced-key", "held@example.com"
	ctx := context.Background()
	calls := map[string]func(*SQL) (Identity, error){
		"upsert": func(st *SQL) (Identity, error) { return st.UpsertIdentity(ctx, email, key, "") },
		"invite": func(st *SQL) (Identity, error) { return invited(st, email, key) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			if _, err := st.UpsertIdentity(ctx, email, "holder", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.ExecContext(ctx, `CREATE TRIGGER raced BEFORE INSERT ON identity
				WHEN NEW.id <> 'winner' AND NOT EXISTS (SELECT 1 FROM identity WHERE id='winner') BEGIN
				  INSERT INTO identity(id, email, user_key) VALUES('winner', '', '`+key+`');
				END`); err != nil {
				t.Fatal(err)
			}
			if got, err := call(st); !errors.Is(err, ErrIdentityHeld) {
				t.Errorf("got %+v, %v, want ErrIdentityHeld", got, err)
			}
			if name == "invite" {
				return // the trigger's row is part of the refused invite's transaction
			}
			if row, _, err := st.GetIdentityByUserKey(ctx, key); err != nil || row.ID != "winner" || row.Email != "" {
				t.Errorf("row that appeared = %+v, %v, want it untouched", row, err)
			}
		})
	}
}

func TestInviteCandidate(t *testing.T) {
	for name, st := range guardStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			for key, email := range map[string]string{"empty": "", "owner": "taken@example.com"} {
				if _, err := st.UpsertIdentity(ctx, email, key, ""); err != nil {
					t.Fatal(err)
				}
			}
			for _, tc := range []struct {
				key, email  string
				held, found bool
			}{
				{"empty", "taken@example.com", true, true},
				{"empty", "free@example.com", false, true},
				{"empty", "", false, true},
				{"owner", "taken@example.com", false, true}, // its own address is not held by another
				{"missing", "taken@example.com", false, false},
			} {
				ident, held, found, err := st.inviteCandidate(ctx, st.db, tc.email, tc.key)
				if err != nil || held != tc.held || found != tc.found || (found && ident.UserKey != tc.key) {
					t.Errorf("%s for %q = %+v held=%v found=%v err=%v, want held=%v found=%v",
						tc.key, tc.email, ident, held, found, err, tc.held, tc.found)
				}
			}
		})
	}
}

// Starting over after a lost race must not turn the refusal of somebody else's address into a
// success, whether or not the refused key already has a row.
func TestIdentityEmailHeldByAnotherKeyIsRefused(t *testing.T) {
	for name, st := range guardStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			const email = "held@example.com"
			holder, err := st.UpsertIdentity(ctx, email, "holder", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.UpsertIdentity(ctx, "", "placeholder", ""); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"newcomer", "placeholder"} {
				if got, err := st.UpsertIdentity(ctx, email, key, ""); !errors.Is(err, ErrIdentityHeld) {
					t.Errorf("upsert %s with a held address = %+v, %v, want ErrIdentityHeld", key, got, err)
				}
			}
			if got, err := invited(st, email, "newcomer"); !errors.Is(err, ErrIdentityHeld) {
				t.Errorf("invite with a held address = %+v, %v, want ErrIdentityHeld", got, err)
			}
			// An invite never writes the address of a row that was there before, so it has
			// nothing to refuse.
			if got, err := invited(st, email, "placeholder"); err != nil || got.UserKey != "placeholder" {
				t.Errorf("invite of an existing row = %+v, %v, want the row", got, err)
			}
			if _, ok, err := st.GetIdentityByUserKey(ctx, "newcomer"); err != nil || ok {
				t.Errorf("refused key has a row: ok=%v err=%v", ok, err)
			}
			if got, _, err := st.GetIdentityByUserKey(ctx, "placeholder"); err != nil || got.Email != "" {
				t.Errorf("placeholder after the refusal = %+v, %v, want no address", got, err)
			}
			if got, _, err := st.GetIdentityByUserKey(ctx, "holder"); err != nil || got.ID != holder.ID || got.Email != email {
				t.Errorf("holder after the refusals = %+v, %v", got, err)
			}
		})
	}
}
