package main

// schedule_wiring.go — the seam onto scheduled execution (internal/schedsrv): the implementation of
// its CP. No product logic belongs here.

import (
	"context"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/wslease"
)

// scheduleCPAdapter answers schedsrv.CP from the manager. It reads every value at the call, because a
// test or a reload may change the manager after the adapter was made.
type scheduleCPAdapter struct{ m *manager }

func newScheduleCP(m *manager) schedsrv.CP { return scheduleCPAdapter{m} }

func scheduleErr(e *apiError) *schedsrv.APIError {
	if e == nil {
		return nil
	}
	return &schedsrv.APIError{Status: e.status, Code: e.code, Message: e.message}
}

// fromScheduleErr is scheduleErr the other way, for an error that passes through the workspace
// lifecycle and comes back.
func fromScheduleErr(e *schedsrv.APIError) *apiError {
	if e == nil {
		return nil
	}
	return &apiError{status: e.Status, code: e.Code, message: e.Message}
}

func scheduleWorkspaceOf(res *resolved) *schedsrv.Workspace {
	if res == nil {
		return nil
	}
	return &schedsrv.Workspace{RT: res.rt, WS: res.ws, Ident: res.ident, MV: res.mv, GitEpoch: res.gitEpoch}
}

func resolvedOfSchedule(w *schedsrv.Workspace) *resolved {
	return &resolved{rt: w.RT, ws: w.WS, ident: w.Ident, mv: w.MV, gitEpoch: w.GitEpoch}
}

// workspaces is the workspace API a fire starts and locks the workspace through.
func (c scheduleCPAdapter) workspaces() workspaceAPI { return newWorkspaceAPI(c.m, true) }

func (c scheduleCPAdapter) Store() store.Store { return c.m.store }

func (c scheduleCPAdapter) VerifyBridge(ctx context.Context, signKey []byte, token string, verify func([]byte, string) (string, bool)) (string, bool) {
	return c.m.verifyBridge(ctx, signKey, token, verify)
}

func (c scheduleCPAdapter) SigningRoot() []byte { return c.m.tokenSigningRoot() }

func (c scheduleCPAdapter) Resolve(ctx context.Context, identityID, membershipID string) (*schedsrv.Workspace, *schedsrv.APIError) {
	res, aerr := c.m.resolveByMembership(ctx, identityID, membershipID)
	return scheduleWorkspaceOf(res), scheduleErr(aerr)
}

func (c scheduleCPAdapter) ReadRuntime(ws store.Workspace) runtime.Runtime {
	return c.m.runtimeFor(ws, noSecretKeys)
}

func (c scheduleCPAdapter) StartUnattended(ctx context.Context, w *schedsrv.Workspace, allowed func(context.Context) *schedsrv.APIError) *schedsrv.APIError {
	var may func(context.Context) *apiError
	if allowed != nil {
		may = func(ctx context.Context) *apiError { return fromScheduleErr(allowed(ctx)) }
	}
	return scheduleErr(c.workspaces().ensureWorkspaceStartedUnattendedIf(ctx, resolvedOfSchedule(w), may))
}

func (c scheduleCPAdapter) StartUnattendedDecided(ctx context.Context, w *schedsrv.Workspace, env []string, decide func(context.Context) *schedsrv.APIError) *schedsrv.APIError {
	ctx = withStartDecision(ctx, func(ctx context.Context) *apiError { return fromScheduleErr(decide(ctx)) })
	return scheduleErr(c.workspaces().ensureWorkspaceStartedUnattendedIf(ctx, resolvedOfSchedule(w), nil, env...))
}

func (c scheduleCPAdapter) UnderLifecycle(ctx context.Context, w *schedsrv.Workspace, op func(context.Context) *schedsrv.APIError) *schedsrv.APIError {
	return scheduleErr(c.workspaces().withWorkspaceLifecycle(ctx, resolvedOfSchedule(w), w.RT, func(ctx context.Context, lease *wslease.Guard) *apiError {
		if err := lease.Checkpoint(ctx); err != nil {
			return workspaceLifecycleLeaseError(err)
		}
		return fromScheduleErr(op(ctx))
	}))
}

func (c scheduleCPAdapter) TrackConnection(ctx context.Context, workspaceID string) (func(), error) {
	return c.m.trackWorkspaceConnection(ctx, workspaceID, "")
}

func (c scheduleCPAdapter) TouchWorkspace(ctx context.Context, workspaceID string) error {
	return c.m.touchWorkspace(ctx, workspaceID)
}

func (c scheduleCPAdapter) AgentClient() *http.Client         { return agentHTTPClient }
func (c scheduleCPAdapter) AgentLongCallClient() *http.Client { return agentLongCallClient }

func (c scheduleCPAdapter) AgentSessions(ctx context.Context, rt runtime.Runtime) ([]agentsession.Session, error) {
	return c.m.agentSessions(ctx, rt)
}

func (c scheduleCPAdapter) ProvidedRouteRefusal(ctx context.Context, membershipID, route string) *schedsrv.APIError {
	return scheduleErr(providedRouteCreateRefusal(ctx, membershipID, route))
}

func (c scheduleCPAdapter) RoutePolicyRefusal(ctx context.Context, tenantID, route string) *schedsrv.APIError {
	return scheduleErr(routePolicyCreateRefusal(ctx, c.m.store, tenantID, route))
}

func (c scheduleCPAdapter) AgentPolicyRefusal(ctx context.Context, tenantID, kind string, rt runtime.Runtime) *schedsrv.APIError {
	return scheduleErr(agentPolicyRefusal(ctx, c.m.store, tenantID, kind, rt))
}
