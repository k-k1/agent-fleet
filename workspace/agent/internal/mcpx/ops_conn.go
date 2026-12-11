package mcpx

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
func zabbixMeta(c *secrets.ZabbixConn) secrets.OpsConnMeta         { return c.OpsConnMeta }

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

// opsAWSLoginPath is a connection's own login file, the one the Console tells the member to
// `aws sso login` against. It is named by the connection's id in opsAWSLoginDir, a folder only
// the Agent writes, so it never holds another connection's account and a sync can reclaim
// whatever no stored connection rides there without touching a member's own files.
//
// The first connection also has the tool's front file (opsAWSConfigPath(tool)), the name from
// before a tool could hold several, which a member may have logged in against. It cannot be
// relied on: when ~/.aws/af-ops is read-only it keeps naming a removed connection's account.
func opsAWSLoginPath(tool, connID string) (string, error) {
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
// path. The name carries the connection's id and a digest of the content, so a launch never
// shares its file with one that chose other settings: the login files change when connections
// are edited or removed, and a launch reading one could pair its connection's flags (the AWS
// write tools) with another account. The file is published whole on every launch
// (publishSSMConfig), which also repairs one that was damaged.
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
	return path, publishSSMConfig(path, m)
}

// publishSSMConfig puts the aws config for m at path in one step: it is written under a
// temporary name in the same folder and renamed over path, so a reader (aws sso login, a
// launch) sees the old file or the new one, never an emptied or half-written one, and a failed
// write leaves the old file whole. A file that already holds the content is left as it is,
// before anything is created: a save that changes nothing in the file (the AWS write tools
// turned off) must not depend on the folder being writable, as it did not before.
func publishSSMConfig(path string, m session.SSMMeta) error {
	ini, err := renderSSMConfig(m)
	if err != nil {
		return err
	}
	want := []byte(ini)
	if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, want) {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.Write(want)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return renameFile(tmp, path)
}

// renameFile is os.Rename; a test makes it fail.
var renameFile = os.Rename

// OpsAWSConn is one AWS-profile connection as SyncOpsAWSConfigs needs it.
type OpsAWSConn struct {
	ID  string
	Ref secrets.AWSProfileRef
}

// SyncOpsAWSConfigs makes the login files of a tool's SSO-linked connections (conns, the first
// one first) match them: each one's own file (opsAWSLoginPath) and, for the first, the front
// file. Launches do not read these files (writeOpsRunAWSConfig).
//
// A login file no connection rides any more (removed, no longer SSO-linked, or a front file
// after the first connection stopped using SSO) is removed: left behind it would name an account
// the member no longer connects to under the same profile name. That is the tool's own file in
// ~/.aws/af-ops and any of the tool's files in opsAWSLoginDir; nothing else in ~/.aws/af-ops is
// touched. An own file that cannot be rewritten stays, with the settings it had. A front file
// that cannot be rewritten stays only while it holds those same settings; otherwise it names
// another account, or settings that were replaced, and is removed if it can be.
//
// writeErrs holds, by connection id, an own file that could not be written (but see the first
// connection's unchanged front file below); cleanupErr everything else that failed, which the
// next sync (at the latest the next Agent start) tries again.
func SyncOpsAWSConfigs(tool string, conns []OpsAWSConn) (writeErrs map[string]error, cleanupErr error) {
	keep := map[string]bool{}
	for i, c := range conns {
		if c.Ref.StartURL == "" {
			continue
		}
		var had []byte // the connection's own file as it was before this sync
		path, err := opsAWSLoginPath(tool, c.ID)
		if err == nil {
			keep[path] = true
			had, _ = os.ReadFile(path)
			err = publishSSMConfig(path, ssmMetaOf(c.Ref))
		}
		if err != nil {
			if writeErrs == nil {
				writeErrs = map[string]error{}
			}
			writeErrs[c.ID] = err
		}
		if i > 0 {
			continue
		}
		front := opsAWSConfigPath(tool)
		before, _ := os.ReadFile(front)
		if ferr := publishSSMConfig(front, ssmMetaOf(c.Ref)); ferr == nil {
			keep[front] = true
			// A save that changes no login settings does not depend on a writable folder: the
			// front file already held them and there is no own file that could name another
			// account. The own file is left to a later sync.
			if now, _ := os.ReadFile(front); err != nil && had == nil && bytes.Equal(before, now) {
				delete(writeErrs, c.ID)
				cleanupErr = fmt.Errorf("write %s: %w", path, err)
			}
		} else {
			cleanupErr = fmt.Errorf("write %s: %w", front, ferr)
			// The connection's change did not go through and the front file holds what it
			// had (or there is no own file to compare with): the file stays.
			if now, rerr := os.ReadFile(front); err != nil && rerr == nil && (had == nil || bytes.Equal(now, had)) {
				keep[front] = true
			}
		}
	}
	stale := []string{opsAWSConfigPath(tool)}
	ents, err := os.ReadDir(opsAWSLoginDir())
	if err != nil && !os.IsNotExist(err) {
		cleanupErr = errors.Join(cleanupErr, err)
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
