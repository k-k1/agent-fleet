package mcpreg

// A builtin's server name (`aws`, `aws-<label>`, `af`, …) is chosen by the Agent, so a user
// who added a server of that name to a CLI's own config did not ask for it to be replaced.
// Such a builtin is left out of that CLI and reported. A name is the user's when the config
// holds it, the ownership ledger does not list it, and the entry does not launch this Agent
// the way the builtin would (a lost ledger must not turn the Agent's own rows into clashes).
//
// The user's and the tenant's registry servers are not covered: someone chose their names, and
// registering one is how a hand-written entry is taken over.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/jsonc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// ownEntries maps each server name a CLI's config holds to the launch lines found under it
// (nil for a remote server or one that cannot be read).
type ownEntries map[string][][]string

func (o ownEntries) add(name string, line []string) { o[name] = append(o[name], line) }

// foreignTo reports whether name holds anything but this Agent running subcommand.
func (o ownEntries) foreignTo(name, subcommand string) bool {
	for _, line := range o[name] {
		if len(line) < 2 || !isAgentBinary(line[0]) || line[1] != subcommand {
			return true
		}
	}
	return false
}

// splitClashes divides defs into the ones a writer may install and the names of the builtins
// the user's config already holds.
func splitClashes(defs []ServerDef, prev []string, have ownEntries) (install []ServerDef, clashed []string) {
	owned := map[string]bool{}
	for _, n := range prev {
		owned[n] = true
	}
	for _, d := range defs {
		if d.Origin == OriginBuiltin && !owned[d.Name] && len(d.Args) > 0 && have.foreignTo(d.Name, d.Args[0]) {
			clashed = append(clashed, d.Name)
			continue
		}
		install = append(install, d)
	}
	sort.Strings(clashed)
	return install, clashed
}

func entriesFor(kind string) ownEntries {
	for _, e := range writerTable {
		if e.kind == kind {
			return e.entries()
		}
	}
	return nil
}

// Clashes reports, by server name, the kinds that do not get a builtin of reg because their own
// config holds that name. It reads the configs as they are now. An unreadable ledger reports
// nothing: Materialize says why it failed.
func Clashes(reg Registry) map[string][]string {
	materializeMu.Lock()
	defer materializeMu.Unlock()
	managed, err := loadManagedNames()
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, e := range writerTable {
		var defs []ServerDef
		for _, d := range reg.Servers {
			if d.Origin == OriginBuiltin && AppliesTo(d, e.kind) && Ready(d) {
				defs = append(defs, d)
			}
		}
		_, clashed := splitClashes(defs, managed.Kinds[e.kind], e.entries())
		for _, n := range clashed {
			out[n] = append(out[n], e.kind)
		}
	}
	return out
}

// names reads the entries of one JSON config. A missing or unparseable file has none: the
// writer refuses an unparseable one itself.
func (c jsonConfig) names() ownEntries {
	out := ownEntries{}
	servers, _ := readJSONObject(c.path())[c.key].(map[string]any)
	for name, entry := range servers {
		out.add(name, jsonLaunchLine(entry))
	}
	return out
}

func readJSONObject(path string) map[string]any {
	var root map[string]any
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &root) != nil {
		return nil
	}
	return root
}

// opencodeEntries also looks where af does not write: opencode merges both config files, and
// 2.x keeps its servers one level down (mcp.servers.<name>).
func opencodeEntries() ownEntries {
	out := ownEntries{}
	for _, file := range opencodeConfigNames {
		path := filepath.Join(paths.OpencodeConfigDir(), file)
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var root map[string]any
		if json.Unmarshal(jsonc.Strip(b), &root) != nil {
			continue
		}
		servers, _ := root[opencodeConfig.key].(map[string]any)
		nested, _ := servers["servers"].(map[string]any)
		for name, entry := range nested {
			out.add(name, jsonLaunchLine(entry))
		}
		for name, entry := range servers {
			if name != "servers" {
				out.add(name, jsonLaunchLine(entry))
			}
		}
	}
	return out
}

// codexEntries parses config.toml, which finds a server however it is spelled (a table, an
// inline table, dotted keys). Recover names from individual expressions if the whole file
// fails to parse, so a half-edited config keeps its names too.
func codexEntries() ownEntries {
	out := ownEntries{}
	path, err := paths.CodexConfigWritePath()
	if err != nil {
		return out
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var root map[string]any
	if toml.Unmarshal(b, &root) == nil {
		servers, _ := root["mcp_servers"].(map[string]any)
		for name, entry := range servers {
			out.add(name, jsonLaunchLine(entry))
		}
		return out
	}
	if table, _ := codexRootMCP(b); table != nil {
		entries := table.Children()
		for entries.Next() {
			key := entries.Node().Key()
			key.Next()
			name := string(key.Node().Data)
			out[name] = [][]string{nil}
		}
	}
	lines := strings.Split(string(b), "\n")
	inString := tomlLinesInMultilineValue(lines, false)
	inServers, rootTable := false, true
	for i, line := range lines {
		if inString[i] {
			continue
		}
		if m := tomlHeaderRE.FindStringSubmatch(line); m != nil {
			rootTable = false
			inServers = !strings.HasPrefix(strings.TrimSpace(line), "[[") && strings.TrimSpace(m[1]) == "mcp_servers"
			if name := mcpServerTableName(m[1]); name != "" {
				out.add(name, nil)
			}
			continue
		}
		if !inServers && !rootTable {
			continue
		}
		key, _, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		var parsed map[string]any
		if toml.Unmarshal([]byte(key+" = 0"), &parsed) != nil {
			continue
		}
		if !inServers {
			parsed, _ = parsed["mcp_servers"].(map[string]any)
		}
		for name := range parsed {
			out.add(name, nil)
		}
	}
	return out
}

// codexRootMCP returns why appending MCP tables would conflict with a root assignment
// and its inline table, if available for recovering server names.
func codexRootMCP(src []byte) (*unstable.Node, string) {
	parser := unstable.Parser{KeepComments: true}
	var inValue []bool
	line := 0
	for remaining := src; len(remaining) > 0; {
		parser.Reset(remaining)
		pending := remaining
		for parser.NextExpression() {
			expr := parser.Expression()
			switch expr.Kind {
			case unstable.Table, unstable.ArrayTable:
				return nil, "" // Root assignments end at the first table header.
			case unstable.KeyValue:
				if isCodexRootMCPKey(expr) {
					if value := expr.Value(); value.Kind == unstable.InlineTable {
						return value, "an inline table"
					}
					return nil, "a non-table value"
				}
			}
			_, pending, _ = bytes.Cut(remaining[expr.Raw.Offset+expr.Raw.Length:], []byte("\n"))
		}
		parseErr, ok := parser.Error().(*unstable.ParserError)
		if !ok {
			return nil, ""
		}
		if firstLine, _, _ := bytes.Cut(bytes.TrimLeft(pending, " \t\r\n"), []byte("\n")); isBrokenCodexRootMCP(firstLine) {
			return nil, "an invalid assignment"
		}
		if inValue == nil {
			inValue = tomlLinesInMultilineValue(strings.Split(string(src), "\n"), true)
		}
		// An error can land inside a multiline value. Resume at the next root expression.
		offset := parser.Range(parseErr.Highlight).Offset
		line += bytes.Count(remaining[:offset], []byte("\n"))
		remaining = remaining[offset:]
		for {
			_, remaining, ok = bytes.Cut(remaining, []byte("\n"))
			if !ok {
				return nil, ""
			}
			line++
			if !inValue[line] {
				break
			}
		}
	}
	return nil, ""
}

func isCodexRootMCPKey(expr *unstable.Node) bool {
	key := expr.Key()
	return key.Next() && string(key.Node().Data) == "mcp_servers" && !key.Next()
}

// isBrokenCodexRootMCP parses the key with a stand-in value so a malformed value
// cannot hide the assignment. TOML keys and the equals sign fit on one line.
func isBrokenCodexRootMCP(line []byte) bool {
	key, _, ok := bytes.Cut(line, []byte("="))
	if !ok {
		return false
	}
	var parser unstable.Parser
	parser.Reset([]byte(string(key) + "=0"))
	return parser.NextExpression() && parser.Expression().Kind == unstable.KeyValue && isCodexRootMCPKey(parser.Expression())
}
