package gitx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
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
			conns[h] = e
		}
	}
	t, ok := forgeCLITarget(cli, kind, repo, remote, dir, conns)
	if !ok {
		return
	}
	e, host := conns[t.key], t.host
	base := respellForgeBase(e.BaseURL, t)
	if e.Kind != kind || e.Token == "" || strings.ContainsAny(e.Token, "\r\n") {
		return
	}
	caFile := ""
	if e.CAPEM != "" {
		if caFile, err = forgeCABundle(t.key, e.CAPEM); err != nil {
			return
		}
	}
	configDir := ""
	if cli == "glab" {
		if configDir, err = glabConfigDir(host, base); err != nil {
			return
		}
	}
	fmt.Fprintf(w, "host=%s\nbase=%s\ntoken=%s\nca_file=%s\nconfig_dir=%s\n", host, base, e.Token, caFile, configDir)
}

// forgeTarget is the server a command is about: the key its connection is stored under, and the host
// as the command's remote or flag spells it. Both CLIs compare the server they are given with a
// remote as text, so a remote at "h:08443" needs that spelling whatever the connection's is.
type forgeTarget struct{ key, host string }

// respellForgeBase is base with the host t's remote has.
func respellForgeBase(base string, t forgeTarget) string {
	if t.host == t.key {
		return base
	}
	rest := strings.TrimPrefix(base, "https://")
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return "https://" + t.host + rest[i:]
	}
	return "https://" + t.host
}

// forgeCLITarget is the connected forge of kind (its key is one of conns) the
// command is about. A repository the flags name decides alone: on a host that is not such a
// forge it names no target, so the token of another server never follows it. Otherwise:
//   - glab: the repository's origin, else the one connected forge its other remotes are on.
//     glab then works only with the remotes on that host (GITLAB_HOST), so another remote never
//     receives the token.
//   - tea: the remote tea itself picks (a named or preferred remote, else teaRemote), read as
//     tea reads it (teaRemoteURLs), and only when its URLs are on one connected forge.
//     tea takes the repository from that remote, so when it picks one on another server while a
//     remote on a connected forge exists, an OWNER/NAME the member gives would be looked up on
//     the wrong server: no target.
//
// With no remote on a connected forge, the only connection of that kind is used.
func forgeCLITarget(cli, kind, repo, remote, dir string, conns map[string]secrets.GitEntry) (forgeTarget, bool) {
	none := forgeTarget{}
	find := func(host string) (string, bool) {
		return forgehost.Find(conns, host, func(secrets.GitEntry) bool { return true })
	}
	lookup := func(hostport string) (forgeSite, error) {
		key, ok := find(hostport)
		if !ok {
			return forgeSite{}, nil
		}
		return forgeSite{key: key, kind: conns[key].Kind, base: conns[key].BaseURL}, nil
	}
	// match is the connected forge an URL is on (none for no forge) and whether it is of kind.
	match := func(u string) (forgeTarget, bool) {
		site, h, path, err := forgeOriginMatchIn(u, lookup)
		if err != nil || path == "" {
			return none, false
		}
		return forgeTarget{key: site.key, host: h}, site.kind == kind
	}
	switch cli {
	case "glab":
		// glab's -R takes a URL, an SSH remote, or [HOST/]GROUP/.../NAME. OWNER/NAME (two
		// segments) is always a project on the default host; from three segments on glab reads
		// the first as a host when it is gitlab.com, the default host or a host of its config
		// (glrepo matchFullNameHost). The config here lists the target alone, so any other first
		// segment is a group on the target found below. A host-qualified name is not stripped of
		// a sub-path by glab, so only its host is matched.
		if strings.Contains(repo, "://") || strings.HasPrefix(repo, "git@") {
			return match(repo)
		}
		if parts := strings.Split(repo, "/"); len(parts) >= 3 {
			first := strings.ToLower(parts[0])
			if key, connected := find(first); connected {
				return forgeTarget{key: key, host: first}, conns[key].Kind == kind
			}
			if first == "gitlab.com" {
				return none, false
			}
		}
	case "tea":
		// tea's --repo is a local directory or an OWNER/NAME slug, and its --remote names a remote
		// of that directory.
		if st, err := os.Stat(repo); repo != "" && err == nil && st.IsDir() {
			dir = repo
		}
		// tea reads the raw URLs (`git config --get-all`, no insteadOf) and takes the repository
		// from the first one a login matches, testing an https URL by a plain string prefix of the
		// login's URL: https://h/tea-old/o/r passes for a login at https://h/tea. So a remote is
		// on a forge only when every URL of it is, and a URL that passes that prefix test without
		// matching the connection leaves the answer open.
		remotes := teaRemoteURLs(dir)
		on := func(urls []string) (forgeTarget, bool, bool) { // target, of kind, unambiguous
			hosts := map[forgeTarget]bool{}
			stray := false
			for _, u := range urls {
				h, ok := match(u)
				if h == none {
					stray = true
					for _, e := range conns {
						if e.Kind == kind && strings.HasPrefix(u, e.BaseURL) {
							return none, false, false
						}
					}
					continue
				}
				hosts[h] = ok
			}
			for h, ok := range hosts {
				return h, ok, len(hosts) == 1 && !stray
			}
			return none, false, true
		}
		named := remote != ""
		if !named {
			remote = teaDefaultRemote()
			named = remote != ""
		}
		if !named {
			remote = teaRemote(dir, remotes)
		}
		if remote != "" {
			urls, ok := remotes[remote]
			if !ok {
				return none, false
			}
			h, ok, one := on(urls)
			if !one {
				return none, false
			}
			if h != none || named {
				return h, ok
			}
			for _, urls := range remotes {
				if h, _, one := on(urls); h != none || !one {
					return none, false
				}
			}
		} else if len(remotes) > 1 {
			// tea takes any one of them: only one server for every remote is certain.
			hosts := map[forgeTarget]bool{}
			for _, urls := range remotes {
				h, ok, one := on(urls)
				if !one {
					return none, false
				}
				hosts[h] = ok
			}
			if len(hosts) > 1 {
				return none, false
			}
			for h, ok := range hosts {
				if h != none {
					return h, ok
				}
			}
		}
		return forgeOnlyConnection(kind, conns)
	}
	remotes := gitRemoteURLs(dir)
	if h, ok := match(remotes["origin"]); h != none {
		return h, ok
	}
	onForge := map[string]string{} // store key -> the remotes' spelling of it
	for _, u := range remotes {
		h, _ := match(u)
		if h == none {
			continue
		}
		// glab sees only the remotes spelled like the host it is given: of several spellings the
		// connection's own, else the first by name.
		if cur, ok := onForge[h.key]; !ok || cur != h.key && (h.host == h.key || h.host < cur) {
			onForge[h.key] = h.host
		}
	}
	if len(onForge) > 1 {
		return none, false
	}
	for key, host := range onForge {
		return forgeTarget{key: key, host: host}, conns[key].Kind == kind
	}
	return forgeOnlyConnection(kind, conns)
}

// forgeOnlyConnection is the one connection of kind, if there is exactly one.
func forgeOnlyConnection(kind string, conns map[string]secrets.GitEntry) (forgeTarget, bool) {
	host := ""
	for h, e := range conns {
		if e.Kind == kind {
			if host != "" {
				return forgeTarget{}, false
			}
			host = h
		}
	}
	return forgeTarget{key: host, host: host}, host != ""
}

// teaRemote is the remote tea 0.16 picks when none is named (modules/context/context_repo.go):
// with one remote, that one; with more, the remote main, master or trunk tracks (the first of
// them with a remote or merge key decides, even with no remote set; tea reads only those two
// keys, and the last of a repeated key), else upstream, else origin. "" means none of these: tea
// then takes any of them.
func teaRemote(dir string, remotes map[string][]string) string {
	if len(remotes) == 1 {
		for n := range remotes {
			return n
		}
	}
	if len(remotes) < 2 {
		return ""
	}
	type branch struct{ remote string }
	branches := map[string]*branch{}
	out, _ := Run(dir, "config", "--get-regexp", `^branch\..*\.(remote|merge)$`)
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		key, val, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || !strings.HasPrefix(key, "branch.") {
			continue
		}
		name, field := strings.TrimPrefix(key, "branch."), ""
		switch {
		case strings.HasSuffix(name, ".remote"):
			name, field = strings.TrimSuffix(name, ".remote"), "remote"
		case strings.HasSuffix(name, ".merge"):
			name, field = strings.TrimSuffix(name, ".merge"), "merge"
		default:
			continue
		}
		b := branches[name]
		if b == nil {
			b = &branch{}
			branches[name] = b
		}
		if field == "remote" {
			b.remote = val
		}
	}
	for _, n := range []string{"main", "master", "trunk"} {
		if b, ok := branches[n]; ok {
			if b.remote != "" {
				return b.remote
			}
			break
		}
	}
	for _, n := range []string{"upstream", "origin"} {
		if _, ok := remotes[n]; ok {
			return n
		}
	}
	return ""
}

// teaRemoteURLs is every remote's URLs as tea 0.16 reads them: the names from `git remote`, the
// raw values of remote.<name>.url, insteadOf not applied.
func teaRemoteURLs(dir string) map[string][]string {
	m := map[string][]string{}
	out, err := Run(dir, "remote")
	if err != nil {
		return m
	}
	for _, name := range strings.Fields(out) {
		urls, _ := Run(dir, "config", "--get-all", "remote."+name+".url")
		var l []string
		for _, u := range strings.Split(strings.TrimSpace(urls), "\n") {
			if u = strings.TrimSpace(u); u != "" {
				l = append(l, u)
			}
		}
		m[name] = l
	}
	return m
}

// teaDefaultRemote is the remote tea's preferences name for every command
// (preferences.flag_defaults.remote) in the config tea reads: config.yml, or the legacy tea.yml
// when there is no config.yml.
func teaDefaultRemote() string {
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(os.Getenv("HOME"), ".config")
	}
	b, err := os.ReadFile(filepath.Join(cfg, "tea", "config.yml"))
	if os.IsNotExist(err) {
		b, err = os.ReadFile(filepath.Join(os.Getenv("HOME"), ".tea", "tea.yml"))
	}
	if err != nil {
		return ""
	}
	var c struct {
		Preferences struct {
			FlagDefaults struct {
				Remote string `yaml:"remote"`
			} `yaml:"flag_defaults"`
		} `yaml:"preferences"`
	}
	if yaml.Unmarshal(b, &c) != nil {
		return ""
	}
	return c.Preferences.FlagDefaults.Remote
}

// gitRemoteURLs is the fetch URL of every remote of the repository at dir, by name, as git and
// glab resolve it (url.<base>.insteadOf applied, which `git config` would not do); empty outside
// a repository.
func gitRemoteURLs(dir string) map[string]string {
	m := map[string]string{}
	out, err := Run(dir, "remote", "-v")
	if err != nil {
		return m
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 3 && f[2] == "(fetch)" {
			m[f[0]] = f[1]
		}
	}
	return m
}

// forgeCLIHasOwnLogin reports a login of the member's own in any configuration file the CLI
// could read (`glab auth login`, `tea login add`), or one that cannot be read as YAML. Every
// candidate counts, not only the one the CLI picks: a miss puts the workspace's token next to
// the member's login, so when in doubt this answers true.
func forgeCLIHasOwnLogin(cli string) bool {
	home := os.Getenv("HOME")
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	var files []string
	has := glabConfigHasCredential
	switch cli {
	case "glab":
		files = []string{filepath.Join(home, ".config", "glab-cli", "config.yml"), filepath.Join(cfg, "glab-cli", "config.yml")}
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
	case "tea":
		files = []string{filepath.Join(cfg, "tea", "config.yml"), filepath.Join(home, ".tea", "tea.yml")}
		has = teaConfigHasLogin
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if os.IsNotExist(err) {
			continue
		}
		var doc any
		if err != nil || yaml.Unmarshal(b, &doc) != nil || has(doc) {
			return true
		}
	}
	return false
}

// glabCredentialKeys are the keys under which glab keeps a credential: a value, or a mapping such
// as {valueFromCommand: …} that produces one.
var glabCredentialKeys = map[string]bool{"token": true, "job_token": true, "oauth2_refresh_token": true, "oauth2_access_token": true}

// glabConfigHasCredential reports a credential anywhere in a parsed glab config: a credential key
// with a non-empty value, a token kept in the keyring, a value taken from a command or a
// variable, or any custom header (a header given as a plain value can authenticate as well).
func glabConfigHasCredential(doc any) bool {
	switch v := doc.(type) {
	case map[string]any:
		for k, x := range v {
			switch {
			case glabCredentialKeys[k] && yamlSet(x):
				return true
			case k == "use_keyring" && (x == true || strings.EqualFold(fmt.Sprint(x), "true")):
				return true
			case k == "valueFromCommand" || k == "valueFromEnv":
				return true
			case k == "custom_headers":
				if l, ok := x.([]any); (ok && len(l) > 0) || (!ok && yamlSet(x)) {
					return true
				}
			case glabConfigHasCredential(x):
				return true
			}
		}
	case []any:
		for _, x := range v {
			if glabConfigHasCredential(x) {
				return true
			}
		}
	}
	return false
}

// teaConfigHasLogin reports any login in a parsed tea config. tea always prefers its environment
// login to the ones in its config, so with one there the member's own setup is used instead.
func teaConfigHasLogin(doc any) bool {
	m, ok := doc.(map[string]any)
	if !ok {
		return doc != nil // a config that is not a mapping cannot be told apart from a login
	}
	logins, present := m["logins"]
	if !present || logins == nil {
		return false
	}
	l, ok := logins.([]any)
	return !ok || len(l) > 0
}

// yamlSet reports a YAML value that holds something: not null, not an empty string.
func yamlSet(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(x) != ""
	}
	return true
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

// glabBasePathRe is a sub-path glab can be given as part of its API host: glab joins that host
// into the API URL as text, so an escape or a reserved character there would reach the server as
// something else (an encoded `?` as a query) and carry the token to another path.
var glabBasePathRe = regexp.MustCompile(`^[A-Za-z0-9._~/-]*$`)

// glabConfigDir is the configuration directory glab runs on for host: a config.yml whose hosts
// list that one host, so glab trusts its environment token for it alone. A GitLab under a
// sub-path also gets its API host there, which glab has no variable for: GITLAB_HOST with a path
// reaches the API but no longer matches the repository's remote. The file holds no credential;
// the token stays in the environment. One directory per base URL, so a command started while the
// connection moves to another path never pairs one base's token with the other's config.
func glabConfigDir(host, base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	sub := strings.Trim(u.EscapedPath(), "/")
	if u.RawQuery != "" || u.Fragment != "" || !glabBasePathRe.MatchString(sub) || strings.Contains("/"+sub+"/", "/../") || strings.Contains("/"+sub+"/", "/./") {
		return "", fmt.Errorf("glab cannot be given the base path %q", u.EscapedPath())
	}
	want := "hosts:\n  " + strconv.Quote(host) + ":\n    api_protocol: https\n"
	if sub != "" {
		want += "    api_host: " + strconv.Quote(host+"/"+sub) + "\n"
	}
	want += "check_update: false\n"
	sum := sha256.Sum256([]byte(base))
	name := strings.NewReplacer(":", "_", "[", "", "]", "").Replace(host) + "-" + hex.EncodeToString(sum[:])
	dir := filepath.Join(paths.AgentStateDir(), "forge-glab", name)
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
