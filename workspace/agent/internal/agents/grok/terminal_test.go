package grok

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

const testSID = "01234567-0123-4321-8765-0123456789ab"
const nestedSID = "fedcba98-0123-4321-8765-0123456789ab"

func launchForTest(t *testing.T, a agents.Agent, m session.Meta) agents.LaunchPlan {
	t.Helper()
	plan, err := a.BuildLaunch(m, agents.LaunchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestTerminalConfigWaitsForAConcurrentWriter(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	lock, err := os.Create(filepath.Join(home, ".agent-fleet.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		unlocked := make(chan error, 1)
		go func() {
			time.Sleep(2 * time.Second)
			unlocked <- syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		}()
		configErr := configureTerminal(home, cwd, "agent")
		if err := <-unlocked; err != nil {
			t.Fatal(err)
		}
		if configErr != nil {
			t.Fatal(configErr)
		}
	})
}

func TestTerminalConfigPreservesUnsupportedHooks(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config.toml")
	before := []byte("[hooks]\nStop = \"user-hook\"\n")
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	err := configureTerminal(home, t.TempDir(), "agent")
	if err == nil || !strings.Contains(err.Error(), "config.toml: hooks.Stop") {
		t.Fatalf("expected an actionable hook configuration error, got %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("config changed after a failed merge: %q, %v", after, err)
	}
}

func TestTerminalLaunchPinsTheCapturedConversation(t *testing.T) {
	a := New()
	m := session.Meta{Kind: Kind, Name: "s-grok", Dir: t.TempDir()}
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(Home(), "config.toml")
	if err := os.WriteFile(path, []byte(`
[cli]
auto_update = true
[models]
default = "test-model"
[permission]
ask = ["Bash"]
[mcp_servers.example]
command = "fixture"
[[hooks.Stop]]
hooks = [{type = "command", command = "user-hook"}]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	first := launchForTest(t, a, m)
	if strings.Contains(first.Program, "--resume") || !strings.Contains(first.Program, "--model 'grok-4.7'") {
		t.Fatalf("fresh launch = %s", first.Program)
	}
	slot := session.UUID(m.Dir, m.Name)
	launch, ok := launches.Read(slot)
	if !ok || launch.Nonce == "" || !strings.Contains(strings.Join(first.Env, "\n"), routeEnv+"="+launch.Nonce) {
		t.Fatalf("launch marker was not persisted and passed to the pane: %v", first.Env)
	}
	if _, err := recordHook(slot, launch.Nonce, "SessionStart", hookInput{SessionID: testSID}, time.Now()); err != nil {
		t.Fatal(err)
	}
	second := launchForTest(t, a, m)
	if !strings.Contains(second.Program, "--resume '"+testSID+"'") {
		t.Fatalf("resumed launch = %s", second.Program)
	}
	if strings.Join(first.Env, "\n") == strings.Join(second.Env, "\n") {
		t.Fatal("new launch reused the route marker")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		CLI struct {
			AutoUpdate bool `toml:"auto_update"`
		}
		Models     struct{ Default string }
		Permission struct{ Ask []string }
		MCPServers map[string]struct{ Command string } `toml:"mcp_servers"`
		Hooks      map[string][]struct {
			Hooks []struct{ Command string }
		}
	}
	if err := toml.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	if config.CLI.AutoUpdate || config.Models.Default != "test-model" ||
		len(config.Permission.Ask) != 1 || config.MCPServers["example"].Command != "fixture" {
		t.Fatalf("config after two launches = %s", raw)
	}
	for _, event := range terminalEvents {
		groups := config.Hooks[event]
		want := 1
		if event == "Stop" {
			want = 2
		}
		if len(groups) != want || len(groups[want-1].Hooks) != 1 ||
			!strings.HasSuffix(groups[want-1].Hooks[0].Command, " grok-hook "+event) {
			t.Fatalf("hook %s duplicated or missing: %#v", event, groups)
		}
	}
	if hooks := config.Hooks["Stop"][0].Hooks; len(hooks) != 1 || hooks[0].Command != "user-hook" {
		t.Fatalf("user's Stop hook = %#v", hooks)
	}
	var trust struct {
		Folders map[string]struct {
			Trusted   bool
			DecidedAt int64 `toml:"decided_at"`
		}
	}
	raw, err = os.ReadFile(filepath.Join(Home(), "trusted_folders.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := toml.Unmarshal(raw, &trust); err != nil {
		t.Fatal(err)
	}
	if folder := trust.Folders[first.Cwd]; !folder.Trusted || folder.DecidedAt <= 0 {
		t.Fatalf("folder trust = %s", raw)
	}
	a.ClearResume(slot)
	if plan := launchForTest(t, a, m); strings.Contains(plan.Program, "--resume") {
		t.Fatalf("recreated slot resumed a conversation: %s", plan.Program)
	}
}

func TestHookFencesAndSettlement(t *testing.T) {
	m := session.Meta{Kind: Kind, Name: "s-grok", Dir: t.TempDir()}
	slot := session.UUID(m.Dir, m.Name)
	status.Persist(slot, "working")
	if got := TerminalLiveState(m); got != "" {
		t.Fatalf("working status without a launch was treated as %q", got)
	}
	if err := launches.Write(slot, terminalLaunch{Nonce: "current"}); err != nil {
		t.Fatal(err)
	}
	if got := TerminalLiveState(m); got != "idle" {
		t.Fatalf("stale status blocked the new composer: %s", got)
	}
	fire := func(nonce, event string, in hookInput) {
		t.Helper()
		if _, err := recordHook(slot, nonce, event, in, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	fire("stale", "SessionStart", hookInput{SessionID: nestedSID})
	fire("", "SessionStart", hookInput{SessionID: nestedSID})
	fire("current", "UserPromptSubmit", hookInput{SessionID: testSID, PromptID: "p1"})
	fire("current", "SessionStart", hookInput{SessionID: testSID})
	fire("current", "Stop", hookInput{SessionID: nestedSID, PromptID: "p1", Reason: "end_turn"})
	fire("current", "Stop", hookInput{SessionID: testSID, PromptID: "p1", Reason: "shutdown"})
	fire("current", "Stop", hookInput{SessionID: testSID, PromptID: "p1", Reason: "end_turn", SubagentType: "child"})
	if rec, _ := status.Read(slot); rec.State != "working" || rec.PromptID != "p1" || sids.Read(slot) != testSID {
		t.Fatalf("wrong slot attribution or premature settlement: %+v, sid %s", rec, sids.Read(slot))
	}
	fire("current", "StopFailure", hookInput{SessionID: testSID, PromptID: "p1"})
	if rec, _ := status.Read(slot); !rec.TurnEnd || rec.TurnEndReason != status.TurnEndReasonFailed {
		t.Fatalf("failure was not recorded: %+v", rec)
	}
	fire("current", "UserPromptSubmit", hookInput{SessionID: testSID, PromptID: "p2"})
	fire("current", "StopFailure", hookInput{SessionID: testSID, PromptID: "p1"})
	fire("current", "Notification", hookInput{SessionID: testSID, NotificationType: "idle_prompt"})
	if rec, _ := status.Read(slot); rec.State != "working" || rec.PromptID != "p2" {
		t.Fatalf("old or unattributed event settled the new turn: %+v", rec)
	}
	fire("current", "StopCancelled", hookInput{SessionID: testSID, PromptID: "p2"})
	if rec, _ := status.Read(slot); !rec.TurnEnd || rec.TurnEndReason != status.TurnEndReasonAborted {
		t.Fatalf("cancellation was not recorded: %+v", rec)
	}
	fire("current", "UserPromptSubmit", hookInput{SessionID: testSID, PromptID: "p3"})
	fire("current", "Stop", hookInput{SessionID: testSID, PromptID: "p3", Reason: "end_turn"})
	if rec, _ := status.Read(slot); !rec.TurnEnd || rec.TurnEndReason != "" || rec.PromptID != "p3" {
		t.Fatalf("completion was not recorded: %+v", rec)
	}
}

func TestTerminalTranscriptGroupsToolAndAnswer(t *testing.T) {
	turns := parseTranscript(strings.NewReader(`
{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\n  keep the indent\n</user_query>"}]}}
{"role":"assistant","message":{"content":[{"type":"tool_use","name":"Shell","input":{"command":"printf fixture"}}]}}
{"role":"assistant","message":{"content":[{"type":"text","text":"Done."}]}}
{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\nNext\n</user_query>"}]}}
{"role":"assistant","message":{"content":[{"type":"text","text":"Partial
`))
	if len(turns) != 3 || turns[0].Text != "  keep the indent" || turns[1].Text != "Done." ||
		len(turns[1].Parts) != 2 || turns[1].Parts[0].Tool != "Shell" ||
		turns[1].Parts[0].Command != "printf fixture" || turns[2].Text != "Next" {
		t.Fatalf("transcript = %+v", turns)
	}
}
