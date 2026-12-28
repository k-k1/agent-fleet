package enginegw_test

// What the instance has not synced yet, and what the gateway does about it
// (ADR 0072 P2 欠落 7 / open question 3).

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginecatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginegw"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetable"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// pendingEngine is a gateway in front of enginetest's pending engine.
func pendingEngine(t *testing.T, ssmc enginetable.SSMAPI) (enginegw.Gateway, *enginerun.State, store.Store) {
	t.Helper()
	e, st := enginetest.NewPendingEngine(t, ssmc)
	return enginegw.Gateway{Reg: &enginerun.Registry{ByKey: map[string]*enginerun.State{"image": e}}}, e, st
}

func pendingAsk(t *testing.T, g enginegw.Gateway, e *enginerun.State, model string) *enginegw.APIError {
	t.Helper()
	r := httptest.NewRequest("POST", "/engine/image/v1/prompt", strings.NewReader(enginetest.ComfyPrompt("")))
	// An image request names no model — ComfyUI's API has no such field — so the Agent states
	// it in the header the usage accounting already reads.
	r.Header.Set("X-AF-Model", model)
	return g.PendingGuard(t.Context(), e, []byte(`{}`), r)
}

// 🔴 The window this exists for. The sidecar releases the engine as soon as the START model is
// down and keeps fetching: `engine may start; 6 file(s) still to sync`. Measured on af-sandbox,
// a second instance spent ~270 s on 12 files / 48 GB, and a request for one of the others got
// ComfyUI's bare `Value not in list: unet_name: 'z_image_turbo_bf16.safetensors' not in […]`
// — a 400, from an engine that was telling the truth, which nothing in the fleet retries.
func TestEngineGatewayWaitsForAModelTheInstanceIsStillSyncing(t *testing.T) {
	ssmc := &enginetest.PendingSSM{Value: `["image/diffusion_models/z_image_turbo_bf16.safetensors"]`}
	g, e, _ := pendingEngine(t, ssmc)

	aerr := pendingAsk(t, g, e, "z-image-turbo")
	if aerr == nil {
		t.Fatal("a model whose file is still being synced went straight through — that is the bare 400")
	}
	if aerr.Status != http.StatusServiceUnavailable || aerr.Code != "engine_waking" {
		t.Fatalf("refusal = %d %s, want 503 engine_waking (the one every caller already retries)",
			aerr.Status, aerr.Code)
	}
	if !strings.Contains(aerr.Message, "z-image-turbo") {
		t.Errorf("the refusal does not say which model: %s", aerr.Message)
	}
	if ssmc.Name != "/af-ws/engines/image/pending" {
		t.Errorf("read %q, want the pending parameter beside the active set", ssmc.Name)
	}

	// 🔴 The positive control. The model the instance DID start with is on the same parameter's
	// other side, and it must go through — a guard that held everything would pass the
	// assertion above while making the engine unusable.
	if aerr := pendingAsk(t, g, e, "flux-2-klein"); aerr != nil {
		t.Fatalf("the model the instance started with was held: %v", aerr.Message)
	}
	// And one file of a model being pending is enough: the vae of z-image is already there,
	// the unet is not, and the graph needs both.
	if aerr := pendingAsk(t, g, e, "z-image-turbo"); aerr == nil {
		t.Error("a model with ONE missing file went through")
	}

	// The catalogue's own TTL, not one SSM call per request: the reads above are one.
	if ssmc.Reads != 1 {
		t.Errorf("SSM was read %d times for four requests — this is on the completion path", ssmc.Reads)
	}
}

// An empty list is the sidecar saying "everything is here", which is the state a synced
// instance sits in for the whole of its life. It must cost nothing and hold nothing.
func TestEngineGatewayLetsASyncedInstanceThrough(t *testing.T) {
	g, e, _ := pendingEngine(t, &enginetest.PendingSSM{Value: `[]`})
	for _, id := range []string{"z-image-turbo", "flux-2-klein"} {
		if aerr := pendingAsk(t, g, e, id); aerr != nil {
			t.Errorf("%s was held with nothing pending: %v", id, aerr.Message)
		}
	}
}

// 🔴 UNKNOWN is not "still syncing". A deployment whose engine stack predates this has no such
// parameter at all, and every one of them has to behave exactly as it did before the check
// existed — including the one where SSM itself is unreachable.
func TestEngineGatewayDoesNotHoldWhatItCannotKnow(t *testing.T) {
	for _, c := range []struct {
		what string
		ssmc *enginetest.PendingSSM
	}{
		{"no parameter (an older sidecar)", &enginetest.PendingSSM{Err: &ssmtypes.ParameterNotFound{}}},
		{"SSM unreachable", &enginetest.PendingSSM{Err: errors.New("dial tcp: i/o timeout")}},
		{"a value this CP cannot read", &enginetest.PendingSSM{Value: `{"keys":"not a list"}`}},
	} {
		g, e, _ := pendingEngine(t, c.ssmc)
		if aerr := pendingAsk(t, g, e, "z-image-turbo"); aerr != nil {
			t.Errorf("%s held a request: %v", c.what, aerr.Message)
		}
	}
	// And a CP with no SSM at all (an inline engine table, a dev machine) never even builds one.
	if p := enginecatalog.NewPending(nil, "/af-ws/engines", "image"); p != nil {
		t.Error("a CP with no SSM client built a pending reader")
	}
	if p := enginecatalog.NewPending(&enginetest.PendingSSM{}, "", "image"); p != nil {
		t.Error("a deployment with no parameter base built a pending reader")
	}
	// nil is the shape the gateway asks, so it has to answer rather than panic.
	if got := (*enginecatalog.Pending)(nil).Missing(context.Background(), store.EngineModel{}); got != nil {
		t.Errorf("a nil reader answered %v", got)
	}
}

// pendingRefusalLines is the guard's refusal records for model in what enginetest.CaptureLog caught. The
// logger is process-wide, so lines of other goroutines land in the same buffer.
func pendingRefusalLines(captured, model string) []string {
	var lines []string
	for line := range strings.Lines(captured) {
		if strings.HasPrefix(line, "engines: image: refusing a request for "+model+" with engine_waking") {
			lines = append(lines, line)
		}
	}
	return lines
}

// 🔴 The refusal has to leave a trace on the SERVER, not only in a response body nobody
// keeps. Until this line existed, PendingGuard's 503 went out through writeAPIErr and
// nowhere else — and the caller that hits it in practice, `generate_image`, retries on every
// Retry-After for up to a quarter of an hour and returns only the eventual success. The
// window was therefore observable nowhere: PR #535 could only reproduce it by driving raw
// HTTP by hand.
func TestEnginePendingRefusalIsLoggedOncePerMinute(t *testing.T) {
	var buf bytes.Buffer
	defer enginetest.CaptureLog(&buf)()
	ssmc := &enginetest.PendingSSM{Value: `["image/diffusion_models/z_image_turbo_bf16.safetensors"]`}
	g, e, _ := pendingEngine(t, ssmc)

	if aerr := pendingAsk(t, g, e, "z-image-turbo"); aerr == nil {
		t.Fatal("nothing was refused, so there is nothing to log about")
	}
	refusals := pendingRefusalLines(buf.String(), "z-image-turbo")
	if len(refusals) != 1 {
		t.Fatalf("the refusal wrote %d record(s), want exactly 1:\n%s", len(refusals), buf.String())
	}
	line := refusals[0]
	// Role, model, how many files are left, and when to come back — the four things an
	// operator reading this needs to tell a sync apart from a broken engine.
	for _, want := range []string{"image", "z-image-turbo", "1 file(s)", "engine_waking",
		"Retry-After " + strconv.Itoa(enginegw.WakingRetryAfter()) + "s"} {
		if !strings.Contains(line, want) {
			t.Errorf("the log line does not carry %q:\n%s", want, line)
		}
	}

	// 🔴 The retries arrive every few seconds for the whole ~270 s sync. They must not each
	// write a line.
	buf.Reset()
	for i := 0; i < 5; i++ {
		if aerr := pendingAsk(t, g, e, "z-image-turbo"); aerr == nil {
			t.Fatal("the retry was not refused")
		}
	}
	if n := len(pendingRefusalLines(buf.String(), "z-image-turbo")); n != 0 {
		t.Errorf("retries within the minute wrote %d refusal record(s):\n%s", n, buf.String())
	}

	// A DIFFERENT model is a different fact, and is not suppressed by the first one's slot.
	// (Give z-image's second file to the sidecar too, so flux is the one still syncing.)
	ssmc.Value = `["image/diffusion_models/flux-2-klein-4b.safetensors"]`
	e.Pending = enginecatalog.NewPending(ssmc, "/af-ws/engines", "image")
	buf.Reset()
	if aerr := pendingAsk(t, g, e, "flux-2-klein"); aerr == nil {
		t.Fatal("the other model was not refused")
	}
	if len(pendingRefusalLines(buf.String(), "flux-2-klein")) != 1 {
		t.Errorf("a second model's refusal was suppressed:\n%s", buf.String())
	}
}

// 🔴 The positive control for the test above. "No second line" and "the second refusal never
// happened" look identical in a log, so defeat the throttle and show the second line appear
// with everything else unchanged.
func TestEnginePendingRefusalLogThrottleIsWhatSuppressesTheSecondLine(t *testing.T) {
	var buf bytes.Buffer
	defer enginetest.CaptureLog(&buf)()
	prev := enginecatalog.PendingLogEvery
	enginecatalog.PendingLogEvery = 0
	defer func() { enginecatalog.PendingLogEvery = prev }()

	g, e, _ := pendingEngine(t, &enginetest.PendingSSM{
		Value: `["image/diffusion_models/z_image_turbo_bf16.safetensors"]`})
	for i := 0; i < 2; i++ {
		if aerr := pendingAsk(t, g, e, "z-image-turbo"); aerr == nil {
			t.Fatal("the request was not refused")
		}
		// Another goroutine's line in the same buffer, which must not be counted.
		log.Print("provided routes: orphan sweep: sql: database is closed")
	}
	if n := len(pendingRefusalLines(buf.String(), "z-image-turbo")); n != 2 {
		t.Fatalf("with the throttle defeated the log has %d refusal record(s), want 2 — the suppression "+
			"in the test above was not the throttle:\n%s", n, buf.String())
	}
}

// The slot is keyed on (role, model), not on the model alone: two engines can be syncing a
// model of the same name, and silencing one because the other just logged would hide a role
// entirely. Asserted directly — one gateway test cannot hold two roles.
func TestEnginePendingLogSlotIsPerRoleAndModel(t *testing.T) {
	p := enginecatalog.NewPending(&enginetest.PendingSSM{}, "/af-ws/engines", "image")
	now := time.Now()
	if !p.ClaimLogSlot("image", "z-image-turbo", now) {
		t.Fatal("the first claim was refused")
	}
	if p.ClaimLogSlot("image", "z-image-turbo", now.Add(time.Second)) {
		t.Error("the same (role, model) claimed a slot again within the minute")
	}
	if !p.ClaimLogSlot("llm", "z-image-turbo", now.Add(time.Second)) {
		t.Error("another role was silenced by the first one's slot")
	}
	if !p.ClaimLogSlot("image", "flux-2-klein", now.Add(time.Second)) {
		t.Error("another model was silenced by the first one's slot")
	}
	if !p.ClaimLogSlot("image", "z-image-turbo", now.Add(enginecatalog.PendingLogEvery)) {
		t.Error("the slot never reopened")
	}
	// The gateway asks a nil reader on every deployment that has no pending parameter.
	if (*enginecatalog.Pending)(nil).ClaimLogSlot("image", "z-image-turbo", now) {
		t.Error("a nil reader claimed a log slot")
	}
}

// What the guard must NOT do: hold a request because some OTHER model is being synced. The
// whole point is that an instance mid-sync keeps serving what it already has.
func TestEngineGatewayHoldsOnlyTheModelThatIsMissing(t *testing.T) {
	ssmc := &enginetest.PendingSSM{Value: `["image/diffusion_models/z_image_turbo_bf16.safetensors","image/vae/ae.safetensors"]`}
	g, e, _ := pendingEngine(t, ssmc)
	if aerr := pendingAsk(t, g, e, "flux-2-klein"); aerr != nil {
		t.Errorf("a model with nothing pending was held while another was syncing: %v", aerr.Message)
	}
	// A request naming no model at all is not this check's business: an image request that
	// carries no header, and every chat request that names nothing, go to the engine as before.
	r := httptest.NewRequest("POST", "/engine/image/v1/prompt", strings.NewReader(enginetest.ComfyPrompt("")))
	if aerr := g.PendingGuard(t.Context(), e, []byte(`{}`), r); aerr != nil {
		t.Errorf("a request naming no model was held: %v", aerr.Message)
	}
	// Nor is an id the catalogue does not hold — that request's answer is the 404 above.
	if aerr := pendingAsk(t, g, e, "never-registered"); aerr != nil {
		t.Errorf("an unknown id was held rather than 404'd: %v", aerr.Message)
	}
}
