package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/k-k1/agent-fleet/control-plane/internal/sshsrv"
)

// The tests of internal/sshsrv run against a stand-in for sshCPAdapter, so what the adapter reads
// from a request, and which registry a stream is filed in, is checked here on the real one.
func TestSSHAdapterReadsTheRealRequest(t *testing.T) {
	e := newSSHEnv(t, true, true)
	cp := sshCPAdapter{m: e.mgr, brand: newBrandResolver(brandConfig{}, nil)}

	ctx := withLoginRef(context.Background(), loginRef{provider: "google", subject: "sub-1"})
	if p, s, ok := cp.LoginSubject(ctx); p != "google" || s != "sub-1" || !ok {
		t.Errorf("LoginSubject = %q %q %v", p, s, ok)
	}
	if got := cp.LoginProvider(ctx); got != "google" {
		t.Errorf("LoginProvider = %q", got)
	}
	// A login that names its provider but no subject still answers for the provider rule.
	noSub := withLoginRef(context.Background(), loginRef{provider: "github"})
	if _, _, ok := cp.LoginSubject(noSub); ok || cp.LoginProvider(noSub) != "github" {
		t.Errorf("without a subject: subject %v, provider %q", ok, cp.LoginProvider(noSub))
	}

	old := trustedProxyHops
	trustedProxyHops = 1
	t.Cleanup(func() { trustedProxyHops = old })
	var ip sshsrv.ClientIP
	var source string
	h := withClientIP(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ip, source = cp.ClientIP(r.Context()), cp.RequestSource(r)
	}))
	req := httptest.NewRequest(http.MethodGet, testBase+"/ssh/login", nil)
	req.Header.Set("X-Forwarded-For", "2001:db8:1:2::9")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if !ip.OK || ip.IP != netip.MustParseAddr("2001:db8:1:2::9") || source != "2001:db8:1:2::/64" {
		t.Errorf("ClientIP = %+v, RequestSource = %q", ip, source)
	}

	id := cp.ResolveIdentity(req)
	if id != (sshsrv.Identity{Key: "dev-user"}) {
		t.Errorf("ResolveIdentity = %+v", id)
	}
	e.mgr.authMode, e.mgr.superAdmins = "oauth", map[string]bool{"root@example.com": true}
	for email, role := range map[string]string{"root@example.com": "super_admin", "member@example.com": "user"} {
		got, err := cp.UpsertIdentity(context.Background(), sshsrv.Identity{Key: email, Email: email})
		if err != nil || got.Role != role || got.Email != email {
			t.Errorf("UpsertIdentity(%s) = %+v %v, want role %q", email, got, err, role)
		}
	}
}

func TestSSHAdapterEndsAStreamWithTheMembership(t *testing.T) {
	e := newSSHEnv(t, true, true)
	ctx, untrack := sshCPAdapter{m: e.mgr}.TrackMember(context.Background(), e.mem.ID)
	defer untrack()
	if n := e.mgr.memberConns.cancel(e.mem.ID); n != 1 || ctx.Err() == nil {
		t.Errorf("a removal ended %d streams, ctx %v", n, ctx.Err())
	}
}

func TestSSHAdapterKeepsMainsErrors(t *testing.T) {
	cp := sshCPAdapter{}
	cause := errors.New("database down")
	text := func(s string) string { s, _, _ = strings.Cut(s, " (ref: "); return s } // the reference is new each time
	for name, c := range map[string]struct {
		got  *sshsrv.APIError
		want *apiError
	}{
		"identity": {cp.IdentityError(cause), identityErr(cause)},
		"activity": {cp.ActivityError(cause), workspaceActivityAPIError(cause)},
	} {
		if c.got.Status != c.want.status || c.got.Code != c.want.code || text(c.got.Message) != text(c.want.message) {
			t.Errorf("%s: %+v, want %+v", name, c.got, c.want)
		}
	}
	if sshErr(nil) != nil {
		t.Error("no error became one")
	}
}

func TestSSHAdapterSignsOnlyWithAKeyVersion(t *testing.T) {
	e := newSSHEnv(t, true, true)
	cp := sshCPAdapter{m: e.mgr}
	priv, kid, ok := cp.StreamKey()
	if !ok || kid != memberOriginKID(1) || !priv.Equal(memberOriginKey(e.mgr.tokenSignMaster(), 1)) {
		t.Errorf("StreamKey = %q %v", kid, ok)
	}
	t.Setenv(memberOriginKeyVersionEnv, "0")
	if _, _, ok := cp.StreamKey(); ok {
		t.Error("a stream is signed with the member-origin keys switched off")
	}
}

// The member's routes answer for the tenant the request names, and touch nothing of the member's
// other one.
func TestSSHDeviceRoutesFollowTheSelectedTenant(t *testing.T) {
	r := newRelayEnv(t)
	other := r.inAnotherTenant("other")
	call := func(e *relayEnv, method, path string) *httptest.ResponseRecorder {
		return r.requestAt("", method, path, "", map[string]string{"X-AF-Tenant": e.tenant.Slug})
	}
	for _, e := range []*relayEnv{r, other} {
		rec := call(e, http.MethodGet, "/api/ssh/devices")
		var got sshsrv.DevicesWire
		if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("%s: %d %s", e.tenant.Slug, rec.Code, rec.Body)
		}
		if len(got.Devices) != 1 || got.Devices[0].ID != e.device {
			t.Errorf("%s: devices = %+v, want only %s", e.tenant.Slug, got.Devices, e.device)
		}
	}
	revoked := func(e *relayEnv) bool {
		d, ok, err := r.base.GetSSHDevice(context.Background(), e.device)
		if err != nil || !ok {
			t.Fatalf("device: %v %v", ok, err)
		}
		return d.RevokedAt != 0
	}
	if rec := call(r, http.MethodDelete, "/api/ssh/devices/"+other.device); rec.Code != http.StatusNotFound || revoked(other) {
		t.Errorf("revoking through the wrong tenant: %d, revoked %v", rec.Code, revoked(other))
	}
	if rec := call(other, http.MethodDelete, "/api/ssh/devices/"+other.device); rec.Code != http.StatusNoContent || !revoked(other) || revoked(r) {
		t.Errorf("revoking: %d, revoked %v and the other tenant's %v", rec.Code, revoked(other), revoked(r))
	}
}

// A refusal by the Agent reaches the device as the Agent gave it, with the server's time.
func TestSSHStreamPassesOnTheAgentsRefusal(t *testing.T) {
	r := newRelayEnv(t)
	r.agent.RefuseWS = http.StatusForbidden
	edge := httptest.NewServer(r.mux)
	t.Cleanup(edge.Close)
	c, resp, err := websocket.DefaultDialer.Dial(streamURL(edge), r.streamHeader())
	if err == nil {
		c.Close()
		t.Fatal("a refused stream was upgraded")
	}
	if resp == nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusForbidden || string(body) != "no\n" || resp.Header.Get("X-AF-Server-Time") == "" ||
		resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Errorf("the Agent's refusal arrived as %d %q %v", resp.StatusCode, body, resp.Header)
	}
}
