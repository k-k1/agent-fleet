package mcpx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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

// opsAWSLoginPath is the login file of an AWS-profile connection. The first connection keeps
// the name it had before #5778 (opsAWSConfigPath(tool)), which a member may have logged in
// against. Every other connection gets its own file in opsAWSLoginDir, a folder only the Agent
// writes, so a sync can reclaim whatever no stored connection rides there without touching a
// member's own files.
func opsAWSLoginPath(tool, connID string, first bool) (string, error) {
	if first {
		return opsAWSConfigPath(tool), nil
	}
	if !secrets.ValidOpsConnID(connID) {
		return "", fmt.Errorf("connection id %q cannot name a config file", connID)
	}
	return filepath.Join(opsAWSLoginDir(), tool+"-"+connID+".config"), nil
}

func opsAWSLoginDir() string {
	return filepath.Join(filepath.Dir(opsAWSConfigPath("x")), "conn")
}

func ssmMetaOf(p secrets.AWSProfileRef) session.SSMMeta {
	return session.SSMMeta{
		Profile:   p.Profile,
		StartURL:  p.StartURL,
		SSORegion: p.SSORegion,
		AccountID: p.AccountID,
		RoleName:  p.RoleName,
		Region:    p.Region,
	}
}

// writeOpsRunAWSConfig writes the aws config one launch of a connection reads, and returns its
// path. The name carries the connection's id and a digest of the content, and a file of that
// name is never rewritten with anything else: the login files change when connections are
// edited or removed, and a launch reading one could pair its connection's flags (the AWS write
// tools) with another account. It is written to a temporary name and renamed, so a launch never
// reads half of one.
func writeOpsRunAWSConfig(tool, connID string, p secrets.AWSProfileRef) (string, error) {
	if !secrets.ValidOpsConnID(connID) {
		return "", fmt.Errorf("connection id %q cannot name a config file", connID)
	}
	m := ssmMetaOf(p)
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	dir := filepath.Join(filepath.Dir(opsAWSConfigPath(tool)), "run")
	path := filepath.Join(dir, tool+"-"+connID+"-"+hex.EncodeToString(sum[:8])+".config")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	tmp := path + ".tmp-" + strconv.Itoa(os.Getpid())
	if err := writeSSMConfig(tmp, m); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return path, nil
}

// OpsAWSConn is one AWS-profile connection as SyncOpsAWSConfigs needs it.
type OpsAWSConn struct {
	ID  string
	Ref secrets.AWSProfileRef
}

// SyncOpsAWSConfigs makes the login files of a tool's SSO-linked connections (conns, the first
// one first) match them (opsAWSLoginPath), so a member can `aws sso login` against one before
// the first turn. Launches do not read these files (writeOpsRunAWSConfig).
//
// A login file no connection rides any more (removed, moved to another position, no longer
// SSO-linked) is removed: left behind it would name an account the member no longer connects to
// under the same profile name. That is the tool's own file in ~/.aws/af-ops and any of the
// tool's files in opsAWSLoginDir; nothing else in ~/.aws/af-ops is touched. A file a connection
// needs is never removed, also when it could not be rewritten.
//
// writeErrs holds, by connection id, a login file that could not be written; cleanupErr a stale
// one that could not be removed, which the next sync (at the latest the next Agent start) tries
// again.
func SyncOpsAWSConfigs(tool string, conns []OpsAWSConn) (writeErrs map[string]error, cleanupErr error) {
	keep := map[string]bool{}
	for i, c := range conns {
		if c.Ref.StartURL == "" {
			continue
		}
		path, err := opsAWSLoginPath(tool, c.ID, i == 0)
		if err == nil {
			keep[path] = true
			err = writeSSMConfig(path, ssmMetaOf(c.Ref))
		}
		if err != nil {
			if writeErrs == nil {
				writeErrs = map[string]error{}
			}
			writeErrs[c.ID] = err
		}
	}
	stale := []string{opsAWSConfigPath(tool)}
	ents, err := os.ReadDir(opsAWSLoginDir())
	if err != nil && !os.IsNotExist(err) {
		cleanupErr = err
	}
	for _, e := range ents {
		if n := e.Name(); strings.HasPrefix(n, tool+"-") && strings.HasSuffix(n, ".config") {
			stale = append(stale, filepath.Join(opsAWSLoginDir(), n))
		}
	}
	for _, p := range stale {
		if keep[p] {
			continue
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	return writeErrs, cleanupErr
}
