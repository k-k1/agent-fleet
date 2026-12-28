package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslease"
)

func TestScheduleAdapterKeepsAWorkspaceAndAnError(t *testing.T) {
	res := &resolved{rt: stubRuntime{endpoint: "http://agent"}, ws: store.Workspace{ID: "ws"},
		ident: store.Identity{ID: "id"}, mv: store.MembershipView{MembershipID: "m"}, gitEpoch: 7}
	if back := resolvedOfSchedule(scheduleWorkspaceOf(res)); back.rt != res.rt || back.ws != res.ws || back.ident != res.ident || back.mv != res.mv || back.gitEpoch != res.gitEpoch {
		t.Errorf("the workspace changed on its way back: %+v", back)
	}
	e := &apiError{http.StatusConflict, "code", "message"}
	if back := fromScheduleErr(scheduleErr(e)); *back != *e {
		t.Errorf("the error changed on its way back: %+v", back)
	}
	// A nil has to stay nil: a pointer to an empty error would refuse every start.
	if scheduleErr(nil) != nil || fromScheduleErr(nil) != nil || scheduleWorkspaceOf(nil) != nil {
		t.Error("a nil did not stay nil")
	}
}

// The wake's booking check runs under the lease, and its refusal is what the fire reads back.
func TestScheduleAdapterStartsOnlyWhenAllowed(t *testing.T) {
	st, ws, mgr := reaperLifecycleFixture(t)
	rt := stubRuntime{state: "stopped"}
	mgr.rtFactory = fixedRuntimeFactory{rt: rt}
	res := &schedsrv.Workspace{RT: rt, WS: ws, MV: store.MembershipView{MembershipID: ws.MembershipID}}
	refusal := &schedsrv.APIError{Status: http.StatusConflict, Code: "not_now", Message: "no"}
	leased := func(ctx context.Context) *schedsrv.APIError {
		if l, err := wslease.Acquire(ctx, st, ws.MembershipID); err == nil {
			l.Close()
			t.Error("the check ran without the workspace's lifecycle lease")
		}
		return refusal
	}
	cp := newScheduleCP(mgr)
	for name, got := range map[string]*schedsrv.APIError{
		"StartUnattended": cp.StartUnattended(t.Context(), res, leased),
		"UnderLifecycle":  cp.UnderLifecycle(t.Context(), res, leased),
	} {
		if got == nil || *got != *refusal {
			t.Errorf("%s = %+v, want the refusal as it was", name, got)
		}
	}
	if aerr := cp.UnderLifecycle(t.Context(), res, func(context.Context) *schedsrv.APIError { return nil }); aerr != nil {
		t.Errorf("an operation that succeeds = %+v, want nil", aerr)
	}
}
