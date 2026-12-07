package mcpreg

import (
	"reflect"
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
	if d.ID != BuiltinGrafana || d.Name != "grafana" || d.Label != "Grafana" || !reflect.DeepEqual(d.Args, []string{"mcp-run", "grafana"}) {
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
	if cw := opsDefsOf(compose(s, tenantCache{}, nil), BuiltinCloudWatch); len(cw) != 1 || cw[0].ID != BuiltinCloudWatch {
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
	if got := idsOf(SelectIntegrations(avail, []string{oneID}, one)); !reflect.DeepEqual(got, []string{"grafana"}) {
		t.Fatalf("a pick of the only connection = %v", got)
	}
	if got := SelectIntegrations(avail, []string{prod, "grafana:nope"}, one); len(got) != 0 {
		t.Fatalf("a pick of a connection that is gone = %v", idsOf(got))
	}
}
