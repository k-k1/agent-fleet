package main

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func forgeReq(t *testing.T, method, host, body string, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/connections/git/"+host, strings.NewReader(body))
	req.SetPathValue("host", host)
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func forgeErrCode(rec *httptest.ResponseRecorder) string {
	var b struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	return b.Error.Code
}

// A Gitea behind a self-signed certificate on a non-standard port and a sub-path: the token is
// checked before anything is stored, an unpinned certificate is reported by its own code, and
// disconnecting it leaves another git connection alone (#5793 acceptance, Agent half).
func TestForgeConnectLifecycle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/gitea/api/v1/user" || r.Header.Get("Authorization") != "token fake-pat" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"login":"bob","email":"b@example.com"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	host := u.Host
	base := srv.URL + "/gitea"
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	body := func(token, caPEM string) string {
		b, _ := json.Marshal(map[string]string{"kind": "gitea", "base_url": base, "token": token, "ca_pem": caPEM})
		return string(b)
	}

	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["github.com"] = secrets.GitEntry{User: "x-access-token", Token: "fake-gh"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if rec := forgeReq(t, "PUT", host, body("fake-pat", ""), handlePutGitConn); forgeErrCode(rec) != "forge_cert_untrusted" {
		t.Fatalf("unpinned: %d %s", rec.Code, rec.Body)
	}
	if rec := forgeReq(t, "PUT", host, body("wrong", ca), handlePutGitConn); forgeErrCode(rec) != "forge_unauthorized" {
		t.Fatalf("wrong token: %d %s", rec.Code, rec.Body)
	}
	if rec := forgeReq(t, "PUT", "other.example:1", body("fake-pat", ca), handlePutGitConn); forgeErrCode(rec) != "bad_host" {
		t.Fatalf("path host != base host: %d %s", rec.Code, rec.Body)
	}
	if rec := forgeReq(t, "PUT", "github.com", `{"kind":"gitlab","base_url":"https://github.com","token":"x"}`, handlePutGitConn); forgeErrCode(rec) != "bad_host" {
		t.Fatalf("forge over github.com: %d %s", rec.Code, rec.Body)
	}
	if s, _ := secrets.Load(); len(s.Git) != 1 {
		t.Fatalf("a refused connect stored something: %+v", s.Git)
	}

	if rec := forgeReq(t, "PUT", host, body("fake-pat", ca), handlePutGitConn); rec.Code != http.StatusOK {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body)
	}
	s, _ := secrets.Load()
	e := s.Git[host]
	if e.Kind != "gitea" || e.BaseURL != base || e.User != "bob" || e.Email != "b@example.com" || e.CAPEM == "" {
		t.Fatalf("entry: %+v", e)
	}
	st := gitx.ForgeStatuses(s)
	if len(st) != 1 || st[0].Host != host || st[0].Username != "bob" || st[0].CASHA256 == "" || st[0].Kind != "gitea" {
		t.Fatalf("status: %+v", st)
	}

	if rec := forgeReq(t, "DELETE", host, "", handleDeleteGitConn); rec.Code != http.StatusOK {
		t.Fatalf("disconnect: %d %s", rec.Code, rec.Body)
	}
	s, _ = secrets.Load()
	if _, ok := s.Git[host]; ok || s.Git["github.com"].Token != "fake-gh" {
		t.Fatalf("after disconnect: %+v", s.Git)
	}
	if gitx.ForgeConnected(host) {
		t.Fatal("kind cache still names the disconnected forge")
	}
}

// A connection stored under "host:0<port>" from before hosts were spelled one way keeps working by
// either spelling, and saving it again moves it, its commit identity and its certificate to the one
// spelling instead of leaving two connections to one server.
func TestForgeConnectionStoredUnderAnotherSpelling(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	t.Cleanup(gitx.ForgeKindsChanged)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token fake-new" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"login":"bob"}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	host, typed := u.Host, u.Hostname()+":0"+u.Port()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	old := secrets.GitEntry{Kind: gitx.ForgeGitea, BaseURL: "https://" + typed, User: "bob", Token: "fake-old", CAPEM: ca}
	store := func() {
		t.Helper()
		if err := secrets.Update(func(s *secrets.Data) error {
			s.Git = map[string]secrets.GitEntry{typed: old}
			s.GitIdentity = map[string]secrets.GitIdentity{typed: {Name: "Bob"}}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		gitx.ForgeConnChanged(typed)
	}
	ask := func(h string) string {
		var out strings.Builder
		credHelperGet(strings.NewReader("protocol=https\nhost="+h+"\n\n"), &out)
		return out.String()
	}
	store()
	if err := gitx.ApplyForgeCA(typed, old); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{typed, host, strings.ToUpper(typed), u.Hostname() + ":000" + u.Port()} {
		if got := ask(h); got != "username=bob\npassword=fake-old\n" {
			t.Errorf("git at %s got %q", h, got)
		}
		if c, err := gitx.ForgeConnFor(h); err != nil || c.BaseURL != old.BaseURL || c.Fingerprint != gitx.ForgeFingerprint(host) {
			t.Errorf("ForgeConnFor(%s) = %q %q %v", h, c.BaseURL, c.Fingerprint, err)
		}
	}
	if got := ask(u.Hostname() + ":1"); got != "" {
		t.Errorf("another port got %q", got)
	}

	before := gitx.ForgeFingerprint(host)
	b, _ := json.Marshal(map[string]string{"kind": "gitea", "base_url": "https://" + typed, "token": "fake-new", "ca_pem": ca})
	rec := forgeReq(t, "PUT", typed, string(b), handlePutGitConn)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"host":"`+host+`"`) {
		t.Fatalf("saved again: %d %s", rec.Code, rec.Body)
	}
	// The answer lists what is stored now: one entry, under the one spelling, with its identity
	// and its certificate.
	var put struct {
		Forges []gitx.ForgeStatus `json:"forges"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &put); err != nil || len(put.Forges) != 1 || put.Forges[0].Host != host ||
		put.Forges[0].CommitName != "Bob" || put.Forges[0].CASHA256 != gitx.CertFingerprint(ca) {
		t.Errorf("forges in the answer: %+v %v", put.Forges, err)
	}
	s, _ := secrets.Load()
	if len(s.Git) != 1 || s.Git[host].Token != "fake-new" || s.Git[host].BaseURL != srv.URL || len(s.GitIdentity) != 1 || s.GitIdentity[host].Name != "Bob" {
		t.Fatalf("store after saving again: %+v %+v", s.Git, s.GitIdentity)
	}
	if ask(typed) != "username=bob\npassword=fake-new\n" || gitx.ForgeFingerprint(typed) == before {
		t.Errorf("a remote spelled as typed: %q", ask(typed))
	}
	// git matches a port as a number, so the old entry would compete with the new one.
	if out, _ := gitx.Run("", "config", "--global", "--get-regexp", `^http\..*\.sslcainfo$`); strings.Contains(out, typed) || !strings.Contains(out, srv.URL+"/") {
		t.Errorf("git's certificate settings: %q", out)
	}
	if out, _ := gitx.Run("", "config", "--global", "--get-urlmatch", "http.sslCAInfo", "https://"+typed+"/o/r"); out == "" {
		t.Error("git finds no certificate for a remote spelled as typed")
	}

	// Disconnecting by the one spelling reaches an entry stored under the other.
	store()
	if rec := forgeReq(t, "DELETE", host, "", handleDeleteGitConn); rec.Code != http.StatusOK || gitx.ForgeConnected(typed) || !strings.Contains(rec.Body.String(), `"forges":[]`) {
		t.Fatalf("disconnect: %d %s", rec.Code, rec.Body)
	}
	if s, _ := secrets.Load(); len(s.Git) != 0 || s.GitIdentity[typed].Name != "Bob" {
		t.Fatalf("after disconnect: %+v %+v", s.Git, s.GitIdentity)
	}
	// Connected again after that: the identity chosen for the server is still its.
	if rec := forgeReq(t, "PUT", host, string(b), handlePutGitConn); rec.Code != http.StatusOK {
		t.Fatalf("connected again: %d %s", rec.Code, rec.Body)
	}
	if s, _ := secrets.Load(); len(s.GitIdentity) != 1 || s.GitIdentity[host].Name != "Bob" {
		t.Fatalf("identity after connecting again: %+v", s.GitIdentity)
	}
}

// A forge's token is offered over https only: an http:// remote for the same host gets
// nothing, while github.com keeps its old behaviour.
func TestCredHelperOffersAForgeTokenOverHTTPSOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["code.example.org:3000"] = secrets.GitEntry{Kind: gitx.ForgeGitea, BaseURL: "https://code.example.org:3000", User: "bob", Token: "fake-pat"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ask := func(in string) string {
		var out strings.Builder
		credHelperGet(strings.NewReader(in), &out)
		return out.String()
	}
	if got := ask("protocol=https\nhost=code.example.org:3000\n\n"); got != "username=bob\npassword=fake-pat\n" {
		t.Fatalf("https: %q", got)
	}
	if got := ask("host=code.example.org:3000\nprotocol=http\n\n"); got != "" {
		t.Fatalf("http got a credential: %q", got)
	}
}
