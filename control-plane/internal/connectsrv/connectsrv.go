// Package connectsrv connects a member's Bitbucket, Jira and GitHub accounts with the OAuth app of
// their tenant: the start, the callback or poll, and the hand-over of the tokens to the member's
// Agent, which alone keeps them. The refresh is package main's git_oauth_bridge.go.
package connectsrv

import (
	"context"
	"encoding/json"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsignin"
	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The provider slugs, as the connection routes spell them. Package main's gitOAuthProviders says
// what each is.
const (
	GitHub    = "github"
	Bitbucket = "bitbucket"
	Jira      = "jira"
)

// The optional scope groups of a Jira app.
const (
	// GroupJiraSoftware is the Jira Software scopes: boards, sprints, epics.
	GroupJiraSoftware = "jira_software"
	// GroupConfluence is the Confluence scopes on a Jira app: the same Atlassian authorization
	// then also serves the Confluence CLI.
	GroupConfluence = "confluence"
)

// CP is all the connections of Bitbucket, Jira and GitHub may ask of the Control Plane. A new
// need is a new method here, so that what ties them to the rest stays in one list.
type CP interface {
	Store() store.Store
	// AgentClient reaches an Agent. Never use another client: only this one finds a Workspace made
	// after this process started.
	AgentClient() *http.Client
	// TenantSel is the tenant the request names; empty when it names none.
	TenantSel(r *http.Request) string
	// Member is the signed-in member and their membership in the tenant the request names. The user
	// key is the one stored for the person: since docs/log/61 §61.5 an identity keeps its key when the
	// IdP changes the email, so a key made from the email could name another workspace.
	// A callback names no tenant, so the one of this answer is carried into it: that is the tenant the
	// Console is showing.
	Member(r *http.Request) (store.Identity, store.MembershipView, *APIError)
	// Caller is the signed-in person alone.
	Caller(r *http.Request) (store.Identity, *APIError)
	// CallbackCaller names the browser that reached a callback. ok is false without a session that is
	// allowed now.
	CallbackCaller(r *http.Request) (ident store.Identity, ok bool)
	// BrowserWorkspace is the workspace of an active membership, with its tenant's sign-in and network
	// rules applied to the browser of ctx.
	BrowserWorkspace(ctx context.Context, identityID, membershipID string) (agentsignin.Workspace, *APIError)
	// WorkspaceOf is the workspace of a stored user key in the tenant tenantSel names.
	WorkspaceOf(ctx context.Context, userKey, tenantSel string) (runtime.Runtime, *APIError)
	// App is the OAuth app the tenant registered for provider; ok is false when there is none.
	App(ctx context.Context, tenantID, provider string) (clientID, secret string, ok bool, err error)
	ScopeGroups(ctx context.Context, tenantID, provider string) ([]string, error)
	// GitHubApp is the app of the tenant's GitHub button, a built-in one included.
	GitHubApp(ctx context.Context, tenantID string) (app githubapp.App, ok bool, err error)
	// RedirectURI is the callback the tenant registers with provider; empty without a public base URL.
	RedirectURI(provider string) string
}

// API serves the connections. It holds nothing of its own, so it is made anew wherever it is
// needed.
type API struct{ cp CP }

// New is the connections over cp.
func New(cp CP) API { return API{cp} }

// APIError is the CP's API error shape (package main's apiError).
type APIError struct {
	Status  int
	Code    string
	Message string
}

func internalErr(err error) *APIError {
	return &APIError{http.StatusInternalServerError, "internal", errref.Message(errref.Log(err))}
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
	if e.Status >= 500 {
		log.Printf("api error %d %s: %q", e.Status, e.Code, e.Message)
	}
	writeJSON(w, e.Status, map[string]any{
		"error": map[string]string{"code": e.Code, "message": e.Message},
	})
}
