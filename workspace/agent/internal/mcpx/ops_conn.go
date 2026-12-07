package mcpx

import (
	"fmt"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func grafanaMeta(c *secrets.GrafanaCreds) secrets.OpsConnMeta      { return c.OpsConnMeta }
func cloudWatchMeta(c *secrets.CloudWatchConn) secrets.OpsConnMeta { return c.OpsConnMeta }
func awsMeta(c *secrets.AWSConn) secrets.OpsConnMeta               { return c.OpsConnMeta }

// pickOpsConn picks the connection an `mcp-run <provider>[:<id>]` reference names (#5778):
// the first one when id is empty, else the one with that id. first reports whether it is the
// first connection. An id that matches nothing is an error that lists the ids there are, and
// never falls back to another connection: a model that asked for staging must not be answered
// from production.
func pickOpsConn[T any](tool, id string, all []T, meta func(*T) secrets.OpsConnMeta) (c T, first bool, err error) {
	if len(all) == 0 {
		return c, false, fmt.Errorf("no %s connection configured", tool)
	}
	if id == "" {
		return all[0], true, nil
	}
	have := make([]string, 0, len(all))
	for i := range all {
		m := meta(&all[i])
		if m.ID == id {
			return all[i], i == 0, nil
		}
		if m.Label != "" {
			have = append(have, m.ID+" ("+m.Label+")")
		} else {
			have = append(have, m.ID)
		}
	}
	return c, false, fmt.Errorf("no %s connection with id %q; connected: %s", tool, id, strings.Join(have, ", "))
}

// opsAWSConfigID names the durable aws config an AWS-profile connection rides
// (opsAWSConfigPath). The first connection keeps the name it had before #5778, which the
// connect handlers also write and a member may have logged in against; every other
// connection gets its own file, since two of them name different profiles.
func opsAWSConfigID(tool, connID string, first bool) (string, error) {
	if first {
		return tool, nil
	}
	if !secrets.ValidOpsConnID(connID) {
		return "", fmt.Errorf("connection id %q cannot name a config file", connID)
	}
	return tool + "-" + connID, nil
}

// WriteOpsConnAWSConfig materializes the durable aws config of one AWS-profile connection under
// the name mcp-run gives it, so a member can `aws sso login` against it before the first turn.
func WriteOpsConnAWSConfig(tool, connID string, first bool, p secrets.AWSProfileRef) error {
	cfg, err := opsAWSConfigID(tool, connID, first)
	if err != nil {
		return err
	}
	return WriteOpsAWSConfig(cfg, p)
}
