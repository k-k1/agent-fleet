package gitx

import (
	"cmp"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// Forges are the git providers a member connects with a base URL and a personal access token:
// GitLab (gitlab.com or self-managed) and Gitea / Forgejo. Unlike github.com and bitbucket.org
// their host says nothing about what they are, so the kind is recorded with the connection and
// every API call is built from the stored base URL. The credential key is still git's `host=`
// (host[:port]), which is why two forges on one host are out of scope. That key is spelled one way
// (forgehost.Canon) and looked up in any (ForgeKeyIn): git asks with the host as the remote has it,
// its port as a number (measured: "host:08443" asks for "host:8443"), and a store from before the
// key was spelled can hold "host:08443".

const (
	ForgeGitLab = "gitlab"
	ForgeGitea  = "gitea" // Forgejo speaks the same API

	GitLabComURL = "https://gitlab.com"
)

// ValidForgeKind reports whether kind names a forge this Agent can connect.
func ValidForgeKind(kind string) bool { return kind == ForgeGitLab || kind == ForgeGitea }

var (
	ErrForgeUnauthorized = errors.New("token rejected (check the token and its scopes)")
	ErrForgeNotConnected = errors.New("not connected")
)

// ParseForgeBaseURL normalises a member-typed base URL and returns it with the credential key
// it is stored under (forgehost.Canon: lower-case host, port only when not 443). Only https is accepted:
// the token rides on every git request. Userinfo, a query or a fragment are refused rather than
// dropped, because a URL that silently loses parts is not the one the member checked.
func ParseForgeBaseURL(kind, raw string) (base, host string, err error) {
	if !ValidForgeKind(kind) {
		return "", "", fmt.Errorf("unknown kind %q", kind)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if kind != ForgeGitLab {
			return "", "", errors.New("base URL is required")
		}
		raw = GitLabComURL
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("base URL: %v", err)
	}
	if u.Scheme != "https" {
		return "", "", errors.New("base URL must start with https://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", "", errors.New("base URL must not carry a user, a query or a fragment")
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", "", errors.New("base URL has no host")
	}
	port := u.Port()
	if port != "" {
		if n, perr := strconv.Atoi(port); perr != nil || n < 1 || n > 65535 {
			return "", "", errors.New("base URL has a bad port")
		}
	}
	if !forgehost.Valid(u.Host) {
		return "", "", errors.New("base URL's host is not an IPv6 address, or has a zone")
	}
	host = forgehost.Canon(u.Host)
	p := strings.TrimRight(u.EscapedPath(), "/")
	if !ValidForgeBasePath(p) {
		return "", "", errors.New("base URL path must not contain empty, . or .. segments, or an encoded slash, backslash or dot")
	}
	return "https://" + host + p, host, nil
}

// ValidForgeBasePath reports whether p, an escaped URL path ("" or "/a/b"), is a base path the
// origin match, the PR links and the Console all read the same way: segments of URL path
// characters, none empty, "." or "..", and no encoded slash, backslash or dot, which a server
// or a browser may decode into another path than the one checked. The Console's forgePRURL
// accepts the same segments.
func ValidForgeBasePath(p string) bool {
	if p == "" {
		return true
	}
	if !strings.HasPrefix(p, "/") {
		return false
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." || !forgePathSeg.MatchString(seg) {
			return false
		}
	}
	return true
}

var forgePathSeg = regexp.MustCompile(`^(?:[A-Za-z0-9\-._~!$&'()*+,;=:@]|%(?:[01346-9A-Fa-f][0-9A-Fa-f]|2[0-9A-Da-d]|5[0-9ABabD-Fd-f]))+$`)

// forgeAPIBase is where the forge's REST API lives under its base URL.
func forgeAPIBase(e secrets.GitEntry) string {
	if e.Kind == ForgeGitLab {
		return e.BaseURL + "/api/v4"
	}
	return e.BaseURL + "/api/v1"
}

func forgeAuth(req *http.Request, e secrets.GitEntry) {
	if e.Kind == ForgeGitLab {
		req.Header.Set("PRIVATE-TOKEN", e.Token)
	} else {
		req.Header.Set("Authorization", "token "+e.Token)
	}
	req.Header.Set("Accept", "application/json")
}

// ParseCAPEM returns the certificates in a PEM bundle, refusing one that holds none: an empty
// trust list would otherwise look like a saved certificate and fail every call later.
func ParseCAPEM(p string) ([]*x509.Certificate, error) {
	rest := []byte(p)
	var out []*x509.Certificate
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, fmt.Errorf("certificate: %v", err)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, errors.New("no PEM certificate found")
	}
	return out, nil
}

// forgeClient is an HTTP client that trusts the system roots plus the connection's own
// certificate, keeps the environment's proxy, and follows only same-origin read-only redirects
// (the token header must never reach another host).
func forgeClient(caPEM string, timeout time.Duration) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if caPEM != "" {
		certs, err := ParseCAPEM(caPEM)
		if err != nil {
			return nil, err
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		for _, c := range certs {
			pool.AddCert(c)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &http.Client{Timeout: timeout, Transport: tr, CheckRedirect: redirectpolicy.SameOriginReadOnly}, nil
}

// IsCertUntrusted reports whether err is a TLS verification failure a trusted certificate would
// fix (unknown authority), as opposed to a hostname mismatch or an expired certificate, which
// trusting the presented chain must not paper over.
func IsCertUntrusted(err error) bool {
	var ua x509.UnknownAuthorityError
	if errors.As(err, &ua) {
		return true
	}
	var ve *tls.CertificateVerificationError
	if errors.As(err, &ve) {
		return errors.As(ve.Err, &ua)
	}
	return false
}

// forgeGet GETs apiPath (relative to the API base, may carry a query) and returns the body and
// headers. 401 maps to ErrForgeUnauthorized so callers can say "reconnect".
func forgeGet(client *http.Client, e secrets.GitEntry, apiPath string) ([]byte, http.Header, error) {
	req, err := http.NewRequest("GET", forgeAPIBase(e)+apiPath, nil)
	if err != nil {
		return nil, nil, err
	}
	forgeAuth(req, e)
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, nil, ErrForgeUnauthorized
	case resp.StatusCode != http.StatusOK:
		msg := strings.TrimSpace(string(b))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, nil, fmt.Errorf("%s %d: %s", e.Kind, resp.StatusCode, msg)
	}
	return b, resp.Header, nil
}

// ForgeAccount returns the token owner's login and the email commits should carry. GitLab's
// commit_email is the address the member picked for commits; email is the fallback.
func ForgeAccount(e secrets.GitEntry) (login, email string, err error) {
	client, err := forgeClient(e.CAPEM, 15*time.Second)
	if err != nil {
		return "", "", err
	}
	b, _, err := forgeGet(client, e, "/user")
	if err != nil {
		return "", "", err
	}
	var u struct {
		Username    string `json:"username"` // GitLab
		Login       string `json:"login"`    // Gitea
		CommitEmail string `json:"commit_email"`
		Email       string `json:"email"`
		PublicEmail string `json:"public_email"`
	}
	if err := json.Unmarshal(b, &u); err != nil {
		return "", "", fmt.Errorf("%s /user: %v", e.Kind, err)
	}
	login = firstNonEmpty(u.Username, u.Login)
	if login == "" {
		return "", "", fmt.Errorf("%s /user named no account (is %s the API's base URL?)", e.Kind, e.BaseURL)
	}
	return login, firstNonEmpty(u.CommitEmail, u.Email, u.PublicEmail), nil
}

// forgeMaxPages caps pagination the way the GitHub and Bitbucket lists do.
const forgeMaxPages = 10

func forgeListRepos(e secrets.GitEntry) ([]remoteRepo, error) {
	client, err := forgeClient(e.CAPEM, 20*time.Second)
	if err != nil {
		return nil, err
	}
	out := []remoteRepo{}
	for page := 1; page <= forgeMaxPages; page++ {
		var q string
		if e.Kind == ForgeGitLab {
			q = "/projects?membership=true&archived=false&order_by=last_activity_at&sort=desc&per_page=100&page=" + strconv.Itoa(page)
		} else {
			q = "/user/repos?limit=50&page=" + strconv.Itoa(page)
		}
		b, h, err := forgeGet(client, e, q)
		if err != nil {
			return nil, err
		}
		var n int
		if e.Kind == ForgeGitLab {
			var ps []struct {
				Path           string `json:"path_with_namespace"`
				HTTPURL        string `json:"http_url_to_repo"`
				Visibility     string `json:"visibility"`
				LastActivityAt string `json:"last_activity_at"`
			}
			if err := json.Unmarshal(b, &ps); err != nil {
				return nil, fmt.Errorf("gitlab projects: %v", err)
			}
			for _, p := range ps {
				out = append(out, remoteRepo{FullName: p.Path, CloneURL: forgeCloneURL(e, p.Path, p.HTTPURL), Private: p.Visibility != "public", UpdatedAt: p.LastActivityAt})
			}
			n = len(ps)
			if h.Get("X-Next-Page") == "" {
				break
			}
		} else {
			var rs []struct {
				FullName  string `json:"full_name"`
				CloneURL  string `json:"clone_url"`
				Private   bool   `json:"private"`
				UpdatedAt string `json:"updated_at"`
			}
			if err := json.Unmarshal(b, &rs); err != nil {
				return nil, fmt.Errorf("gitea repos: %v", err)
			}
			for _, r := range rs {
				out = append(out, remoteRepo{FullName: r.FullName, CloneURL: forgeCloneURL(e, r.FullName, r.CloneURL), Private: r.Private, UpdatedAt: r.UpdatedAt})
			}
			n = len(rs)
		}
		if n == 0 {
			break
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return parseISOUnix(out[i].UpdatedAt) > parseISOUnix(out[j].UpdatedAt) })
	return out, nil
}

// forgeCloneURL is the clone URL the picker offers: built from the base URL the member
// connected and verified, not taken from the server. A server behind a proxy that reports the
// wrong scheme or host answers with http:// or an internal name (measured on Gitea 28.4 behind
// a TLS proxy without X-Forwarded-Proto: "http://…"), and cloning that would send the token in
// the clear or to a host the credential is not stored for. The server's value is kept only
// for a path the base cannot express.
func forgeCloneURL(e secrets.GitEntry, fullName, served string) string {
	if ValidForgeRepo(e.Kind, fullName) {
		return e.BaseURL + "/" + fullName + ".git"
	}
	return served
}

// forgeRepoSegRe is one path segment of a forge repository; the whole path is concatenated into
// an API URL, so anything path- or query-shaped is refused before it gets there.
var forgeRepoSegRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ValidForgeRepo reports whether repo is a repository path of kind: owner/name on Gitea,
// group[/subgroup…]/name on GitLab (whose groups nest up to 20 levels).
func ValidForgeRepo(kind, repo string) bool {
	segs := strings.Split(repo, "/")
	max := 2
	if kind == ForgeGitLab {
		max = 21
	}
	if len(segs) < 2 || len(segs) > max {
		return false
	}
	for _, s := range segs {
		if !forgeRepoSegRe.MatchString(s) || s == "." || s == ".." {
			return false
		}
	}
	return true
}

func forgeListBranches(e secrets.GitEntry, repo string) ([]remoteBranch, string, error) {
	if !ValidForgeRepo(e.Kind, repo) {
		return nil, "", errors.New("bad repository path")
	}
	client, err := forgeClient(e.CAPEM, 20*time.Second)
	if err != nil {
		return nil, "", err
	}
	out := []remoteBranch{}
	def := ""
	if e.Kind == ForgeGitLab {
		// GitLab names a project by its URL-encoded full path (slashes included).
		id := url.PathEscape(repo)
		for page := 1; page <= forgeMaxPages; page++ {
			b, h, err := forgeGet(client, e, "/projects/"+id+"/repository/branches?per_page=100&page="+strconv.Itoa(page))
			if err != nil {
				return nil, "", err
			}
			var bs []struct {
				Name    string `json:"name"`
				Default bool   `json:"default"`
				Commit  struct {
					CommittedDate string `json:"committed_date"`
					Title         string `json:"title"`
				} `json:"commit"`
			}
			if err := json.Unmarshal(b, &bs); err != nil {
				return nil, "", fmt.Errorf("gitlab branches: %v", err)
			}
			for _, x := range bs {
				if x.Default {
					def = x.Name
				}
				out = append(out, remoteBranch{Name: x.Name, Unix: parseISOUnix(x.Commit.CommittedDate), Date: x.Commit.CommittedDate, Subject: x.Commit.Title, Default: x.Default})
			}
			if len(bs) == 0 || h.Get("X-Next-Page") == "" {
				break
			}
		}
	} else {
		owner, name, _ := splitRepo(repo)
		rp := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
		if b, _, err := forgeGet(client, e, rp); err == nil {
			var r struct {
				DefaultBranch string `json:"default_branch"`
			}
			if json.Unmarshal(b, &r) == nil {
				def = r.DefaultBranch
			}
		} else {
			return nil, "", err
		}
		for page := 1; page <= forgeMaxPages; page++ {
			b, _, err := forgeGet(client, e, rp+"/branches?limit=50&page="+strconv.Itoa(page))
			if err != nil {
				return nil, "", err
			}
			var bs []struct {
				Name   string `json:"name"`
				Commit struct {
					Timestamp string `json:"timestamp"`
					Message   string `json:"message"`
				} `json:"commit"`
			}
			if err := json.Unmarshal(b, &bs); err != nil {
				return nil, "", fmt.Errorf("gitea branches: %v", err)
			}
			for _, x := range bs {
				out = append(out, remoteBranch{Name: x.Name, Unix: parseISOUnix(x.Commit.Timestamp), Date: x.Commit.Timestamp, Subject: FirstLine(x.Commit.Message), Default: x.Name == def})
			}
			if len(bs) < 50 {
				break
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Default != out[j].Default {
			return out[i].Default
		}
		return out[i].Unix > out[j].Unix
	})
	return out, def, nil
}

// --- Certificate trust (TOFU) ---------------------------------------------------

// ForgeCert describes one certificate of the chain a server presented.
type ForgeCert struct {
	Subject    string `json:"subject"`
	Issuer     string `json:"issuer"`
	SHA256     string `json:"sha256"`
	NotAfter   string `json:"not_after"`
	SelfSigned bool   `json:"self_signed"`
}

// ForgeCertProbe is what the Console shows before the member trusts a server: whether the
// system already trusts it, the chain, and the certificate that would be pinned.
type ForgeCertProbe struct {
	BaseURL      string      `json:"base_url"`
	Host         string      `json:"host"`
	Trusted      bool        `json:"trusted"`
	Chain        []ForgeCert `json:"chain"`
	AnchorPEM    string      `json:"anchor_pem,omitempty"`
	AnchorSHA256 string      `json:"anchor_sha256,omitempty"`
}

func certSHA256(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// CertFingerprint is the SHA-256 fingerprint of the first certificate in a PEM bundle, in the
// form the probe reports, so the Console can show what was saved.
func CertFingerprint(p string) string {
	certs, err := ParseCAPEM(p)
	if err != nil {
		return ""
	}
	return certSHA256(certs[0])
}

// ProbeForgeCert connects to baseURL without verifying, records the chain the server presents,
// and proposes its top certificate as the anchor to pin. The proposal is offered only when that
// anchor would actually make the chain verify for this host name: trusting it must never accept
// a name mismatch or an expired certificate, which is the difference from turning verification
// off.
func ProbeForgeCert(kind, rawBase string) (ForgeCertProbe, error) {
	return probeForgeCert(kind, rawBase, nil)
}

func probeForgeCert(kind, rawBase string, roots *x509.CertPool) (ForgeCertProbe, error) {
	base, host, err := ParseForgeBaseURL(kind, rawBase)
	if err != nil {
		return ForgeCertProbe{}, err
	}
	var peer []*x509.Certificate
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{
		// Verification is done below by hand against an explicit pool; this connection only
		// collects the chain and sends nothing secret.
		InsecureSkipVerify: true, //nolint:gosec
		MinVersion:         tls.VersionTLS12,
		VerifyConnection: func(cs tls.ConnectionState) error {
			peer = cs.PeerCertificates
			return nil
		},
	}
	client := &http.Client{Timeout: 15 * time.Second, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(base + "/")
	if err != nil && len(peer) == 0 {
		return ForgeCertProbe{}, err
	}
	if resp != nil {
		resp.Body.Close()
	}
	if len(peer) == 0 {
		return ForgeCertProbe{}, errors.New("the server presented no certificate")
	}
	out := ForgeCertProbe{BaseURL: base, Host: host}
	for _, c := range peer {
		out.Chain = append(out.Chain, ForgeCert{
			Subject: c.Subject.String(), Issuer: c.Issuer.String(), SHA256: certSHA256(c),
			NotAfter: c.NotAfter.UTC().Format(time.RFC3339), SelfSigned: c.CheckSignatureFrom(c) == nil,
		})
	}
	name := hostOnly(host)
	inter := x509.NewCertPool()
	for _, c := range peer[1:] {
		inter.AddCert(c)
	}
	sys := roots
	if sys == nil {
		if sys, err = x509.SystemCertPool(); err != nil || sys == nil {
			sys = x509.NewCertPool()
		}
	}
	if _, err := peer[0].Verify(x509.VerifyOptions{DNSName: name, Roots: sys, Intermediates: inter}); err == nil {
		out.Trusted = true
		return out, nil
	}
	anchor := peer[len(peer)-1]
	pin := x509.NewCertPool()
	pin.AddCert(anchor)
	if _, err := peer[0].Verify(x509.VerifyOptions{DNSName: name, Roots: pin, Intermediates: inter}); err != nil {
		return out, fmt.Errorf("the server's certificate cannot be trusted even when pinned: %v", err)
	}
	out.AnchorPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: anchor.Raw}))
	out.AnchorSHA256 = certSHA256(anchor)
	return out, nil
}

func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.Trim(hostport, "[]")
}

// --- git's view of the certificate -------------------------------------------

// forgeCADir holds one PEM per forge host for git's http.<url>.sslCAInfo. The store is the
// source of truth; SyncForgeCAFiles rewrites these from it.
func forgeCADir() string { return filepath.Join(paths.AgentStateDir(), "forge-ca") }

func forgeCAFile(host string) string {
	safe := strings.NewReplacer(":", "_", "[", "", "]", "").Replace(host)
	return filepath.Join(forgeCADir(), safe+".pem")
}

// gitURLKey is the http.<url>.* key git matches against: the base URL with a trailing slash, so
// a sub-path base does not also match a sibling path that merely shares its prefix.
func gitURLKey(base string) string { return "http." + base + "/.sslCAInfo" }

// ApplyForgeCA writes the connection's certificate where git reads it and points git at it, or
// removes both when the connection trusts the system roots only.
func ApplyForgeCA(host string, e secrets.GitEntry) error {
	key := gitURLKey(e.BaseURL)
	if e.CAPEM == "" {
		_ = Cmd("", "config", "--global", "--unset-all", key).Run()
		_ = os.Remove(forgeCAFile(host))
		return nil
	}
	if err := os.MkdirAll(forgeCADir(), 0o700); err != nil {
		return err
	}
	f := forgeCAFile(host)
	if err := os.WriteFile(f, []byte(e.CAPEM), 0o600); err != nil {
		return err
	}
	if out, err := Combined("", "config", "--global", key, f); err != nil {
		return fmt.Errorf("git config %s: %v: %s", key, err, out)
	}
	return nil
}

// RemoveForgeCA undoes ApplyForgeCA for a disconnected forge.
func RemoveForgeCA(host string, e secrets.GitEntry) {
	if e.BaseURL != "" {
		_ = Cmd("", "config", "--global", "--unset-all", gitURLKey(e.BaseURL)).Run()
	}
	_ = os.Remove(forgeCAFile(host))
}

// SyncForgeCAFiles rewrites every forge's certificate file from the store: the state directory
// can be emptied (a moved volume) while ~/.gitconfig still points at the file, and git would
// then fail every fetch with "error setting certificate file".
func SyncForgeCAFiles() {
	s, err := secrets.Load()
	if err != nil {
		return
	}
	for host, e := range s.Git {
		if e.Kind != "" && e.CAPEM != "" {
			_ = ApplyForgeCA(host, e)
		}
	}
	forgeKindsReset()
}

// --- provider kind by host ------------------------------------------------------

var forgeKinds struct {
	sync.Mutex
	loaded bool
	m      map[string]forgeSite // host[:port] -> what is connected there
}

// forgeSite is the part of a forge connection that names it: no token, so the cache holds
// nothing secret between store reads. key is what it is stored under, fp forgeFingerprint of the
// entry.
type forgeSite struct{ key, kind, base, fp string }

// forgeFingerprint identifies one saved state of a forge connection: it changes when its kind,
// base URL, token or CA does, and with nothing else. A one-way digest, so holding it in memory
// keeps no credential.
func forgeFingerprint(e secrets.GitEntry) string {
	sum := sha256.Sum256([]byte(e.Kind + "\x00" + e.BaseURL + "\x00" + e.Token + "\x00" + e.CAPEM))
	return hex.EncodeToString(sum[:12])
}

// ForgeFingerprint identifies the forge connection at host as it stands, "" when none: its
// version in this process (forgeVersions) and forgeFingerprint of what is stored. A cache of that
// host's answers made under one identity is stale under another; a change to another host's
// connection leaves it alone. The version is what tells a reconnection with the same settings
// from the connection removed before it, whose answers and holds must not come back.
func ForgeFingerprint(host string) string {
	site := forgeSiteOf(host)
	if site.kind == "" {
		return ""
	}
	return forgeIdentity(host, site.fp)
}

func forgeIdentity(host, fp string) string {
	forgeVersions.Lock()
	v := forgeVersions.m[forgehost.Canon(host)]
	forgeVersions.Unlock()
	return strconv.FormatUint(v, 10) + ":" + fp
}

// forgeVersions counts, per host (forgehost.Canon: a save can move a connection from another
// spelling of its key), the saves and removals of its forge connection in this process (the only
// writer of forge entries).
var forgeVersions struct {
	sync.Mutex
	m map[string]uint64
}

// ForgeConnChanged records that the forge connection at host was saved or removed: its identity
// (ForgeFingerprint) moves even when the new settings equal an earlier one's, and every host's
// origins are matched again (ForgeGeneration).
func ForgeConnChanged(host string) {
	forgeVersions.Lock()
	if forgeVersions.m == nil {
		forgeVersions.m = map[string]uint64{}
	}
	forgeVersions.m[forgehost.Canon(host)]++
	forgeVersions.Unlock()
	forgeKindsReset()
}

// forgeKindsReset makes the next lookup reread the store; called whenever a forge connection
// is saved or removed in this process (the only writer of forge entries).
func forgeKindsReset() {
	forgeKinds.Lock()
	defer forgeKinds.Unlock()
	forgeKindsDropLocked()
}

// forgeKindsDropLocked drops the cache and moves the generation as one step of the caller's lock on
// forgeKinds: whoever reads the new connection through the cache must see the new generation.
func forgeKindsDropLocked() {
	forgeGen.Add(1)
	forgeKinds.loaded = false
}

// forgeGen counts forge connection changes in this process.
var forgeGen atomic.Uint64

// ForgeGeneration changes whenever a forge connection is saved or removed. A cache of origin
// classifications that records it is stale once it moves: any change can make an origin a
// forge's, or no longer one. Per-host answers compare ForgeFingerprint instead.
func ForgeGeneration() uint64 { return forgeGen.Load() }

// ForgeKindsChanged is forgeKindsReset for the connection handlers outside this package.
func ForgeKindsChanged() { forgeKindsReset() }

// forgeKindOf is the recorded kind of the forge connected at hostport, "" when none.
func forgeKindOf(hostport string) string { return forgeSiteOf(hostport).kind }

// forgeSiteOf is the forge connected at hostport, zero when none.
func forgeSiteOf(hostport string) forgeSite {
	site, _ := forgeSiteOrErr(hostport)
	return site
}

// forgeSiteOrErr is forgeSiteOf with the store's error: a store that cannot be read just now
// says nothing about the connection.
func forgeSiteOrErr(hostport string) (forgeSite, error) {
	forgeKinds.Lock()
	defer forgeKinds.Unlock()
	if !forgeKinds.loaded {
		s, err := secrets.Load()
		if err != nil {
			return forgeSite{}, err // try again next time: a store held by a writer is not "no forges"
		}
		m := map[string]forgeSite{}
		for h, e := range s.Git {
			if e.Kind != "" && e.BaseURL != "" {
				m[h] = forgeSite{key: h, kind: e.Kind, base: e.BaseURL, fp: forgeFingerprint(e)}
			}
		}
		forgeKinds.m, forgeKinds.loaded = m, true
	}
	key, _ := forgehost.Find(forgeKinds.m, hostport, func(forgeSite) bool { return true })
	return forgeKinds.m[key], nil
}

// ForgeStoreKey is the key the forge connected at host is stored under, which can be another
// spelling of it, and host's one spelling (forgehost.Canon) when none is connected there or the
// store cannot be read.
func ForgeStoreKey(host string) string { return cmp.Or(forgeSiteOf(host).key, forgehost.Canon(host)) }

// ForgeKeyIn is ForgeStoreKey on a store the caller has read; ok is false when none is connected.
func ForgeKeyIn(s *secrets.Data, host string) (key string, ok bool) {
	return forgehost.Find(s.Git, host, func(e secrets.GitEntry) bool { return e.Kind != "" && e.BaseURL != "" })
}

// ForgeConnected reports whether a forge is connected at host, however either is spelled.
func ForgeConnected(host string) bool { return forgeKindOf(host) != "" }

// ForgeIdentity is the kind, ForgeFingerprint and web base URL (sub-path included) of the forge
// connected at host, read in one lookup; empty when none is. err is a store that cannot be read
// just now, which is not "not connected".
func ForgeIdentity(host string) (kind, fp, base string, err error) {
	site, err := forgeSiteOrErr(host)
	if err != nil || site.kind == "" {
		return "", "", "", err
	}
	return site.kind, forgeIdentity(host, site.fp), site.base, nil
}

// forgeEntry loads the forge connection of host (ForgeKeyIn).
func forgeEntry(s *secrets.Data, host string) (secrets.GitEntry, bool) {
	key, ok := ForgeKeyIn(s, host)
	return s.Git[key], ok
}
