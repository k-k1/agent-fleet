package gitx

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// The connection a forge CLI (glab for GitLab, tea for Gitea / Forgejo) is started with, for the
// PATH wrappers workspace/glab-auth-wrapper.sh and workspace/tea-auth-wrapper.sh. Neither CLI
// reads git's credential helper, so the wrapper asks `workspace-agent forge-cred` which
// connected server the command is about and hands its base URL and token to the CLI through
// the CLI's own environment variables. The answer names one host only, and the CLI must be
// confined to it: glab sends an environment token to every host its config file lists, so glab
// always runs here on a config directory of its own that lists that one host.

// forgeCLIKind is the connection kind each wrapped CLI speaks.
var forgeCLIKind = map[string]string{"glab": ForgeGitLab, "tea": ForgeGitea}

// forgeCredStoreWait bounds the one read of the store: the wrapper blocks on this process, so a
// writer wedged on the lock costs the CLI a delay, not a hang (bkt-cred does the same).
var forgeCredStoreWait = 30 * time.Second

// systemCABundles are where Debian, Fedora and Alpine keep the system roots, in the order Go's
// crypto/x509 reads them.
var systemCABundles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/pki/tls/cacert.pem",
	"/etc/ssl/cert.pem",
}

// RunForgeCred is `workspace-agent forge-cred <glab|tea> [--repo V] [--remote NAME]`, run in the
// caller's working directory. It prints nothing when no connection is to be injected.
func RunForgeCred(args []string) {
	dir, err := os.Getwd()
	if err != nil {
		return
	}
	ForgeCredGet(os.Stdout, args, dir)
}

// ForgeCredGet writes, for the forge the command in dir is about, `host=`, `base=`, `token=`,
// `ca_file=` (a bundle of the system roots and the connection's pinned CA, "" when it has none)
// and `config_dir=` (glab's own configuration directory for that host, "" for tea). It writes
// nothing when the member has a login of their own in the CLI's configuration, when the server
// cannot be told or is not connected as the CLI's kind, and on any error.
func ForgeCredGet(w io.Writer, args []string, dir string) {
	if len(args) == 0 {
		return
	}
	cli := args[0]
	kind, ok := forgeCLIKind[cli]
	if !ok {
		return
	}
	var repo, remote string
	for i := 1; i+1 < len(args); i += 2 {
		switch args[i] {
		case "--repo":
			repo = args[i+1]
		case "--remote":
			remote = args[i+1]
		}
	}
	// A login of the member's own is their setup: the CLI then runs as they configured it, for
	// every server (an injected token would also reach the hosts their config names).
	if forgeCLIHasOwnLogin(cli) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), forgeCredStoreWait)
	defer cancel()
	s, err := secrets.LoadContext(ctx)
	if err != nil {
		return
	}
	conns := map[string]secrets.GitEntry{}
	for h, e := range s.Git {
		if e.Kind != "" && e.BaseURL != "" {
			conns[strings.ToLower(h)] = e
		}
	}
	host, ok := forgeCLITarget(cli, kind, repo, remote, dir, conns)
	if !ok {
		return
	}
	e := conns[host]
	if e.Kind != kind || e.Token == "" || strings.ContainsAny(e.Token, "\r\n") {
		return
	}
	caFile := ""
	if e.CAPEM != "" {
		if caFile, err = forgeCABundle(host, e.CAPEM); err != nil {
			return
		}
	}
	configDir := ""
	if cli == "glab" {
		if configDir, err = glabConfigDir(host, e.BaseURL); err != nil {
			return
		}
	}
	fmt.Fprintf(w, "host=%s\nbase=%s\ntoken=%s\nca_file=%s\nconfig_dir=%s\n", host, e.BaseURL, e.Token, caFile, configDir)
}

// forgeCLITarget is the credential host (a key of conns) of the connected forge of kind the
// command is about. A repository the flags name decides alone: on a host that is not such a
// forge it names no target, so the token of another server never follows it. Otherwise the
// repository's origin decides, else the one connected forge its other remotes are on, else,
// with no remote on any connected forge, the only connection of that kind.
func forgeCLITarget(cli, kind, repo, remote, dir string, conns map[string]secrets.GitEntry) (string, bool) {
	lookup := func(hostport string) (forgeSite, error) {
		e, ok := conns[strings.ToLower(hostport)]
		if !ok {
			return forgeSite{}, nil
		}
		return forgeSite{kind: e.Kind, base: e.BaseURL}, nil
	}
	// match is the connected forge an URL is on ("" for none) and whether it is of kind.
	match := func(u string) (string, bool) {
		site, h, path, err := forgeOriginMatchIn(u, lookup)
		if err != nil || path == "" {
			return "", false
		}
		return h, site.kind == kind
	}
	switch cli {
	case "glab":
		// glab's -R takes a URL, an SSH remote, or [HOST/]GROUP/.../NAME. Its first segment is a
		// host only when glab's config lists it, and the config glab runs on here lists the
		// target alone: any other first segment is a group on the default host, which is the
		// target found below.
		if strings.Contains(repo, "://") || strings.HasPrefix(repo, "git@") {
			return match(repo)
		}
		if first, _, ok := strings.Cut(repo, "/"); ok {
			if _, connected := conns[strings.ToLower(first)]; connected {
				return match("https://" + repo)
			}
		}
	case "tea":
		// tea's --repo is a local directory or an OWNER/NAME slug, and its --remote names a remote
		// of that directory.
		if st, err := os.Stat(repo); repo != "" && err == nil && st.IsDir() {
			dir = repo
		}
		if remote != "" {
			out, err := Run(dir, "remote", "get-url", remote)
			if err != nil {
				return "", false
			}
			return match(strings.TrimSpace(out))
		}
	}
	remotes := gitRemoteURLs(dir)
	if h, ok := match(remotes["origin"]); h != "" {
		return h, ok
	}
	onForge := map[string]bool{}
	for _, u := range remotes {
		if h, ok := match(u); h != "" {
			onForge[h] = ok
		}
	}
	if len(onForge) > 1 {
		return "", false
	}
	for h, ok := range onForge {
		return h, ok
	}
	host := ""
	for h, e := range conns {
		if e.Kind == kind {
			if host != "" {
				return "", false
			}
			host = h
		}
	}
	return host, host != ""
}

// gitRemoteURLs is every remote of the repository at dir, by name; empty outside one.
func gitRemoteURLs(dir string) map[string]string {
	m := map[string]string{}
	out, err := Run(dir, "config", "--get-regexp", `^remote\..*\.url$`)
	if err != nil {
		return m
	}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(k, "remote."), ".url")
		if _, seen := m[name]; !seen {
			m[name] = v
		}
	}
	return m
}

// forgeCLIHasOwnLogin reports a login of the member's own in any configuration file the CLI
// could read (`glab auth login`, `tea login add`). Every candidate counts, not only the one the
// CLI picks: a miss puts the workspace's token next to the member's login, so when in doubt
// this answers true.
func forgeCLIHasOwnLogin(cli string) bool {
	home := os.Getenv("HOME")
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	switch cli {
	case "glab":
		files := []string{filepath.Join(home, ".config", "glab-cli", "config.yml"), filepath.Join(cfg, "glab-cli", "config.yml")}
		if d := os.Getenv("GLAB_CONFIG_DIR"); d != "" {
			files = append(files, filepath.Join(d, "config.yml"))
		}
		dirs := os.Getenv("XDG_CONFIG_DIRS")
		if dirs == "" {
			dirs = "/etc/xdg"
		}
		for _, d := range filepath.SplitList(dirs) {
			files = append(files, filepath.Join(d, "glab-cli", "config.yml"))
		}
		for _, f := range files {
			if glabConfigHasCredential(f) {
				return true
			}
		}
	case "tea":
		return teaConfigHasLogin(filepath.Join(cfg, "tea", "config.yml")) ||
			teaConfigHasLogin(filepath.Join(home, ".tea", "tea.yml"))
	}
	return false
}

// glabCredentialKeys are the keys under which glab keeps a credential of the member's.
var glabCredentialKeys = map[string]bool{"token": true, "job_token": true, "oauth2_refresh_token": true}

// glabConfigHasCredential reports a credential anywhere in a glab config: a non-empty token, job
// token or OAuth refresh token, or a token kept in the keyring. A line scan rather than a YAML
// parse (this module has no YAML dependency), so it reads any indentation, both quoting styles
// and one-line flow mappings.
func glabConfigHasCredential(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sc.Text()), "- "))
		for _, kv := range strings.Split(strings.Trim(t, "{}"), ",") {
			k, v, ok := strings.Cut(kv, ":")
			if !ok {
				continue
			}
			k = strings.Trim(strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(k), "{")), `"'`)
			v = yamlScalar(v)
			switch {
			case glabCredentialKeys[k] && v != "":
				return true
			case k == "use_keyring" && strings.EqualFold(v, "true"):
				return true
			}
		}
	}
	return false
}

// teaConfigHasLogin reports any login in a tea config. tea always prefers its environment login
// to the ones in its config, so with one there the member's own setup is used instead.
func teaConfigHasLogin(path string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		t := sc.Text()
		for _, key := range []string{"url:", "token:"} {
			if i := strings.Index(t, key); i >= 0 && yamlScalar(t[i+len(key):]) != "" {
				return true
			}
		}
	}
	return false
}

// yamlScalar is a plain or quoted YAML value with a comment, a following flow-mapping entry and
// the closing brace cut off; "" for a null.
func yamlScalar(v string) string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, `"`) && !strings.HasPrefix(v, "'") {
		if i := strings.Index(" "+v, " #"); i >= 0 {
			v = v[:i]
		}
		if i := strings.IndexAny(v, ",}"); i >= 0 {
			v = v[:i]
		}
	}
	v = strings.Trim(strings.TrimSpace(v), `"'`)
	switch v {
	case "null", "Null", "NULL", "~", "!!null":
		return ""
	}
	return v
}

// forgeCABundle writes the system roots followed by the connection's pinned CA, for the CLI's
// SSL_CERT_FILE: Go replaces its whole trust list with that file, so the pinned CA alone would
// break every other host the CLI calls.
func forgeCABundle(host, caPEM string) (string, error) {
	var buf bytes.Buffer
	for _, p := range systemCABundles {
		if b, err := os.ReadFile(p); err == nil {
			buf.Write(b)
			if !bytes.HasSuffix(b, []byte("\n")) {
				buf.WriteByte('\n')
			}
			break
		}
	}
	buf.WriteString(strings.TrimSpace(caPEM) + "\n")
	f := strings.TrimSuffix(forgeCAFile(host), ".pem") + ".bundle.pem"
	return f, writeIfChanged(f, buf.Bytes())
}

// glabConfigDir is the configuration directory glab runs on for host: a config.yml whose hosts
// list that one host, so glab trusts its environment token for it alone. A GitLab under a
// sub-path also gets its API host there, which glab has no variable for: GITLAB_HOST with a path
// reaches the API but no longer matches the repository's remote. The file holds no credential;
// the token stays in the environment.
func glabConfigDir(host, base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	want := "hosts:\n  " + strconv.Quote(host) + ":\n    api_protocol: https\n"
	// glab strips the sub-path from the decoded path, so the API host carries it decoded too.
	if sub := strings.Trim(u.Path, "/"); sub != "" {
		want += "    api_host: " + strconv.Quote(host+"/"+sub) + "\n"
	}
	want += "check_update: false\n"
	dir := filepath.Join(paths.AgentStateDir(), "forge-glab", strings.NewReplacer(":", "_", "[", "", "]", "").Replace(host))
	// glab adds keys of its own as it runs; the file is put back whenever it differs, which also
	// drops any host glab may have added.
	return dir, writeIfChanged(filepath.Join(dir, "config.yml"), []byte(want))
}

// writeIfChanged replaces path with b through a rename, so a CLI starting meanwhile never reads a
// half-written file; an identical file is left alone. The file is 0600 (CreateTemp's mode),
// which glab requires of its config.
func writeIfChanged(path string, b []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
