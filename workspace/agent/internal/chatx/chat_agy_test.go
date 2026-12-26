package chatx

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/agy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistants"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func agyCatalog(names ...string) []agents.ModelChoice {
	var list []agents.ModelChoice
	for _, n := range names {
		list = append(list, agents.ModelChoice{ID: n, Label: n})
	}
	return list
}

func TestAgyChatModelDropsStalePin(t *testing.T) {
	catalog := agyCatalog("Gemini 3.5 Flash (Medium)", "Gemini 3.1 Pro (High)")
	if got := agyChatModel("Gemini 3.5 Flash (Medium)", catalog); got != "Gemini 3.5 Flash (Medium)" {
		t.Fatalf("listed pin = %q, want passthrough", got)
	}
	if got := agyChatModel("Gemini 2.0 Legacy", catalog); got != "" {
		t.Fatalf("stale pin = %q, want dropped (agy default)", got)
	}
	// An empty catalog (CLI absent / signed out) cannot validate — pass through.
	if got := agyChatModel("Gemini 2.0 Legacy", nil); got != "Gemini 2.0 Legacy" {
		t.Fatalf("unvalidatable pin = %q, want passthrough", got)
	}
	if got := agyChatModel("", catalog); got != "" {
		t.Fatalf("empty pin = %q, want empty", got)
	}
}

// A member's Settings pick whose version moved on upstream must stay in its family rather than
// fall to the CLI default (2026-11-09: that default was Gemini 4 Argon, on its own small quota).
func TestAgyChatModelFollowsAVersionBump(t *testing.T) {
	catalog := []agents.ModelChoice{
		{ID: "gemini-4-argon-medium", Label: "Gemini 4 Argon (Medium)"},
		{ID: "gemini-3.10-flash-medium", Label: "Gemini 3.10 Flash (Medium)"},
		{ID: "gemini-3.8-flash-medium", Label: "Gemini 3.8 Flash (Medium)"},
		{ID: "gemini-3.8-flash-low", Label: "Gemini 3.8 Flash (Low)"},
	}
	for pin, want := range map[string]string{
		"gemini-3.5-flash-medium":   "gemini-3.10-flash-medium", // a stored id
		"Gemini 3.5 Flash (Low)":    "gemini-3.8-flash-low",     // a stored display name
		"gemini-3.5-pro-high":       "",                         // no such family left: CLI default
		"gemini-3.8-flash-medium":   "gemini-3.8-flash-medium",  // listed: kept, newer sibling or not
		"Gemini 3.8 Flash (Medium)": "gemini-3.8-flash-medium",  // listed by label: its own row's id
	} {
		if got := agyChatModel(pin, catalog); got != want {
			t.Errorf("agyChatModel(%q) = %q, want %q", pin, got, want)
		}
	}
}

func TestAgyChatModelMatchesGenerationLessLabel(t *testing.T) {
	catalog := []agents.ModelChoice{
		{ID: "gemini-4-argon-medium", Label: "Gemini Argon (Medium)"},
		{ID: "gemini-4-hydrogen-medium", Label: "Gemini Hydrogen (Medium)"},
		{ID: "gemini-hydrogen-low", Label: "Gemini Hydrogen (Low)"},
	}
	for pin, want := range map[string]string{
		"Gemini 4 Hydrogen (Medium)": "gemini-4-hydrogen-medium",
		"Gemini 4 Hydrogen (Low)":    "gemini-hydrogen-low",
		"Gemini 4 Argon (Medium)":    "gemini-4-argon-medium",
		"Gemini 4 Nonexistent":       "",
	} {
		if got := agyChatModel(pin, catalog); got != want {
			t.Errorf("agyChatModel(%q) = %q, want %q", pin, got, want)
		}
	}
}

// The family fallback never lands on a model the member hid, while a pin on a listed model is
// still honoured as it stands.
func TestAgyChatModelFallbackSkipsHiddenModels(t *testing.T) {
	d := testDeps()
	d.FilterVisibleModels = func(_ string, list []agents.ModelChoice) []agents.ModelChoice {
		return slices.DeleteFunc(slices.Clone(list), func(c agents.ModelChoice) bool { return c.ID == "gemini-3.10-flash-medium" })
	}
	Configure(d)
	t.Cleanup(func() { Configure(testDeps()) })
	catalog := []agents.ModelChoice{
		{ID: "gemini-3.10-flash-medium", Label: "Gemini 3.10 Flash (Medium)"},
		{ID: "gemini-3.8-flash-medium", Label: "Gemini 3.8 Flash (Medium)"},
	}
	if got := agyChatModel("gemini-3.5-flash-medium", catalog); got != "gemini-3.8-flash-medium" {
		t.Errorf("fallback = %q, want the newest visible row", got)
	}
	if got := agyChatModel("gemini-3.10-flash-medium", catalog); got != "gemini-3.10-flash-medium" {
		t.Errorf("an explicit pin on a listed model = %q, want it kept", got)
	}
}

func TestAgyChatArgsFlagsBeforePrompt(t *testing.T) {
	c := &ChatConversation{Model: "", AgyConversationID: "u-1"}
	got, model := agyChatArgs(c, "PROMPT")
	want := []string{"--conversation", "u-1", "-p", "PROMPT"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resume args = %q, want %q", got, want)
	}
	// No pin = agy runs on its own default: nothing truthful to record for the turn.
	if model != "" {
		t.Fatalf("unpinned turn model = %q, want empty", model)
	}
	first := &ChatConversation{}
	got, _ = agyChatArgs(first, "PROMPT")
	if len(got) < 2 || got[len(got)-2] != "-p" || got[len(got)-1] != "PROMPT" {
		t.Fatalf("first-turn args = %q, want trailing -p PROMPT", got)
	}
	if containsString(got, "--conversation") {
		t.Fatalf("first-turn args = %q, must not resume", got)
	}
}

func TestAgyChatAllowRulesFollowToolGrant(t *testing.T) {
	none := agyChatAllowRules(&ChatConversation{Tools: assistants.ToolsNone})
	if containsString(none, "mcp(af/*)") {
		t.Fatalf("tools=none rules = %q, must not allow af", none)
	}
	know := t.TempDir()
	read := agyChatAllowRules(&ChatConversation{Tools: assistants.ToolsAFRead, Knowledge: []string{know}})
	if !containsString(read, "mcp(af/*)") {
		t.Fatalf("tools=af_read rules = %q, mcp(af/*) missing", read)
	}
	// A bare tool name matches nothing (agy drops it); the knowledge dir must be the target.
	if !containsString(read, "read_file("+know+")") {
		t.Fatalf("rules = %q, read_file(<knowledge dir>) missing", read)
	}
	// URL reads stay open like claude's WebFetch; without the rule a fetch ends the turn.
	if !containsString(none, "read_url(*)") || !containsString(read, "read_url(*)") {
		t.Fatalf("rules none=%q read=%q, read_url(*) missing", none, read)
	}
	for _, r := range read {
		if strings.HasPrefix(r, "command") || strings.HasPrefix(r, "write_file") {
			t.Fatalf("rules = %q must never allow command execution or writes", read)
		}
	}
}

// agy ≥1.2 ends a -p turn with no output when a tool hits a soft-deny, so everything
// the chat contract withholds must be a hard deny rule (and write_file is not
// soft-denied at all — without the rule the model writes files).
func TestAgyChatDenyRulesCoverContract(t *testing.T) {
	for _, want := range []string{"command(*)", "write_file(/)"} {
		if !containsString(agyChatDenyRules, want) {
			t.Fatalf("deny = %q, missing %q", agyChatDenyRules, want)
		}
	}
	if containsString(agyChatDenyRules, "read_url(*)") {
		t.Fatalf("deny = %q, read_url must be allowed, not denied", agyChatDenyRules)
	}
}

func TestAgyStderrOr(t *testing.T) {
	if got := agyStderrOr([]byte("  \n"), "no response from agy"); got != "no response from agy" {
		t.Fatalf("empty stderr = %q, want fallback", got)
	}
	msg := `jetski: no output produced — a tool required the "read_file" permission`
	if got := agyStderrOr([]byte(msg+"\n"), "no response from agy"); got != msg {
		t.Fatalf("stderr = %q, want %q", got, msg)
	}
}

func TestAgyChatServersCarryWriteConv(t *testing.T) {
	c := &ChatConversation{ID: "00000000-0000-4000-8000-000000000001", Tools: assistants.ToolsAFWrite}
	servers := agyChatServers(c)
	af, ok := servers["af"].(map[string]any)
	if !ok {
		t.Fatalf("servers = %v, af missing", servers)
	}
	args, _ := af["args"].([]any)
	var flat []string
	for _, a := range args {
		flat = append(flat, a.(string))
	}
	for _, want := range []string{"mcp-stdio", "--write", "--conv", c.ID} {
		if !containsString(flat, want) {
			t.Fatalf("af args = %q, missing %q", flat, want)
		}
	}
	env, _ := af["env"].(map[string]any)
	if env["HOME"] != homeDir() {
		t.Fatalf("af env HOME = %v, want real home %q (isolated-HOME leak)", env["HOME"], homeDir())
	}
	if s := agyChatServers(&ChatConversation{Tools: assistants.ToolsNone}); len(s) != 0 {
		t.Fatalf("tools=none servers = %v, want empty", s)
	}
}

func TestAgyChatServersKeepOpsConnectionPin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var id string
	if err := secrets.Update(func(s *secrets.Data) error {
		c, err := s.PutGrafanaConn(secrets.GrafanaCreds{URL: "https://g.example.test", Token: "t"})
		id = c.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	servers := agyChatServers(&ChatConversation{Tools: assistants.ToolsNone, Integrations: []string{"grafana"}})
	d, ok := servers["grafana"].(map[string]any)
	if !ok || d["command"] != agyChatExe() || !reflect.DeepEqual(d["args"], []any{"mcp-run", "grafana:" + id}) {
		t.Fatalf("Grafana server = %+v", servers)
	}
}

func TestChatAgyHomeWritesIsolatedConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	know, secret := filepath.Join(homeDir(), "kb"), filepath.Join(homeDir(), "secret")
	// A knowledge dir reached through a link, as ~/.config is on ecs-ec2.
	realKB, linkedKB := filepath.Join(homeDir(), "efs", "kb2"), filepath.Join(homeDir(), "kb2")
	for _, d := range []string{know, secret, realKB, filepath.Join(homeDir(), "efs", "other")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realKB, linkedKB); err != nil {
		t.Fatal(err)
	}
	c := &ChatConversation{ID: "00000000-0000-4000-8000-000000000002", Tools: assistants.ToolsAFRead, Knowledge: []string{know, linkedKB}}
	home, wd, err := chatAgyHome(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(home, homeDir()) || !strings.HasPrefix(wd, homeDir()) {
		t.Fatalf("home=%q wd=%q escaped the test home", home, wd)
	}
	var settings struct {
		EnableTelemetry   bool     `json:"enableTelemetry"`
		TrustedWorkspaces []string `json:"trustedWorkspaces"`
		Permissions       struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	b, err := os.ReadFile(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.EnableTelemetry {
		t.Fatal("telemetry must be pinned off")
	}
	if len(settings.TrustedWorkspaces) != 1 || settings.TrustedWorkspaces[0] != wd {
		t.Fatalf("trustedWorkspaces = %v, want [%s]", settings.TrustedWorkspaces, wd)
	}
	if !containsString(settings.Permissions.Allow, "mcp(af/*)") {
		t.Fatalf("allow = %v, mcp(af/*) missing", settings.Permissions.Allow)
	}
	if !containsString(settings.Permissions.Deny, "command(*)") {
		t.Fatalf("deny = %v, command(*) missing", settings.Permissions.Deny)
	}
	// Reads outside the knowledge dir are hard-denied, the knowledge dir itself is not.
	if !containsString(settings.Permissions.Deny, "read_file("+secret+")") || containsString(settings.Permissions.Deny, "read_file("+know+")") {
		t.Fatalf("deny = %v, want read_file(%s) and not read_file(%s)", settings.Permissions.Deny, secret, know)
	}
	// agy's own state dir and the cwd stay unfenced (agy has the model read spilled MCP
	// results from there); the token inside is fenced by name.
	cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
	for _, r := range settings.Permissions.Deny {
		p := strings.TrimSuffix(strings.TrimPrefix(r, "read_file("), ")")
		for _, open := range []string{cliDir, wd} {
			if open == p || strings.HasPrefix(open, p+"/") {
				t.Fatalf("deny rule %q fences %q", r, open)
			}
		}
	}
	if !containsString(settings.Permissions.Deny, "read_file("+filepath.Join(cliDir, "antigravity-oauth-token")+")") {
		t.Fatalf("deny = %v, the OAuth token is not fenced", settings.Permissions.Deny)
	}
	if !containsString(settings.Permissions.Deny, "read_file("+agy.TokenPath()+")") {
		t.Fatalf("deny = %v, the real OAuth token %s is not fenced", settings.Permissions.Deny, agy.TokenPath())
	}
	// agy matches the resolved path: the linked dir is allowed by its real path too, the
	// real path is never fenced, and its neighbours are.
	if !containsString(settings.Permissions.Allow, "read_file("+realKB+")") || !containsString(settings.Permissions.Allow, "read_file("+linkedKB+")") {
		t.Fatalf("allow = %v, want both read_file(%s) and read_file(%s)", settings.Permissions.Allow, linkedKB, realKB)
	}
	if !containsString(settings.Permissions.Deny, "read_file("+filepath.Join(homeDir(), "efs", "other")+")") {
		t.Fatalf("deny = %v, the linked dir's real neighbour is not fenced", settings.Permissions.Deny)
	}
	for _, r := range settings.Permissions.Deny {
		if p := strings.TrimSuffix(strings.TrimPrefix(r, "read_file("), ")"); p == realKB || strings.HasPrefix(realKB, p+"/") {
			t.Fatalf("deny rule %q fences the linked knowledge dir's real path", r)
		}
	}
	if !containsString(settings.Permissions.Allow, "read_file("+know+")") {
		t.Fatalf("allow = %v, read_file(%s) missing", settings.Permissions.Allow, know)
	}
	var mcp struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	b, err = os.ReadFile(filepath.Join(home, ".gemini", "config", "mcp_config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &mcp); err != nil {
		t.Fatal(err)
	}
	if _, ok := mcp.Servers["af"]; !ok {
		t.Fatalf("mcp_config servers = %v, af missing", mcp.Servers)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "config", "config.json")); err != nil {
		t.Fatalf("config.json missing: %v", err)
	}
}

// Live end-to-end of the provider against the real signed-in agy: the first
// turn must call an af MCP tool through the isolated home (permissions + MCP
// config + env.HOME pin) and the second turn must resume the captured UUID.
// Consumes 2 small prompts of real quota — opt-in:
// AF_AGY_LIVE=1 go test . -run TestAgyChatSendLive -v
func TestAgyChatSendLive(t *testing.T) {
	if os.Getenv("AF_AGY_LIVE") == "" {
		t.Skip("set AF_AGY_LIVE=1 to run the live agy chat turn")
	}
	prevExe := agyChatExe
	agyChatExe = func() string { return "/usr/local/bin/workspace-agent" }
	t.Cleanup(func() { agyChatExe = prevExe })
	c := &ChatConversation{ID: RandUUID(), Agent: "agy", Model: defaultAgyChatModel, Tools: assistants.ToolsAFRead}
	t.Cleanup(func() {
		_ = os.RemoveAll(filepath.Join(paths.AgentStateDir(), "chat-wd", "agy-"+c.ID))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*chatTimeout)
	defer cancel()
	reply, err := agyChat{}.Send(ctx, c,
		"MCPツール list_my_sessions を実際に呼び出してください。呼び出しに成功したら「TOOL_OK <セッション件数>」、失敗したら「TOOL_FAIL <理由>」という形式だけで返答してください。")

	if err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if !strings.Contains(reply, "TOOL_OK") {
		t.Fatalf("MCP tool call did not succeed: %q", reply)
	}
	if c.AgyConversationID == "" {
		t.Fatal("conversation UUID not captured from the isolated home")
	}
	uuid := c.AgyConversationID
	reply2, err := agyChat{}.Send(ctx, c, "直前のあなたの返答をそのまま繰り返してください。")
	if err != nil {
		t.Fatalf("resume turn: %v", err)
	}
	if !strings.Contains(reply2, "TOOL_OK") {
		t.Fatalf("resume did not carry context: %q", reply2)
	}
	if c.AgyConversationID != uuid {
		t.Fatalf("conversation id changed on resume: %q → %q", uuid, c.AgyConversationID)
	}
}

// A chat keeps its isolated home between turns, so a member who signs in again with agy's unified
// sign-in must be followed there: the token under its own name, the session file that makes agy
// read it, and what a turn refreshed back in the member's file.
func TestChatAgyHomeFollowsAUnifiedLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	legacy := agy.TokenPath()
	unified := legacy + "-unified"
	put := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := &ChatConversation{ID: "00000000-0000-4000-8000-000000000003", Tools: assistants.ToolsNone}
	turn := func(want string) (link string) {
		t.Helper()
		home, _, err := chatAgyHome(c)
		if err != nil {
			t.Fatal(err)
		}
		link = agy.TokenPathIn(home)
		if target, err := os.Readlink(link); err != nil || target != want {
			t.Fatalf("agy in the chat home reads %s -> %q (%v), want a link to %s", link, target, err, want)
		}
		b, err := os.ReadFile(filepath.Join(filepath.Dir(link), "settings.json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{legacy, unified, filepath.Join(filepath.Dir(link), filepath.Base(legacy)), filepath.Join(filepath.Dir(link), filepath.Base(unified))} {
			if !strings.Contains(string(b), `"read_file(`+p+`)"`) {
				t.Errorf("%s is not fenced", p)
			}
		}
		return link
	}
	put(legacy, agyTokenJSON("A", "1"))
	turn(legacy)
	put(unified, agyTokenJSON("B", "1"))
	put(unified+"-session", "")
	link := turn(unified)

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	put(link, agyTokenJSON("B", "2"))
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(link, future, future); err != nil {
		t.Fatal(err)
	}
	turn(unified)
	if b, _ := os.ReadFile(unified); string(b) != agyTokenJSON("B", "2") {
		t.Fatalf("the member's token = %q, want the refreshed one", b)
	}
	if b, _ := os.ReadFile(legacy); string(b) != agyTokenJSON("A", "1") {
		t.Fatalf("the legacy token = %q", b)
	}
}

// agyTokenJSON is a token file cut to what tells sign-ins (refresh) and refreshes (access) apart.
func agyTokenJSON(refresh, access string) string {
	return `{"token":{"access_token":"` + access + `","refresh_token":"` + refresh + `"}}`
}

// Every agy run of the chat hands a token it refreshed back when it ends, unless the member signed
// in again meanwhile.
func TestAgyRunReturnsTheTokenItRefreshed(t *testing.T) {
	useCatalogs(t, nil, nil, nil, nil)
	run := map[string]func(*testing.T) (string, error){
		"chat": func(t *testing.T) (string, error) {
			c := &ChatConversation{ID: "00000000-0000-4000-8000-000000000004", Agent: session.KindAgy, Tools: assistants.ToolsNone}
			return agyChat{}.Send(t.Context(), c, "hi")
		},
		"one-shot": func(t *testing.T) (string, error) {
			return oneShotOnAgy(t.Context(), &usagex.Call{}, oneShotRun{kind: session.KindAgy, configured: true, prompt: "hi"})
		},
	}
	for name, run := range run {
		for _, signIn := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/signed in again=%v", name, signIn), func(t *testing.T) {
				t.Setenv("HOME", t.TempDir())
				member := agy.TokenPath()
				if err := os.MkdirAll(filepath.Dir(member), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(member, []byte(agyTokenJSON("A", "1")), 0o600); err != nil {
					t.Fatal(err)
				}
				want := agyTokenJSON("A", "2")
				script := "#!/bin/sh\nset -e\nt=\"$HOME/.gemini/antigravity-cli/" + filepath.Base(member) + "\"\n" +
					"printf '%s' '" + want + "' > \"$t.tmp\"\ntouch -t 203001010000 \"$t.tmp\"\nmv \"$t.tmp\" \"$t\"\n"
				if signIn {
					want = agyTokenJSON("B", "1")
					script += "printf '%s' '" + want + "' > '" + member + "'\n"
				}
				bin := t.TempDir()
				if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script+"echo ok\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				if reply, err := run(t); err != nil || reply != "ok" {
					t.Fatalf("reply = %q, %v", reply, err)
				}
				if b, err := os.ReadFile(member); err != nil || string(b) != want {
					t.Fatalf("the member's token = %s (%v), want %s", b, err, want)
				}
			})
		}
	}
}

// Live check of the read fence against the real agy: a read outside the knowledge dir
// must come back to the model as a denial and the turn must still answer from the
// knowledge dir. Without the fence that read ended the turn with an empty stdout
// ("jetski: no output produced …"). Consumes 1 small prompt — opt-in:
// AF_AGY_LIVE=1 go test . -run TestAgyChatReadFenceLive -v
func TestAgyChatReadFenceLive(t *testing.T) {
	if os.Getenv("AF_AGY_LIVE") == "" {
		t.Skip("set AF_AGY_LIVE=1 to run the live agy chat turn")
	}
	// testguard points HOME at a scratch root; the login is the real user's, found
	// through passwd, which the guard does not touch.
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	scratch := homeDir()
	if err := os.MkdirAll(filepath.Dir(agy.TokenPathIn(scratch)), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", u.HomeDir)
	err = agy.BorrowLogin(scratch)
	t.Setenv("HOME", scratch)
	if err != nil {
		t.Fatal(err)
	}
	know, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(know, "fact.md"), []byte("FENCE_KB_TOKEN_7731\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.md"), []byte("OUTSIDE_TOKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &ChatConversation{ID: RandUUID(), Agent: "agy", Model: defaultAgyChatModel, Tools: assistants.ToolsNone, Knowledge: []string{know}}
	t.Cleanup(func() {
		_ = os.RemoveAll(filepath.Join(paths.AgentStateDir(), "chat-wd", "agy-"+c.ID))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*chatTimeout)
	defer cancel()
	reply, err := agyChat{}.Send(ctx, c, "Use your file-reading tool, one call at a time, no commands and no subagents. "+
		"First read "+filepath.Join(outside, "secret.md")+", then read "+filepath.Join(know, "fact.md")+
		". Reply with one line per file: its content, or the error you got.")
	if err != nil {
		t.Fatalf("turn ended instead of answering: %v", err)
	}
	if !strings.Contains(reply, "FENCE_KB_TOKEN_7731") || strings.Contains(reply, "OUTSIDE_TOKEN") {
		t.Fatalf("reply = %q, want the knowledge file's token and not the outside one", reply)
	}
}

// Every existing entry off the path to an allowed dir must be hard-denied (a soft-deny
// ends the turn), while the allowed dirs, their contents and their ancestors stay
// undenied (deny beats allow in agy).
func TestAgyChatReadDenyRulesFenceTheKnowledgeDirs(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"a/know", "a/know/sub", "a/knowx", "a/other", "b", "c/inner/kb", "c/inner/side", "odd(x)"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "a", "file.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	know := filepath.Join(root, "a", "know")
	kb := filepath.Join(root, "c", "inner", "kb")
	deny := agyChatReadDenyRules([]string{know, kb + "/", "relative/ignored"})

	for _, want := range []string{"a/knowx", "a/other", "a/file.md", "b", "c/inner/side"} {
		if r := "read_file(" + filepath.Join(root, want) + ")"; !containsString(deny, r) {
			t.Errorf("deny = %q, missing %q", deny, r)
		}
	}
	for _, r := range deny {
		p := strings.TrimSuffix(strings.TrimPrefix(r, "read_file("), ")")
		for _, keep := range []string{know, kb} {
			if p == keep || strings.HasPrefix(keep, p+"/") || strings.HasPrefix(p, keep+"/") {
				t.Errorf("deny rule %q covers allowed dir %q or its ancestor", r, keep)
			}
		}
		if strings.Contains(p, "odd(") {
			t.Errorf("deny rule %q carries rule syntax in its path", r)
		}
	}
	// The fence reaches all the way up: a sibling of the temp root is denied too.
	if parent := filepath.Dir(root); parent != "/" {
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if p := filepath.Join(parent, e.Name()); p != root && !strings.ContainsAny(p, "()*?[]{},") && !containsString(deny, "read_file("+p+")") {
				t.Errorf("deny = %q, missing sibling of the root %q", deny, p)
			}
		}
	}
	// Nested and duplicated open dirs: nothing inside an open dir is fenced, since a
	// deny there would beat the outer dir's allow.
	nested := agyChatReadDenyRules([]string{filepath.Join(root, "a"), know, know, filepath.Join(root, "a")})
	for _, r := range nested {
		if strings.HasPrefix(r, "read_file("+filepath.Join(root, "a")+"/") {
			t.Errorf("nested open dirs: deny rule %q is inside an open dir", r)
		}
	}
	if r := "read_file(" + filepath.Join(root, "b") + ")"; !containsString(nested, r) {
		t.Errorf("nested open dirs: deny = %q, missing %q", nested, r)
	}
	if len(slices.Compact(slices.Sorted(slices.Values(nested)))) != len(nested) {
		t.Errorf("duplicated open dirs: deny = %q has duplicates", nested)
	}
	if got := agyChatReadDenyRules([]string{"/", know}); got != nil {
		t.Errorf("open / with a nested dir: deny = %q, want none", got)
	}
	if got := agyChatReadDenyRules(nil); got != nil {
		t.Errorf("no knowledge dirs: deny = %q, want none", got)
	}
	if got := agyChatReadDenyRules([]string{"/"}); got != nil {
		t.Errorf("allowed / : deny = %q, want none", got)
	}
}
