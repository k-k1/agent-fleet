package mcpreg

import (
	"context"
	"io"
	"net/http"
	"testing"
)

func TestProbeReportsAnAuthenticatedRefusalOnlyForABoundGrant(t *testing.T) {
	clearRefusal(relayTestID)
	up := newUpstream(t, func(w http.ResponseWriter, r *http.Request, n int) {
		if r.Header.Get("Authorization") != "Bearer tok-initial" {
			t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
		}
		if n == 0 {
			refuseWith(http.StatusForbidden, nil, googleServiceDisabled)(w, r, n)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)
	})
	newRelayEnv(t, up)
	d, _, err := relayTarget(relayTestID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	r := probeGrantRefusal(ctx, d)
	if r == nil || r.Kind != RefusalServiceDisabled || r.Service != "slides.googleapis.com" {
		t.Fatalf("refusal = %+v", r)
	}
	if LastRefusal(relayTestID) == nil {
		t.Error("the refusal was not recorded for the Console")
	}
	if r := probeGrantRefusal(ctx, d); r != nil {
		t.Fatalf("an answered call reported %+v", r)
	}
	if LastRefusal(relayTestID) != nil {
		t.Error("an answered call left the refusal")
	}

	// Not this grant's URL (a form edited to point elsewhere), no id (an unsaved form), or not OAuth:
	// nothing is sent.
	before := up.count()
	elsewhere := newUpstream(t, okFor("never"))
	moved := d
	moved.URL = elsewhere.srv.URL + "/mcp?tenant=a"
	noID := d
	noID.ID = ""
	static := d
	static.Auth = ""
	for name, def := range map[string]ServerDef{"moved": moved, "no id": noID, "static": static} {
		if r := probeGrantRefusal(ctx, def); r != nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if elsewhere.count() != 0 {
		t.Errorf("the grant's token was sent to another URL (%d requests)", elsewhere.count())
	}
	if up.count() != before {
		t.Errorf("a call that must not be made reached the server (%d -> %d)", before, up.count())
	}
}
