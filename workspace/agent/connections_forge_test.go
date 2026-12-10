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
