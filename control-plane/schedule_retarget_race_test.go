package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// noLedgerStore fails every separate ledger write, which is what a database error between two writes
// looks like to the PATCH handler.
type noLedgerStore struct{ store.ScheduleStore }

func (noLedgerStore) SetScheduleReuse(context.Context, store.Schedule, string, string, int, string) (bool, error) {
	return false, errors.New("the ledger write failed")
}

// A member points a pinned schedule at another session while a fire that read the old target is still
// delivering. That fire finishes where it started, but it must not write the old session back: the
// next fire goes to the new target (#5492). The fire either sends to the old target or, when that is
// gone, creates a replacement for it. On both dialects.
func TestRetargetDuringAFireWins(t *testing.T) {
	eachStoreDialect(t, func(t *testing.T, st *store.SQL) {
		ctx := context.Background()
		mid := realMembership(t, st, ctx)
		mv := store.MembershipView{MembershipID: mid, TenantID: "default"}
		for _, c := range []struct {
			name, id string
			sessions []agentsession.Session
			during   func(r *http.Request) bool // the Agent call the retarget lands in
			fired    string                     // where the first fire went
		}{
			{"it sends to the old target", "sch_send",
				[]agentsession.Session{{Name: "old", Alive: true, State: "idle"}, {Name: "new", Alive: true, State: "idle"}},
				func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/input") }, "old"},
			{"it recreates the old target", "sch_recreate",
				[]agentsession.Session{{Name: "new", Alive: true, State: "idle"}},
				func(r *http.Request) bool { return r.Method == http.MethodPost && r.URL.Path == "/sessions" }, "recreated"},
		} {
			t.Run(c.name, func(t *testing.T) {
				slot := time.Now().Add(-time.Minute).UTC()
				sch := store.Schedule{ID: c.id, MembershipID: mid, TenantID: "default", SpecKind: "interval", Spec: "3600",
					Prompt: "go", SessionMode: "reuse", ReuseTarget: "old", Enabled: true, NextRun: slot.Format(time.RFC3339),
					CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}
				applyScheduleDefaults(&sch)
				if err := st.CreateSchedule(ctx, sch); err != nil {
					t.Fatal(err)
				}
				api := newScheduleAPI(scheduleCPOn(st))
				api.store = noLedgerStore{st}
				a := &fakeAgent{sessions: c.sessions, newName: "recreated"}
				var once sync.Once
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if c.during(r) {
						once.Do(func() {
							rr := consolePatch(api, mv, `{"reuse_target":"new"}`, c.id)
							if rr.Code != http.StatusOK {
								t.Errorf("retarget during the fire: %d %s", rr.Code, rr.Body.String())
							}
						})
					}
					a.handler().ServeHTTP(w, r)
				}))
				t.Cleanup(srv.Close)
				f := &wakeFirer{cp: scheduleCPOn(st)}
				res := &schedsrv.Workspace{RT: stubRuntime{endpoint: srv.URL}}
				fire := func() string {
					t.Helper()
					cur, _, err := st.GetSchedule(ctx, c.id)
					if err != nil {
						t.Fatal(err)
					}
					status, session, err := f.fireReuse(ctx, res, cur, slot)
					if err != nil || status != "fired" {
						t.Fatalf("status=%q err=%v, want fired", status, err)
					}
					return session
				}

				if got := fire(); got != c.fired {
					t.Fatalf("the fire under way went to %q, want %q", got, c.fired)
				}
				got, _, _ := st.GetSchedule(ctx, c.id)
				if got.ReuseTarget != "new" || got.ReuseSession != "" || got.ReuseStartedAt != "" || got.ReuseRunCount != 0 {
					t.Fatalf("after the fire: target=%q ledger=%q/%q/%d, want new and an empty ledger",
						got.ReuseTarget, got.ReuseSession, got.ReuseStartedAt, got.ReuseRunCount)
				}
				if got := fire(); got != "new" {
					t.Fatalf("the next fire went to %q, want new", got)
				}
				if got, _, _ := st.GetSchedule(ctx, c.id); got.ReuseSession != "new" || got.ReuseRunCount != 1 {
					t.Fatalf("ledger = %q/%d, want new/1", got.ReuseSession, got.ReuseRunCount)
				}
			})
		}
	})
}
