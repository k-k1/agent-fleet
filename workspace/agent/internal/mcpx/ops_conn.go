package mcpx

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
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

// opsAWSConfigID names the login file of an AWS-profile connection (opsAWSConfigPath). The
// first connection keeps the name it had before #5778, which a member may have logged in
// against; every other connection gets its own file, since two of them name different profiles.
func opsAWSConfigID(tool, connID string, first bool) (string, error) {
	if first {
		return tool, nil
	}
	if !secrets.ValidOpsConnID(connID) {
		return "", fmt.Errorf("connection id %q cannot name a config file", connID)
	}
	return tool + "-" + connID, nil
}

// writeOpsRunAWSConfig writes the aws config one launch of a connection reads, and returns its
// path. It is named after the connection's id, not its position, and only a launch of that
// connection writes it: the login file of the first connection is rewritten when another one is
// removed, and a launch reading it could pair this connection's flags (the AWS write tools) with
// another connection's account.
func writeOpsRunAWSConfig(tool, connID string, p secrets.AWSProfileRef) (string, error) {
	if !secrets.ValidOpsConnID(connID) {
		return "", fmt.Errorf("connection id %q cannot name a config file", connID)
	}
	path := filepath.Join(filepath.Dir(opsAWSConfigPath(tool)), "run", tool+"-"+connID+".config")
	return path, writeSSMConfig(path, session.SSMMeta{
		Profile:   p.Profile,
		StartURL:  p.StartURL,
		SSORegion: p.SSORegion,
		AccountID: p.AccountID,
		RoleName:  p.RoleName,
		Region:    p.Region,
	})
}

// OpsAWSConn is one AWS-profile connection as SyncOpsAWSConfigs needs it.
type OpsAWSConn struct {
	ID  string
	Ref secrets.AWSProfileRef
}

// SyncOpsAWSConfigs makes the login files of a tool's SSO-linked connections (conns, the first
// one first) match them, under the names opsAWSConfigID gives, so a member can
// `aws sso login` against one before the first turn. Launches do not read these files
// (writeOpsRunAWSConfig).
//
// A login file whose connection is gone, moved to another position or no longer SSO-linked is
// removed: left behind it would name an account the member no longer connects to under the same
// profile name. Only names this function writes are removed: the tool's own and one per id in
// conns or prevIDs (the connections before the change), never a file it cannot have written.
// writeErr is a login file that could not be written; cleanupErr a stale one that could not be
// removed, which the next sync tries again.
func SyncOpsAWSConfigs(tool string, conns []OpsAWSConn, prevIDs []string) (writeErr, cleanupErr error) {
	keep := map[string]bool{}
	for i, c := range conns {
		if c.Ref.StartURL == "" {
			continue
		}
		cfg, err := opsAWSConfigID(tool, c.ID, i == 0)
		if err == nil {
			err = WriteOpsAWSConfig(cfg, c.Ref)
		}
		if err != nil {
			writeErr = errors.Join(writeErr, err)
			continue
		}
		keep[cfg] = true
	}
	known := []string{tool}
	for _, c := range conns {
		prevIDs = append(prevIDs, c.ID)
	}
	for _, id := range prevIDs {
		if secrets.ValidOpsConnID(id) {
			known = append(known, tool+"-"+id)
		}
	}
	for _, cfg := range known {
		if keep[cfg] {
			continue
		}
		if err := os.Remove(opsAWSConfigPath(cfg)); err != nil && !os.IsNotExist(err) {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	return writeErr, cleanupErr
}
