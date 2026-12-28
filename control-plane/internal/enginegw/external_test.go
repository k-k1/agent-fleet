package enginegw_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginedial"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginegw"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetable"
)

// redirectStub answers every path with a 302 to target, except the health path, which is up.
func redirectStub(t *testing.T, target string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/system_stats" && !strings.Contains(r.URL.RawQuery, "hop") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		http.Redirect(w, r, target+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A 302 from the panel's URL to the same host on another port must not carry the panel key
// there: net/http copies Authorization onto such a hop, so the panel row's requests refuse it —
// on the health probe and on the gateway's generation path alike. An environment row keeps
// net/http's own rules (the hop is followed, as before).
func TestComfyPanelKeyDoesNotFollowARedirectOffOrigin(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		origin   string
		wantSent bool
	}{
		{engine.OriginPanel, false},
		{engine.OriginEnv, true},
	} {
		other := enginetest.NewComfyAuthStub(t)
		up := redirectStub(t, other.URL)
		e := &enginerun.State{Def: enginetable.ComfyRow(up.URL, tc.origin), APIKey: "panel-probe-secret",
			Catalog: enginecatalog.New(nil, "image")}

		// The health probe, sent to a path that redirects.
		e.Def.Health = "/system_stats?hop=1"
		healthy := enginedial.Healthy(ctx, e.Dial())
		e.Def.Health = "/system_stats"

		// The gateway's generation path.
		g := enginegw.Gateway{Reg: &enginerun.Registry{ByKey: map[string]*enginerun.State{"image": e}}}
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/engine/image/v1/prompt", strings.NewReader(enginetest.ComfyPrompt("")))
		r.SetPathValue("path", "prompt")
		g.Plain(rec, r, e, engine.SessionClaims{Key: "image"}, enginetest.Membership(), []byte(`{}`))

		sent := 0
		other.Mu.Lock()
		for _, a := range other.Auths {
			if a == "Bearer panel-probe-secret" {
				sent++
			}
		}
		other.Mu.Unlock()
		if tc.wantSent {
			if sent != 2 || !healthy || rec.Code != http.StatusOK {
				t.Errorf("env row: key reached the redirect target %d time(s), healthy=%v, gateway=%d; want the hop followed as before",
					sent, healthy, rec.Code)
			}
			continue
		}
		if sent != 0 || other.Calls() != 0 {
			t.Errorf("panel row: the redirect target was asked %d time(s), %d with the panel key", other.Calls(), sent)
		}
		if healthy || rec.Code == http.StatusOK {
			t.Errorf("panel row: an off-origin redirect counted as success (healthy=%v, gateway=%d)", healthy, rec.Code)
		}
	}
}

// --- decision 4: nothing here can start it -------------------------------------

// The forwarding half is unchanged, and this says so: health passes, the request goes upstream
// with no /v1 prefix, and the answer comes back.
func TestEngineGatewayForwardsToAnExternalEngine(t *testing.T) {
	up := httptest.NewServer(enginetest.ComfyStub())
	defer up.Close()
	e := enginetest.NewExternalEngine(t, up.URL, nil)
	g := enginegw.Gateway{Reg: &enginerun.Registry{ByKey: map[string]*enginerun.State{"image": e}}}

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/engine/image/v1/prompt", strings.NewReader(enginetest.ComfyPrompt("")))
	r.SetPathValue("path", "prompt")
	g.Plain(rec, r, e, engine.SessionClaims{Key: "image"}, enginetest.Membership(), []byte(`{}`))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"seen":"/prompt"`) {
		t.Errorf("body = %s, want the request forwarded to /prompt", rec.Body.String())
	}
}

// And the half decision 4 changes. A LAN box that is not answering does not come up because
// the fleet waited, so the refusal is immediate, is `engine_unavailable` rather than the
// `engine_waking` the provider retries for sixteen minutes, and names the URL an operator can
// go and look at.
func TestEngineGatewayFailsAtOnceWhenAnExternalEngineIsDown(t *testing.T) {
	up := httptest.NewServer(enginetest.ComfyStub())
	url := up.URL
	up.Close() // nothing is listening on it any more
	e := enginetest.NewExternalEngine(t, url, nil)
	g := enginegw.Gateway{Reg: &enginerun.Registry{ByKey: map[string]*enginerun.State{"image": e}}}

	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/engine/image/v1/prompt", strings.NewReader(enginetest.ComfyPrompt("")))
	r.SetPathValue("path", "prompt")
	started := time.Now()
	g.Plain(rec, r, e, engine.SessionClaims{Key: "image"}, enginetest.Membership(), []byte(`{}`))
	waited := time.Since(started)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %s: %v", rec.Body.String(), err)
	}
	if out.Error.Code != "engine_unavailable" {
		t.Errorf("code = %q, want engine_unavailable (engine_waking buys 16 minutes of retries "+
			"for a box nothing here can start)", out.Error.Code)
	}
	if !strings.Contains(out.Error.Message, url+"/system_stats") {
		t.Errorf("message = %q, want the health URL the operator has to go and look at", out.Error.Message)
	}
	if !strings.Contains(out.Error.Message, "externally managed") {
		t.Errorf("message = %q, want it to say who owns the engine", out.Error.Message)
	}
	// One health probe and out. The plain path would otherwise hold for 45 seconds.
	if waited > 10*time.Second {
		t.Errorf("the refusal took %s — something waited for a start that cannot happen", waited)
	}
}
