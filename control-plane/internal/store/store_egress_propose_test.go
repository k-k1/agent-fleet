package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

func TestProposeAllowlistSQLite(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkProposeAllowlist(t, st)
}

func TestProposeAllowlistPostgres(t *testing.T) {
	url, ok := pgtest.Schema(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
	}
	st, err := OpenPostgres(url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkProposeAllowlist(t, st)
}

func proposal(entry string) (AllowlistEntry, AuditLog) {
	return AllowlistEntry{ID: NewID(), Entry: entry, State: "proposed", AddedAt: NowTS()},
		AuditLog{ID: NewID(), ActorKind: "user", ActorID: "u", Action: "egress.propose", Target: entry, At: NowTS()}
}

// checkProposeAllowlist: an entry already active or asked for, however old, is found and nothing
// is written; concurrent requests for one entry file one row; concurrent requests for different
// entries never pass the cap; each filed row has its audit row.
func checkProposeAllowlist(t *testing.T, st *SQL) {
	t.Helper()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// An old active row behind more than a thousand newer ones still counts.
	if err := st.AddAllowlist(ctx, AllowlistEntry{ID: NewID(), Entry: "old.example.com", State: "active", AddedAt: "2000-01-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1001; i++ {
		if err := st.AddAllowlist(ctx, AllowlistEntry{ID: NewID(), Entry: fmt.Sprintf("r%d.example.com", i), State: "retired", AddedAt: NowTS()}); err != nil {
			t.Fatal(err)
		}
	}
	e, a := proposal("old.example.com")
	if got, found, err := st.ProposeAllowlist(ctx, e, 10, a); err != nil || !found || got.State != "active" {
		t.Fatalf("old active row = %+v %v %v", got, found, err)
	}
	// A retired entry may be asked for again.
	e, a = proposal("r0.example.com")
	if _, found, err := st.ProposeAllowlist(ctx, e, 10, a); err != nil || found {
		t.Fatalf("retired entry = %v %v", found, err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, a := proposal("same.example.com")
			if _, _, err := st.ProposeAllowlist(ctx, e, 100, a); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	rows, err := st.ListAllowlist(ctx, "proposed", 5000)
	if err != nil {
		t.Fatal(err)
	}
	same := 0
	for _, r := range rows {
		if r.Entry == "same.example.com" {
			same++
		}
	}
	if same != 1 {
		t.Errorf("%d rows for one entry asked for at once", same)
	}

	const max = 5
	var full sync.Map
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e, a := proposal(fmt.Sprintf("n%d.example.com", i))
			if _, _, err := st.ProposeAllowlist(ctx, e, max, a); errors.Is(err, ErrAllowlistProposalsFull) {
				full.Store(i, true)
			} else if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	rows, _ = st.ListAllowlist(ctx, "proposed", 5000)
	if len(rows) != max {
		t.Errorf("%d open requests, the cap is %d", len(rows), max)
	}
	audits, _ := st.ListAuditByTenant(ctx, "", 100)
	filed := 0
	for _, l := range audits {
		if l.Action == "egress.propose" {
			filed++
		}
	}
	if filed != len(rows) {
		t.Errorf("%d audit rows for %d filed requests", filed, len(rows))
	}
}
