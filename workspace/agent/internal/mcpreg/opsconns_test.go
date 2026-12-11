package mcpreg

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// opsStore holds n Grafana connections labelled from labels (none for ""), and one CloudWatch
// connection, the way the Agent API leaves the store.
func opsStore(t *testing.T, labels ...string) *secrets.Data {
	t.Helper()
	s := &secrets.Data{}
	for _, l := range labels {
		if _, err := s.PutGrafanaConn(secrets.GrafanaCreds{OpsConnMeta: secrets.OpsConnMeta{Label: l}, URL: "https://" + l + ".example.test", Token: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.PutCloudWatchConn(secrets.CloudWatchConn{AWSProfileRef: secrets.AWSProfileRef{Profile: "p"}}); err != nil {
		t.Fatal(err)
	}
	return s
}

func opsDefsOf(reg Registry, tool string) []ServerDef {
	var out []ServerDef
	for _, d := range reg.Servers {
		if t, _, ok := SplitOpsConnID(d.ID); ok && t == tool {
			out = append(out, d)
		}
	}
	return out
}

// One connection keeps the server it had before several were possible: an assistant or a
// prompt that names `grafana` keeps working after the upgrade.
func TestOpsOneConnectionKeepsTheToolServer(t *testing.T) {
	s := opsStore(t, "prod")
	defs := opsDefsOf(compose(s, tenantCache{}, nil), BuiltinGrafana)
	if len(defs) != 1 {
		t.Fatalf("defs = %+v", defs)
	}
	d := defs[0]
	if d.ID != BuiltinGrafana || d.Name != "grafana" || d.Label != "Grafana" || !reflect.DeepEqual(d.Args, []string{"mcp-run", "grafana:" + s.Grafana.ID}) {
		t.Fatalf("one connection = %+v", d)
	}
}

// Two connections are two servers, named after their labels and each launching its own
// connection, with the tool's attachment.
func TestOpsSeveralConnectionsAreOneServerEach(t *testing.T) {
	s := opsStore(t, "prod", "stg")
	conns := s.GrafanaConns()
	defs := opsDefsOf(compose(s, tenantCache{}, nil), BuiltinGrafana)
	if len(defs) != 2 {
		t.Fatalf("defs = %+v", defs)
	}
	byName := map[string]ServerDef{}
	for _, d := range defs {
		byName[d.Name] = d
	}
	for i, l := range []string{"prod", "stg"} {
		d, ok := byName["grafana-"+l]
		if !ok {
			t.Fatalf("no grafana-%s in %+v", l, defs)
		}
		id := "grafana:" + conns[i].ID
		if d.ID != id || !reflect.DeepEqual(d.Args, []string{"mcp-run", id}) || d.Origin != OriginBuiltin ||
			d.Targets != (Targets{Assistant: true}) || !d.Enabled || !Ready(d) {
			t.Fatalf("grafana-%s = %+v", l, d)
		}
		if !IsBuiltin(d.ID) || !BuiltinReady(d.ID, s) {
			t.Fatalf("%s is not a ready builtin", d.ID)
		}
		if args, ok := BuiltinRunArgs(d.ID); !ok || !reflect.DeepEqual(args, d.Args) {
			t.Fatalf("BuiltinRunArgs(%s) = %v", d.ID, args)
		}
	}
	// CloudWatch still has one connection and keeps its own server.
	if cw := opsDefsOf(compose(s, tenantCache{}, nil), BuiltinCloudWatch); len(cw) != 1 || cw[0].ID != BuiltinCloudWatch ||
		!reflect.DeepEqual(cw[0].Args, []string{"mcp-run", "cloudwatch:" + s.CloudWatch.ID}) {
		t.Fatalf("cloudwatch = %+v", cw)
	}
}

// An AWS connection among several still attaches to sessions, as the tool's server does.
func TestOpsSeveralAWSConnectionsKeepSessionTarget(t *testing.T) {
	s := &secrets.Data{}
	for _, l := range []string{"prod", "stg"} {
		if _, err := s.PutAWSConn(secrets.AWSConn{OpsConnMeta: secrets.OpsConnMeta{Label: l}, AWSProfileRef: secrets.AWSProfileRef{Profile: l}}); err != nil {
			t.Fatal(err)
		}
	}
	defs := opsDefsOf(compose(s, tenantCache{}, nil), BuiltinAWS)
	if len(defs) != 2 {
		t.Fatalf("defs = %+v", defs)
	}
	for _, d := range defs {
		if d.Targets != (Targets{Assistant: true, Session: true}) {
			t.Fatalf("%s targets = %+v", d.Name, d.Targets)
		}
	}
}

// A connection that is not ready is left out without taking the others with it, and an
// unlabelled one among several (a hand-edited store) is named after its id.
func TestOpsSeveralConnectionsSkipNotReadyAndNameUnlabelled(t *testing.T) {
	s := opsStore(t, "", "stg")
	conns := s.GrafanaConns()
	defs := opsDefsOf(compose(s, tenantCache{}, nil), BuiltinGrafana)
	if len(defs) != 2 || defs[0].Name != "grafana-"+conns[0].ID {
		t.Fatalf("defs = %+v", defs)
	}
	s.GrafanaMore[0].Token = ""
	defs = opsDefsOf(compose(s, tenantCache{}, nil), BuiltinGrafana)
	if len(defs) != 1 || defs[0].ID != "grafana:"+conns[0].ID {
		t.Fatalf("with one not ready: %+v", defs)
	}
	if BuiltinReady("grafana:"+conns[1].ID, s) || BuiltinReady("grafana:nope", s) {
		t.Fatal("a connection without a token, or a missing one, is ready")
	}
}

func TestSplitOpsConnID(t *testing.T) {
	for id, want := range map[string][3]any{
		"grafana":          {"grafana", "", true},
		"aws:0a1b2c3d":     {"aws", "0a1b2c3d", true},
		"cloudwatch:def":   {"cloudwatch", "def", true},
		"pagerduty":        {"", "", false},
		"pagerduty:x":      {"", "", false},
		"grafana:":         {"", "", false},
		"grafana:Bad":      {"", "", false},
		"grafana:../x":     {"", "", false},
		"mcp-0123456789ab": {"", "", false},
	} {
		tool, conn, ok := SplitOpsConnID(id)
		if got := [3]any{tool, conn, ok}; got != want {
			t.Errorf("SplitOpsConnID(%q) = %v, want %v", id, got, want)
		}
	}
	if IsBuiltin("grafana:") || IsBuiltin("pagerduty:x") {
		t.Fatal("a malformed id is a builtin")
	}
}

func TestBuiltinRunArgsRequiresOpsConnectionID(t *testing.T) {
	for _, tool := range []string{BuiltinGrafana, BuiltinCloudWatch, BuiltinAWS, BuiltinZabbix} {
		if args, ok := BuiltinRunArgs(tool); ok || args != nil {
			t.Errorf("BuiltinRunArgs(%q) = %v, %v; want no args for an aggregate id", tool, args, ok)
		}
	}
}

func idsOf(defs []ServerDef) []string {
	var out []string
	for _, d := range defs {
		out = append(out, d.ID)
	}
	return out
}

// The SRE Assistant holds the bare tool ids: it gets every connection. A pick of one
// connection gets that one alone, also while it is the only one and its server is `grafana`,
// and none once it is gone.
func TestSelectIntegrations(t *testing.T) {
	two := opsStore(t, "prod", "stg")
	conns := two.GrafanaConns()
	avail := forAssistant(compose(two, tenantCache{}, nil), "")
	prod, stg := "grafana:"+conns[0].ID, "grafana:"+conns[1].ID

	got := idsOf(SelectIntegrations(avail, []string{"grafana", "cloudwatch", "pagerduty"}, two))
	if want := []string{prod, stg, "cloudwatch"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("bare ids with two = %v, want %v", got, want)
	}
	if got := idsOf(SelectIntegrations(avail, []string{stg, "grafana", stg}, two)); !reflect.DeepEqual(got, []string{stg, prod}) {
		t.Fatalf("a pick plus the bare id = %v", got)
	}

	one := opsStore(t, "prod")
	oneID := "grafana:" + one.GrafanaConns()[0].ID
	avail = forAssistant(compose(one, tenantCache{}, nil), "")
	// The pick keeps the server's name and launches by its id, so the launch fails rather than
	// opens another connection should this one be replaced first. With the bare id beside it,
	// it is one server.
	picked := SelectIntegrations(avail, []string{oneID, "grafana"}, one)
	if len(picked) != 1 || picked[0].Name != "grafana" || picked[0].ID != oneID || !reflect.DeepEqual(picked[0].Args, []string{"mcp-run", oneID}) {
		t.Fatalf("a pick of the only connection = %+v", picked)
	}
	if args, ok := BuiltinRunArgs(picked[0].ID); !ok || !reflect.DeepEqual(args, picked[0].Args) {
		t.Fatalf("BuiltinRunArgs of the pick = %v", args)
	}
	if got := SelectIntegrations(avail, []string{prod, "grafana:nope"}, one); len(got) != 0 {
		t.Fatalf("a pick of a connection that is gone = %v", idsOf(got))
	}
}

// A connection's server never takes the name of a tenant or member server: codex would get two
// tables of one name and an unreadable config, and compose would hide the member's own.
func TestOpsConnectionNamesAvoidOtherServers(t *testing.T) {
	s := &secrets.Data{MCP: []ServerDef{{ID: "mcp-1", Name: "AWS-stg", Transport: TransportStdio, Command: "x", Enabled: true, Targets: Targets{Session: true}}}}
	prod, err := s.PutAWSConn(secrets.AWSConn{OpsConnMeta: secrets.OpsConnMeta{Label: "prod"}, AWSProfileRef: secrets.AWSProfileRef{Profile: "p"}})
	if err != nil {
		t.Fatal(err)
	}
	stg, err := s.PutAWSConn(secrets.AWSConn{OpsConnMeta: secrets.OpsConnMeta{Label: "stg"}, AWSProfileRef: secrets.AWSProfileRef{Profile: "s"}})
	if err != nil {
		t.Fatal(err)
	}
	// This label is the name prod falls back to once the tenant holds aws-prod.
	odd, err := s.PutAWSConn(secrets.AWSConn{OpsConnMeta: secrets.OpsConnMeta{Label: "prod-" + prod.ID}, AWSProfileRef: secrets.AWSProfileRef{Profile: "o"}})
	if err != nil {
		t.Fatal(err)
	}
	tc := tenantCache{Servers: []ServerDef{{ID: "t1", Name: "aws-prod", Transport: TransportHTTP, URL: "https://t.example.test/mcp", Enabled: true, Targets: Targets{Session: true}}}}
	reg := compose(s, tc, nil)
	if len(reg.Shadowed) != 0 {
		t.Fatalf("shadowed = %v", reg.Shadowed)
	}
	names := map[string]string{}
	for _, d := range reg.Servers {
		n := strings.ToLower(d.Name)
		if prev, dup := names[n]; dup {
			t.Fatalf("%s and %s are both named %s", prev, d.ID, n)
		}
		names[n] = d.ID
	}
	if names["aws-prod"] != "t1" || names["aws-stg"] != "mcp-1" {
		t.Fatalf("tenant or member server lost its name: %v", names)
	}
	if names["aws-stg-"+stg.ID] != "aws:"+stg.ID {
		t.Fatalf("stg = %v", names)
	}
	// prod falls back to aws-prod-<id>; odd wanted that same name and takes its next one.
	if names["aws-prod-"+prod.ID] != "aws:"+prod.ID || names["aws-prod-"+prod.ID+"-"+odd.ID] != "aws:"+odd.ID {
		t.Fatalf("names = %v", names)
	}
}

// Every name a connection prefers may be taken by servers the member registered on purpose; the
// connection still gets a server, under a numbered name.
func TestOpsConnectionNameWhenEveryCandidateIsTaken(t *testing.T) {
	s := &secrets.Data{}
	prod, err := s.PutAWSConn(secrets.AWSConn{OpsConnMeta: secrets.OpsConnMeta{Label: "prod"}, AWSProfileRef: secrets.AWSProfileRef{Profile: "p"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutAWSConn(secrets.AWSConn{OpsConnMeta: secrets.OpsConnMeta{Label: "stg"}, AWSProfileRef: secrets.AWSProfileRef{Profile: "s"}}); err != nil {
		t.Fatal(err)
	}
	for i, n := range []string{"aws-prod", "aws-prod-" + prod.ID, "aws-" + prod.ID, "aws-" + prod.ID + "-2"} {
		s.MCP = append(s.MCP, ServerDef{ID: "mcp-" + strconv.Itoa(i), Name: n, Transport: TransportStdio, Command: "x", Enabled: true, Targets: Targets{Session: true}})
	}
	reg := compose(s, tenantCache{}, nil)
	var got []string
	for _, d := range reg.Servers {
		if d.ID == "aws:"+prod.ID {
			got = append(got, d.Name)
		}
	}
	if len(got) != 1 || got[0] != "aws-"+prod.ID+"-3" || len(reg.Shadowed) != 0 {
		t.Fatalf("prod = %v, shadowed %v", got, reg.Shadowed)
	}
}

func TestOpsServerNameFitsTheLimit(t *testing.T) {
	id := strings.Repeat("a", 32)
	label := strings.Repeat("b", 24)
	// The label's own name is taken, so the next candidate would be label plus id: 68 characters.
	taken := func(n string) bool { return n == "cloudwatch-"+label }
	n := opsServerName("cloudwatch", secrets.OpsConnMeta{ID: id, Label: label}, taken)
	if n != "cloudwatch-"+id || !nameRe.MatchString(n) {
		t.Errorf("got %q", n)
	}
}

// Zabbix attaches to the assistant and to sessions, one server per connection, and a
// connection without its password is not offered.
func TestOpsZabbixConnections(t *testing.T) {
	s := &secrets.Data{}
	if _, err := s.PutZabbixConn(secrets.ZabbixConn{URL: "https://z.example.test", User: "ro", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	defs := opsDefsOf(compose(s, tenantCache{}, nil), BuiltinZabbix)
	if len(defs) != 1 || defs[0].ID != BuiltinZabbix || defs[0].Name != "zabbix" ||
		!reflect.DeepEqual(defs[0].Args, []string{"mcp-run", "zabbix:" + s.Zabbix.ID}) || defs[0].Targets != (Targets{Assistant: true, Session: true}) {
		t.Fatalf("one connection = %+v", defs)
	}
	s.Zabbix.Label = "prod"
	if _, err := s.PutZabbixConn(secrets.ZabbixConn{OpsConnMeta: secrets.OpsConnMeta{Label: "stg"}, URL: "https://z2.example.test", User: "ro", Password: "pw"}); err != nil {
		t.Fatal(err)
	}
	defs = opsDefsOf(compose(s, tenantCache{}, nil), BuiltinZabbix)
	if len(defs) != 2 || defs[0].Name != "zabbix-prod" || defs[1].Name != "zabbix-stg" {
		t.Fatalf("two connections = %+v", defs)
	}
	for _, d := range defs {
		if d.Targets != (Targets{Assistant: true, Session: true}) {
			t.Fatalf("%s targets = %+v", d.Name, d.Targets)
		}
	}
	s.ZabbixMore[0].Password = ""
	if defs = opsDefsOf(compose(s, tenantCache{}, nil), BuiltinZabbix); len(defs) != 1 || defs[0].Name != "zabbix-prod" {
		t.Fatalf("with one lacking its password: %+v", defs)
	}
}
