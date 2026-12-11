package mcpreg

import (
	"strconv"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Each Grafana, CloudWatch, AWS and Zabbix connection gets its own server. With one
// connection the registry id and name stay `grafana`. With several, the registry id is
// `grafana:<conn id>` and the name is `grafana-<label>`. Every launch uses the connection
// id so a stale definition fails if the connection has been removed.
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

// opsConnDefs supplies one server per ready connection for tools with connection ids.
//
// Names derived from connection labels avoid the tenant's and member's server names.
// Two servers under one name make Codex's config.toml unreadable.
func opsConnDefs(s *secrets.Data, tool string, spec builtinSpec, others map[string]bool) (defs []ServerDef, ok bool) {
	if !opsTools[tool] {
		return nil, false
	}
	conns := opsConns(s, tool)
	chosen := map[string]bool{}
	for _, c := range conns {
		if !c.ready {
			continue
		}
		launchID := tool + ":" + c.meta.ID
		args, ok := BuiltinRunArgs(launchID)
		if !ok {
			continue
		}
		id, name, label := tool, tool, spec.label
		if len(conns) > 1 {
			id = launchID
			name = opsServerName(tool, c.meta, func(n string) bool { return others[n] || chosen[n] })
			chosen[name] = true
			suffix := c.meta.Label
			if suffix == "" {
				suffix = c.meta.ID
			}
			label += " (" + suffix + ")"
		}
		defs = append(defs, ServerDef{
			ID:        id,
			Name:      name,
			Label:     label,
			Origin:    OriginBuiltin,
			Transport: TransportStdio,
			Command:   paths.ConfigExePath(),
			Args:      args,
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
// `<tool>:<conn id>` can also find a connection whose only server is named after the tool.
// An id that resolves to nothing is left out.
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
				d.ID = id
				add(d)
			}
		}
	}
	return out
}
