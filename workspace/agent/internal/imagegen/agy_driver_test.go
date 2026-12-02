package imagegen

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// useAgyDriverSeams answers the catalog and the fallback for one test, so no real agy runs.
func useAgyDriverSeams(t *testing.T, catalog []agents.ModelChoice, fallback string) {
	t.Helper()
	prevCatalog, prevFallback := agyCatalog, AgyFallbackDriver
	t.Cleanup(func() { agyCatalog, AgyFallbackDriver = prevCatalog, prevFallback })
	agyCatalog = func() []agents.ModelChoice { return catalog }
	AgyFallbackDriver = func([]agents.ModelChoice) string { return fallback }
	t.Setenv("AF_IMAGEGEN_AGY_MODEL", "")
}

// The catalog agy 1.5.21 printed (#5655): no Gemini 3.8 Flash row.
var agyCatalogWithoutPin = []agents.ModelChoice{
	{ID: "gemini-4-neon-high", Label: "Gemini 4 Neon (High)"},
	{ID: "gemini-4-carbon-low", Label: "Gemini 4 Carbon (Low)"},
	{ID: "gemini-4-hydrogen-medium", Label: "Gemini 4 Hydrogen (Medium)"},
}

func TestAgyDriverPicksFromTheCatalog(t *testing.T) {
	withPin := append([]agents.ModelChoice{{ID: defaultAgyModel, Label: "Pinned (Low)"}}, agyCatalogWithoutPin...)
	for _, tc := range []struct {
		name     string
		catalog  []agents.ModelChoice
		fallback string
		want     string
	}{
		{"a listed pin is used", withPin, "gemini-4-carbon-low", defaultAgyModel},
		{"a retired pin moves to the listed fallback", agyCatalogWithoutPin, "gemini-4-carbon-low", "gemini-4-carbon-low"},
		{"a fallback named by display name runs as its id", agyCatalogWithoutPin, "Gemini 4 Carbon (Low)", "gemini-4-carbon-low"},
		// A fallback computed from a stale view must not put the failure back.
		{"an unlisted fallback leaves it to agy", agyCatalogWithoutPin, "gemini-3.8-flash-low", ""},
		{"no fallback leaves it to agy", agyCatalogWithoutPin, "", ""},
		// Signed out or no CLI: nothing to check against, so the pin runs as it always did.
		{"an unreadable catalog keeps the pin", nil, "gemini-4-carbon-low", defaultAgyModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useAgyDriverSeams(t, tc.catalog, tc.fallback)
			if got := agyDriver(); got != tc.want {
				t.Fatalf("agyDriver() = %q, want %q", got, tc.want)
			}
		})
	}
}

// The operator's override is theirs: passed as is even when the catalog does not list it, as
// AF_IMAGEGEN_CODEX_MODEL is, and it is what the status endpoint reports.
func TestAgyDriverKeepsTheOperatorOverride(t *testing.T) {
	useAgyDriverSeams(t, agyCatalogWithoutPin, "gemini-4-carbon-low")
	t.Setenv("AF_IMAGEGEN_AGY_MODEL", "my-own-model")
	if got := agyDriver(); got != "my-own-model" {
		t.Fatalf("agyDriver() = %q, want the override", got)
	}
	if got := agyDriverModel(); got != "my-own-model" {
		t.Fatalf("status model = %q, want the override", got)
	}
}

// Status is polled under the tools/list budget, so without an override it must answer without
// reading the catalog (a CLI spawn).
func TestAgyDriverModelDoesNotReadTheCatalog(t *testing.T) {
	useAgyDriverSeams(t, nil, "")
	agyCatalog = func() []agents.ModelChoice {
		t.Fatal("the status path read the agy catalog")
		return nil
	}
	if got := agyDriverModel(); got != "" {
		t.Fatalf("status model = %q, want \"\" (picked at generation time)", got)
	}
}

// With nothing listed to drive, the run carries no --model at all: agy's own default runs
// instead of a flag the CLI rejects with "model ... is not recognized".
func TestAgyGenerateOmitsModelWhenNothingIsListed(t *testing.T) {
	useAgyDriverSeams(t, agyCatalogWithoutPin, "")
	exe, argvLog, _ := fakeAgy(t, map[string][]byte{"conv-1/a.png": tinyPNG(t, 16, 9)}, agyHappyStream, 0)
	p := newAgyTestProvider(t, exe)
	p.model = ""
	res, err := p.Generate(context.Background(), Request{Op: OpGenerate, Prompt: "a leaf"})
	if err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argv), "--model") {
		t.Fatalf("argv carries --model with nothing listed to drive:\n%s", argv)
	}
	// The job metadata and the usage ledger still name the model: the one agy's init event
	// says it ran (agyHappyStream's "m").
	if res.Model != "m" || !res.ModelDefaulted {
		t.Fatalf("Result.Model = %q (defaulted %v), want the init event's model, marked defaulted", res.Model, res.ModelDefaulted)
	}
}

// The fallback is handed the list agyDriver read, so a generation reads the catalog once.
func TestAgyDriverReadsTheCatalogOnce(t *testing.T) {
	useAgyDriverSeams(t, nil, "")
	reads := 0
	agyCatalog = func() []agents.ModelChoice { reads++; return agyCatalogWithoutPin }
	var handed []agents.ModelChoice
	AgyFallbackDriver = func(list []agents.ModelChoice) string { handed = list; return "gemini-4-carbon-low" }
	if got := agyDriver(); got != "gemini-4-carbon-low" {
		t.Fatalf("agyDriver() = %q", got)
	}
	if reads != 1 || len(handed) != len(agyCatalogWithoutPin) {
		t.Fatalf("catalog reads = %d, fallback handed %d rows; want 1 read and the same list", reads, len(handed))
	}
}

func TestAgyGeneratePassesThePickedDriver(t *testing.T) {
	useAgyDriverSeams(t, agyCatalogWithoutPin, "gemini-4-carbon-low")
	exe, argvLog, _ := fakeAgy(t, map[string][]byte{"conv-1/a.png": tinyPNG(t, 16, 9)}, agyHappyStream, 0)
	p := newAgyTestProvider(t, exe)
	p.model = ""
	if _, err := p.Generate(context.Background(), Request{Op: OpGenerate, Prompt: "a leaf"}); err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(argvLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argv), "--model\ngemini-4-carbon-low\n") {
		t.Fatalf("argv = %s, want --model gemini-4-carbon-low", argv)
	}
}

// A run that passed no model files the CLI's reported model as reported, not as a model we
// asked for: model_req stays empty, so a later reader does not see a request that never went out.
func TestRunFilesADefaultedDriverAsReported(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_USAGE_DIR", filepath.Join(home, "usage"))
	withStubProvider(t, stubProvider{id: ProviderCodex, res: Result{
		Provider: ProviderCodex, Model: "gemini-4-neon-high", ModelDefaulted: true,
		Images: []Image{{Bytes: tinyPNG(t, 10, 20), MIME: "image/png", Width: 10, Height: 20}},
		Usage:  Usage{In: 100, Out: 5, Measured: true},
	}})
	if _, err := Run(context.Background(), Job{Session: "slot01", SID: "sid-1",
		Request: Request{Op: OpGenerate, Prompt: "a cat"}}); err != nil {
		t.Fatal(err)
	}
	rows := usagex.ReadRows()
	if len(rows) != 1 {
		t.Fatalf("ledger rows = %d, want 1", len(rows))
	}
	r := rows[0]
	if r.ModelReq != "" || r.ModelSrc != usagex.ModelReported || r.ModelRaw != "gemini-4-neon-high" {
		t.Fatalf("row model = req %q src %q raw %q, want reported gemini-4-neon-high with no request", r.ModelReq, r.ModelSrc, r.ModelRaw)
	}
	if r.In != 100 || r.Out != 5 || r.Images != 1 {
		t.Fatalf("row tokens/images = %d/%d/%d", r.In, r.Out, r.Images)
	}
}
