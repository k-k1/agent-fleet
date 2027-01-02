package chatx

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistants"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func envOf(env []string, key string) (out []string) {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			out = append(out, v)
		}
	}
	return out
}

// With or without an af grant, a chat's run gets the allow-list, the hard denies and the member's
// providers and models, and none of the member's MCP servers or plugins.
func TestOpencodeChatEnvKeepsOnlyTheMembersModels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	member := `{
		// a comment
		"provider": {"p": {"options": {"apiKey": "{file:key.txt}"}}},
		"model": "p/m",
		"mcp": {"mine": {"type": "local", "command": ["true"]}},
		"plugin": ["x"],
		"permission": {"bash": "allow"},
		"policies": [{"action": "provider.use", "resource": "q", "effect": "deny"}, {"action": "tool.use", "resource": "*", "effect": "allow"}],
	}`
	if err := os.WriteFile(filepath.Join(dir, "opencode.jsonc"), []byte(member), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tools := range []string{assistants.ToolsNone, assistants.ToolsAFWrite} {
		env := opencodeChatEnv(&ChatConversation{ID: "ce4f94b9-2854-44ee-8425-61859128d669", Tools: tools})
		inline := envOf(env, "OPENCODE_CONFIG_CONTENT")
		if len(inline) != 1 {
			t.Fatalf("%s: inline config = %v", tools, inline)
		}
		var cfg map[string]any
		if err := json.Unmarshal([]byte(inline[0]), &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg["model"] != "p/m" || !strings.Contains(inline[0], "{file:"+filepath.Join(dir, "key.txt")+"}") {
			t.Errorf("%s: the member's model or provider is missing: %s", tools, inline[0])
		}
		if _, ok := cfg["plugin"]; ok || strings.Contains(inline[0], `"mine"`) {
			t.Errorf("%s: the member's plugins or MCP servers are in the chat: %s", tools, inline[0])
		}
		perm, _ := cfg["permission"].(map[string]any)
		if perm["*"] != "deny" || perm["bash"] != "deny" || perm["subagent"] != nil || perm["execute"] != "allow" {
			t.Errorf("%s: permission = %v", tools, perm)
		}
		if pol, _ := cfg["policies"].([]any); len(pol) != 1 {
			t.Errorf("%s: want only the provider policy, got %v", tools, pol)
		}
		if !strings.Contains(inline[0], `"resource":"subagent:*"`) {
			t.Errorf("%s: no hard denies", tools)
		}
		_, af := perm["af_*"]
		if af != (tools != assistants.ToolsNone) {
			t.Errorf("%s: af tools allowed = %v", tools, af)
		}
		if got := envOf(env, "OPENCODE_DISABLE_PROJECT_CONFIG"); len(got) != 1 {
			t.Errorf("%s: project config is on", tools)
		}
	}
}

// The chat's global config directory replaces whatever the route pin or the parent set.
func TestOpencodeChatIsolate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	env, err := opencodeChatIsolate([]string{"XDG_CONFIG_HOME=/elsewhere", "OPENCODE_CONFIG_DIR=/x", "PATH=/bin"})
	if err != nil {
		t.Fatal(err)
	}
	x := envOf(env, "XDG_CONFIG_HOME")
	if len(x) != 1 || filepath.Base(x[0]) != "opencode-xdg" || len(envOf(env, "OPENCODE_CONFIG_DIR")) != 0 || len(envOf(env, "PATH")) != 1 {
		t.Fatalf("env = %v", env)
	}
}

// Nothing the Agent inherited configures a chat's run, new or resumed, with or without a grant.
func TestOpencodeChatDropsInheritedConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("AF_SECRET_KEY", "")
	t.Setenv("AF_USAGE_DIR", t.TempDir())
	inherited := []string{"OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR", "OPENCODE_CLI_CONFIG_CONTENT", "OPENCODE_CONFIG_CONTENT", "OPENCODE_PERMISSION"}
	for _, k := range inherited {
		t.Setenv(k, "from-the-parent")
	}
	env := recordingOpencode(t)
	for _, tools := range []string{assistants.ToolsNone, assistants.ToolsAFWrite} {
		c := &ChatConversation{ID: "0b6f4c55-7c1f-4f4e-9a59-1d2f3e4a5b6c", Agent: session.KindOpencode, Tools: tools}
		for _, turn := range []string{"new", "resumed"} {
			if _, err := (opencodeChat{}).Send(context.Background(), c, "hi"); err != nil {
				t.Fatalf("%s %s: %v", tools, turn, err)
			}
			got := env()
			for _, k := range inherited {
				for _, v := range envOf(got, k) {
					if v == "from-the-parent" {
						t.Errorf("%s %s: %s reached the run", tools, turn, k)
					}
				}
			}
			if len(envOf(got, "OPENCODE_CONFIG_CONTENT")) != 1 {
				t.Errorf("%s %s: no inline config", tools, turn)
			}
			if c.OpencodeSessionID == "" {
				t.Errorf("%s %s: no session to resume", tools, turn)
			}
		}
	}
}

// A member's denial that reaches providers comes along; a wildcard allow does not.
func TestOpencodeChatKeepsProviderDenials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	dir := filepath.Join(home, ".config", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	member := `{"policies":[{"action":"*","resource":"a","effect":"deny"},{"resource":"b","effect":"deny"},
		{"action":"*","resource":"c","effect":"allow"},{"action":"tool.use","resource":"d","effect":"deny"}]}`
	if err := os.WriteFile(filepath.Join(dir, "opencode.json"), []byte(member), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(opencode.MemberModelConfig()["policies"])
	if err != nil {
		t.Fatal(err)
	}
	for r, want := range map[string]bool{"a": true, "b": true, "c": false, "d": false} {
		if got := strings.Contains(string(b), `"resource":"`+r+`"`); got != want {
			t.Errorf("rule %s kept = %v: %s", r, got, b)
		}
	}
}
