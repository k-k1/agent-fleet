// Package schedsrv is scheduled execution (ADR 0021): what a schedule needs from the rest of the
// Control Plane, and the guard that keeps a schedule's repository and session from being deleted.
//
// It asks the Control Plane only through CP below, whose implementation is
// control-plane/schedule_wiring.go.
package schedsrv

import (
	"context"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Workspace is a member and their workspace, as the Control Plane resolved them for one fire.
type Workspace struct {
	RT    runtime.Runtime
	WS    store.Workspace
	Ident store.Identity
	MV    store.MembershipView
	// GitEpoch is only carried back to the Control Plane (cachedRT.gitEpoch); nothing here reads it.
	GitEpoch int64
}

// CP is all that scheduled execution may ask of the Control Plane. It never holds a *manager: a new
// need is a new method here, so that what ties it to package main stays in one list.
type CP interface {
	Store() store.Store
	// VerifyBridge checks a Workspace bridge token under the membership's current bridge epoch
	// and returns the membership id. SigningRoot is the root its key is derived from.
	VerifyBridge(ctx context.Context, signKey []byte, token string, verify func([]byte, string) (string, bool)) (string, bool)
	SigningRoot() []byte

	// Resolve answers the membership's workspace, or an *APIError with code forbidden_tenant when
	// the membership is not active.
	Resolve(ctx context.Context, identityID, membershipID string) (*Workspace, *APIError)
	// ReadRuntime is a runtime to read the workspace's state and address with. It makes no secret
	// keys, so it must never start the workspace.
	ReadRuntime(ws store.Workspace) runtime.Runtime

	// StartUnattended starts the workspace if it is not running, as a start nobody watches. allowed,
	// when it is not nil, runs under the start's lifecycle lease, and an error from it is the answer.
	StartUnattended(ctx context.Context, res *Workspace, allowed func(context.Context) *APIError) *APIError
	// UnderLifecycle runs op while no other start or stop of the workspace can run. The context it
	// hands over ends when that hold is lost.
	UnderLifecycle(ctx context.Context, res *Workspace, op func(context.Context) *APIError) *APIError
	// TrackConnection keeps the workspace from being idle-stopped until release is called. It fails
	// with agentsession.ErrWorkspaceStopping when a stop is already under way.
	TrackConnection(ctx context.Context, workspaceID string) (release func(), err error)
	TouchWorkspace(ctx context.Context, workspaceID string) error

	// AgentClient and AgentLongCallClient are the clients for a call to an Agent. Never use
	// another: only their transport finds a workspace made after this process started. The first
	// cuts at two minutes; the other only ends with the request's context.
	AgentClient() *http.Client
	AgentLongCallClient() *http.Client
	AgentSessions(ctx context.Context, rt runtime.Runtime) ([]agentsession.Session, error)

	// ProvidedRouteRefusal, RoutePolicyRefusal and AgentPolicyRefusal say why a session may not be
	// created now: a route of this deployment the member cannot use, a route the tenant's credential
	// policy forbids, and an Agent too old to enforce that policy. nil when it may.
	ProvidedRouteRefusal(ctx context.Context, membershipID, route string) *APIError
	RoutePolicyRefusal(ctx context.Context, tenantID, route string) *APIError
	AgentPolicyRefusal(ctx context.Context, tenantID, kind string, rt runtime.Runtime) *APIError
}

// APIError is the CP's API error shape (package main's apiError). Declared here, not aliased:
// package main's fields are unexported.
type APIError struct {
	Status  int
	Code    string
	Message string
}
