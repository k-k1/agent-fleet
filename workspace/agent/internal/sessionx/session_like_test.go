package sessionx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// A session like an earlier one takes over its settings but not its plan mode, and its first turn is
// followed from the start.
func TestCreateLike(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	skip := false
	p.meta(session.Meta{Name: "old", Kind: session.KindClaude, Dir: p.repo, Model: "opus", Effort: "high", Mode: "plan", SkipPermissions: &skip,
		Route: &routes.Selection{Route: routes.RouteAnthropicSubscription}})
	l, ok := LaunchLikeOf("old")
	if !ok || l.Dir != p.repo || l.Model != "opus" || l.Effort != "high" || l.Route != routes.RouteAnthropicSubscription || !l.Picked || !l.Asks || l.WorkingCopyID == "" {
		t.Fatalf("%+v %v", l, ok)
	}
	code, body := CreateLike(l, "11111111-1111-4111-8111-111111111111", "acme/web#7", "Fix it")
	name, created, _, err := CreatedLike(body)
	if code >= 300 || err != nil {
		t.Fatalf("%d %s %v", code, body, err)
	}
	m, _ := session.ReadMeta(name)
	if m.Dir != p.repo || m.Model != "opus" || m.Effort != "high" || m.Mode == "plan" || m.Title != "acme/web#7" || m.CreatedAt != created ||
		m.Route == nil || m.Route.Route != routes.RouteAnthropicSubscription || m.SkipPermissions == nil || *m.SkipPermissions {
		t.Errorf("meta = %+v", m)
	}
	if again, ok := LaunchLikeOf(name); !ok || again.Model != l.Model || again.Route != l.Route || again.Asks != l.Asks || again.Driver != l.Driver {
		t.Errorf("the new session is not like the old one: %+v, want %+v", again, l)
	}
	// The same start again answers the same session.
	if _, body = CreateLike(l, "11111111-1111-4111-8111-111111111111", "acme/web#7", "Fix it"); true {
		if n, _, _, _ := CreatedLike(body); n != name {
			t.Errorf("the start made %q beside %q", n, name)
		}
	}
	if s := ThreadOf(name, created); !s.Read || s.Gone || s.Ended {
		t.Errorf("under way: %+v", s)
	}
	if !ledgerExists(session.UUID(m.Dir, m.Name)) {
		t.Error("the first turn is not followed")
	}
	if s := ThreadOf(name, "another"); !s.Read || !s.Gone {
		t.Errorf("a later session of the name: %+v", s)
	}
}

func TestLaunchLikeOfSaysWhatItCannotTell(t *testing.T) {
	p := newCreateProbe(t)
	p.meta(session.Meta{Name: "sh", Kind: session.KindShell, Dir: p.repo})
	for _, name := range []string{"absent", "sh"} {
		if l, ok := LaunchLikeOf(name); ok || l.Dir != "" {
			t.Errorf("%s: %+v", name, l)
		}
	}
	p.meta(session.Meta{Name: "lost", Kind: session.KindClaude, Dir: p.home + "/repos/lost", Route: &routes.Selection{Route: routes.RouteAnthropicSubscription}})
	if l, ok := LaunchLikeOf("lost"); ok {
		t.Errorf("a folder that is gone: %+v", l)
	}
}

func TestThreadOfAnEnd(t *testing.T) {
	p := newCreateProbe(t)
	const at = "2026-12-29T10:00:00+09:00"
	see := func(m session.Meta) ThreadSight {
		m.Name, m.Kind, m.Dir, m.CreatedAt = "one", session.KindClaude, p.repo, at
		p.meta(m)
		status.ArmFirstTurn(session.UUID(p.repo, "one"), false)
		return ThreadOf("one", at)
	}
	if s := see(session.Meta{}); s.Ended {
		t.Errorf("armed: %+v", s)
	}
	if s := see(session.Meta{InitialPromptState: session.InitialPromptFailed}); !s.Ended || s.Outcome != ThreadNotDelivered {
		t.Errorf("not delivered: %+v", s)
	}
	if s := see(session.Meta{InitialPromptState: session.InitialPromptUnknown}); !s.Ended || s.Outcome != ThreadUnseen {
		t.Errorf("unknown delivery: %+v", s)
	}
	p.meta(session.Meta{Name: "two", Kind: session.KindClaude, Dir: p.repo, CreatedAt: "c2"})
	if s := see(session.Meta{MovedTo: "two"}); s.MovedTo != "two" || s.MovedAt != "c2" || !s.Ended || s.Outcome != ThreadUnseen {
		t.Errorf("moved: %+v", s)
	}
}

// A process that could not be stopped after its meta was not written can still run.
func TestCreateLikeLeavesAnOpenOutcomeOpen(t *testing.T) {
	p := newCreateProbe(t)
	l := LaunchLike{From: "old", Dir: p.repo, Kind: session.KindClaude, Driver: session.DriverTUI, Asks: true}
	if code, body := CreateLike(l, "a", "t", "p"); code < 400 {
		t.Errorf("a launch that failed: %d %s", code, body)
	}
	launchTmuxFn = func(m session.Meta, _ bool) error { return os.MkdirAll(session.MetaPath(m.Name), 0o700) } // no file can be written there
	if code, body := CreateLike(l, "b", "t", "p"); code != 0 {
		t.Errorf("a meta that was not written: %d %s", code, body)
	}
}

// boundAgent is a kind whose picked route is bound to the login behind it.
type boundAgent struct {
	oneRouteAgent
	login *string
}

func (b boundAgent) BindRoute(sel agents.RouteSelection) (agents.RouteSelection, *agents.RouteRefusal) {
	if *b.login == "" {
		return sel, &agents.RouteRefusal{Status: 409, Code: "x", Message: "no login"}
	}
	sel.Connection = "slot@" + *b.login
	return sel, nil
}

func TestAPickedRouteIsBoundToItsLogin(t *testing.T) {
	p := newCreateProbe(t)
	login := "one"
	real, _ := RegisteredAgent(session.KindClaude)
	t.Cleanup(agentreg.SwapForTest(session.KindClaude, boundAgent{oneRouteAgent{Agent: real, launch: &routes.Launch{}}, &login}))
	p.meta(session.Meta{Name: "old", Kind: session.KindClaude, Dir: p.repo, Route: &routes.Selection{Route: routes.RouteAnthropicAPI, Connection: "slot"}})
	if l, ok := LaunchLikeOf("old"); !ok || l.Connection != "slot@one" {
		t.Errorf("%+v %v", l, ok)
	}
	login = "two"
	if l, ok := LaunchLikeOf("old"); !ok || l.Connection != "slot@two" {
		t.Errorf("another login: %+v %v", l, ok)
	}
	login = ""
	if l, ok := LaunchLikeOf("old"); ok {
		t.Errorf("no login: %+v", l)
	}
}

func TestLaunchLikeOfFollowsLinks(t *testing.T) {
	p := newCreateProbe(t)
	link := filepath.Join(p.repo, "web")
	p.meta(session.Meta{Name: "old", Kind: session.KindClaude, Dir: p.repo, Subdir: "web", Route: &routes.Selection{Route: routes.RouteAnthropicSubscription}})
	point := func(to string) LaunchLike {
		t.Helper()
		_ = os.Remove(link)
		if err := os.MkdirAll(to, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
		l, ok := LaunchLikeOf("old")
		if inside := strings.HasPrefix(to, p.repo+"/"); ok != inside {
			t.Errorf("%s: ok = %v", to, ok)
		}
		return l
	}
	if a, b := point(p.repo+"/a"), point(p.repo+"/b"); a == b {
		t.Error("another folder reads the same")
	}
	point(p.home + "/repos/other")
	point(p.repo + "-beside")
}

// Claude's subscription has no connection to bind: only the login's binding tells a switch.
func TestAPickedSubscriptionIsComparedByItsLogin(t *testing.T) {
	p := newCreateProbe(t)
	p.meta(session.Meta{Name: "old", Kind: session.KindClaude, Dir: p.repo, Route: &routes.Selection{Route: routes.RouteAnthropicSubscription}})
	login := func(id string) string {
		t.Helper()
		dir := claude.ConfigDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{".credentials.json": `{"claudeAiOauth":{}}`, ".claude.json": `{"oauthAccount":{"accountUuid":"` + id + `"}}`} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		l, ok := LaunchLikeOf("old")
		if !ok || l.Account == "" {
			t.Errorf("%+v %v", l, ok)
		}
		return l.Account
	}
	if a, b := login("account-1"), login("another-2"); a == b {
		t.Errorf("another login reads the same: %q", a)
	}
}
