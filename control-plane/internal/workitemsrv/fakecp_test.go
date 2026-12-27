package workitemsrv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

// fakeCP takes every request for the Console's own and signs nothing. The real check and the real
// mark are tested through package main's wiring (workitems_wiring_test.go).
type fakeCP struct{}

func (fakeCP) MemberRequestCheck(*http.Request) *APIError { return nil }
func (fakeCP) SignMember(*Resolved, string, string, []byte) (string, string, *APIError) {
	return "X-Mark", "", nil
}

type stubRuntime struct {
	endpoint string
	token    string
	state    string // "" = running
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

// The write-backs stop at the first refusal of the Control Plane: nothing reaches the Agent and
// nothing is written to the ledger.
type refusingCP struct{ check, sign *APIError }

func (c refusingCP) MemberRequestCheck(*http.Request) *APIError { return c.check }
func (c refusingCP) SignMember(*Resolved, string, string, []byte) (string, string, *APIError) {
	return "", "", c.sign
}

func TestWorkItemWriteBacksStopAtTheControlPlanesRefusal(t *testing.T) {
	no := &APIError{Status: http.StatusForbidden, Code: "refused_here", Message: "no"}
	for name, cp := range map[string]refusingCP{"check": {check: no}, "sign": {sign: no}} {
		env := newWorkItemEnv(t, "running")
		reached := 0
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ }))
		env.api.cp = cp
		for action, post := range map[string]func(*httptest.ResponseRecorder){
			"merge": func(w *httptest.ResponseRecorder) {
				env.api.Merge(w, consoleMergeReq(mergeBody), mergeRes(env, srv.URL, "running"))
			},
			"comment": func(w *httptest.ResponseRecorder) {
				env.api.Comment(w, consoleCommentReq(`{"key":"acme/web#1","body":"hi"}`), mergeRes(env, srv.URL, "running"))
			},
		} {
			w := httptest.NewRecorder()
			post(w)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "refused_here") || reached != 0 {
				t.Errorf("%s refused at the %s: %d %s, agent reached %d times", action, name, w.Code, w.Body, reached)
			}
		}
		srv.Close()
		if rows, err := env.st.ListAuditByTenant(context.Background(), "", 10); err != nil || len(rows) != 0 {
			t.Errorf("%s: a refused write-back is in the ledger: %v %v", name, rows, err)
		}
	}
}
