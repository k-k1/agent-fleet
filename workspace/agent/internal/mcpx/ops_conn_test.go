package mcpx

import (
	"strings"
	"testing"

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

func TestOpsAWSLoginPath(t *testing.T) {
	t.Setenv("HOME", "/h")
	if got, err := opsAWSLoginPath("cloudwatch", "0a1b2c3d", true); err != nil || got != "/h/.aws/af-ops/cloudwatch.config" {
		t.Fatalf("first = %q, %v; want the file it used before several connections", got, err)
	}
	if got, err := opsAWSLoginPath("aws", "0a1b2c3d", false); err != nil || got != "/h/.aws/af-ops/conn/aws-0a1b2c3d.config" {
		t.Fatalf("other = %q, %v", got, err)
	}
	for _, id := range []string{"", "../x", "a/b", "A"} {
		if got, err := opsAWSLoginPath("aws", id, false); err == nil {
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
	} {
		p, id, err := parseMCPRunTarget(arg)
		if err != nil || p != want[0] || id != want[1] {
			t.Errorf("%q = %q, %q, %v; want %q, %q", arg, p, id, err, want[0], want[1])
		}
	}
	// An empty id must not read as "the first connection".
	for _, arg := range []string{"grafana:", "aws:", ":", ":x", "", "pagerduty:default", "pagerduty:", "zabbix", "zabbix:x"} {
		if p, id, err := parseMCPRunTarget(arg); err == nil {
			t.Errorf("%q accepted as %q, %q", arg, p, id)
		}
	}
}
