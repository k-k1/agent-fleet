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
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// The connection a forge CLI (glab for GitLab, tea for Gitea / Forgejo) is started with, for the
// PATH wrappers workspace/glab-auth-wrapper.sh and workspace/tea-auth-wrapper.sh. Neither CLI
// reads git's credential helper, so the wrapper asks `workspace-agent forge-cred` which
// connected server the command is about and hands its base URL and token to the CLI through
// the CLI's own environment variables. The answer names one host only: a command about one
// repository never carries another server's token.

// forgeCLIKind is the connection kind each wrapped CLI speaks.
var forgeCLIKind = map[string]string{"glab": ForgeGitLab, "tea": ForgeGitea}

// forgeCredStoreWait bounds the wait for the store: the wrapper blocks on this process, so a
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
// and `config_dir=` (a glab configuration naming the API under a sub-path, "" otherwise). It
// writes nothing when the server cannot be told, is not connected as the CLI's kind, or the
// member has a login of their own for it in the CLI's configuration, and on any error.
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
	host, base, ok := forgeCLITarget(cli, kind, repo, remote, dir)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), forgeCredStoreWait)
	defer cancel()
	s, err := secrets.LoadContext(ctx)
	if err != nil {
		return
	}
	e, ok := s.Git[host]
	if !ok || e.Kind != kind || e.BaseURL != base || e.Token == "" || strings.ContainsAny(e.Token, "\r\n") {
		return
	}
	if forgeCLIHasOwnLogin(cli, host) {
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
		if configDir, err = glabSubPathConfig(host, base); err != nil {
			return
		}
	}
	fmt.Fprintf(w, "host=%s\nbase=%s\ntoken=%s\nca_file=%s\nconfig_dir=%s\n", host, base, e.Token, caFile, configDir)
}

// forgeCLITarget is the credential host and base URL of the connected forge of kind the command
// is about: the repository its flags name, else dir's origin, else the only connection of that
// kind. A repository named with a host that is not such a forge names no target: the token of
// another server is never the fallback for it.
func forgeCLITarget(cli, kind, repo, remote, dir string) (host, base string, ok bool) {
	origin, explicit := "", false
	switch cli {
	case "glab":
		// glab's -R takes a URL, HOST/GROUP/.../NAME, or GROUP/.../NAME on the default host.
		if strings.Contains(repo, "://") {
			origin, explicit = repo, true
		} else if segs := strings.Split(repo, "/"); len(segs) >= 3 && strings.ContainsAny(segs[0], ".:") {
			origin, explicit = "https://"+repo, true
		}
	case "tea":
		// tea's --remote names a git remote; its --repo is a local path or an OWNER/NAME slug.
		if remote != "" {
			out, err := Run(dir, "remote", "get-url", remote)
			if err != nil {
				return "", "", false
			}
			origin, explicit = out, true
		} else if st, err := os.Stat(repo); repo != "" && err == nil && st.IsDir() {
			dir = repo
		}
	}
	if origin == "" {
		origin, _ = GitOriginURL(dir)
	}
	if origin != "" {
		k, h, _, b, err := ForgeOriginSite(origin)
		switch {
		case err != nil:
			return "", "", false
		case h != "":
			return h, b, k == kind
		case explicit:
			return "", "", false
		}
	}
	// No repository names a forge: a workspace with one server of the kind means that one.
	s, err := secrets.Load()
	if err != nil {
		return "", "", false
	}
	for h, e := range s.Git {
		if e.Kind == kind && e.BaseURL != "" {
			if host != "" {
				return "", "", false
			}
			host, base = strings.ToLower(h), e.BaseURL
		}
	}
	return host, base, host != ""
}

// forgeCLIHasOwnLogin reports a login of the member's own for host in the CLI's configuration
// (`glab auth login`, `tea login add`): that setup is theirs, and an injected one would
// override it (tea always prefers its environment login).
func forgeCLIHasOwnLogin(cli, host string) bool {
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(os.Getenv("HOME"), ".config")
	}
	switch cli {
	case "glab":
		p := filepath.Join(cfg, "glab-cli", "config.yml")
		if d := os.Getenv("GLAB_CONFIG_DIR"); d != "" {
			p = filepath.Join(d, "config.yml")
		}
		return glabConfigHasToken(p, host)
	case "tea":
		return teaConfigHasLogin(filepath.Join(cfg, "tea", "config.yml"), host) ||
			teaConfigHasLogin(filepath.Join(os.Getenv("HOME"), ".tea", "tea.yml"), host)
	}
	return false
}

// glabConfigHasToken reports a non-empty `token` under `hosts: <host>:` in a glab config. A line
// scan, not a YAML parse: glab writes this file in one layout, and a miss only means the member's
// login is not detected, which `GITLAB_TOKEN` in their environment still overrides.
func glabConfigHasToken(path, host string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	inHosts, cur := false, ""
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := sc.Text()
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			inHosts, cur = t == "hosts:", ""
			continue
		}
		if !inHosts {
			continue
		}
		if indent == 2 && strings.HasSuffix(t, ":") {
			cur = strings.ToLower(strings.Trim(strings.TrimSuffix(t, ":"), `"'`))
			continue
		}
		if cur == strings.ToLower(host) && strings.HasPrefix(t, "token:") {
			v := strings.Trim(strings.TrimSpace(strings.TrimPrefix(t, "token:")), `"'`)
			if v != "" && v != "null" && v != "~" {
				return true
			}
		}
	}
	return false
}

// teaConfigHasLogin reports a login whose `url` is on host in a tea config.
func teaConfigHasLogin(path, host string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sc.Text()), "- "))
		v, ok := strings.CutPrefix(t, "url:")
		if !ok {
			continue
		}
		u, err := url.Parse(strings.Trim(strings.TrimSpace(v), `"'`))
		if err == nil && strings.TrimSuffix(strings.ToLower(u.Host), ":443") == strings.ToLower(host) {
			return true
		}
	}
	return false
}

// forgeCABundle writes the system roots followed by the connection's pinned CA, for the CLI's
// SSL_CERT_FILE: Go replaces its whole trust list with that file, so the pinned CA alone would
// break every other host the CLI calls (glab's update check, for one).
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

// glabSubPathConfig is a glab configuration directory that names the API of a GitLab served
// under a sub-path, "" for one at the root of its host. glab has no environment variable for
// it: GITLAB_HOST with a path reaches the API but no longer matches the repository's remote.
// The file holds no credential; the token stays in the environment.
func glabSubPathConfig(host, base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	sub := strings.Trim(u.EscapedPath(), "/")
	if sub == "" {
		return "", nil
	}
	dir := filepath.Join(paths.AgentStateDir(), "forge-glab", strings.NewReplacer(":", "_", "[", "", "]", "").Replace(host))
	want := fmt.Sprintf("hosts:\n  %s:\n    api_protocol: https\n    api_host: %s/%s\n", host, host, sub)
	// glab adds its own keys to this file as it runs; the hosts entry is what must stay.
	if b, err := os.ReadFile(filepath.Join(dir, "config.yml")); err == nil && bytes.Contains(b, []byte(want)) {
		return dir, nil
	}
	return dir, writeIfChanged(filepath.Join(dir, "config.yml"), []byte(want))
}

// writeIfChanged replaces path with b through a rename, so a CLI starting meanwhile never reads a
// half-written file; an identical file is left alone.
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
