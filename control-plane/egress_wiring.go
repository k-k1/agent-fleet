package main

// egress_wiring.go — the seam onto egress control (internal/egresssrv). No product logic belongs here.

import (
	"context"

	"github.com/k-k1/agent-fleet/control-plane/internal/egresssrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func newEgressAPI(cfg config) egresssrv.API {
	return egresssrv.New(egresssrv.Options{
		Store: cfg.mgr.store, Token: cfg.egressToken, Proxy: cfg.egressProxyAddr, Dedup: cfg.egressDedup,
		Infra: cfg.egressInfra, Retention: cfg.egressEventRetention, CPURLs: cfg.mgr.workspaceFacingURLs(),
	})
}

// workspaceFacingURLs are the URLs a workspace reaches this Control Plane by.
func (m *manager) workspaceFacingURLs() []string {
	return []string{m.publicBaseURL, m.internalBaseURL}
}

// egressWorkspaces gives the address recorder the runtimes of the manager.
type egressWorkspaces struct{ m *manager }

func (e egressWorkspaces) Runtime(ws store.Workspace) runtime.Runtime {
	return e.m.runtimeFor(ws, noSecretKeys)
}

func (e egressWorkspaces) AddressSnapshot(ctx context.Context) runtime.AddressSnapshot {
	if s, ok := e.m.rtFactory.(runtime.AddressSnapshotter); ok {
		return s.AddressSnapshot(ctx)
	}
	return nil
}
