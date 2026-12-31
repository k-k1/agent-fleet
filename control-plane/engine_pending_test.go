package main

// The refusal of a model the instance has not synced yet, through the whole gateway (ADR 0072 P2 欠落 7).
// The guard itself is pinned in internal/enginegw/pending_test.go.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// 🔴 Through `Serve`, because the guard being CALLED is the half a unit test of the guard
// cannot see: the check can be perfect and unreachable. What the caller gets has to be the
// retryable refusal with a Retry-After on it, which is the whole difference from the 400.
func TestEngineServeAnswersWakingWhileTheModelIsStillSyncing(t *testing.T) {
	// A short hold throughout: what is under test is WHICH refusal comes back, and the wait
	// that a dial to a dead engine would otherwise spend is 45 seconds of the suite.
	t.Setenv("AF_ENGINE_PLAIN_HOLD", "1")
	ssmc := &fakePendingSSM{Value: `["image/diffusion_models/z_image_turbo_bf16.safetensors"]`}
	e, st := enginetest.NewPendingEngine(t, ssmc)
	sql, ok := st.(*store.SQL)
	if !ok {
		t.Fatalf("the test store is %T", st)
	}
	mgr := &manager{store: sql}
	g := testEngineGateway(t, mgr, &engineRegistry{ByKey: map[string]*engineRuntimeState{"image": e}})
	g.Reg.SignKey = []byte("0123456789abcdef0123456789abcdef")
	// A real membership: the gateway resolves it from the store on every request rather than
	// trusting the token, so a stub would not get past the door.
	tn := seedGitOAuthTenant(t, sql, "pending", "admin@pending.co.jp")
	who, err := sql.UpsertIdentity(t.Context(), "user@pending.co.jp", "user-pending-co-jp", "")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := sql.EnsureMembership(t.Context(), who.ID, tn.ID, "member")
	if err != nil {
		t.Fatal(err)
	}
	tok := mintEngineSessionToken(g.Reg.SignKey, mem.ID, "sess-a", "image", time.Now().Add(time.Hour))

	ask := func(model string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/engine/image/v1/prompt", strings.NewReader(comfyTestPrompt("")))
		r.SetPathValue("key", "image")
		r.SetPathValue("path", "prompt")
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("X-AF-Model", model)
		g.Serve(rec, r)
		return rec
	}

	rec := ask("z-image-turbo")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d (%s), want 503 — the engine is up, the weights are not", rec.Code, rec.Body.String())
	}
	// 🔴 Both halves. `engine_waking` is the code the caller retries on — and it is ALSO what a
	// dial to an engine that never answers produces, so the code alone cannot tell the two
	// apart and a guard that was never called would pass on it. The sentence is what says the
	// weights are on their way, and it is the assertion that fails when the guard is unwired.
	if !strings.Contains(rec.Body.String(), "engine_waking") {
		t.Errorf("the refusal is not the retryable one: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "still being synced") {
		t.Errorf("this is the generic wake, not the sync: %s", rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After — the caller is told to come back with no idea when")
	}
	// 🔴 The positive control, through the same door: the model the instance started with is
	// answered, so what is being measured is the sync and not the gateway refusing everything.
	// It gets past this check and fails at the upstream dial instead (there is no engine at
	// 127.0.0.1:1), which is the ordinary wake.
	if body := ask("flux-2-klein").Body.String(); strings.Contains(body, "still being synced") {
		t.Errorf("the model the instance has was held as syncing: %s", body)
	}
	_ = e
}
