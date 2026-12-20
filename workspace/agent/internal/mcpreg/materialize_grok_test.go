package mcpreg

import (
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestMaterializeGrokReferencesOnlyAndPreservesMemberEntries(t *testing.T) {
	withTempCLIHomes(t)
	path := grokMCPConfigPath()
	writeFile(t, path, "[cli]\nauto_update = false\n[mcp_servers.mine]\ncommand = \"/bin/echo\"\n")
	create := func(d ServerDef) ServerDef {
		t.Helper()
		d.Kinds = []string{session.KindGrok}
		saved, err := Create(sessionDef(d))
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	local := create(ServerDef{Name: "local", Transport: TransportStdio,
		Command: "/bin/fixture", Args: []string{"private-argument"}, Env: map[string]string{"TOKEN": "private-env"}})
	remote := create(ServerDef{Name: "remote", Transport: TransportHTTP,
		URL: "https://mock.example.test/?test-url-value", Headers: map[string]string{"Authorization": "Bearer fixture-header"}})
	values := []string{local.Command, local.Args[0], local.Env["TOKEN"], remote.URL, remote.Headers["Authorization"]}
	pass := Materialize(session.KindGrok)
	if pass.Err != "" || !pass.Changed || !slices.Equal(pass.Written, []string{"af", "local", "remote"}) {
		t.Fatalf("first materialize: %+v", pass)
	}
	before := readFile(t, path)
	for _, value := range values {
		if strings.Contains(before, value) {
			t.Fatal("registry value leaked into the native config")
		}
	}
	if !strings.Contains(before, "auto_update = false") || !strings.Contains(before, "[mcp_servers.mine]") {
		t.Fatal("the member's CLI config or server was replaced")
	}
	servers, err := grokServersOnDisk()
	if err != nil {
		t.Fatal(err)
	}
	if line := jsonLaunchLine(servers["af"]); len(line) < 2 || line[1] != "mcp-stdio" {
		t.Fatalf("builtin launch line: %v", line)
	}
	readEnv := func() []string {
		t.Helper()
		env, err := GrokLaunchEnv()
		if err != nil {
			t.Fatal(err)
		}
		return env
	}
	env := readEnv()
	var got []string
	for _, assignment := range env {
		name, value, _ := strings.Cut(assignment, "=")
		if !strings.HasPrefix(name, "AF_GROK_MCP_") || !strings.Contains(before, "${"+name+"}") {
			t.Fatalf("unexpected environment variable %s", name)
		}
		got = append(got, value)
	}
	slices.Sort(got)
	slices.Sort(values)
	if !slices.Equal(got, values) {
		t.Fatal("launch environment did not match the registry")
	}
	if res := Materialize(session.KindGrok); res.Err != "" || res.Changed || readFile(t, path) != before {
		t.Fatalf("unchanged definitions rewrote config: %+v", res)
	}
	if err := Delete(local.ID); err != nil {
		t.Fatal(err)
	}
	if res := Materialize(session.KindGrok); res.Err != "" || !slices.Equal(res.Removed, []string{"local"}) {
		t.Fatalf("delete materialize: %+v", res)
	}
	if got := readFile(t, path); strings.Contains(got, "[mcp_servers.local]") || !strings.Contains(got, "[mcp_servers.mine]") {
		t.Fatal("removal did not follow the ownership ledger")
	}
	if got := len(readEnv()); got != 2 {
		t.Fatalf("launch still forwards removed variables: got %d assignments, want 2", got)
	}
}
