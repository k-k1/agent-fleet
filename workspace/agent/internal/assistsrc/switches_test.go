package assistsrc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin/memberorigintest"
)

func (e *env) server1(t *testing.T) SwitchView {
	t.Helper()
	all, err := e.Switches()
	if err != nil || len(all) != 1 {
		t.Fatalf("switches: %+v, %v", all, err)
	}
	return all[0]
}

// listedTool is ToolView.Listed as the screen gets it.
func (e *env) listedTool(t *testing.T, name string) string {
	t.Helper()
	tools, err := e.Tools(context.Background(), "cal", "")
	if err != nil {
		t.Fatalf("tools: %v", err)
	}
	for _, x := range tools {
		if x.Name == name {
			return x.Listed
		}
	}
	t.Fatalf("no tool %q", name)
	return ""
}

func TestSwitchIsOffUntilTurnedOnAndBoundToTheServer(t *testing.T) {
	e := newEnv(t)
	v := e.server1(t)
	if v.On || v.Changed {
		t.Fatalf("at first: %+v", v)
	}
	if err := e.Switch("cal", true, ""); reason(err) != ReasonServer {
		t.Errorf("on without what the screen listed: %v", err)
	}
	e.change(func() { e.on = false })
	if err := e.Switch("cal", true, v.Listed); reason(err) != ReasonTenantOff {
		t.Errorf("on with the tenant switch off: %v", err)
	}
	e.change(func() { e.on = true })
	if err := e.Switch("cal", true, v.Listed); err != nil {
		t.Fatal(err)
	}
	if now := e.server1(t); !now.On {
		t.Fatalf("after on: %+v", now)
	}
	// The consent was for that definition: another one reads as off, and the old listing is refused.
	e.change(func() { e.urlPath = "/moved" })
	if now := e.server1(t); now.On || !now.Changed {
		t.Errorf("after the server changed: %+v", now)
	}
	if err := e.Switch("cal", true, v.Listed); reason(err) != ReasonServer {
		t.Errorf("on again from the old screen: %v", err)
	}
	// Off needs no server.
	e.change(func() { e.gone = true })
	if err := e.Switch("cal", false, ""); err != nil {
		t.Errorf("off for a server that is gone: %v", err)
	}
}

func TestWordsAreKeptAndBounded(t *testing.T) {
	e := newEnv(t)
	if err := e.SetWords("cal", "  mail about the release  "); err != nil {
		t.Fatal(err)
	}
	if err := e.SetWords("cal", "token SECRET-MARK"); !errors.Is(err, ErrSecret) {
		t.Errorf("a secret: %v", err)
	}
	if err := e.SetWords("cal", strings.Repeat("あ", maxWords+1)); !errors.Is(err, ErrWords) {
		t.Errorf("too long: %v", err)
	}
	if got := e.server1(t).Words; got != "mail about the release" {
		t.Errorf("words = %q", got)
	}
	if err := e.SetWords("nope", "x"); err == nil {
		t.Error("words for a server that is not offered")
	}
}

func TestOnlyAnUndeclaredToolAsListedIsAllowed(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	search := e.listedTool(t, "search")
	if err := e.Allow(ctx, "cal", "search", true, search); !errors.Is(err, ErrNotOn) {
		t.Errorf("while off: %v", err)
	}
	if err := e.Switch("cal", true, e.server1(t).Listed); err != nil {
		t.Fatal(err)
	}
	if err := e.Allow(ctx, "cal", "send", true, search); reason(err) != ReasonWrites {
		t.Errorf("a writing tool: %v", err)
	}
	if err := e.Allow(ctx, "cal", "events", true, e.listedTool(t, "events")); !errors.Is(err, ErrRequest) {
		t.Errorf("a tool that declares it reads: %v", err)
	}
	e.fake.set(func() {
		e.fake.tools = []string{readTool, strings.Replace(plainTool, `"object"`, `"object","title":"new"`, 1), writeTool}
	})
	if err := e.Allow(ctx, "cal", "search", true, search); reason(err) != ReasonTool {
		t.Errorf("a definition that changed since the list: %v", err)
	}
	if got := e.server1(t).Allowed; len(got) != 0 {
		t.Fatalf("allowed after refusals: %v", got)
	}
	if err := e.Allow(ctx, "cal", "search", true, e.listedTool(t, "search")); err != nil {
		t.Fatal(err)
	}
	if got := e.server1(t).Allowed; len(got) != 1 || got[0] != "search" {
		t.Errorf("allowed = %v", got)
	}
	if len(e.fake.called()) != 0 {
		t.Errorf("a tool was called: %v", e.fake.called())
	}
	// Turned on again for another definition of the server, what was allowed is forgotten.
	e.change(func() { e.urlPath = "/moved" })
	if err := e.Switch("cal", true, e.server1(t).Listed); err != nil {
		t.Fatal(err)
	}
	if got := e.server1(t).Allowed; len(got) != 0 {
		t.Errorf("allowed after the server changed: %v", got)
	}
}

// A file that cannot be read is an error, and is not written over.
func TestUnreadableSwitchesAreNotReplaced(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(e.switchPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Switches(); err == nil {
		t.Error("Switches: no error")
	}
	if err := e.Switch("cal", false, ""); err == nil {
		t.Error("Switch: no error")
	}
	if b, _ := os.ReadFile(e.switchPath()); string(b) != "{" {
		t.Errorf("the file was written: %q", b)
	}
}

// A permission still being listed for does not undo one taken back, or a switch off and on again.
func TestALateAllowDoesNotOverrideALaterChange(t *testing.T) {
	for name, meanwhile := range map[string]func(e *env) error{
		"taken back": func(e *env) error { return e.Allow(context.Background(), "cal", "search", false, "") },
		"off and on": func(e *env) error {
			if err := e.Switch("cal", false, ""); err != nil {
				return err
			}
			return e.Switch("cal", true, e.server1(t).Listed)
		},
	} {
		e := newEnv(t)
		if err := e.Switch("cal", true, e.server1(t).Listed); err != nil {
			t.Fatal(err)
		}
		listed := e.listedTool(t, "search")
		var once sync.Once
		e.fake.set(func() {
			e.fake.onList = func() {
				once.Do(func() {
					if err := meanwhile(e); err != nil {
						t.Errorf("%s: %v", name, err)
					}
				})
			}
		})
		if err := e.Allow(context.Background(), "cal", "search", true, listed); !errors.Is(err, ErrNotOn) {
			t.Errorf("%s: %v", name, err)
		}
		if got := e.server1(t).Allowed; len(got) != 0 {
			t.Errorf("%s: allowed = %v", name, got)
		}
	}
}

// A consent taken back while the first look at the registry waits is not given after it.
func TestAConsentTakenBackDuringTheFirstLookStays(t *testing.T) {
	for name, give := range map[string]func(e *env, listed, tool string) error{
		"on": func(e *env, listed, _ string) error { return e.Switch("cal", true, listed) },
		"allow": func(e *env, _, tool string) error {
			return e.Allow(context.Background(), "cal", "search", true, tool)
		},
	} {
		e := newEnv(t)
		listed := e.server1(t).Listed
		if err := e.Switch("cal", true, listed); err != nil {
			t.Fatal(err)
		}
		tool := e.listedTool(t, "search")
		servers, first := e.Servers, true
		e.Servers = func() (map[string]mcpreg.SourceServer, error) {
			all, err := servers()
			if first {
				first = false
				var back error
				if name == "on" {
					back = e.Switch("cal", false, "")
				} else {
					back = e.Allow(context.Background(), "cal", "search", false, "")
				}
				if back != nil {
					t.Error(back)
				}
			}
			return all, err
		}
		if err := give(e, listed, tool); !errors.Is(err, ErrNotOn) {
			t.Errorf("%s: %v", name, err)
		}
		e.Servers = servers
		v := e.server1(t)
		if (name == "on" && v.On) || len(v.Allowed) != 0 {
			t.Errorf("%s: %+v", name, v)
		}
		if len(e.giving) != 0 {
			t.Errorf("%s: still held: %v", name, e.giving)
		}
	}
}

// Taking back what was never given writes nothing, and an entry that holds nothing goes.
func TestNothingIsKeptForNothing(t *testing.T) {
	e := newEnv(t)
	for _, err := range []error{
		e.Switch("gone", false, ""),
		e.SetWords("gone", ""),
		e.Allow(context.Background(), "gone", "search", false, ""),
	} {
		if err != nil {
			t.Error(err)
		}
	}
	if len(e.giving) != 0 {
		t.Errorf("held in memory: %v", e.giving)
	}
	if _, err := os.Stat(e.switchPath()); !os.IsNotExist(err) {
		t.Errorf("a file was written: %v", err)
	}
	if err := e.SetWords("cal", "x"); err != nil {
		t.Fatal(err)
	}
	if err := e.SetWords("cal", ""); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(e.switchPath()); strings.Contains(string(b), "cal") {
		t.Errorf("an empty entry stays: %s", b)
	}
	if err := e.Switch(strings.Repeat("a", maxServerID+1), false, ""); !errors.Is(err, ErrRequest) {
		t.Errorf("a long id: %v", err)
	}
}

// The sign-in and the tenant switch are looked at again as the consent is stored.
func TestOnIsRefusedWhenItChangesBeforeItIsStored(t *testing.T) {
	for want, change := range map[string]func(e *env){
		ReasonSignIn:    func(e *env) { e.signIn = "another account" },
		ReasonTenantOff: func(e *env) { e.on = false },
	} {
		e := newEnv(t)
		listed := e.server1(t).Listed
		servers, looks := e.Servers, 0
		e.Servers = func() (map[string]mcpreg.SourceServer, error) {
			all, err := servers()
			// After the first look, which Switch takes before the lock.
			if looks++; looks == 1 {
				e.change(func() { change(e) })
			}
			return all, err
		}
		if err := e.Switch("cal", true, listed); reason(err) != want {
			t.Errorf("%s: %v", want, err)
		}
		e.Servers = servers
		e.change(func() { e.on, e.signIn = true, "" })
		if v := e.server1(t); v.On {
			t.Errorf("%s: stored on", want)
		}
	}
}

// A body that leaves a value out changes nothing.
func TestTheValueToSetMustBeStated(t *testing.T) {
	e := newEnv(t)
	for path, h := range map[string]http.HandlerFunc{"switch": e.handleSwitch, "words": e.handleWords, "allow": e.handleAllow} {
		for _, body := range []string{`{"serverId":"cal","tool":"search"}`, `{"serverId":"cal","tool":"search","on":null,"words":null,"allow":null}`} {
			s := memberorigintest.Install(t)
			req := httptest.NewRequest(http.MethodPost, "/assistant/servers/"+path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			s.Sign(req, []byte(body))
			w := httptest.NewRecorder()
			memberorigin.Require(MaxRequest, h).ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad_request") {
				t.Errorf("%s %s = %d %s", path, body, w.Code, w.Body)
			}
		}
	}
}

// The list of servers names a server and why it is Refresh only: nothing of its definition.
func TestTheServerListShowsNothingOfTheDefinition(t *testing.T) {
	e := newEnv(t)
	e.headers = map[string]string{"Authorization": "Bearer do-not-show"}
	e.urlPath = "/private-path"
	w := httptest.NewRecorder()
	e.handleSwitches(w, httptest.NewRequest(http.MethodGet, "/assistant/servers", nil))
	body := w.Body.String()
	want := `"id":"cal","name":"calendar","refreshOnly":"` + ReasonHeaderKey + `","listed":"`
	if !strings.Contains(body, want) {
		t.Fatalf("list: %s", body)
	}
	for _, hidden := range []string{"do-not-show", "Authorization", "private-path", e.fake.url} {
		if strings.Contains(body, hidden) {
			t.Errorf("%q is in the list: %s", hidden, body)
		}
	}
}
