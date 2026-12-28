package main

// memo_wiring.go — the seam onto the memo family (internal/memosrv): the implementation of its CP
// and Waker, and the /mcp methods that hand over to it. No product logic belongs here.

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/memosrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/schedsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// memoCPAdapter answers memosrv.CP from the manager. It reads every value at the call, because a test
// or a reload may change the manager after the adapter was made.
type memoCPAdapter struct{ m *manager }

func newMemoCP(m *manager) memosrv.CP { return memoCPAdapter{m} }

func memoErr(e *apiError) *memosrv.APIError {
	if e == nil {
		return nil
	}
	return &memosrv.APIError{Status: e.status, Code: e.code, Message: e.message}
}

func memoWorkspaceOf(res *resolved) *memosrv.Workspace {
	if res == nil {
		return nil
	}
	return &memosrv.Workspace{RT: res.rt, WS: res.ws, Ident: res.ident, MV: res.mv, GitEpoch: res.gitEpoch}
}

func resolvedOf(w *memosrv.Workspace) *resolved {
	return &resolved{rt: w.RT, ws: w.WS, ident: w.Ident, mv: w.MV, gitEpoch: w.GitEpoch}
}

func (c memoCPAdapter) Store() store.Store  { return c.m.store }
func (c memoCPAdapter) RepoSettings() bool  { return c.m.memoRepoSettings }
func (c memoCPAdapter) NativeRuntime() bool { return c.m.nativeRuntime }

func (c memoCPAdapter) WithMembership(h func(http.ResponseWriter, *http.Request, store.Identity, store.MembershipView)) http.HandlerFunc {
	return memberAuth{c.m}.withMembership(h)
}

func (c memoCPAdapter) WithResolved(h func(http.ResponseWriter, *http.Request, *memosrv.Workspace)) http.HandlerFunc {
	return memberAuth{c.m}.withResolved(func(w http.ResponseWriter, r *http.Request, res *resolved) {
		h(w, r, memoWorkspaceOf(res))
	})
}

func (c memoCPAdapter) JSONSameOriginOnly(h http.HandlerFunc) http.HandlerFunc {
	return jsonSameOriginOnly(h)
}

func (c memoCPAdapter) VerifyBridge(ctx context.Context, signKey []byte, token string, verify func([]byte, string) (string, bool)) (string, bool) {
	return c.m.verifyBridge(ctx, signKey, token, verify)
}

func (c memoCPAdapter) SigningRoot() []byte { return c.m.tokenSigningRoot() }

func (c memoCPAdapter) Resolve(ctx context.Context, identityID, membershipID string) (*memosrv.Workspace, *memosrv.APIError) {
	res, aerr := c.m.resolveByMembership(ctx, identityID, membershipID)
	return memoWorkspaceOf(res), memoErr(aerr)
}

func (c memoCPAdapter) ResolveNoWait(ctx context.Context, identityID, membershipID string) (*memosrv.Workspace, *memosrv.APIError) {
	res, aerr := c.m.resolveByMembershipNoWait(ctx, identityID, membershipID)
	return memoWorkspaceOf(res), memoErr(aerr)
}

func (c memoCPAdapter) ActiveMembership(ctx context.Context, identityID, membershipID string) (store.Identity, store.MembershipView, *memosrv.APIError) {
	ident, mv, aerr := c.m.activeMembership(ctx, identityID, membershipID)
	return ident, mv, memoErr(aerr)
}

func (c memoCPAdapter) ReadRuntime(membershipID string, ws store.Workspace) runtime.Runtime {
	if cached, ok := c.m.cachedRTFor(membershipID); ok && cached.ws.ID == ws.ID {
		return cached.rt
	}
	return c.m.runtimeFor(ws, noSecretKeys)
}

func (c memoCPAdapter) AgentSessions(ctx context.Context, rt runtime.Runtime) (agentsession.Envelope, error) {
	return c.m.agentSessionsEnv(ctx, rt)
}

func (c memoCPAdapter) CountSessions(ctx context.Context, rt runtime.Runtime) (int, error) {
	return c.m.countSessions(ctx, rt)
}

func (c memoCPAdapter) SessionLimit(ctx context.Context, res *memosrv.Workspace) int {
	return c.m.sessionLimit(ctx, resolvedOf(res))
}

func (c memoCPAdapter) AgentClient() *http.Client         { return agentHTTPClient }
func (c memoCPAdapter) AgentRelayClient() *http.Client    { return agentRelayClient }
func (c memoCPAdapter) AgentLongCallClient() *http.Client { return agentLongCallClient }

func (c memoCPAdapter) AgentText(ctx context.Context, rt runtime.Runtime, method, path string, body []byte) (string, bool, error) {
	return agentsession.TextWhole(ctx, agentHTTPClient, rt, method, path, body)
}

func (c memoCPAdapter) AgentNotice(membershipID string, n memosrv.AgentNotice) store.Notification {
	return agentNotificationRow(agentNotification{ID: n.ID, Kind: n.Kind, SessionName: n.SessionName, SessionKind: n.SessionKind,
		DisplayName: n.DisplayName, CreatedAt: n.At.UTC().Format(time.RFC3339), OriginRoot: json.RawMessage(`"autorun"`)}, membershipID)
}

func (c memoCPAdapter) ProvidedRouteRefusal(ctx context.Context, membershipID, route string) *memosrv.APIError {
	return memoErr(providedRouteCreateRefusal(ctx, membershipID, route))
}

func (c memoCPAdapter) TrackConnection(ctx context.Context, workspaceID string) (func(), error) {
	return c.m.trackWorkspaceConnection(ctx, workspaceID, "")
}

func (c memoCPAdapter) TouchWorkspace(ctx context.Context, workspaceID string) error {
	return c.m.touchWorkspace(ctx, workspaceID)
}

// memoWakerAdapter answers memosrv.Waker from the scheduler's WakeFirer.
type memoWakerAdapter struct {
	m *manager
	f *schedsrv.WakeFirer
}

func (w memoWakerAdapter) ScheduleRelease(release func()) { w.f.ScheduleRelease(release) }

func (w memoWakerAdapter) StartUnattended(ctx context.Context, res *memosrv.Workspace) *memosrv.APIError {
	return memoErr(newWorkspaceAPI(w.m, true).ensureWorkspaceStartedUnattended(ctx, resolvedOf(res)))
}

func (w memoWakerAdapter) AwaitAgentReady(ctx context.Context, rt runtime.Runtime) error {
	return w.f.AwaitAgentReady(ctx, rt)
}

// memoQueueRunnerFor is the queue runner that wakes and waits through f.
func memoQueueRunnerFor(m *manager, f *schedsrv.WakeFirer) *memosrv.QueueRunner {
	return memosrv.NewQueueRunner(newMemoCP(m), memoWakerAdapter{m, f}, f.ReadyTimeout)
}

func (d cpDeps) memos() memosrv.MCPFace { return memosrv.MCPFace{CP: newMemoCP(d.m)} }

func (d cpDeps) MemoList(ctx context.Context, membershipID string) (any, error) {
	return d.memos().MemoList(ctx, membershipID)
}

func (d cpDeps) MemoCreate(ctx context.Context, mv store.MembershipView, connection, repo, category, kind, body, refPath string, ref *mcpsrv.MemoRef, after []string, startAfter string, recipe mcpsrv.MemoRecipe, runNext bool) (any, error) {
	return d.memos().MemoCreate(ctx, mv, connection, repo, category, kind, body, refPath, ref, after, startAfter, recipe, runNext)
}

func (d cpDeps) MemoUpdate(ctx context.Context, membershipID, id string, repo, category, body, refPath *string, position *int, ref *mcpsrv.MemoRef, after *[]string, startAfter *string, recipe mcpsrv.MemoRecipe) (any, error) {
	return d.memos().MemoUpdate(ctx, membershipID, id, repo, category, body, refPath, position, ref, after, startAfter, recipe)
}

func (d cpDeps) MemoFlush(ctx context.Context, rt runtime.Runtime, membershipID, sessionName string, ids []string) (map[string]any, error) {
	return d.memos().MemoFlush(ctx, rt, membershipID, sessionName, ids)
}

func (d cpDeps) MemoDelete(ctx context.Context, membershipID, id string) error {
	return d.memos().MemoDelete(ctx, membershipID, id)
}
