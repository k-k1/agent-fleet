package claude

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

const testBearer = "afrt_test0bedrock0bearer0not0a0secret"

// testBedrockModel is a system inference profile id in the fixtures' region.
const testBedrockModel = "eu.anthropic.claude-opus-5-5"

// fakeGateway stands in for internal/routegw behind the agents seam.
type fakeGateway struct {
	issued  []session.Meta
	checked []agents.RouteSelection
	refuse  *agents.RouteRefusal
}

func (f *fakeGateway) Issue(m session.Meta) (agents.RouteGrant, *agents.RouteRefusal) {
	f.issued = append(f.issued, m)
	if f.refuse != nil {
		return agents.RouteGrant{}, f.refuse
	}
	return agents.RouteGrant{Socket: "/state/route-gateway.sock", BaseURL: "http://af-route-gateway.invalid",
		Token: testBearer, Region: "eu-west-1"}, nil
}

func (f *fakeGateway) IssueLoopback(session.Meta) (agents.RouteGrant, *agents.RouteRefusal) {
	panic("claude never asks for a loopback grant: it uses the socket")
}

func (f *fakeGateway) Bind(sel agents.RouteSelection) (agents.RouteSelection, *agents.RouteRefusal) {
	if f.refuse != nil {
		return sel, f.refuse
	}
	sel.Connection += "#00112233aabbccdd"
	return sel, nil
}

func (f *fakeGateway) CheckRoute(_ context.Context, sel agents.RouteSelection, _ string) *agents.RouteRefusal {
	f.checked = append(f.checked, sel)
	return f.refuse
}

func withGateway(t *testing.T, g agents.RouteGateway) {
	t.Helper()
	prev := agents.CurrentRouteGateway()
	agents.SetRouteGateway(g)
	t.Cleanup(func() { agents.SetRouteGateway(prev) })
}

func bedrockMeta(t *testing.T, name string) session.Meta {
	return session.Meta{Kind: session.KindClaude, Name: name, Dir: t.TempDir(), CreatedAt: "2026-11-06T09:00:00Z",
		Model: testBedrockModel, Route: sel(RouteBedrock, routes.AWSConnection("p1", "eu-west-1"))}
}

// The launch: the bearer rides this pane's environment only; the gateway's socket, base URL and
// region ride the environment AND the flag layer (the CLI reads the socket from the environment
// alone); nothing that would put the CLI on another provider or credential survives.
func TestBedrockLaunch(t *testing.T) {
	isolateSlot(t)
	isolateClaudeConfig(t)
	gw := &fakeGateway{}
	withGateway(t, gw)
	m := bedrockMeta(t, "bed-1")
	plan, err := launchOf(t, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(gw.issued) != 1 || gw.issued[0].Route.Connection != "p1@eu-west-1" {
		t.Fatalf("issued = %+v, want one bearer for the stored selection", gw.issued)
	}
	wantEnv := []string{"AWS_BEARER_TOKEN_BEDROCK=" + testBearer, "CLAUDE_CODE_USE_BEDROCK=1",
		"ANTHROPIC_BEDROCK_BASE_URL=http://af-route-gateway.invalid", "ANTHROPIC_UNIX_SOCKET=/state/route-gateway.sock", "AWS_REGION=eu-west-1",
		"ANTHROPIC_MODEL=" + testBedrockModel, "ANTHROPIC_DEFAULT_OPUS_MODEL=" + testBedrockModel, "ANTHROPIC_DEFAULT_SONNET_MODEL=" + testBedrockModel,
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=" + testBedrockModel, "ANTHROPIC_DEFAULT_FABLE_MODEL=" + testBedrockModel,
		"ANTHROPIC_SMALL_FAST_MODEL=" + testBedrockModel, "CLAUDE_CODE_SUBAGENT_MODEL=" + testBedrockModel}
	wantEnv = append(wantEnv, "API_TIMEOUT_MS=1200000", "CLAUDE_STREAM_IDLE_TIMEOUT_MS=1200000",
		"CLAUDE_STREAM_FIRST_BYTE_TIMEOUT_MS=1200000", "CLAUDE_BYTE_STREAM_IDLE_TIMEOUT_MS=1200000")
	if !slices.Equal(plan.Env, wantEnv) {
		t.Errorf("env = %v\nwant %v", plan.Env, wantEnv)
	}
	if strings.Contains(plan.Program, testBearer) {
		t.Errorf("the bearer is on the command line: %q", plan.Program)
	}
	for _, u := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN",
		"CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_SKIP_BEDROCK_AUTH"} {
		if !strings.Contains(plan.Program, "-u "+u+" ") {
			t.Errorf("%s is not removed: %q", u, plan.Program)
		}
	}
	for _, kept := range []string{"CLAUDE_CODE_USE_BEDROCK", "ANTHROPIC_UNIX_SOCKET", "ANTHROPIC_BEDROCK_BASE_URL", "AWS_REGION", "AWS_BEARER_TOKEN_BEDROCK",
		"API_TIMEOUT_MS", "CLAUDE_STREAM_IDLE_TIMEOUT_MS", "CLAUDE_STREAM_FIRST_BYTE_TIMEOUT_MS", "CLAUDE_BYTE_STREAM_IDLE_TIMEOUT_MS"} {
		if strings.Contains(plan.Program, "-u "+kept+" ") {
			t.Errorf("%s is set by the route and removed by the launch: %q", kept, plan.Program)
		}
	}
	doc := launchSettingsOf(t, plan.Program)
	env, _ := doc["env"].(map[string]any)
	for k, v := range map[string]string{
		"CLAUDE_CODE_USE_BEDROCK": "1", "ANTHROPIC_UNIX_SOCKET": "/state/route-gateway.sock",
		"ANTHROPIC_BEDROCK_BASE_URL": "http://af-route-gateway.invalid", "AWS_REGION": "eu-west-1",
		"ANTHROPIC_API_KEY": "", "CLAUDE_CODE_OAUTH_TOKEN": "", "ANTHROPIC_BASE_URL": "", "CLAUDE_CODE_SKIP_BEDROCK_AUTH": "",
	} {
		if got, ok := env[k]; !ok || got != v {
			t.Errorf("flag layer %s = %v (present %v), want %q", k, got, ok, v)
		}
	}
	if _, ok := env["AWS_BEARER_TOKEN_BEDROCK"]; ok {
		t.Error("the bearer is in the flag layer")
	}
	if h, ok := doc["apiKeyHelper"]; !ok || h != "" {
		t.Errorf("apiKeyHelper = %v, want pinned empty", h)
	}
}

// The gateway on the member's route waits ProfileHeaderWait for Bedrock's response headers, so
// every one of the CLI's four limits has to be above it, in the environment and in the flag
// layer: a shorter one cuts a slow but valid call at the client and sends it again (#7015).
func TestBedrockLaunchOutwaitsTheGateway(t *testing.T) {
	isolateSlot(t)
	isolateClaudeConfig(t)
	withGateway(t, &fakeGateway{})
	plan, err := launchOf(t, bedrockMeta(t, "bed-wait"))
	if err != nil {
		t.Fatal(err)
	}
	flagEnv, _ := launchSettingsOf(t, plan.Program)["env"].(map[string]any)
	longEnough := func(v any) bool {
		s, _ := v.(string)
		ms, err := strconv.ParseInt(s, 10, 64)
		return err == nil && time.Duration(ms)*time.Millisecond > routes.ProfileHeaderWait
	}
	for _, name := range []string{"API_TIMEOUT_MS", "CLAUDE_STREAM_IDLE_TIMEOUT_MS", "CLAUDE_STREAM_FIRST_BYTE_TIMEOUT_MS", "CLAUDE_BYTE_STREAM_IDLE_TIMEOUT_MS"} {
		i := slices.IndexFunc(plan.Env, func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
		if i < 0 || !longEnough(strings.TrimPrefix(plan.Env[i], name+"=")) {
			t.Errorf("env does not hold %s above %s: %v", name, routes.ProfileHeaderWait, plan.Env)
		}
		if !longEnough(flagEnv[name]) {
			t.Errorf("flag layer %s = %v, want above %s", name, flagEnv[name], routes.ProfileHeaderWait)
		}
	}
}

// No gateway, or a gateway that refuses (an unmarked, deleted or foreign profile, no region):
// the launch is refused with the reason, never run another way.
func TestBedrockLaunchRefusals(t *testing.T) {
	isolateSlot(t)
	isolateClaudeConfig(t)
	withGateway(t, nil)
	m := bedrockMeta(t, "bed-2")
	_, err := launchOf(t, m)
	var ref *agents.RouteRefusal
	if !errors.As(err, &ref) || ref.Code != routes.CodeRouteUnavailable {
		t.Fatalf("no gateway: err = %v", err)
	}
	if ref := (agentImpl{}).CheckRoute(context.Background(), *m.Route, testBedrockModel); ref == nil || ref.Code != routes.CodeRouteUnavailable {
		t.Fatalf("no gateway: CheckRoute = %v", ref)
	}
	unmarked := &agents.RouteRefusal{Status: http.StatusForbidden, Code: routes.CodeRouteForbidden, Message: "profile \"x\" is not marked as a model route"}
	withGateway(t, &fakeGateway{refuse: unmarked})
	if _, err := launchOf(t, m); !errors.As(err, &ref) || ref != unmarked {
		t.Fatalf("an unmarked profile: err = %v", err)
	}
	if ref := (agentImpl{}).CheckRoute(context.Background(), *m.Route, testBedrockModel); ref != unmarked {
		t.Fatalf("CheckRoute of an unmarked profile = %v", ref)
	}
	// A malformed reference is refused by the adapter itself, before the gateway is asked.
	gw := &fakeGateway{}
	withGateway(t, gw)
	for _, conn := range []string{"", "p1", "p1@eu-west-1@x", "p/1@eu-west-1"} {
		if ref := (agentImpl{}).CheckRoute(context.Background(), *sel(RouteBedrock, conn), testBedrockModel); ref == nil {
			t.Errorf("connection %q was accepted", conn)
		}
	}
	if len(gw.checked) != 0 {
		t.Errorf("the gateway was asked about a malformed reference: %+v", gw.checked)
	}
	if ref := (agentImpl{}).CheckRoute(context.Background(), *sel(RouteBedrock, "p1@"), testBedrockModel); ref != nil {
		t.Errorf("the profile's own region (empty) was refused: %v", ref)
	}
	if len(gw.checked) != 1 || gw.checked[0].Connection != "p1@" {
		t.Errorf("the gateway did not check the selection: %+v", gw.checked)
	}
}

// A settings file that would put the CLI on a bearer or AWS identity of its own is refused for
// bedrock; the same file does not concern the other routes.
func TestBedrockSettingsConflicts(t *testing.T) {
	isolateSlot(t)
	cfg := isolateClaudeConfig(t)
	withGateway(t, &fakeGateway{})
	withAPIKey(t, "sk-ant-api03-test-0123456789abcdef", nil)
	user := filepath.Join(cfg, "settings.json")
	for _, body := range []string{
		`{"env":{"AWS_BEARER_TOKEN_BEDROCK":"other"}}`,
		`{"env":{"CLAUDE_CODE_SKIP_BEDROCK_AUTH":"1"}}`,
		`{"awsCredentialExport":"/bin/creds"}`,
		`{"awsAuthRefresh":"aws sso login"}`,
		`{"env":{"CLAUDE_CODE_USE_BEDROCK":"1"}}`,
		// A model pin set in a settings file would outrank the flag-layer pin from the managed
		// layer and leave subagents on an id the gateway refuses.
		`{"env":{"ANTHROPIC_DEFAULT_OPUS_MODEL":"us.anthropic.claude-opus-4-1"}}`,
		`{"env":{"ANTHROPIC_SMALL_FAST_MODEL":"us.anthropic.claude-haiku-4-5"}}`,
		`{"env":{"CLAUDE_CODE_SUBAGENT_MODEL":"sonnet"}}`,
		`{"env":{"ANTHROPIC_MODEL":"opus"}}`,
	} {
		writeFile(t, user, body)
		m := bedrockMeta(t, "bed-sc")
		_, err := launchOf(t, m)
		var ref *agents.RouteRefusal
		if !errors.As(err, &ref) || ref.Code != routes.CodeRouteSettings {
			t.Errorf("%s: bedrock err = %v, want %s", body, err, routes.CodeRouteSettings)
		}
		if ref := (agentImpl{}).CheckRoute(context.Background(), *m.Route, testBedrockModel); ref == nil || ref.Code != routes.CodeRouteSettings {
			t.Errorf("%s: CheckRoute = %v", body, ref)
		}
		// The provider and credential env names concern every route; the AWS credential commands
		// and the model pins only bedrock.
		api := session.Meta{Kind: session.KindClaude, Name: "api-sc", Dir: t.TempDir(), Route: sel(RouteAPI, "")}
		_, apiErr := launchOf(t, api)
		bedrockOnly := strings.Contains(body, `"aws`) || strings.Contains(body, "_MODEL")
		if bedrockOnly != (apiErr == nil) {
			t.Errorf("%s: anthropic-api launch err = %v", body, apiErr)
		}
	}
}

// The guard, the recovery and the ledger see the bedrock route as a credential of its own,
// billed per call.
func TestBedrockIsItsOwnCredentialAndMetered(t *testing.T) {
	dir := isolateClaudeConfig(t)
	now := time.Now()
	writeCredsExpiry(t, dir, now.Add(-48*time.Hour), now.Add(-24*time.Hour)) // a dead login
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	if !AuthExpired() {
		t.Fatal("the fixture's login should read as expired")
	}
	m := bedrockMeta(t, "bed-3")
	if AuthExpiredFor(m) {
		t.Error("an expired OAuth login refuses a bedrock session")
	}
	if !OwnsCredential(m) || UsesAPIKey(m) {
		t.Error("bedrock is not its own credential, or is taken for the API key")
	}
	turns := stampRoute(m, []transcript.Turn{{TS: "2026-11-06T09:05:00Z"}})
	if turns[0].Route != RouteBedrock || turns[0].Billing != usagex.BillingMetered {
		t.Errorf("stamped %q %q", turns[0].Route, turns[0].Billing)
	}
	if _, ref := (agentImpl{}).SwitchTarget(m); ref == nil {
		t.Error("a bedrock session was offered a switch")
	}
}

// routeOverridesFrom is the CLI version routeOverrides was taken from.
const routeOverridesFrom = "2.1.358"

// The list was read off the pinned CLI's own lists of provider switches, credentials, base URLs
// and auth skips. A bump of the pin has to look again: read the new binary's stored strings and
// compare its lists naming CLAUDE_CODE_USE_*, *_BASE_URL, *_API_KEY / *_AUTH_TOKEN and
// CLAUDE_CODE_SKIP_*_AUTH with routeOverrides, then update routeOverridesFrom.
// deploy/local/claude-route-overrides.sh does that in the bump PR when the names are the same
// as in routeOverridesFrom, apart from names deploy/local/claude-route-overrides.reviewed holds;
// any other change it leaves alone, so this stays red for a human.
func TestRouteOverridesCoverTheCLIsLists(t *testing.T) {
	df, err := os.ReadFile("../../../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^ARG CLAUDE_CODE_VERSION=(\S+)`).FindSubmatch(df)
	if m == nil {
		t.Fatal("workspace/Dockerfile no longer has `ARG CLAUDE_CODE_VERSION=`")
	}
	if string(m[1]) != routeOverridesFrom {
		t.Errorf("claude is pinned at %s but routeOverrides was read off %s: re-derive it from the new CLI (see this test's comment)", m[1], routeOverridesFrom)
	}
	for _, n := range []string{
		"CLAUDE_CODE_USE_MANTLE", "ANTHROPIC_BEDROCK_MANTLE_BASE_URL", "CLAUDE_CODE_USE_ANTHROPIC_AWS", "ANTHROPIC_AWS_BASE_URL",
		"ANTHROPIC_AWS_API_KEY", "CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD", "CLAUDE_CODE_USE_GATEWAY", "CLAUDE_CODE_USE_GATEWAY_AUTH", "CLAUDE_CODE_SKIP_MANTLE_AUTH",
		"AWS_ENDPOINT_URL_BEDROCK_RUNTIME", "ANTHROPIC_UNIX_SOCKET", "CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR",
	} {
		if !slices.Contains(routeOverrides, n) {
			t.Errorf("%s is missing from routeOverrides", n)
		}
	}
}

// The reviewed list is the names a person decided to leave out of routeOverrides. A line needs a
// reason, and a name cannot be both left out and listed in routeOverrides: the script ignores it
// then, so the contradiction would hide a reviewed-looking name that is in fact enforced.
func TestReviewedRouteNamesAreLeftOut(t *testing.T) {
	raw, err := os.ReadFile("../../../../../deploy/local/claude-route-overrides.reviewed")
	if err != nil {
		t.Fatal(err)
	}
	nameRe := regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`)
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		// Split on every tab, like the script's awk: NAME<TAB><TAB>reason has an empty reason.
		f := strings.Split(line, "\t")
		switch {
		case len(f) < 2 || !nameRe.MatchString(f[0]) || strings.TrimSpace(f[1]) == "":
			t.Errorf("line %d: want NAME<TAB>reason, got %q", i+1, line)
		case slices.Contains(routeOverrides, f[0]):
			t.Errorf("line %d: %s is in routeOverrides, so it is not left out", i+1, f[0])
		}
	}
}

// Every route removes and pins empty every provider, endpoint and credential variable except the
// ones it sets itself, so nothing the pane inherits (CLAUDE_CODE_USE_MANTLE with a Mantle base
// URL, an ANTHROPIC_UNIX_SOCKET of someone else's) can move its calls or its bearer elsewhere.
func TestEveryRouteRemovesAndPinsEveryOtherSelector(t *testing.T) {
	isolateSlot(t)
	isolateClaudeConfig(t)
	withGateway(t, &fakeGateway{})
	withAPIKey(t, "sk-ant-api03-test-0123456789abcdef", nil)
	own := map[string][]string{
		RouteBedrock:      {"CLAUDE_CODE_USE_BEDROCK", "ANTHROPIC_BEDROCK_BASE_URL", "ANTHROPIC_UNIX_SOCKET", "AWS_BEARER_TOKEN_BEDROCK"},
		RouteAPI:          {"ANTHROPIC_API_KEY"},
		RouteSubscription: nil,
	}
	for route, mine := range own {
		m := bedrockMeta(t, "sel-"+route)
		if route != RouteBedrock {
			m.Route = sel(route, "")
		}
		plan, err := launchOf(t, m)
		if err != nil {
			t.Fatalf("%s: %v", route, err)
		}
		_, env := func() (map[string]any, map[string]any) {
			doc := launchSettingsOf(t, plan.Program)
			e, _ := doc["env"].(map[string]any)
			return doc, e
		}()
		for _, n := range routeOverrides {
			if slices.Contains(mine, n) {
				if strings.Contains(plan.Program, "-u "+n+" ") {
					t.Errorf("%s: its own %s is removed", route, n)
				}
				continue
			}
			if !strings.Contains(plan.Program, "-u "+n+" ") {
				t.Errorf("%s: %s is not removed from the pane", route, n)
			}
			if v, ok := env[n]; !ok || v != "" {
				t.Errorf("%s: %s is not pinned empty in the flag layer (%v)", route, n, v)
			}
		}
	}
	// A settings file that selects Mantle refuses every route.
	cfg := isolateClaudeConfig(t)
	writeFile(t, filepath.Join(cfg, "settings.json"), `{"env":{"CLAUDE_CODE_USE_MANTLE":"1"}}`)
	for route := range own {
		m := bedrockMeta(t, "selset-"+route)
		if route != RouteBedrock {
			m.Route = sel(route, "")
		}
		var ref *agents.RouteRefusal
		if _, err := launchOf(t, m); !errors.As(err, &ref) || ref.Code != routes.CodeRouteSettings {
			t.Errorf("%s with a Mantle settings file: %v", route, err)
		}
	}
}

// The stored form of a bedrock selection is the gateway's binding; without a gateway nothing is
// stored, and a gateway's refusal (an edited profile under a bound fork) is passed on.
func TestBedrockBindRouteIsTheGateways(t *testing.T) {
	withGateway(t, &fakeGateway{})
	got, ref := agentImpl{}.BindRoute(*sel(RouteBedrock, "p1@"))
	if ref != nil || got.Connection != "p1@#00112233aabbccdd" {
		t.Fatalf("BindRoute = %+v %v", got, ref)
	}
	changed := &agents.RouteRefusal{Status: http.StatusConflict, Code: "route_connection_changed", Message: "changed"}
	withGateway(t, &fakeGateway{refuse: changed})
	if _, ref := (agentImpl{}).BindRoute(*sel(RouteBedrock, "p1@eu-west-1#00112233aabbccdd")); ref != changed {
		t.Fatalf("a changed binding = %v", ref)
	}
	withGateway(t, nil)
	if _, ref := (agentImpl{}).BindRoute(*sel(RouteBedrock, "p1@")); ref == nil {
		t.Fatal("bound without a gateway")
	}
}

// The member's bedrock route has no release gate (ADR 0128 decision 14 passed): offered, checked,
// bound and launched with no switch in the environment, and a leftover AF_CLAUDE_BEDROCK_ROUTE
// from the acceptance run, whatever its value, changes nothing.
func TestBedrockRouteHasNoReleaseGate(t *testing.T) {
	isolateSlot(t)
	isolateClaudeConfig(t)
	withGateway(t, &fakeGateway{})
	for _, v := range []string{"", "0", "1"} {
		t.Setenv("AF_CLAUDE_BEDROCK_ROUTE", v)
		m := bedrockMeta(t, "nogate-"+v)
		if !slices.Contains(agentImpl{}.OfferedRoutes(), RouteBedrock) {
			t.Errorf("switch %q: not offered: %v", v, agentImpl{}.OfferedRoutes())
		}
		if ref := (agentImpl{}).CheckRoute(context.Background(), *m.Route, testBedrockModel); ref != nil {
			t.Errorf("switch %q: CheckRoute = %v", v, ref)
		}
		if _, ref := (agentImpl{}).BindRoute(*m.Route); ref != nil {
			t.Errorf("switch %q: BindRoute = %v", v, ref)
		}
		if _, err := launchOf(t, m); err != nil {
			t.Errorf("switch %q: launch = %v", v, err)
		}
	}
}

// The bedrock route runs on one Bedrock model id the member chose: anything the CLI would map or
// fall back from (no model, a tier alias, a claude-… id) is refused at the check and at the
// launch, and the chosen id is pinned for every way the CLI picks a model, in the environment and
// in the flag layer, beside --model.
func TestBedrockModelIsRequiredAndPinned(t *testing.T) {
	isolateSlot(t)
	isolateClaudeConfig(t)
	gw := &fakeGateway{}
	withGateway(t, gw)
	for _, model := range []string{"", "opus", "sonnet[1m]", "claude-opus-5-5", "us.anthropic.claude-opus-5-5[1m]",
		"arn:aws:bedrock:eu-west-1:123456789012:application-inference-profile/abc", "global.openai.gpt-oss-120b-1:0"} {
		m := bedrockMeta(t, "bed-model")
		m.Model = model
		if ref := (agentImpl{}).CheckRoute(context.Background(), *m.Route, model); ref == nil || ref.Code != routes.CodeRouteModel {
			t.Errorf("CheckRoute with model %q = %v, want %s", model, ref, routes.CodeRouteModel)
		}
		var ref *agents.RouteRefusal
		if _, err := launchOf(t, m); !errors.As(err, &ref) || ref.Code != routes.CodeRouteModel {
			t.Errorf("launch with model %q: err = %v, want %s", model, err, routes.CodeRouteModel)
		}
	}
	if len(gw.checked) != 0 || len(gw.issued) != 0 {
		t.Errorf("the gateway was asked about a session it must not run: checked %v, issued %v", gw.checked, gw.issued)
	}
	for _, model := range []string{"anthropic.claude-opus-4-6-v1", "global.anthropic.claude-opus-5-5", "apac.anthropic.claude-sonnet-4-5-20250929-v1:0"} {
		m := bedrockMeta(t, "bed-model-ok")
		m.Model = model
		plan, err := launchOf(t, m)
		if err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		if !strings.Contains(plan.Program, "--model '"+model+"'") {
			t.Errorf("%s: --model is not the chosen id: %q", model, plan.Program)
		}
		env, _ := launchSettingsOf(t, plan.Program)["env"].(map[string]any)
		for _, name := range bedrockModelPins {
			if !slices.Contains(plan.Env, name+"="+model) {
				t.Errorf("%s: %s is not set in the pane's environment: %v", model, name, plan.Env)
			}
			if env[name] != model {
				t.Errorf("%s: flag layer %s = %v", model, name, env[name])
			}
			if strings.Contains(plan.Program, "-u "+name+" ") {
				t.Errorf("%s: %s is removed by the launch", model, name)
			}
		}
	}
	// The Anthropic routes take any Claude model, as before.
	withAPIKey(t, "sk-ant-api03-test-0123456789abcdef", nil)
	if ref := (agentImpl{}).CheckRoute(context.Background(), *sel(RouteAPI, ""), "opus"); ref != nil {
		t.Errorf("anthropic-api with opus = %v", ref)
	}
}

// The member's bedrock route is offered only while the route gateway runs: without it nothing can
// serve the calls, and the launch dialog would offer an option that can only fail.
func TestBedrockRouteIsNotOfferedWithoutAGateway(t *testing.T) {
	isolateSlot(t)
	isolateClaudeConfig(t)
	prev := agents.CurrentRouteGateway()
	agents.SetRouteGateway(nil)
	t.Cleanup(func() { agents.SetRouteGateway(prev) })
	if slices.Contains(agentImpl{}.OfferedRoutes(), RouteBedrock) {
		t.Errorf("offered with no gateway: %v", agentImpl{}.OfferedRoutes())
	}
	withGateway(t, &fakeGateway{})
	if !slices.Contains(agentImpl{}.OfferedRoutes(), RouteBedrock) {
		t.Errorf("not offered with a gateway: %v", agentImpl{}.OfferedRoutes())
	}
}
