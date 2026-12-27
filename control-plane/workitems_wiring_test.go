package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

type workItemEnv struct {
	api  workItemsAPI
	res  *resolved
	st   *store.SQL
	mid  string
	body func() string // what the stub Agent answers /work-items/fetch with
	hits *int
	sent *string // the last request body the stub Agent received
}

func newWorkItemEnv(t *testing.T, state string) *workItemEnv {
	t.Helper()
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, _ := st.EnsureDefaultTenant(ctx)
	id, _ := st.UpsertIdentity(ctx, "wi@example.com", "wi", "")
	m, _ := st.EnsureMembership(ctx, id.ID, tenant.ID, "member")

	env := &workItemEnv{st: st, mid: m.ID, hits: new(int), sent: new(string)}
	env.body = func() string { return `{"items":[],"errors":[]}` }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/work-items/fetch" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		*env.hits++
		b, _ := io.ReadAll(r.Body)
		*env.sent = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(env.body()))
	}))
	t.Cleanup(srv.Close)

	mgr := &manager{store: st}
	env.api = newWorkItemsAPI(mgr)
	env.res = &resolved{rt: stubRuntime{endpoint: srv.URL, token: "tok", state: state},
		mv: store.MembershipView{MembershipID: m.ID}}
	return env
}

// mergeRes is a resolved workspace owned by the env's member, whose Agent is srv.
func mergeRes(env *workItemEnv, endpoint, state string) *resolved {
	return &resolved{
		rt:    stubRuntime{endpoint: endpoint, token: "tok", state: state},
		ws:    store.Workspace{ID: "ws1", MembershipID: env.mid},
		ident: store.Identity{ID: "user1"},
		mv:    store.MembershipView{MembershipID: env.mid},
	}
}

// consoleMergeReq is the request the Console itself sends: JSON, no cross-site markers.
func consoleMergeReq(body string) *http.Request {
	r := httptest.NewRequest("POST", "/api/work-items/merge", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func consoleCommentReq(body string) *http.Request {
	r := consoleMergeReq(body)
	r.URL.Path = "/api/work-items/comment"
	return r
}

const commentBody = `{"provider":"github","key":"acme/web#518","body":"hello"}`
const mergeBody = `{"provider":"github","key":"acme/web#518","sha":"abc","method":"merge"}`

// The Agent receives exactly the four fields (provider pinned to github) under a member-origin
// mark that covers that exact body, and its answer (here a moved head) passes through with its
// status and code intact.
func TestWorkItemMergeRelaysSignedAndPassesRefusalThrough(t *testing.T) {
	t.Parallel()
	env := newWorkItemEnv(t, "running")
	var raw []byte
	var path, auth, mark string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, mark = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get(memberOriginHeader)
		raw, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"head_changed","message":"moved"}}`))
	}))
	defer srv.Close()
	w := httptest.NewRecorder()
	env.api.Merge(w, consoleMergeReq(`{"key":"acme/web#518","sha":"abc","method":"squash","extra":"x"}`), workItemsResolved(mergeRes(env, srv.URL, "running")))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "head_changed") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if path != "/work-items/merge" || auth != "Bearer tok" {
		t.Errorf("agent saw %s with %q", path, auth)
	}
	var got map[string]string
	_ = json.Unmarshal(raw, &got)
	if got["provider"] != "github" || got["key"] != "acme/web#518" || got["sha"] != "abc" || got["method"] != "squash" || len(got) != 4 {
		t.Errorf("agent body = %s", raw)
	}
	pub := memberOriginKey(env.api.mgr.tokenSignMaster(), memberOriginKeyVersion()).Public().(ed25519.PublicKey)
	c := decodeMark(t, pub, mark)
	sum := sha256.Sum256(raw)
	if c.Method != "POST" || c.Path != "/work-items/merge" || c.Query != "" || c.BodySHA256 != hex.EncodeToString(sum[:]) ||
		c.Membership != env.mid || c.Workspace != "ws1" || c.Subject != "user1" {
		t.Errorf("claims = %+v — the mark must cover the body that was sent, for this member", c)
	}
}

// A page other than the Console could have made this request with the member's cookie (a
// same-site preview app, text/plain no-cors): it is refused before anything is read, signed or
// sent. The Console's own JSON request still goes through.
func TestWorkItemMergeRefusesCrossOriginRequests(t *testing.T) {
	t.Parallel()
	for name, mod := range map[string]func(*http.Request){
		"text/plain":      func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"no content type": func(r *http.Request) { r.Header.Del("Content-Type") },
		"same-site":       func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		"cross-site":      func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"foreign origin":  func(r *http.Request) { r.Header.Set("Origin", "https://preview.example.test") },
	} {
		env := newWorkItemEnv(t, "running")
		var reached int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached++ }))
		r := consoleMergeReq(mergeBody)
		mod(r)
		w := httptest.NewRecorder()
		env.api.Merge(w, r, workItemsResolved(mergeRes(env, srv.URL, "running")))
		srv.Close()
		if w.Code != http.StatusUnsupportedMediaType && w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d %s, want 415/403", name, w.Code, w.Body.String())
		}
		if reached != 0 {
			t.Errorf("%s: the Agent was reached", name)
		}
	}
	env := newWorkItemEnv(t, "running")
	var reached int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		_, _ = w.Write([]byte(`{"merged":true,"sha":"f"}`))
	}))
	defer srv.Close()
	r := consoleMergeReq(mergeBody)
	r.Host = "console.example.test"
	r.Header.Set("Origin", "https://console.example.test")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	env.api.Merge(w, r, workItemsResolved(mergeRes(env, srv.URL, "running")))
	if w.Code != http.StatusOK || reached != 1 {
		t.Fatalf("the Console's own request: %d %s (agent reached %d)", w.Code, w.Body.String(), reached)
	}
}

// The Agent receives the normalised body under a member-origin mark that covers it, for this
// member.
func TestWorkItemCommentRelaysSigned(t *testing.T) {
	t.Parallel()
	env := newWorkItemEnv(t, "running")
	var raw []byte
	var path, auth, mark string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, mark = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get(memberOriginHeader)
		raw, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"code":"provider_error","message":"refused"}}`))
	}))
	defer srv.Close()
	w := httptest.NewRecorder()
	env.api.Comment(w, consoleCommentReq(`{"key":"acme/web#518","body":"hello","extra":"x"}`), workItemsResolved(mergeRes(env, srv.URL, "running")))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "provider_error") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if path != "/work-items/comment" || auth != "Bearer tok" {
		t.Errorf("agent saw %s with %q", path, auth)
	}
	if strings.Contains(string(raw), "extra") {
		t.Errorf("agent body = %s, want the normalised body", raw)
	}
	pub := memberOriginKey(env.api.mgr.tokenSignMaster(), memberOriginKeyVersion()).Public().(ed25519.PublicKey)
	c := decodeMark(t, pub, mark)
	sum := sha256.Sum256(raw)
	if c.Method != "POST" || c.Path != "/work-items/comment" || c.Query != "" || c.BodySHA256 != hex.EncodeToString(sum[:]) ||
		c.Membership != env.mid || c.Workspace != "ws1" || c.Subject != "user1" {
		t.Errorf("claims = %+v — the mark must cover the body that was sent, for this member", c)
	}
}

func TestWorkItemCommentRefusesCrossOriginRequests(t *testing.T) {
	t.Parallel()
	for name, mod := range map[string]func(*http.Request){
		"text/plain":      func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"no content type": func(r *http.Request) { r.Header.Del("Content-Type") },
		"same-site":       func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		"cross-site":      func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		"foreign origin":  func(r *http.Request) { r.Header.Set("Origin", "https://preview.example.test") },
	} {
		env := newWorkItemEnv(t, "running")
		var reached int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached++ }))
		r := consoleCommentReq(commentBody)
		mod(r)
		w := httptest.NewRecorder()
		env.api.Comment(w, r, workItemsResolved(mergeRes(env, srv.URL, "running")))
		srv.Close()
		if w.Code != http.StatusUnsupportedMediaType && w.Code != http.StatusForbidden {
			t.Errorf("%s: got %d %s, want 415/403", name, w.Code, w.Body.String())
		}
		if reached != 0 {
			t.Errorf("%s: the Agent was reached", name)
		}
	}
	env := newWorkItemEnv(t, "running")
	var reached int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached++
		_, _ = w.Write([]byte(`{"url":"u"}`))
	}))
	defer srv.Close()
	r := consoleCommentReq(commentBody)
	r.Host = "console.example.test"
	r.Header.Set("Origin", "https://console.example.test")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	env.api.Comment(w, r, workItemsResolved(mergeRes(env, srv.URL, "running")))
	if w.Code != http.StatusOK || reached != 1 {
		t.Fatalf("the Console's own request: %d %s (agent reached %d)", w.Code, w.Body.String(), reached)
	}
}
