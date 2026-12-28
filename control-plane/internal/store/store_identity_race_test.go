package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
		return st.InviteIdentity(context.Background(), email, key, "default")
	})
}

// Two people whose addresses reduce to one key ("a.b@x", "a-b@x") must end up as two
// identities even when their first logins overlap: sharing one means sharing its workspace.
func TestIdentityConcurrentKeyCollision(t *testing.T) {
	st := identityRaceStore(t)
	ctx := context.Background()
	calls := map[string]func(email, key string) (Identity, error){
		"upsert": func(email, key string) (Identity, error) { return st.UpsertIdentity(ctx, email, key, "") },
		"invite": func(email, key string) (Identity, error) { return st.InviteIdentity(ctx, email, key, "default") },
	}
	// Both people also race for the address-less row an invite by key leaves behind.
	calls["claim"] = calls["upsert"]
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			for round := range 100 {
				key := fmt.Sprintf("%s-%d-x", name, round)
				if name == "claim" {
					if _, err := st.InviteIdentity(ctx, "", key, "default"); err != nil {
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
	placeholder, err := st.InviteIdentity(ctx, "", "a-b-x", "default")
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
	if _, err := st.InviteIdentity(ctx, "", "c-x", "default"); err != nil {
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
			return st.InviteIdentity(context.Background(), email, key, "default")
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
		"invite": func(st *SQL) (Identity, error) { return st.InviteIdentity(ctx, email, key, "default") },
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
				ident, held, found, err := st.inviteCandidate(ctx, tc.email, tc.key)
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
			if got, err := st.InviteIdentity(ctx, email, "newcomer", "default"); !errors.Is(err, ErrIdentityHeld) {
				t.Errorf("invite with a held address = %+v, %v, want ErrIdentityHeld", got, err)
			}
			// An invite never writes the address of a row that was there before, so it has
			// nothing to refuse.
			if got, err := st.InviteIdentity(ctx, email, "placeholder", "default"); err != nil || got.UserKey != "placeholder" {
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
