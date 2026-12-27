package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginectl"
)

// The path after /engine/<key>/v1/ must not leave the upstream's /v1/. Driven through a real
// ServeMux and serve, because what matters is the value the mux hands over after its own cleaning
// and decoding, which SetPathValue would only guess at.
func TestEngineGatewayRefusesPathsThatLeaveV1(t *testing.T) {
	ctx := context.Background()
	st := testSettingsStore(t)
	var hits atomic.Int32
	var gotURI atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			return
		}
		hits.Add(1)
		gotURI.Store(r.RequestURI)
		_, _ = io.WriteString(w, `{}`)
	}))
	defer up.Close()

	e := newTestExternalEngine(t, up.URL, st)
	e.def.Provider, e.def.Health = "sdcpp", "/health"
	e.demand = enginectl.NewDemand(nil, "", 5*time.Minute)
	reg := &engineRegistry{
		byKey:   map[string]*engineRuntimeState{"image": e},
		signKey: engineSignKey([]byte(strings.Repeat("k", 32))),
	}
	mgr := &manager{store: st}
	a := engineAdminAPI{memberAuth{mgr}, reg, st}
	if code, out := adminModel(t, a, "POST", "image", "",
		`{"id":"m","kind":"checkpoint","base_model":"sdxl","files":[{"s3Key":"checkpoints/m.safetensors"}]}`,
	); code != http.StatusOK {
		t.Fatalf("POST model = %d (%v)", code, out)
	}
	if code, out := adminModel(t, a, "PUT", "image", "m", `{"enabled":true,"selected":true}`); code != http.StatusOK {
		t.Fatalf("PUT model = %d (%v)", code, out)
	}
	e.catalog.Invalidate()

	tn, err := st.CreateTenant(ctx, "acme", "acme")
	if err != nil {
		t.Fatalf("tenant: %v", err)
	}
	ident, err := st.UpsertIdentity(ctx, "u@example.invalid", "u-example-invalid", "")
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	mem, err := st.EnsureMembership(ctx, ident.ID, tn.ID, "member")
	if err != nil {
		t.Fatalf("membership: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/engine/{key}/v1/{path...}", engineGateway{mgr: mgr, reg: reg}.serve)
	front := httptest.NewServer(mux)
	defer front.Close()
	tok := mintEngineSessionToken(reg.signKey, mem.ID, "s-1", "image", time.Now().Add(time.Hour))

	for _, tc := range []struct {
		path    string
		wantURI string // empty: refused with nothing sent upstream
	}{
		{path: "models", wantURI: "/v1/models"},
		{path: "models?x=%2e%2e", wantURI: "/v1/models?x=%2e%2e"},
		{path: "models/org%2Fname-1.5..gguf", wantURI: "/v1/models/org/name-1.5..gguf"},
		{path: "%2e%2e/slots"},
		{path: "%2E%2E/slots"},
		{path: "..%2fslots"},
		{path: "models/%2e%2e/%2e%2e/slots"},
		{path: "%2e/models"},
		{path: "%252e%252e/slots"},
		{path: "..%252fslots"},
		{path: "%25252e%25252e/slots"},
		{path: "..%5cslots"},
		{path: "%2fslots"},
		{path: "models%3Fx=1"},
		{path: "models%23x"},
		{path: "models%0a"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			hits.Store(0)
			before := e.demand.Units()
			req, err := http.NewRequest("GET", front.URL+"/engine/image/v1/"+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			// RoundTrip, not Do: a redirect from the mux must show up as one, not be followed.
			resp, err := http.DefaultTransport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			// serve records demand before anything that can start an engine, so no new demand is
			// what shows the refusal came before the wake.
			demand := e.demand.Units() - before
			if tc.wantURI == "" {
				if demand != 0 {
					t.Errorf("a refused path recorded %d units of demand", demand)
				}
				if resp.StatusCode != http.StatusBadRequest || hits.Load() != 0 {
					t.Errorf("status = %d, upstream hits = %d (%v), want 400 and none: %s",
						resp.StatusCode, hits.Load(), gotURI.Load(), body)
				}
				return
			}
			if demand != 1 {
				t.Errorf("a relayed path recorded %d units of demand, want 1", demand)
			}
			if resp.StatusCode != http.StatusOK || hits.Load() != 1 || gotURI.Load() != tc.wantURI {
				t.Errorf("status = %d, hits = %d, upstream URI = %v, want 200, 1, %q: %s",
					resp.StatusCode, hits.Load(), gotURI.Load(), tc.wantURI, body)
			}
		})
	}
}

// engineUpstreamTarget refuses on its own, so a second caller that skips serve's check cannot
// bring the escape back.
func TestEngineUpstreamTargetRefusesAnUnsafePath(t *testing.T) {
	st := newTestImageEngine(t, "http://192.0.2.20:8080", &engineTestECS{desired: 1, running: 1})
	r := httptest.NewRequest("GET", "/engine/image/v1/x", nil)
	r.SetPathValue("path", "../slots")
	if got, err := engineUpstreamTarget(st, r); err == nil {
		t.Errorf("engineUpstreamTarget = %q, want an error", got)
	}
	r.SetPathValue("path", "models")
	if got, err := engineUpstreamTarget(st, r); err != nil || got != "http://192.0.2.20:8080/v1/models" {
		t.Errorf("engineUpstreamTarget = %q, %v", got, err)
	}
}
