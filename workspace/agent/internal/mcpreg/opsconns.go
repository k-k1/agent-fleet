package mcpreg

import (
	"strconv"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// A member can hold several Grafana, CloudWatch, AWS and Zabbix connections (#5778, #6132), and each becomes
// a server of its own, so the model picks an instance or an account by the server's name.
//
// With one connection the tool's server is exactly what it was before: id and name
// `grafana`, launched as `mcp-run grafana`. With two or more each connection is a server with
// id `grafana:<conn id>`, name `grafana-<label>` and `mcp-run grafana:<conn id>`, which fails
// rather than falls back when the connection is gone.
//
// An assistant that holds the bare tool id (the SRE Assistant holds `grafana`) gets every
// connection of that tool; one that holds `grafana:<conn id>` gets that connection alone, under
// whichever name it has at the moment (SelectIntegrations).

// opsTools are the builtins that can hold several connections.
var opsTools = map[string]bool{BuiltinGrafana: true, BuiltinCloudWatch: true, BuiltinAWS: true, BuiltinZabbix: true}

// SplitOpsConnID splits a registry id of a multi-connection tool into the tool and the
// connection id: "grafana" gives ("grafana", "", true), "grafana:0a1b2c3d" gives ("grafana",
// "0a1b2c3d", true), and anything else ok=false.
func SplitOpsConnID(id string) (tool, conn string, ok bool) {
	tool, conn, has := strings.Cut(id, ":")
	if !opsTools[tool] {
		return "", "", false
	}
	if has && !secrets.ValidOpsConnID(conn) {
		return "", "", false
	}
	return tool, conn, true
}

// opsConn is what the registry needs to know about one connection.
type opsConn struct {
	meta  secrets.OpsConnMeta
	ready bool
}

// opsConns lists a tool's connections, the first one first, each with its effective id.
func opsConns(s *secrets.Data, tool string) []opsConn {
	var out []opsConn
	switch tool {
	case BuiltinGrafana:
		for _, c := range s.GrafanaConns() {
			out = append(out, opsConn{c.OpsConnMeta, c.URL != "" && c.Token != ""})
		}
	case BuiltinCloudWatch:
		for _, c := range s.CloudWatchConns() {
			out = append(out, opsConn{c.OpsConnMeta, c.Profile != ""})
		}
	case BuiltinAWS:
		for _, c := range s.AWSConns() {
			out = append(out, opsConn{c.OpsConnMeta, c.Profile != ""})
		}
	case BuiltinZabbix:
		for _, c := range s.ZabbixConns() {
			out = append(out, opsConn{c.OpsConnMeta, c.URL != "" && c.User != "" && c.Password != ""})
		}
	}
	return out
}

// opsConnDefs is builtinDefs for a tool with two or more connections: one ready server per
// connection. ok=false leaves a tool with one connection or none to the single-server path,
// which keeps the id, name and launch it always had.
//
// A name is never one of others (the tenant's and the member's servers, lowercased): two
// servers under one name make codex's config.toml unreadable, and compose would hide the
// member's own. Such a connection is named after its id as well (opsServerName).
func opsConnDefs(s *secrets.Data, tool string, spec builtinSpec, others map[string]bool) (defs []ServerDef, ok bool) {
	if !opsTools[tool] {
		return nil, false
	}
	conns := opsConns(s, tool)
	if len(conns) < 2 {
		return nil, false
	}
	chosen := map[string]bool{}
	for _, c := range conns {
		if !c.ready {
			continue
		}
		// A label is required once there are two (the Agent API refuses less); a hand-edited
		// store without one still gets a unique name from the id.
		name := opsServerName(tool, c.meta, func(n string) bool { return others[n] || chosen[n] })
		chosen[name] = true
		id := tool + ":" + c.meta.ID
		suffix := c.meta.Label
		if suffix == "" {
			suffix = c.meta.ID
		}
		defs = append(defs, ServerDef{
			ID:        id,
			Name:      name,
			Label:     spec.label + " (" + suffix + ")",
			Origin:    OriginBuiltin,
			Transport: TransportStdio,
			Command:   paths.ConfigExePath(),
			Args:      []string{"mcp-run", id},
			Enabled:   true,
			Targets:   builtinTargets(spec),
		})
	}
	return defs, true
}

// opsServerName picks the server name a connection takes: <tool>-<label>, else
// <tool>-<label>-<id>, else <tool>-<id>, else <tool>-<id>-<n> for the first n that is free.
// taken reports a name already held. A candidate longer than a server name may be (nameRe, 48)
// is passed over; <tool>-<id>-<n> always fits, since an id has at most 32 characters.
func opsServerName(tool string, m secrets.OpsConnMeta, taken func(string) bool) string {
	var cands []string
	if m.Label != "" {
		cands = append(cands, tool+"-"+m.Label, tool+"-"+m.Label+"-"+m.ID)
	}
	cands = append(cands, tool+"-"+m.ID)
	for _, c := range cands {
		if len(c) <= maxServerName && !taken(c) {
			return c
		}
	}
	for n := 2; ; n++ {
		if c := tool + "-" + m.ID + "-" + strconv.Itoa(n); !taken(c) {
			return c
		}
	}
}

// maxServerName is the longest name nameRe accepts.
const maxServerName = 48

// SelectIntegrations resolves an assistant's integration ids against the servers it may attach
// (avail, keyed by registry id), in the order given and without duplicates. Beside an exact id,
// a bare multi-connection tool id stands for every connection of that tool, and
// `<tool>:<conn id>` finds that connection while it is the tool's only one and its server is
// named after the tool (launched by that id). An id that resolves to nothing is left out, as an unconfigured builtin
// always was.
func SelectIntegrations(avail map[string]ServerDef, ids []string, s *secrets.Data) []ServerDef {
	var out []ServerDef
	seen := map[string]bool{}
	// By name: a pick of the only connection and the bare tool id are one server.
	add := func(d ServerDef) {
		if !seen[d.Name] {
			seen[d.Name] = true
			out = append(out, d)
		}
	}
	for _, id := range ids {
		if d, ok := avail[id]; ok {
			add(d)
			continue
		}
		tool, conn, ok := SplitOpsConnID(id)
		if !ok {
			continue
		}
		if conn == "" {
			for _, c := range opsConns(s, tool) {
				if d, ok := avail[tool+":"+c.meta.ID]; ok {
					add(d)
				}
			}
			continue
		}
		if d, ok := avail[tool]; ok {
			if cs := opsConns(s, tool); len(cs) == 1 && cs[0].meta.ID == conn {
				// Same server and name, launched by the picked id: should that connection be
				// replaced before the spawn, the launch fails rather than opens the new one.
				d.ID = id
				d.Args = []string{"mcp-run", id}
				add(d)
			}
		}
	}
	return out
}
