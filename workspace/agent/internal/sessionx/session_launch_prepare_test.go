package sessionx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// coldAgent is an opencode whose serve is down: nothing resolves and no record holds until
// PrepareLaunchEvidence has run (#7049).
type coldAgent struct {
	defaultPerCallAgent
	c *cold
}

type cold struct {
	up    bool
	metas []session.Meta // what PrepareLaunchEvidence was asked for
	err   error
	hang  chan struct{}
	// onPrepare runs while the runtime is being prepared (a policy arriving meanwhile).
	onPrepare func()
}

func (a coldAgent) PrepareLaunchEvidence(_ context.Context, m session.Meta) error {
	a.c.metas = append(a.c.metas, m)
	if a.c.hang != nil {
		<-a.c.hang
	}
	if a.c.onPrepare != nil {
		a.c.onPrepare()
	}
	if a.c.err != nil {
		return a.c.err
	}
	a.c.up = true
	return nil
}

func (a coldAgent) ResolveLaunch(m session.Meta) routes.Launch {
	if !a.c.up || m.Model == "" {
		return routes.Launch{}
	}
	return freeLaunch
}

func (a coldAgent) ResolveDefaultLaunch(m session.Meta, start time.Time) (routes.Launch, agents.LaunchCheck) {
	if !a.c.up {
		return routes.Launch{}, nil
	}
	return a.defaultPerCallAgent.ResolveDefaultLaunch(m, start)
}

func (a coldAgent) HoldsDefaultLaunch(session.Meta, routes.Launch) bool { return a.c.up }

func (coldAgent) ModelRoutes(model string) []string {
	if strings.HasPrefix(model, "opencode/") {
		return []string{routes.RouteOpencodeZen, routes.RouteOpencodeAccount}
	}
	return nil
}

func useColdOpencode(t *testing.T, alive bool) *cold {
	t.Helper()
	c := &cold{}
	def := freeLaunch
	t.Cleanup(agentreg.SwapForTest(session.KindOpencode, coldAgent{c: c, defaultPerCallAgent: defaultPerCallAgent{
		perCallAgent: perCallAgent{Agent: AgentOf(session.KindOpencode), launch: &routes.Launch{}},
		def:          &def, dirs: &[]string{}, holds: true, alive: alive}}))
	return c
}

// #7049 through the create endpoint: with no serve running, a Zen-only member's create with no
// model and one naming a free model both launch on the free record.
func TestCreateUnderZenOnlyWithNoServeRunning(t *testing.T) {
	for name, model := range map[string]string{"no model": "", "a named free model": "opencode/free"} {
		t.Run(name, func(t *testing.T) {
			p := newCreateProbe(t)
			usePolicy(t, zenOnly)
			c := useColdOpencode(t, false)
			got := useLaunchProbe(t)
			body := map[string]any{"kind": "opencode", "driver": "managed", "dir": p.repo}
			if model != "" {
				body["model"] = model
			}
			rec := p.post(body, "")
			if got.LaunchRoute == nil || *got.LaunchRoute != freeLaunch {
				t.Fatalf("launched with %+v (%d %s), want the free record", got.LaunchRoute, rec.Code, rec.Body)
			}
			if len(c.metas) != 1 {
				t.Fatalf("prepared %d times, want once", len(c.metas))
			}
			// The folder's own providers matter only to a launch that names no model.
			if want := map[bool]string{true: p.repo}[model == ""]; c.metas[0].Dir != want {
				t.Errorf("prepared for folder %q, want %q", c.metas[0].Dir, want)
			}
		})
	}
}

// A recreate and a fork of a session from before the policy (no launch record) are new launches
// and get the same chance.
func TestRecreateAndForkUnderZenOnlyWithNoServeRunning(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{"recreate": HandleRecreateSession, "fork": HandleForkSession} {
		t.Run(name, func(t *testing.T) {
			usePolicy(t, zenOnly)
			home := writebackEnv(t)
			useColdOpencode(t, false)
			got := useLaunchProbe(t)
			session.WriteMeta(session.Meta{Name: "cold1", Dir: home, Kind: session.KindOpencode, Driver: session.DriverManaged})
			rec := callHandler(h, http.MethodPost, "cold1", "")
			if got.LaunchRoute == nil || *got.LaunchRoute != freeLaunch {
				t.Errorf("launched with %+v (%d %s), want the free record", got.LaunchRoute, rec.Code, rec.Body)
			}
		})
	}
}

// A stopped session on the free record starts after a restart, while input to a live one, and a
// create under a move's lock, are judged on what is known and never wait for a serve.
func TestOnlyAStartPreparesTheRuntime(t *testing.T) {
	isolateAgentState(t)
	usePolicy(t, zenOnly)
	prev := KindStartRefusal
	KindStartRefusal = nil
	t.Cleanup(func() { KindStartRefusal = prev })
	rec := freeLaunch
	for _, model := range []string{"", "opencode/free"} {
		m := session.Meta{Name: "cold2", Kind: session.KindOpencode, Driver: session.DriverManaged, Dir: t.TempDir(), Model: model, LaunchRoute: &rec}
		c := useColdOpencode(t, false)
		if ref := startRefusalOf(m); ref != nil {
			t.Errorf("model %q: the start was refused: %+v", model, ref)
		}
		if len(c.metas) != 1 || c.metas[0].Dir != "" {
			t.Errorf("model %q: prepared for %+v, want once, for the credentials alone", model, c.metas)
		}
		c = useColdOpencode(t, true)
		if err := liveInputRefusal(m); err == nil || len(c.metas) != 0 {
			t.Errorf("model %q: live input: err=%v, prepared %d times, want a refusal at once", model, err, len(c.metas))
		}
	}
	for _, noProbe := range []bool{true, false} {
		c := useColdOpencode(t, false)
		run := &createRun{w: httptest.NewRecorder(), r: httptest.NewRequest(http.MethodPost, "/sessions", nil),
			kind: session.KindOpencode, driver: session.DriverManaged, req: &CreateReq{}}
		run.req.Kind, run.req.Model, run.req.noProbe = session.KindOpencode, "opencode/free", noProbe
		if ok := run.checkRoute(); ok == noProbe || (len(c.metas) == 0) != noProbe {
			t.Errorf("a create with noProbe=%v: allowed=%v, prepared %d times", noProbe, ok, len(c.metas))
		}
		// The handoff of the same create, whose reading can have expired since checkRoute.
		c = useColdOpencode(t, false)
		m := session.Meta{Name: "cold5", Kind: session.KindOpencode, Driver: session.DriverManaged, Model: "opencode/free", LaunchRoute: &rec}
		if ref := run.handoffRefusal(m); (ref != nil) != noProbe || (len(c.metas) == 0) != noProbe {
			t.Errorf("the handoff with noProbe=%v: %+v, prepared %d times", noProbe, ref, len(c.metas))
		}
	}
}

// heldAgent is a coldAgent that still holds the last reading of its runtime (agents.LiveLaunchResolver).
type heldAgent struct {
	coldAgent
	held routes.Launch
}

func (a heldAgent) ResolveLiveLaunch(session.Meta, routes.Launch) routes.Launch { return a.held }

// #7068: input to a live session is judged on the reading the kind still holds, where a start of
// the same session needs a current one. What the held reading says is judged like any other: another
// payer, or none that can be told, still refuses.
func TestLiveInputIsJudgedOnTheHeldReading(t *testing.T) {
	isolateAgentState(t)
	usePolicy(t, zenOnly)
	rec := freeLaunch
	for name, tc := range map[string]struct {
		held routes.Launch
		code string
	}{
		"unchanged":  {freeLaunch, ""},
		"signed in":  {routes.Launch{Route: routes.RouteOpencodeAccount, Binding: "b"}, routes.CodePolicyForbidden},
		"never read": {routes.Launch{}, routes.CodePolicyRequired},
	} {
		c := useColdOpencode(t, true)
		cold := AgentOf(session.KindOpencode).(coldAgent)
		t.Cleanup(agentreg.SwapForTest(session.KindOpencode, heldAgent{cold, tc.held}))
		for _, model := range []string{"", "opencode/free"} {
			m := session.Meta{Name: "held1", Kind: session.KindOpencode, Driver: session.DriverManaged, Dir: t.TempDir(), Model: model, LaunchRoute: &rec}
			code := ""
			if err := liveInputRefusal(m); err != nil {
				var ref *StartRefusalError
				if !errors.As(err, &ref) {
					t.Fatalf("%s: %v", name, err)
				}
				code = ref.Ref.Code
			}
			if code != tc.code || len(c.metas) != 0 {
				t.Errorf("%s, model %q: live input answered %q after %d preparations, want %q after none", name, model, code, len(c.metas), tc.code)
			}
			if ref := storedLaunchPolicyRefusal(m); ref == nil {
				t.Errorf("%s, model %q: a start was judged on the held reading", name, model)
			}
		}
	}
}

// Nothing is prepared for a launch it could not allow: a policy without opencode.ai's routes, a
// model of another provider, a session whose record is on a forbidden route, names none, or is missing.
func TestNothingIsPreparedForALaunchThatStaysRefused(t *testing.T) {
	usePolicy(t, zenOnly)
	c := useColdOpencode(t, false)
	named := func(model string) *agents.RouteRefusal {
		ref, _, _ := judgeNewLaunch(session.KindOpencode, nil, session.Meta{Kind: session.KindOpencode, Model: model})
		return ref
	}
	start := func(rec *routes.Launch) *agents.RouteRefusal {
		return startingLaunchPolicyRefusal(session.Meta{Name: "cold3", Kind: session.KindOpencode, Driver: session.DriverManaged, LaunchRoute: rec})
	}
	wantPolicyRefusal(t, "another provider's model", named("anthropic/x"), http.StatusConflict, routes.CodePolicyRequired)
	wantPolicyRefusal(t, "a session with no record", start(nil), http.StatusConflict, routes.CodePolicyRequired)
	wantPolicyRefusal(t, "a record that could not tell its route", start(&routes.Launch{}), http.StatusConflict, routes.CodePolicyRequired)
	wantPolicyRefusal(t, "a record on a forbidden route", start(&routes.Launch{Route: routes.RouteOpenAIAPI}), http.StatusForbidden, routes.CodePolicyForbidden)
	usePolicy(t, routepolicy.Policy{Revision: 4, Restricted: true, Allowed: []string{routes.RouteOpencodeZen, routes.RouteAnthropicAPI}})
	for name, m := range map[string]session.Meta{
		"a Terminal naming no model":         {LaunchRoute: &freeLaunch},
		"no model on another route's record": {Driver: session.DriverManaged, LaunchRoute: &routes.Launch{Route: routes.RouteAnthropicAPI}},
		"a model that cannot run on Zen":     {Driver: session.DriverManaged, Model: "opencode-go/x", LaunchRoute: &freeLaunch},
	} {
		m.Name, m.Kind = "cold6", session.KindOpencode
		wantPolicyRefusal(t, name, startingLaunchPolicyRefusal(m), http.StatusConflict, routes.CodePolicyRequired)
	}
	usePolicy(t, routepolicy.Policy{Revision: 4, Restricted: true, Allowed: []string{routes.RouteOpenAIAPI}})
	if ref := named("opencode/free"); ref == nil {
		t.Error("a policy without Zen allowed a free model")
	}
	if len(c.metas) != 0 {
		t.Errorf("prepared %d times: %+v", len(c.metas), c.metas)
	}
}

// A policy that drops the route while the runtime is being prepared is the one each judgement is
// made on.
func TestAPolicyTightenedDuringThePreparationIsJudged(t *testing.T) {
	rec := freeLaunch
	m := session.Meta{Name: "cold7", Kind: session.KindOpencode, Driver: session.DriverManaged, Dir: t.TempDir(), LaunchRoute: &rec}
	named := m
	named.Model = "opencode/free"
	for name, judge := range map[string]func() *agents.RouteRefusal{
		"a named model": func() *agents.RouteRefusal { ref, _, _ := judgeNewLaunch(m.Kind, nil, named); return ref },
		"the default":   func() *agents.RouteRefusal { ref, _, _ := deferredDefaultRefusal(m.Kind, m); return ref },
		"a start":       func() *agents.RouteRefusal { return startingLaunchPolicyRefusal(m) },
	} {
		usePolicy(t, zenOnly)
		c := useColdOpencode(t, false)
		c.onPrepare = func() {
			usePolicy(t, routepolicy.Policy{Revision: 9, Restricted: true, Allowed: []string{routes.RouteOpenAIAPI}})
		}
		wantPolicyRefusal(t, name, judge(), http.StatusForbidden, routes.CodePolicyForbidden)
		if len(c.metas) != 1 {
			t.Errorf("%s: prepared %d times, want once", name, len(c.metas))
		}
	}
}

// A runtime that cannot start leaves the refusal it always was, with the reason, and one that never
// answers is given up on within the budget.
func TestAFailedPreparationKeepsTheRefusal(t *testing.T) {
	usePolicy(t, zenOnly)
	old := launchPrepareBudget
	launchPrepareBudget = 50 * time.Millisecond
	t.Cleanup(func() { launchPrepareBudget = old })
	rec := freeLaunch
	m := session.Meta{Name: "cold4", Kind: session.KindOpencode, Driver: session.DriverManaged, Dir: t.TempDir(), LaunchRoute: &rec}
	named := m
	named.Model = "opencode/free"
	judges := map[string]func() *agents.RouteRefusal{
		"a named model": func() *agents.RouteRefusal { ref, _, _ := judgeNewLaunch(m.Kind, nil, named); return ref },
		"the default":   func() *agents.RouteRefusal { ref, _, _ := deferredDefaultRefusal(m.Kind, m); return ref },
		"a start":       func() *agents.RouteRefusal { return startingLaunchPolicyRefusal(m) },
	}
	for name, judge := range judges {
		useColdOpencode(t, false).err = errors.New("the serve is broken")
		ref := judge()
		wantPolicyRefusal(t, name, ref, http.StatusConflict, routes.CodePolicyRequired)
		if ref != nil && !strings.Contains(ref.Message, "the serve is broken") {
			t.Errorf("%s: %q does not say why", name, ref.Message)
		}
		hang := make(chan struct{})
		release := time.AfterFunc(5*time.Second, func() { close(hang) }) // a lost bound fails, never hangs
		useColdOpencode(t, false).hang = hang
		begin := time.Now()
		ref = judge()
		if d := time.Since(begin); d > 3*time.Second {
			t.Errorf("%s: gave up after %v", name, d)
		}
		wantPolicyRefusal(t, name+", hung", ref, http.StatusConflict, routes.CodePolicyRequired)
		if release.Stop() {
			close(hang)
		}
	}
}
