package schedsrv

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

// testCP is a Control Plane that has a store and an HTTP client and allows every route. What needs
// more (a start, the lifecycle lease, a member's sign-in) is tested in package main against the real
// adapter; a call to one of those here panics on the nil CP.
type testCP struct {
	CP
	st store.Store
}

func scheduleCPOn(st store.Store) CP { return testCP{st: st} }

func (c testCP) Store() store.Store                { return c.st }
func (c testCP) AgentClient() *http.Client         { return http.DefaultClient }
func (c testCP) AgentLongCallClient() *http.Client { return http.DefaultClient }

func (c testCP) ProvidedRouteRefusal(context.Context, string, string) *APIError { return nil }
func (c testCP) RoutePolicyRefusal(context.Context, string, string) *APIError   { return nil }

func (c testCP) AgentSessions(ctx context.Context, rt runtime.Runtime) ([]agentsession.Session, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rt.Endpoint()+"/sessions", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("agent /sessions: %s", resp.Status)
	}
	var body agentsession.Envelope
	err = json.NewDecoder(resp.Body).Decode(&body)
	return body.Sessions, err
}

// stubRuntime is a workspace at a fixed address, running unless state says otherwise.
type stubRuntime struct {
	endpoint string
	token    string
	state    string
}

func (s stubRuntime) Start(context.Context) error { return nil }
func (s stubRuntime) Stop(context.Context) error  { return nil }
func (s stubRuntime) State(context.Context) string {
	if s.state != "" {
		return s.state
	}
	return "running"
}
func (s stubRuntime) Endpoint() string { return s.endpoint }
func (s stubRuntime) Token() string    { return s.token }
func (s stubRuntime) Name() string     { return "stub" }

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %d %s: %v", rec.Code, rec.Body.String(), err)
	}
	return v
}

func openMigratedSQLite(path string) (*store.SQL, error) { return storetest.OpenMigratedSQLite(path) }

// eachStoreDialect runs f on SQLite and, when AF_TEST_DATABASE_URL is set, Postgres.
func eachStoreDialect(t *testing.T, f func(t *testing.T, st *store.SQL)) {
	t.Run("sqlite", func(t *testing.T) {
		st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		if err := st.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
		f(t, st)
	})
	t.Run("postgres", func(t *testing.T) {
		url, ok := storetest.MigratedPostgres(t)
		if !ok {
			t.Skip("set AF_TEST_DATABASE_URL to run the Postgres half")
		}
		st, err := store.OpenPostgres(url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		if err := st.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
		f(t, st)
	})
}

// schedEnv is a tenant with the members "a", "b" and "c" (name -> membership id).
type schedEnv struct {
	st      *store.SQL
	t1      store.Tenant
	members map[string]string
}

func eachDialect(t *testing.T, f func(t *testing.T, e *schedEnv)) {
	eachStoreDialect(t, func(t *testing.T, st *store.SQL) {
		ctx := context.Background()
		t1, err := st.EnsureDefaultTenant(ctx)
		if err != nil {
			t.Fatal(err)
		}
		e := &schedEnv{st: st, t1: t1, members: map[string]string{}}
		for _, name := range []string{"a", "b", "c"} {
			id, err := st.UpsertIdentity(ctx, name+"@example.com", name, "")
			if err != nil {
				t.Fatal(err)
			}
			mem, err := st.EnsureMembership(ctx, id.ID, t1.ID, "member")
			if err != nil {
				t.Fatal(err)
			}
			e.members[name] = mem.ID
		}
		f(t, e)
	})
}
