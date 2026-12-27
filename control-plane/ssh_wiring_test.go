package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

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
