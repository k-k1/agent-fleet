package enginerun_test

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginedial"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
)

type countingSSMWriter struct{ names []string }

func (w *countingSSMWriter) PutParameter(_ context.Context, in *ssm.PutParameterInput, _ ...func(*ssm.Options)) (*ssm.PutParameterOutput, error) {
	w.names = append(w.names, aws.ToString(in.Name))
	return &ssm.PutParameterOutput{}, nil
}

func TestEngineActiveSetIsPublishedOnlyWhereABoxReadsIt(t *testing.T) {
	w := &countingSSMWriter{}
	e := &enginerun.State{Def: engine.Def{Key: "llm"}, SSM: w}
	if err := e.PublishActiveSet(t.Context()); err != nil || len(w.names) != 0 {
		t.Errorf("with no parameter: %v, wrote %q", err, w.names)
	}
	e.ActiveParam = "/x/llm/active"
	if err := e.PublishActiveSet(t.Context()); err != nil || len(w.names) != 1 || w.names[0] != "/x/llm/active" {
		t.Errorf("with a parameter: %v, wrote %q", err, w.names)
	}
}

// --- decision 10: warm is read, never probed ---------------------------------

// 🔴 The site ADR 0079's review found broken. Probing here would be the health call decision 5
// refuses — fired from the admin panel on every load, and on a row whose URL contains the engine
// path it buys a GPU box — and answering false would report every borrowed engine cold for ever.
func TestBorrowedWarmComesFromTheMirror(t *testing.T) {
	remotes := engine.NewRemotesFor("https://af.example.invalid", "afei_borrower", nil, enginetest.CatalogOverlay{
		Catalog: `{"engines":[{"key":"image","negative_always":"  watermark  ","model_rows":[{"id":"sdxl","warm":true}]}]}`,
		Next:    enginedial.Client,
	})
	rem := remotes.ForKey("image")
	e := &enginerun.State{
		Def:    engine.Def{Key: "image", URL: "https://af.example.invalid", Lifecycle: engine.LifecycleRemote},
		Remote: rem,
	}
	// Nothing observed yet: false, and no request made. The URL is unroutable, so a probe would
	// show up as a multi-second test rather than a wrong answer.
	if e.Warm(t.Context()) {
		t.Error("warm() = true before the far side reported anything")
	}
	remotes.RefreshAll(t.Context(), enginetest.NopRemoteHost{})
	if !e.Warm(t.Context()) {
		t.Error("warm() = false while the far catalogue reports a warm model")
	}
	// And the far administrator's exclusion list is read from the same place rather than from a
	// local setting nobody over there can see.
	if got := e.NegativeAlways(t.Context()); got != "watermark" {
		t.Errorf("negativeAlways() = %q, want the far side's list", got)
	}
}
