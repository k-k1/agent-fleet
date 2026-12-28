package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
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

// The fallback after a unique violation must not turn the refusal of somebody else's address
// into a success, whether or not the refused key already has a row.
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
				if got, err := st.UpsertIdentity(ctx, email, key, ""); !isUniqueViolation(err) {
					t.Errorf("upsert %s with a held address = %+v, %v, want a unique violation", key, got, err)
				}
			}
			if got, err := st.InviteIdentity(ctx, email, "newcomer", "default"); !isUniqueViolation(err) {
				t.Errorf("invite with a held address = %+v, %v, want a unique violation", got, err)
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
