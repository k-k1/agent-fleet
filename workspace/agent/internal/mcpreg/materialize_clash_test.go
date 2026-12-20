package mcpreg

import (
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func connectAWS(t *testing.T) {
	t.Helper()
	if err := secrets.Update(func(d *secrets.Data) error {
		d.AWS = &secrets.AWSConn{AWSProfileRef: secrets.AWSProfileRef{Profile: "ops"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// handWritten is, per kind, a config holding a server named `aws` that the user added.
var handWritten = []struct {
	kind, body string
	path       func() string
}{
	{session.KindClaude, `{"mcpServers":{"aws":{"command":"/usr/bin/mine"}}}`, claudeJSONPath},
	{session.KindOpencode, `{"mcp":{"aws":{"type":"local","command":["/usr/bin/mine"]}}}`, opencodeConfigPath},
	{session.KindCodex, "[mcp_servers.aws]\ncommand = \"/usr/bin/mine\"\n", codexConfigPath},
	{session.KindCursor, `{"mcpServers":{"aws":{"url":"https://mine.example.test/mcp"}}}`, cursorMCPConfigPath},
	{session.KindGrok, "[mcp_servers.aws]\ncommand = \"/usr/bin/mine\"\n", grokMCPConfigPath},
	{session.KindKiro, `{"mcpServers":{"aws":{"command":"/usr/bin/mine"}}}`, kiroMCPConfigPath},
	{session.KindAgy, `{"mcpServers":{"aws":{"command":"/usr/bin/mine"}}}`, agyMCPConfigPath},
	{session.KindCopilot, `{"mcpServers":{"aws":{"command":"/usr/bin/mine"}}}`, copilotMCPConfigPath},
}

func clashesNow(t *testing.T) map[string][]string {
	t.Helper()
	reg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	return Clashes(reg)
}

// A builtin never replaces the user's own entry of its name: it is left out of that CLI,
// reported, and not put on the ownership ledger, so nothing later removes the user's entry.
func TestMaterializeLeavesTheUsersOwnServer(t *testing.T) {
	if len(handWritten) != len(writerTable) {
		t.Fatalf("%d kinds covered, writerTable has %d", len(handWritten), len(writerTable))
	}
	for _, c := range handWritten {
		t.Run(c.kind, func(t *testing.T) {
			withTempCLIHomes(t)
			connectAWS(t)
			path := c.path()
			writeFile(t, path, c.body)
			for pass := range 2 {
				res := Materialize(c.kind)
				if res.Err != "" || !slices.Equal(res.Clashed, []string{BuiltinAWS}) || slices.Contains(res.Written, BuiltinAWS) {
					t.Fatalf("pass %d = %+v", pass, res)
				}
				if got := readFile(t, path); !strings.Contains(got, "mine") || strings.Contains(got, "mcp-run") {
					t.Fatalf("pass %d changed the user's entry:\n%s", pass, got)
				}
			}
			managed, err := loadManagedNames()
			if err != nil || slices.Contains(managed.Kinds[c.kind], BuiltinAWS) {
				t.Fatalf("ledger = %v, %v", managed.Kinds[c.kind], err)
			}
			if got := clashesNow(t)[BuiltinAWS]; !slices.Equal(got, []string{c.kind}) {
				t.Fatalf("Clashes = %v", got)
			}

			// The user's entry goes: the builtin takes the name and is the Agent's from then on.
			writeFile(t, path, "")
			if c.kind != session.KindCodex && c.kind != session.KindGrok {
				writeFile(t, path, "{}")
			}
			res := Materialize(c.kind)
			if res.Err != "" || len(res.Clashed) != 0 || !slices.Contains(res.Written, BuiltinAWS) {
				t.Fatalf("after removal = %+v", res)
			}
			if got := clashesNow(t); len(got[BuiltinAWS]) != 0 {
				t.Fatalf("Clashes after removal = %v", got)
			}
		})
	}
}

// A lost ledger does not turn the Agent's own rows into clashes.
func TestMaterializeTakesBackItsOwnRows(t *testing.T) {
	for _, c := range handWritten {
		t.Run(c.kind, func(t *testing.T) {
			withTempCLIHomes(t)
			connectAWS(t)
			if res := Materialize(c.kind); res.Err != "" || !slices.Contains(res.Written, BuiltinAWS) {
				t.Fatalf("first = %+v", res)
			}
			writeFile(t, managedNamesPath(), `{"kinds":{}}`)
			res := Materialize(c.kind)
			if res.Err != "" || len(res.Clashed) != 0 || !slices.Contains(res.Written, BuiltinAWS) {
				t.Fatalf("with the ledger lost = %+v", res)
			}
		})
	}
}

// The Agent's binary launched another way is not the builtin's row.
func TestSplitClashes(t *testing.T) {
	exe := paths.ConfigExePath()
	aws := ServerDef{Name: BuiltinAWS, Origin: OriginBuiltin, Args: []string{"mcp-run", "aws"}}
	mine := ServerDef{Name: "wiki", Origin: OriginUser, Args: []string{"-y"}}
	for _, c := range []struct {
		name  string
		prev  []string
		line  []string
		clash bool
	}{
		{"someone else's command", nil, []string{"/usr/bin/mine", "mcp-run"}, true},
		{"remote server", nil, nil, true},
		{"the Agent run another way", nil, []string{exe, "mcp-stdio"}, true},
		{"the builtin's own row", nil, []string{exe, "mcp-run", "aws"}, false},
		{"on the ledger", []string{BuiltinAWS}, []string{"/usr/bin/mine"}, false},
	} {
		have := ownEntries{}
		have.add(BuiltinAWS, c.line)
		have.add("wiki", []string{"/usr/bin/mine"})
		install, clashed := splitClashes([]ServerDef{aws, mine}, c.prev, have)
		if got := len(clashed) == 1; got != c.clash || len(install)+len(clashed) != 2 {
			t.Errorf("%s: install %v, clashed %v", c.name, defNames(install), clashed)
		}
		// A server the user registered keeps replacing a same-name entry.
		if !slices.Contains(defNames(install), "wiki") {
			t.Errorf("%s: the user's registered server was left out", c.name)
		}
	}
}

// Spellings and places a writer does not edit still hold a name.
func TestMaterializeSeesEverySpellingOfAName(t *testing.T) {
	for name, c := range map[string]struct{ kind, file, body string }{
		"codex broken table dotted": {session.KindCodex, "config.toml", "[mcp_servers]\naws.command = \"/usr/bin/mine\"\nbroken = \n"},
		"opencode commented nested": {session.KindOpencode, "opencode.json", "{ // comment\n\"mcp\": {\"servers\": {\"aws\": {\"command\": [\"/usr/bin/mine\"],},},},}"},
		"codex broken inline":       {session.KindCodex, "config.toml", "[mcp_servers]\naws = { command = \"/usr/bin/mine\" }\nbroken = \n"},
		"codex broken dotted":       {session.KindCodex, "config.toml", "mcp_servers.aws.command = \"/usr/bin/mine\"\nbroken = \n"},
		"opencode commented other":  {session.KindOpencode, "opencode.json", "{ // comment\n\"mcp\": {\"aws\": {\"command\": [\"/usr/bin/mine\"],},},}"},
		"codex inline table":        {session.KindCodex, "config.toml", "[mcp_servers]\naws = { command = \"/usr/bin/mine\" }\n"},
		"codex dotted keys":         {session.KindCodex, "config.toml", "mcp_servers.aws.command = \"/usr/bin/mine\"\n"},
		"codex broken file":         {session.KindCodex, "config.toml", "[mcp_servers.aws]\ncommand = \n"},
		"opencode other file":       {session.KindOpencode, "opencode.json", `{"mcp":{"aws":{"type":"local","command":["/usr/bin/mine"]}}}`},
		"opencode 2.x layout":       {session.KindOpencode, "opencode.jsonc", `{"mcp":{"servers":{"aws":{"type":"local","command":["/usr/bin/mine"]}}}}`},
		"opencode other nested":     {session.KindOpencode, "opencode.json", `{"mcp":{"servers":{"aws":{"type":"local","command":["/usr/bin/mine"]}}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			withTempCLIHomes(t)
			connectAWS(t)
			dir := paths.CodexHome()
			if c.kind == session.KindOpencode {
				dir = paths.OpencodeConfigDir()
				// The file af edits exists, so the .json beside it is the other one.
				writeFile(t, dir+"/opencode.jsonc", "{}")
			}
			writeFile(t, dir+"/"+c.file, c.body)
			res := Materialize(c.kind)
			if res.Err != "" || !slices.Equal(res.Clashed, []string{BuiltinAWS}) {
				t.Fatalf("= %+v", res)
			}
			if got := readFile(t, dir+"/"+c.file); !strings.Contains(got, "/usr/bin/mine") && c.body != "[mcp_servers.aws]\ncommand = \n" {
				t.Fatalf("the user's entry changed:\n%s", got)
			}
			if got := readFile(t, dir+"/"+c.file); c.kind == session.KindCodex && !strings.HasPrefix(got, c.body) {
				t.Fatalf("the user's text changed:\n%s", got)
			}
		})
	}
}

func TestMaterializeReportsClashInEditedOpenCodeJSONC(t *testing.T) {
	withTempCLIHomes(t)
	connectAWS(t)
	path := opencodeConfigPath()
	src := `{ // The member's local server.
  "mcp": {"aws": {"type": "local", "command": ["/usr/bin/mine"],},},
}`
	writeFile(t, path, src)

	res := Materialize(session.KindOpencode)
	if res.Err == "" || res.Changed || len(res.Written) != 0 || !slices.Equal(res.Clashed, []string{BuiltinAWS}) {
		t.Fatalf("Materialize = %+v", res)
	}
	if got := clashesNow(t)[BuiltinAWS]; !slices.Equal(got, []string{session.KindOpencode}) {
		t.Fatalf("Clashes = %v", got)
	}
	if got := readFile(t, path); got != src {
		t.Fatalf("the member's config changed:\n%s", got)
	}
}

func TestMaterializeCodexPreservesRootInlineMCP(t *testing.T) {
	const broken = "broken = \n"
	const singleLine = `mcp_servers = { aws = { command = "/usr/bin/mine" }, other = { command = "other" } }
`
	const multiLine = `"mcp_servers" = {
  "aws" = { command = "/usr/bin/mine" },
  other.url = "https://other.example.test/mcp",
}
`
	for _, tc := range []struct{ name, src, repaired string }{
		{"single line before error", singleLine + broken, singleLine},
		{"multiple lines after error", broken + multiLine, multiLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withTempCLIHomes(t)
			connectAWS(t)
			path := codexConfigPath()
			writeFile(t, path, tc.src)
			if _, err := Create(sessionDef(ServerDef{
				Name: "wiki", Transport: TransportStdio, Command: "/usr/bin/wiki",
			})); err != nil {
				t.Fatal(err)
			}

			res := Materialize(session.KindCodex)
			if res.Err == "" || res.Changed || len(res.Written) != 0 || !slices.Equal(res.Clashed, []string{BuiltinAWS}) {
				t.Fatalf("Materialize = %+v", res)
			}
			if got := clashesNow(t)[BuiltinAWS]; !slices.Equal(got, []string{session.KindCodex}) {
				t.Fatalf("Clashes = %v", got)
			}
			if got := codexEntries(); len(got) != 2 || len(got["other"]) != 1 {
				t.Fatalf("recovered names = %v", got)
			}
			if got := readFile(t, path); got != tc.src {
				t.Fatalf("the member's config changed:\n%s", got)
			}

			// Repairing the original syntax error must suffice to make the config readable.
			writeFile(t, path, tc.repaired)
			res = Materialize(session.KindCodex)
			if res.Err == "" || res.Changed || !slices.Equal(res.Clashed, []string{BuiltinAWS}) {
				t.Fatalf("Materialize after repair = %+v", res)
			}
			var root map[string]any
			if err := toml.Unmarshal([]byte(readFile(t, path)), &root); err != nil {
				t.Fatalf("config after repair: %v", err)
			}
		})
	}
}

func TestMaterializeCodexPreservesInvalidRootMCP(t *testing.T) {
	for _, tc := range []struct{ name, src, reason string }{
		{"unfinished inline table", `mcp_servers = { aws = { command = "/bin/echo" }`, "invalid assignment"},
		{"unfinished multiline value", "model = \"example\" # comment\n\n# MCP\n\"mcp_servers\" = {\n  aws = {},\n", "invalid assignment"},
		{"quoted key after unrelated error", "broken = \n\t\"mcp_\\u0073ervers\" =\n", "invalid assignment"},
		{"scalar", "mcp_servers = \"example\"\n", "non-table value"},
		{"array", "'mcp_servers' = [\n  { command = \"/bin/echo\" },\n]\n", "non-table value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withTempCLIHomes(t)
			connectAWS(t)
			path := codexConfigPath()
			writeFile(t, path, tc.src)

			res := Materialize(session.KindCodex)
			if !strings.Contains(res.Err, "mcp_servers") || !strings.Contains(res.Err, tc.reason) || res.Changed || len(res.Written) != 0 {
				t.Fatalf("Materialize = %+v, want a refused write for %s", res, tc.reason)
			}
			if got := readFile(t, path); got != tc.src {
				t.Fatalf("the member's config changed:\n%s", got)
			}
		})
	}
}

func TestBrokenCodexIgnoresUnrelatedAssignments(t *testing.T) {
	withTempCLIHomes(t)
	writeFile(t, codexConfigPath(), `description = """
invalid \q escape
mcp_servers = { aws = {} }
[mcp_servers]
aws = {}
"""
profile = {
  broken = @,
  mcp_servers = { aws = {} }
}
x = [
  { mcp_servers = "example" },
]
"mcp_servers.extra" = "example"
[other]
mcp_servers = { aws = {} }
mcp_servers.aws.command = "mine"
broken =
`)
	if got := codexEntries(); len(got) != 0 {
		t.Fatalf("unrelated assignments treated as servers: %v", got)
	}
	connectAWS(t)
	if res := Materialize(session.KindCodex); res.Err != "" || !slices.Contains(res.Written, BuiltinAWS) {
		t.Fatalf("Materialize with unrelated assignments = %+v", res)
	}
}

func TestBrokenCodexIgnoresArrayOfServersTables(t *testing.T) {
	withTempCLIHomes(t)
	writeFile(t, codexConfigPath(), "[[mcp_servers]]\naws = {}\nbroken = \n")
	if got := codexEntries(); len(got) != 0 {
		t.Fatalf("array table treated as servers: %v", got)
	}
}
