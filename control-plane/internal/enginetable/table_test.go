package enginetable

import (
	"bytes"
	"io"
	"log"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginefleet"
)

// captureLog sends the standard logger to w until the returned func runs.
func captureLog(w io.Writer) func() {
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(w)
	log.SetFlags(0)
	return func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) }
}

// --- decision 1: the table declares the lifecycle ------------------------------

// A `service` is what a desired count moves on, so a row that declares nobody moves it owes
// none. Everything else stays required: the point of decision 1 is that "external" is written
// down, not derived from a field somebody forgot.
func TestParseEngineTableAllowsAnExternalRowWithoutAService(t *testing.T) {
	raw := `{"engines":[{"key":"image","api":"images","provider":"comfy","lifecycle":"external",
	 "url":"http://192.0.2.20:8188","health":"/system_stats"}]}`
	tab, err := Parse(raw)
	if err != nil {
		t.Fatalf("an external row without a service was refused: %v", err)
	}
	if len(tab.Engines) != 1 || !tab.Engines[0].External() {
		t.Fatalf("table = %+v", tab.Engines)
	}

	for _, bad := range []string{
		// A managed row still owes a service — the whole reason this check exists.
		`{"engines":[{"key":"image","url":"http://x"}]}`,
		// And an external one still owes the two things nothing can invent.
		`{"engines":[{"lifecycle":"external","url":"http://x"}]}`,
		`{"engines":[{"key":"image","lifecycle":"external"}]}`,
	} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%s) accepted an incomplete row", bad)
		}
	}
}

// Decision 2's precedence, all three ways. The third is the one the review reversed: an
// environment variable that replaced a MANAGED row would leave its ECS service running with
// nothing left to stop it, which costs $1.26/hour for as long as nobody notices.
func TestEngineTableEnvRowPrecedence(t *testing.T) {
	env := engine.Def{
		Key: "image", API: engine.APIImages, Provider: "comfy",
		URL: "http://192.0.2.20:8188", Health: "/system_stats", Lifecycle: engine.LifecycleExternal,
	}

	added := WithEnvRow(nil, env, "AF_COMFY_URL")
	if len(added) != 1 || added[0] != env {
		t.Fatalf("no row on that key: got %+v, want the synthesised one", added)
	}

	was := []engine.Def{{Key: "image", URL: "http://192.0.2.9:8188", Lifecycle: engine.LifecycleExternal}}
	got := WithEnvRow(was, env, "AF_COMFY_URL")
	if len(got) != 1 || got[0].URL != env.URL {
		t.Errorf("against an external row: got %+v, want the environment to win", got)
	}
	if was[0].URL != "http://192.0.2.9:8188" {
		t.Error("the table this process started from was rewritten in place")
	}

	managed := []engine.Def{{Key: "image", Service: "af-image", URL: "http://image.af.internal:8080"}}
	got = WithEnvRow(managed, env, "AF_COMFY_URL")
	if len(got) != 1 || got[0].Service != "af-image" || got[0].URL != "http://image.af.internal:8080" {
		t.Errorf("against a managed row: got %+v, want the table to win", got)
	}
}

// WithEnvRow's three log lines used to say "AF_COMFY_URL" no matter which variable
// synthesised the row. Pinning the envVar argument reaches the log line, so a copy-paste that
// hard-codes the string again shows up here rather than only in an operator's log at 3am.
func TestEngineTableEnvRowLogNamesTheVariableThatWon(t *testing.T) {
	env := engine.Def{
		Key: "llm", API: engine.APIChat, Provider: "llamacpp",
		URL: "http://lan-host:8080", Health: "/health", WarmPath: "/models",
		Lifecycle: engine.LifecycleExternal,
	}

	var buf bytes.Buffer
	defer captureLog(&buf)()
	WithEnvRow(nil, env, "AF_LLM_URL")
	if got := buf.String(); !strings.Contains(got, "AF_LLM_URL") || strings.Contains(got, "AF_COMFY_URL") {
		t.Errorf("externally-managed log = %q, want it to name AF_LLM_URL and not AF_COMFY_URL", got)
	}

	buf.Reset()
	was := []engine.Def{{Key: "llm", URL: "http://192.0.2.9:8080", Lifecycle: engine.LifecycleExternal}}
	WithEnvRow(was, env, "AF_LLM_URL")
	if got := buf.String(); !strings.Contains(got, "AF_LLM_URL") || strings.Contains(got, "AF_COMFY_URL") {
		t.Errorf("replacing-external log = %q, want it to name AF_LLM_URL and not AF_COMFY_URL", got)
	}

	buf.Reset()
	managed := []engine.Def{{Key: "llm", Service: "af-llm", URL: "http://llm.af.internal:8080"}}
	WithEnvRow(managed, env, "AF_LLM_URL")
	if got := buf.String(); !strings.Contains(got, "AF_LLM_URL") || strings.Contains(got, "AF_COMFY_URL") {
		t.Errorf("managed-row log = %q, want it to name AF_LLM_URL and not AF_COMFY_URL", got)
	}
}

// LlmEnvRow synthesises the row the 60-engines stack itself writes for the llm role
// (deploy/aws/ecs/cfn/60-engines.yaml: health=/health, warmPath=/models, provider=llamacpp), so
// that a LAN llama.cpp declared this way looks, to every downstream consumer, exactly like one
// this deployment bought.
func TestEngineLlmEnvRowMatchesTheStackWrittenShape(t *testing.T) {
	t.Setenv("AF_LLM_URL", "")
	if _, ok := LlmEnvRow(); ok {
		t.Error("empty AF_LLM_URL synthesised a row")
	}

	t.Setenv("AF_LLM_URL", "http://lan-host:8080")
	def, ok := LlmEnvRow()
	if !ok {
		t.Fatal("AF_LLM_URL synthesised no row")
	}
	if def.Key != "llm" || def.APIFamily() != engine.APIChat || def.Provider != "llamacpp" {
		t.Errorf("def = %+v, want an llm/chat/llamacpp row", def)
	}
	if def.URL != "http://lan-host:8080" {
		t.Errorf("url = %q, want the value of AF_LLM_URL", def.URL)
	}
	if def.Health != "/health" || def.WarmPath != "/models" {
		t.Errorf("health=%q warmPath=%q, want /health and /models (a llama.cpp router answers "+
			"/health with ok while holding no weights)", def.Health, def.WarmPath)
	}
	if !def.External() {
		t.Errorf("lifecycle = %q, want external", def.Lifecycle)
	}
}

// A table key is free text (Parse demands only that it is non-empty); an environment
// variable name is not.
func TestEngineAPIKeyEnvName(t *testing.T) {
	for _, c := range []struct{ key, want string }{
		{"llm", "AF_ENGINE_API_KEY_LLM"},
		{"image", "AF_ENGINE_API_KEY_IMAGE"},
		{"  llm  ", "AF_ENGINE_API_KEY_LLM"},
		{"image-2", "AF_ENGINE_API_KEY_IMAGE_2"},
	} {
		if got := APIKeyEnvName(c.key); got != c.want {
			t.Errorf("APIKeyEnvName(%q) = %q, want %q", c.key, got, c.want)
		}
	}
}

// Which lifecycles read it — and the pairing here is deliberate.
//
// The row that must NOT take a static bearer is the BORROWED one: it mints its own per (engine
// key, session) and dial never reads apiKey for it (ADR 0079 decision 4), so a value here would
// be a second, staler answer. The positive control next to it therefore has to be an EXTERNAL
// row with the same key and the same variable set. Pairing "remote takes none" against a MANAGED
// row instead would pass for an implementation that read nothing at all.
func TestEngineEnvAPIKeyIsExternalOnly(t *testing.T) {
	t.Setenv("AF_ENGINE_API_KEY_LLM", "llm-bearer")

	ext := engine.Def{Key: "llm", URL: "http://192.0.2.30:8080", Lifecycle: engine.LifecycleExternal}
	if got := EnvAPIKey(ext); got != "llm-bearer" {
		t.Errorf("external row: %q, want the value of AF_ENGINE_API_KEY_LLM", got)
	}
	rem := ext
	rem.Lifecycle = engine.LifecycleRemote
	if got := EnvAPIKey(rem); got != "" {
		t.Errorf("borrowed row: %q, want none — it buys its own token per session", got)
	}
	managed := engine.Def{Key: "llm", Service: "af-llm", URL: "http://llm.af.internal:8080"}
	if got := EnvAPIKey(managed); got != "" {
		t.Errorf("managed row: %q, want none — SSM is where a managed row's key lives", got)
	}
}

// A `service` is what a desired count moves on, so neither lifecycle that is not this
// deployment's owes one. A hand-written remote table row is not P0's own path (they are
// synthesised from the far catalogue), but the field exists and somebody will write it.
func TestParseEngineTableAllowsARemoteRowWithoutAService(t *testing.T) {
	raw := `{"engines":[{"key":"llm","api":"chat","provider":"llamacpp","lifecycle":"remote",
	 "url":"https://af.example.com"}]}`
	tab, err := Parse(raw)
	if err != nil {
		t.Fatalf("a remote row without a service was refused: %v", err)
	}
	if len(tab.Engines) != 1 || !tab.Engines[0].Remote() {
		t.Fatalf("table = %+v", tab.Engines)
	}
	// And it still needs the two things nothing can invent.
	if _, err := Parse(`{"engines":[{"lifecycle":"remote","url":"https://x"}]}`); err == nil {
		t.Error("a remote row with no key was accepted")
	}
}

// Borrowing needs no AWS at all: that is the whole point of the lane for a native or docker
// deployment, and loading a config for it would be asking for credentials this host has none of.
func TestEngineTableNeedsNoAWSForARemoteRow(t *testing.T) {
	tab := engine.Table{Engines: []engine.Def{{Key: "llm", URL: "https://af.example.com", Lifecycle: "remote"}}}
	if NeedsAWS(tab) {
		t.Error("a remote-only table asked for AWS")
	}
	tab.Engines = append(tab.Engines, engine.Def{Key: "image", Service: "svc", URL: "http://x"})
	if !NeedsAWS(tab) {
		t.Error("a table with a managed row did not ask for AWS")
	}
}

// --- the table ----------------------------------------------------------------

func TestParseEngineTable(t *testing.T) {
	// 🔴 Contract A as ADR 0077 decision 1 leaves it: `launchTemplate` is what the CP buys from,
	// and the Managed Instances columns a stack written before the migration still emits are
	// IGNORED rather than read. The two sides are deployed separately, so a CP upgraded first
	// meets the old spelling and a stack updated first meets the new one; neither may make a
	// role disappear.
	raw := `{"engines":[{"key":"llm","service":"af-llm","capacityProvider":"cp-llm",
	 "spotCapacityProvider":"cp-llm-spot","launchTemplate":"lt-0abc",
	 "url":"http://llm.af.internal:8080","health":"/health","provider":"llamacpp",
	 "models":["qwen3-coder-30b-a3b"],"idleSec":1800,"startDeadlineSec":900,"mode":"ondemand"}]}`
	tab, err := Parse(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(tab.Engines) != 1 || tab.Engines[0].Key != "llm" || tab.Engines[0].StartDeadlineSec != 900 {
		t.Fatalf("table = %+v", tab)
	}
	if tab.Engines[0].LaunchTemplate != "lt-0abc" {
		t.Errorf("launchTemplate = %q — this is the seam between the CFN lane and the CP", tab.Engines[0].LaunchTemplate)
	}
	if enginefleet.BoxRole(tab.Engines[0]) != "engine-llm" {
		t.Errorf("af-role = %q, want engine-llm", enginefleet.BoxRole(tab.Engines[0]))
	}
	// A row with no launch template buys no box, and says so by having no role to recognise
	// one by: that is the deployment whose CP was upgraded before its stack.
	old, err := Parse(`{"engines":[{"key":"llm","service":"s","url":"http://x","capacityProvider":"cp-llm"}]}`)
	if err != nil {
		t.Fatalf("a table written before ADR 0077 no longer parses: %v", err)
	}
	if enginefleet.BoxRole(old.Engines[0]) != "" {
		t.Errorf("af-role = %q for a row with no launch template", enginefleet.BoxRole(old.Engines[0]))
	}
	// A row missing the parts the gateway cannot invent is an error, not a silently
	// half-wired engine: an empty service name would make the controller drive nothing while
	// the launch menu still offered the model.
	for _, bad := range []string{
		`{"engines":[{"key":"llm","url":"http://x"}]}`,
		`{"engines":[{"service":"s","url":"http://x"}]}`,
		`{"engines":[{"key":"llm","service":"s"}]}`,
	} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%s) accepted an incomplete row", bad)
		}
	}
}
