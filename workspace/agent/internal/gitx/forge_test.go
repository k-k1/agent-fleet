package gitx

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func TestParseForgeBaseURL(t *testing.T) {
	cases := []struct {
		kind, raw, base, host string
		ok                    bool
	}{
		{ForgeGitLab, "", "https://gitlab.com", "gitlab.com", true},
		{ForgeGitLab, "https://GitLab.Example.com/", "https://gitlab.example.com", "gitlab.example.com", true},
		{ForgeGitea, "https://git.example.com:3000/gitea/", "https://git.example.com:3000/gitea", "git.example.com:3000", true},
		{ForgeGitea, "https://git.example.com:443/x", "https://git.example.com/x", "git.example.com", true},
		{ForgeGitea, "https://[::1]:8443", "https://[::1]:8443", "[::1]:8443", true},
		{ForgeGitea, "https://Git.example:08443/Sub", "https://git.example:8443/Sub", "git.example:8443", true},
		{ForgeGitea, "https://git.example:0443", "https://git.example", "git.example", true},
		{ForgeGitea, "https://[2001:DB8:0:0::1]:08443", "https://[2001:db8::1]:8443", "[2001:db8::1]:8443", true},
		{ForgeGitea, "https://[fe80::1%25eth0]:8443", "", "", false},
		{ForgeGitea, "", "", "", false}, // Gitea has no default
		{ForgeGitea, "http://git.example.com", "", "", false},
		{ForgeGitea, "https://u:p@git.example.com", "", "", false},
		{ForgeGitea, "https://git.example.com/?x=1", "", "", false},
		{ForgeGitea, "https://git.example.com/a/../b", "", "", false},
		{ForgeGitea, "https://git.example.com:99999", "", "", false},
		{"github", "https://github.com", "", "", false},
		// Sub-paths the origin match, the links and the Console all read the same way.
		{ForgeGitea, "https://git.example.com/team+git", "https://git.example.com/team+git", "git.example.com", true},
		{ForgeGitea, "https://git.example.com/my forge", "https://git.example.com/my%20forge", "git.example.com", true},
		{ForgeGitea, "https://git.example.com/ギット", "https://git.example.com/%E3%82%AE%E3%83%83%E3%83%88", "git.example.com", true},
		{ForgeGitea, "https://git.example.com/a%2Fb", "", "", false},
		{ForgeGitea, "https://git.example.com/a%2fb", "", "", false},
		{ForgeGitea, "https://git.example.com/a%5Cb", "", "", false},
		{ForgeGitea, "https://git.example.com/%2E%2E/x", "", "", false},
		{ForgeGitea, "https://git.example.com/a%2eb", "", "", false},
	}
	for _, c := range cases {
		base, host, err := ParseForgeBaseURL(c.kind, c.raw)
		if (err == nil) != c.ok || base != c.base || host != c.host {
			t.Errorf("ParseForgeBaseURL(%q, %q) = (%q, %q, %v), want (%q, %q, ok=%v)", c.kind, c.raw, base, host, err, c.base, c.host, c.ok)
		}
	}
}

func TestValidForgeRepo(t *testing.T) {
	cases := []struct {
		kind, repo string
		ok         bool
	}{
		{ForgeGitea, "o/r", true},
		{ForgeGitea, "o/sub/r", false}, // Gitea has no nested owners
		{ForgeGitLab, "group/sub/r", true},
		{ForgeGitLab, "r", false},
		{ForgeGitLab, "g/../r", false},
		{ForgeGitLab, "g/r?x=1", false},
		{ForgeGitLab, "g//r", false},
	}
	for _, c := range cases {
		if got := ValidForgeRepo(c.kind, c.repo); got != c.ok {
			t.Errorf("ValidForgeRepo(%q, %q) = %v, want %v", c.kind, c.repo, got, c.ok)
		}
	}
}

func certPEM(c *x509.Certificate) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
}

// fakeForge serves the slice of the GitLab and Gitea APIs the Agent calls, under a sub-path,
// behind httptest's self-signed certificate: the self-hosted shape (#5793) in one server.
func fakeForge(t *testing.T) *httptest.Server {
	t.Helper()
	write := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux := http.NewServeMux()
	gitlab := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("PRIVATE-TOKEN") != "fake-pat" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	gitea := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "token fake-pat" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /sub/api/v4/user", gitlab(func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"username": "alice", "email": "a@example.com", "commit_email": "commits@example.com"})
	}))
	mux.HandleFunc("GET /sub/api/v4/projects", gitlab(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			w.Header().Set("X-Next-Page", "2")
			write(w, []map[string]any{{"path_with_namespace": "grp/old", "http_url_to_repo": "https://x/grp/old.git", "visibility": "private", "last_activity_at": "2026-01-01T00:00:00Z"}})
			return
		}
		write(w, []map[string]any{{"path_with_namespace": "grp/sub/new", "http_url_to_repo": "https://x/grp/sub/new.git", "visibility": "public", "last_activity_at": "2026-06-01T00:00:00.000Z"}})
	}))
	mux.HandleFunc("GET /sub/api/v4/projects/{id}/repository/branches", gitlab(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.RequestURI, "/projects/grp%2Fsub%2Fnew/") {
			t.Errorf("project id not URL-encoded: %s", r.RequestURI)
		}
		write(w, []map[string]any{
			{"name": "feature", "default": false, "commit": map[string]any{"committed_date": "2026-06-02T00:00:00Z", "title": "f"}},
			{"name": "main", "default": true, "commit": map[string]any{"committed_date": "2026-01-01T00:00:00Z", "title": "m"}},
		})
	}))
	mux.HandleFunc("GET /sub/api/v1/user", gitea(func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"login": "bob", "email": "b@example.com"})
	}))
	mux.HandleFunc("GET /sub/api/v1/user/repos", gitea(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "1" {
			write(w, []any{})
			return
		}
		write(w, []map[string]any{{"full_name": "bob/app", "clone_url": "https://x/sub/bob/app.git", "private": true, "updated_at": "2026-06-01T00:00:00Z"}})
	}))
	mux.HandleFunc("GET /sub/api/v1/repos/bob/app", gitea(func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"default_branch": "trunk"})
	}))
	mux.HandleFunc("GET /sub/api/v1/repos/bob/app/branches", gitea(func(w http.ResponseWriter, _ *http.Request) {
		write(w, []map[string]any{
			{"name": "trunk", "commit": map[string]any{"timestamp": "2026-01-01T00:00:00Z", "message": "first\nbody"}},
			{"name": "topic", "commit": map[string]any{"timestamp": "2026-06-01T00:00:00Z", "message": "second"}},
		})
	}))
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestForgeGitLabAgainstPrivateCA(t *testing.T) {
	srv := fakeForge(t)
	e := secrets.GitEntry{Kind: ForgeGitLab, BaseURL: srv.URL + "/sub", Token: "fake-pat"}

	// Without the pinned certificate the call must fail as "untrusted", the code the Console
	// turns into the trust-this-certificate step.
	if _, _, err := ForgeAccount(e); !IsCertUntrusted(err) {
		t.Fatalf("unpinned: err = %v, want an unknown-authority error", err)
	}
	e.CAPEM = certPEM(srv.Certificate())

	login, email, err := ForgeAccount(e)
	if err != nil || login != "alice" || email != "commits@example.com" {
		t.Fatalf("ForgeAccount = %q, %q, %v", login, email, err)
	}
	repos, err := forgeListRepos(e)
	if err != nil || len(repos) != 2 || repos[0].FullName != "grp/sub/new" || repos[1].FullName != "grp/old" || !repos[1].Private || repos[0].Private {
		t.Fatalf("repos = %+v, %v (want both pages, newest first)", repos, err)
	}
	br, def, err := forgeListBranches(e, "grp/sub/new")
	if err != nil || def != "main" || len(br) != 2 || br[0].Name != "main" || br[1].Name != "feature" {
		t.Fatalf("branches = %+v, %q, %v (want default first)", br, def, err)
	}

	bad := e
	bad.Token = "wrong"
	if _, _, err := ForgeAccount(bad); err != ErrForgeUnauthorized {
		t.Fatalf("wrong token: err = %v, want ErrForgeUnauthorized", err)
	}
}

func TestForgeGitea(t *testing.T) {
	srv := fakeForge(t)
	e := secrets.GitEntry{Kind: ForgeGitea, BaseURL: srv.URL + "/sub", Token: "fake-pat", CAPEM: certPEM(srv.Certificate())}
	login, email, err := ForgeAccount(e)
	if err != nil || login != "bob" || email != "b@example.com" {
		t.Fatalf("ForgeAccount = %q, %q, %v", login, email, err)
	}
	repos, err := forgeListRepos(e)
	if err != nil || len(repos) != 1 || repos[0].FullName != "bob/app" || repos[0].CloneURL != e.BaseURL+"/bob/app.git" {
		t.Fatalf("repos = %+v, %v", repos, err)
	}
	br, def, err := forgeListBranches(e, "bob/app")
	if err != nil || def != "trunk" || len(br) != 2 || br[0].Name != "trunk" || !br[0].Default || br[0].Subject != "first" {
		t.Fatalf("branches = %+v, %q, %v", br, def, err)
	}
}

// The probe offers to pin only a certificate that then verifies for the host name: pinning is
// not turning verification off.
func TestProbeForgeCert(t *testing.T) {
	srv := fakeForge(t)
	want := certSHA256(srv.Certificate())

	p, err := probeForgeCert(ForgeGitea, srv.URL+"/sub", x509.NewCertPool())
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if p.Trusted || p.AnchorSHA256 != want || CertFingerprint(p.AnchorPEM) != want || len(p.Chain) != 1 || !p.Chain[0].SelfSigned {
		t.Fatalf("probe = %+v", p)
	}

	trusted := x509.NewCertPool()
	trusted.AddCert(srv.Certificate())
	if p, err := probeForgeCert(ForgeGitea, srv.URL, trusted); err != nil || !p.Trusted || p.AnchorPEM != "" {
		t.Fatalf("already trusted: %+v, %v", p, err)
	}

	// httptest's certificate names example.com and the loopback IPs, not "localhost".
	other := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	p, err = probeForgeCert(ForgeGitea, other, x509.NewCertPool())
	if err == nil || p.AnchorPEM != "" || len(p.Chain) == 0 {
		t.Fatalf("name mismatch must not be pinnable: %+v, %v", p, err)
	}
}

func TestGitProviderHostUsesRecordedForgeKind(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["code.example.org:3000"] = secrets.GitEntry{Kind: ForgeGitea, BaseURL: "https://code.example.org:3000/gitea", Token: "fake-pat"}
		s.Git["vcs.example.net"] = secrets.GitEntry{Kind: ForgeGitLab, BaseURL: "https://vcs.example.net", Token: "fake-pat"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	forgeKindsReset()
	t.Cleanup(forgeKindsReset)
	cases := []struct{ remote, provider, host string }{
		{"https://code.example.org:3000/gitea/o/r.git", "gitea", "code.example.org"},
		{"https://code.example.org/o/r.git", "code.example.org", "code.example.org"}, // another port: not the connection
		{"https://vcs.example.net/g/s/r.git", "gitlab", "vcs.example.net"},
		{"git@vcs.example.net:g/r.git", "gitlab", "vcs.example.net"},
		{"https://vcs.example.net:443/g/r.git", "gitlab", "vcs.example.net"},
		{"https://github.com/o/r.git", "github", "github.com"},
	}
	for _, c := range cases {
		if p, h := gitProviderHost(c.remote); p != c.provider || h != c.host {
			t.Errorf("gitProviderHost(%q) = (%q, %q), want (%q, %q)", c.remote, p, h, c.provider, c.host)
		}
	}
}

func TestApplyForgeCAPointsGitAtThePinnedFile(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	t.Setenv("HOME", t.TempDir())
	srv := fakeForge(t)
	e := secrets.GitEntry{Kind: ForgeGitea, BaseURL: "https://code.example.org:3000/gitea", CAPEM: certPEM(srv.Certificate())}
	if err := ApplyForgeCA("code.example.org:3000", e); err != nil {
		t.Fatal(err)
	}
	f := gitConfigGlobalGet("http.https://code.example.org:3000/gitea/.sslCAInfo")
	if b, err := os.ReadFile(f); err != nil || string(b) != e.CAPEM {
		t.Fatalf("sslCAInfo = %q: %v", f, err)
	}
	RemoveForgeCA("code.example.org:3000", e)
	if got := gitConfigGlobalGet("http.https://code.example.org:3000/gitea/.sslCAInfo"); got != "" {
		t.Fatalf("still configured: %q", got)
	}
	if _, err := os.Stat(f); !os.IsNotExist(err) {
		t.Fatalf("file left behind: %v", err)
	}
}
