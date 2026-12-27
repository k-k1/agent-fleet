// Package sshsrv is the Control Plane's side of Workspace SSH (ADR 0152): the sign-in that registers
// a device (signin.go), the relay that carries its streams (relay.go), the helper's and the
// Console's routes (helper.go), and what opens and closes admission around a Workspace's start and
// stop (admission.go).
//
// It asks the Control Plane only through CP below, whose implementation is
// control-plane/ssh_wiring.go.
package sshsrv

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// Identity is the login behind a request as the Control Plane names it. An empty Key is no login.
type Identity struct{ Key, Email string }

// ClientIP is the caller's address as the edge worked it out. OK false is "cannot be named", which
// every rule has to treat as a denial.
type ClientIP struct {
	IP netip.Addr
	OK bool
}

// CP is all Workspace SSH may ask of the Control Plane. The package never holds a *manager: a new
// need is a new method here, so that what ties it to package main stays in one list.
type CP interface {
	Store() store.Store
	PublicBaseURL() string
	// Brand is the deployment's accent colour ("" for the default) and label.
	Brand(ctx context.Context) (hex, label string)

	// WithMembership wraps a handler of a signed-in member, and answers the refusals itself.
	WithMembership(h func(http.ResponseWriter, *http.Request, store.Identity, store.MembershipView)) http.HandlerFunc
	// ExemptFromAuth lets the auth gate pass these exact paths without a session.
	ExemptFromAuth(paths ...string)

	// ResolveIdentity names the login behind a request without touching the database.
	ResolveIdentity(r *http.Request) Identity
	// LoginSubject is the proven provider and subject of the login; ok is false without a subject.
	// LoginProvider is the provider alone, which can be known when the subject is not.
	LoginSubject(ctx context.Context) (provider, subject string, ok bool)
	LoginProvider(ctx context.Context) string
	UpsertIdentity(ctx context.Context, id Identity) (store.Identity, error)
	// IdentityError is the answer for an error of UpsertIdentity.
	IdentityError(err error) *APIError
	Memberships(ctx context.Context, ident store.Identity) ([]store.MembershipView, *APIError)

	ClientIP(ctx context.Context) ClientIP
	// RequestSource is the key of the caller's request budget.
	RequestSource(r *http.Request) string
	// WarnForwardedWithoutHops logs once that a proxy's header arrived though none is declared.
	WarnForwardedWithoutHops(r *http.Request)

	// Runtime is a runtime to read the Workspace's state and address with. It makes no secret keys,
	// so it must never start the Workspace.
	Runtime(ws store.Workspace) runtime.Runtime
	// StreamKey is the key a stream request to an Agent is signed with; ok is false while signing
	// is off.
	StreamKey() (priv ed25519.PrivateKey, kid string, ok bool)
	// AgentClient and DialAgent reach an Agent. Never use another client or dialer: only these find
	// a Workspace made after this process started.
	AgentClient() *http.Client
	DialAgent(ctx context.Context, network, addr string) (net.Conn, error)
	// WriteAgentHandshakeError answers a refused WebSocket handshake with the Agent's own answer, or
	// with fallback when there was none (resp is nil).
	WriteAgentHandshakeError(w http.ResponseWriter, resp *http.Response, fallback string)

	// TrackMember returns a context that ends when the membership is removed.
	TrackMember(ctx context.Context, membershipID string) (context.Context, func())
	// TrackConnectionUntil keeps the Workspace from being idle-stopped until release is called, and
	// never past notAfter. ActivityError is the answer for its error.
	TrackConnectionUntil(ctx context.Context, workspaceID string, notAfter time.Time) (release func(), err error)
	ActivityError(err error) *APIError
}

// State is what one replica remembers about SSH. The zero value is ready to use, and it must not be
// copied.
type State struct {
	// sshSigninServed: the deployment serves Workspace SSH.
	sshSigninServed atomic.Bool
	// sshKeyLoops holds the Workspace/incarnation pairs a first-pin loop is running for.
	sshKeyLoops sync.Map
	// sshRecovery is what the recovery of owed host-key checks remembers between passes.
	sshRecovery sshRecoveryState
	// sshHelper is the version policy for the helper, which the auth gate reads ahead of the session.
	sshHelper atomic.Pointer[sshHelperPolicy]
	// sshStreams is this replica's open streams.
	sshStreams sshStreamRegistry
}

// Service is Workspace SSH over one Control Plane. It holds nothing of its own, so it is made anew
// wherever it is needed; what lasts is in State.
type Service struct {
	cp CP
	*state
}

// state names State for the embedding, so that the pointer stays out of callers' reach.
type state = State

func New(cp CP, st *State) *Service { return &Service{cp: cp, state: st} }

// CloseTenantStreams ends this replica's streams of a tenant and reports how many. It is for the
// opt-out, called after the change has committed.
func (m *Service) CloseTenantStreams(tenantID string) int { return m.sshStreams.closeTenant(tenantID) }

// AnnounceHelperVersion puts the newest helper version on an answer the auth gate gives in place of
// a route of this package.
func (m *Service) AnnounceHelperVersion(w http.ResponseWriter) {
	if p := m.sshHelper.Load(); p != nil {
		p.announce(w)
	}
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

// randomToken is n random bytes as unpadded base64url.
func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("ssh: crypto/rand: " + err.Error()) // no sane way to carry on without entropy
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// hashToken is how a ticket or a code is stored: only its hash reaches the database.
func hashToken(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

func csvLower(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.ToLower(strings.TrimSpace(p)); p != "" {
			out = append(out, p)
		}
	}
	return out
}
