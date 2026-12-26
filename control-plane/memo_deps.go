package main

import (
	"context"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// memoWorkspace is a member and their workspace, as the Control Plane resolved them for one
// request or one pass.
type memoWorkspace struct {
	RT    runtime.Runtime
	WS    store.Workspace
	Ident store.Identity
	MV    store.MembershipView
	// GitEpoch is only carried back to the Control Plane (cachedRT.gitEpoch); nothing in the memo
	// family reads it.
	GitEpoch int64
}

// memoAgentNotice is an event of a queue run's session.
type memoAgentNotice struct {
	ID, Kind                              string
	SessionName, SessionKind, DisplayName string
	At                                    time.Time
}

// memoCP is all the memo family may ask of the Control Plane. The family never holds a *manager:
// a new need is a new method here, so that what ties it to package main stays in one list.
type memoCP interface {
	Store() store.Store
	// RepoSettings reports whether queues may take their settings from a file in the repository.
	RepoSettings() bool
	// NativeRuntime reports whether workspaces run on this host. No session limit applies there.
	NativeRuntime() bool

	// WithMembership and WithResolved wrap a handler of a signed-in member, and answer the
	// refusals themselves. Only WithResolved builds the workspace's runtime.
	WithMembership(h func(http.ResponseWriter, *http.Request, store.Identity, store.MembershipView)) http.HandlerFunc
	WithResolved(h func(http.ResponseWriter, *http.Request, *memoWorkspace)) http.HandlerFunc
	// JSONSameOriginOnly refuses a body that is not JSON and a request that a page other than the
	// Console made, before h reads anything.
	JSONSameOriginOnly(h http.HandlerFunc) http.HandlerFunc
	// VerifyBridge checks a Workspace bridge token under the membership's current bridge epoch
	// and returns the membership id. SigningRoot is the root its key is derived from.
	VerifyBridge(ctx context.Context, signKey []byte, token string, verify func([]byte, string) (string, bool)) (string, bool)
	SigningRoot() []byte

	// Resolve may wait for another build of the same workspace's runtime; ResolveNoWait refuses
	// instead.
	Resolve(ctx context.Context, identityID, membershipID string) (*memoWorkspace, *apiError)
	ResolveNoWait(ctx context.Context, identityID, membershipID string) (*memoWorkspace, *apiError)
	// ActiveMembership checks the membership without touching the workspace.
	ActiveMembership(ctx context.Context, identityID, membershipID string) (store.Identity, store.MembershipView, *apiError)
	// ReadRuntime is a runtime to read the workspace's state and address with. It makes no secret
	// keys and publishes nothing in the cache, so it must never start the workspace.
	ReadRuntime(membershipID string, ws store.Workspace) runtime.Runtime

	// AgentSessions is the Agent's session list with the markers of what that Agent can do.
	AgentSessions(ctx context.Context, rt runtime.Runtime) (agentsession.Envelope, error)
	CountSessions(ctx context.Context, rt runtime.Runtime) (int, error)
	// SessionLimit is the member's concurrent-session cap, 0 for none.
	SessionLimit(ctx context.Context, res *memoWorkspace) int

	// AgentClient, AgentRelayClient and AgentLongCallClient are the clients for a call to an Agent.
	// Never use another: only their transport finds a workspace made after this process started.
	// The first cuts at two minutes; the other two only end with the request's context.
	AgentClient() *http.Client
	AgentRelayClient() *http.Client
	AgentLongCallClient() *http.Client
	// AgentText asks the Agent and returns the body as text, and whether it was read whole. An
	// answer of 400 or more is an *agentsession.HTTPError.
	AgentText(ctx context.Context, rt runtime.Runtime, method, path string, body []byte) (text string, whole bool, err error)
	// AgentNotice is the notification row that the Agent's own event of this id would become, so
	// that the two are one notification whichever is stored first.
	AgentNotice(membershipID string, n memoAgentNotice) store.Notification
	// ProvidedRouteRefusal says why the member cannot use a route of this deployment now, nil for
	// a usable one and for every other route.
	ProvidedRouteRefusal(ctx context.Context, membershipID, route string) *apiError

	// TrackConnection keeps the workspace from being idle-stopped until release is called.
	TrackConnection(ctx context.Context, workspaceID string) (release func(), err error)
	TouchWorkspace(ctx context.Context, workspaceID string) error
}

// memoWaker is how a queue run brings a workspace up: the same steps a schedule's fire takes.
type memoWaker interface {
	// ScheduleRelease releases a keep-alive once the run had time to start and report.
	ScheduleRelease(release func())
	StartUnattended(ctx context.Context, res *memoWorkspace) *apiError
	AwaitAgentReady(ctx context.Context, rt runtime.Runtime) error
}
