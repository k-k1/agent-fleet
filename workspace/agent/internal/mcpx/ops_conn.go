package mcpx

import (
	"fmt"
	"os"
	"path/filepath"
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

// OpsAWSConn is one AWS-profile connection as SyncOpsAWSConfigs needs it.
type OpsAWSConn struct {
	ID  string
	Ref secrets.AWSProfileRef
}

// SyncOpsAWSConfigs makes ~/.aws/af-ops hold exactly the configs of a tool's SSO-linked
// connections (conns, the first one first), under the names mcp-run gives them, so a member can
// `aws sso login` against one before the first turn. A file whose connection is gone, moved to
// another position or no longer SSO-linked is removed: left behind it would name an account the
// member no longer connects to under the same profile name. mcp-run writes its own file again
// at every spawn, so these files never decide what a server reaches.
func SyncOpsAWSConfigs(tool string, conns []OpsAWSConn) error {
	keep := map[string]bool{}
	for i, c := range conns {
		if c.Ref.StartURL == "" {
			continue
		}
		cfg, err := opsAWSConfigID(tool, c.ID, i == 0)
		if err != nil {
			return err
		}
		if err := WriteOpsAWSConfig(cfg, c.Ref); err != nil {
			return err
		}
		keep[opsAWSConfigPath(cfg)] = true
	}
	dir := filepath.Dir(opsAWSConfigPath(tool))
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range ents {
		n := e.Name()
		if n != tool+".config" && !(strings.HasPrefix(n, tool+"-") && strings.HasSuffix(n, ".config")) {
			continue
		}
		if p := filepath.Join(dir, n); !keep[p] {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}
