package mcpx

import (
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func TestPickOpsConn(t *testing.T) {
	all := []secrets.GrafanaCreds{
		{OpsConnMeta: secrets.OpsConnMeta{ID: secrets.PrimaryOpsConnID}, URL: "https://prod"},
		{OpsConnMeta: secrets.OpsConnMeta{ID: "0a1b2c3d", Label: "stg"}, URL: "https://stg"},
	}
	if c, first, err := pickOpsConn("Grafana", "", all, grafanaMeta); err != nil || !first || c.URL != "https://prod" {
		t.Fatalf("no id = %+v %v %v; want the first connection", c, first, err)
	}
	if c, first, err := pickOpsConn("Grafana", "0a1b2c3d", all, grafanaMeta); err != nil || first || c.URL != "https://stg" {
		t.Fatalf("by id = %+v %v %v", c, first, err)
	}
	if c, first, err := pickOpsConn("Grafana", secrets.PrimaryOpsConnID, all, grafanaMeta); err != nil || !first || c.URL != "https://prod" {
		t.Fatalf("primary id = %+v %v %v", c, first, err)
	}
	// An unknown id never falls back to another connection, and says which ones there are.
	c, _, err := pickOpsConn("Grafana", "ffffffff", all, grafanaMeta)
	if err == nil || c.URL != "" {
		t.Fatalf("unknown id answered with %+v", c)
	}
	if msg := err.Error(); !strings.Contains(msg, "default") || !strings.Contains(msg, "0a1b2c3d (stg)") {
		t.Fatalf("error does not list the connections: %v", err)
	}
	if _, _, err := pickOpsConn("Grafana", "", []secrets.GrafanaCreds{}, grafanaMeta); err == nil || !strings.Contains(err.Error(), "no Grafana connection configured") {
		t.Fatalf("no connections: %v", err)
	}
}

func TestStaleGrafanaLaunchRejectsReplacedConnection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := secrets.Update(func(s *secrets.Data) error {
		// A connection created before ids were stored still needs an explicit launch target.
		s.Grafana = &secrets.GrafanaCreds{URL: "https://prod.example.test", Token: "t"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	defs, err := mcpreg.AssistantServers("", []string{mcpreg.BuiltinGrafana})
	if err != nil || len(defs) != 1 || len(defs[0].Args) != 2 || defs[0].Args[0] != "mcp-run" {
		t.Fatalf("initial Grafana definition = %+v, %v", defs, err)
	}
	if err := secrets.Update(func(s *secrets.Data) error {
		if _, err := s.PutGrafanaConn(secrets.GrafanaCreds{
			OpsConnMeta: secrets.OpsConnMeta{Label: "stg"}, URL: "https://stg.example.test", Token: "t",
		}); err != nil {
			return err
		}
		if !s.RemoveGrafanaConn(secrets.PrimaryOpsConnID) {
			t.Fatal("original connection was missing")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	provider, id, err := parseMCPRunTarget(defs[0].Args[1])
	if err != nil || provider != mcpreg.BuiltinGrafana {
		t.Fatalf("stale launch target = %q, %q, %v", provider, id, err)
	}
	got, _, err := pickOpsConn("Grafana", id, s.GrafanaConns(), grafanaMeta)
	if want := `no Grafana connection with id "` + secrets.PrimaryOpsConnID + `"`; err == nil || !strings.Contains(err.Error(), want) || got.URL != "" {
		t.Fatalf("stale target %q selected %q, error = %v", defs[0].Args[1], got.URL, err)
	}
}

func TestOpsAWSLoginPath(t *testing.T) {
	t.Setenv("HOME", "/h")
	if got, err := opsAWSLoginPath("aws", "0a1b2c3d"); err != nil || got != "/h/.aws/af-ops/conn/aws-0a1b2c3d.config" {
		t.Fatalf("path = %q, %v", got, err)
	}
	for _, id := range []string{"", "../x", "a/b", "A"} {
		if got, err := opsAWSLoginPath("aws", id); err == nil {
			t.Errorf("id %q made file name %q", id, got)
		}
	}
}

func TestParseMCPRunTarget(t *testing.T) {
	for arg, want := range map[string][2]string{
		"pagerduty":          {"pagerduty", ""},
		"grafana":            {"grafana", ""},
		"grafana:0a1b2c3d":   {"grafana", "0a1b2c3d"},
		"cloudwatch:default": {"cloudwatch", "default"},
		"aws:0a1b2c3d":       {"aws", "0a1b2c3d"},
		"zabbix:0a1b2c3d":    {"zabbix", "0a1b2c3d"},
	} {
		p, id, err := parseMCPRunTarget(arg)
		if err != nil || p != want[0] || id != want[1] {
			t.Errorf("%q = %q, %q, %v; want %q, %q", arg, p, id, err, want[0], want[1])
		}
	}
	// An empty id must not read as "the first connection".
	for _, arg := range []string{"grafana:", "aws:", ":", ":x", "", "pagerduty:default", "pagerduty:", "zabbix:", "nagios", "nagios:x"} {
		if p, id, err := parseMCPRunTarget(arg); err == nil {
			t.Errorf("%q accepted as %q, %q", arg, p, id)
		}
	}
}
