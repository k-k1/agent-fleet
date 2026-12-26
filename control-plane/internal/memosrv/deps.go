// Package memosrv is the memo family: a member's notes and their categories, the message queues that
// send them to sessions on their own (ADR 0137), the tidy runs, and the three faces that reach them
// (the Console, the Workspace's memo token, /mcp).
//
// It asks the Control Plane only through CP and Waker below, whose implementation is
// control-plane/memo_wiring.go.
package memosrv

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Workspace is a member and their workspace, as the Control Plane resolved them for one
// request or one pass.
type Workspace struct {
	RT    runtime.Runtime
	WS    store.Workspace
	Ident store.Identity
	MV    store.MembershipView
	// GitEpoch is only carried back to the Control Plane (cachedRT.gitEpoch); nothing in the memo
	// family reads it.
	GitEpoch int64
}

// AgentNotice is an event of a queue run's session.
type AgentNotice struct {
	ID, Kind                              string
	SessionName, SessionKind, DisplayName string
	At                                    time.Time
}

// CP is all the memo family may ask of the Control Plane. The family never holds a *manager:
// a new need is a new method here, so that what ties it to package main stays in one list.
type CP interface {
	Store() store.Store
	// RepoSettings reports whether queues may take their settings from a file in the repository.
	RepoSettings() bool
	// NativeRuntime reports whether workspaces run on this host. No session limit applies there.
	NativeRuntime() bool

	// WithMembership and WithResolved wrap a handler of a signed-in member, and answer the
	// refusals themselves. Only WithResolved builds the workspace's runtime.
	WithMembership(h func(http.ResponseWriter, *http.Request, store.Identity, store.MembershipView)) http.HandlerFunc
	WithResolved(h func(http.ResponseWriter, *http.Request, *Workspace)) http.HandlerFunc
	// JSONSameOriginOnly refuses a body that is not JSON and a request that a page other than the
	// Console made, before h reads anything.
	JSONSameOriginOnly(h http.HandlerFunc) http.HandlerFunc
	// VerifyBridge checks a Workspace bridge token under the membership's current bridge epoch
	// and returns the membership id. SigningRoot is the root its key is derived from.
	VerifyBridge(ctx context.Context, signKey []byte, token string, verify func([]byte, string) (string, bool)) (string, bool)
	SigningRoot() []byte

	// Resolve may wait for another build of the same workspace's runtime; ResolveNoWait refuses
	// instead.
	Resolve(ctx context.Context, identityID, membershipID string) (*Workspace, *APIError)
	ResolveNoWait(ctx context.Context, identityID, membershipID string) (*Workspace, *APIError)
	// ActiveMembership checks the membership without touching the workspace.
	ActiveMembership(ctx context.Context, identityID, membershipID string) (store.Identity, store.MembershipView, *APIError)
	// ReadRuntime is a runtime to read the workspace's state and address with. It makes no secret
	// keys and publishes nothing in the cache, so it must never start the workspace.
	ReadRuntime(membershipID string, ws store.Workspace) runtime.Runtime

	// AgentSessions is the Agent's session list with the markers of what that Agent can do.
	AgentSessions(ctx context.Context, rt runtime.Runtime) (agentsession.Envelope, error)
	CountSessions(ctx context.Context, rt runtime.Runtime) (int, error)
	// SessionLimit is the member's concurrent-session cap, 0 for none.
	SessionLimit(ctx context.Context, res *Workspace) int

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
	AgentNotice(membershipID string, n AgentNotice) store.Notification
	// ProvidedRouteRefusal says why the member cannot use a route of this deployment now, nil for
	// a usable one and for every other route.
	ProvidedRouteRefusal(ctx context.Context, membershipID, route string) *APIError

	// TrackConnection keeps the workspace from being idle-stopped until release is called.
	TrackConnection(ctx context.Context, workspaceID string) (release func(), err error)
	TouchWorkspace(ctx context.Context, workspaceID string) error
}

// Waker is how a queue run brings a workspace up: the same steps a schedule's fire takes.
type Waker interface {
	// ScheduleRelease releases a keep-alive once the run had time to start and report.
	ScheduleRelease(release func())
	StartUnattended(ctx context.Context, res *Workspace) *APIError
	AwaitAgentReady(ctx context.Context, rt runtime.Runtime) error
}

// APIError is the CP's API error shape (package main's apiError). Declared here, not aliased:
// package main's fields are unexported.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func internalErr(err error) *APIError {
	return &APIError{Status: http.StatusInternalServerError, Code: "internal", Message: errref.Message(errref.Log(err))}
}

// writeJSON and writeAPIErr answer in the shape of package main's httpapi.go, which is the
// contract with the Console.
func writeJSON(w http.ResponseWriter, status int, v any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIErr(w http.ResponseWriter, e *APIError) {
	// A 5xx body may carry only a fixed message; the log keeps the status and code so the
	// operator sees what was answered (internalErr logs the cause under the same ref).
	if e.Status >= 500 {
		log.Printf("api error %d %s: %q", e.Status, e.Code, e.Message)
	}
	writeJSON(w, e.Status, map[string]any{
		"error": map[string]string{"code": e.Code, "message": e.Message},
	})
}
