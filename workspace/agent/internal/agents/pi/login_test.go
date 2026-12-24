package pi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

func loginFixture(t *testing.T, registration string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "pi-login-fixture")
	script := `#!/bin/sh
set -eu
umask 077
printf '%s\n' 'https://auth.openai.com/api/accounts/authorize?state=fixture-state'
IFS= read -r redirect
case "$redirect" in
  'http://127.0.0.1:1455/auth/callback?state=fixture-state&code=fixture-code&client_id=fixture-client') ;;
  *) exit 2 ;;
esac
printf '%s\n' '{"openai":{"type":"oauth","clientId":"REGISTRATION","access":"fixture-access","refresh":"fixture-refresh","expires":1,"scopes":["chatgpt.tokens.use.direct"]}}' > "$PI_CODING_AGENT_DIR/auth.json"
`
	if err := os.WriteFile(bin, []byte(strings.ReplaceAll(script, "REGISTRATION", registration)), 0700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestPiChatGPTLoginStagesAndReplacesRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	start := func(bin string) string {
		t.Helper()
		w := httptest.NewRecorder()
		handleLoginStart(w, httptest.NewRequest(http.MethodPost, "/connections/pi/start", nil), bin)
		if w.Code != http.StatusOK {
			t.Fatalf("start: %d %s", w.Code, w.Body.String())
		}
		var flow struct {
			ID  string `json:"flow_id"`
			URL string `json:"url"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &flow); err != nil || flow.ID == "" || authState(flow.URL) != "fixture-state" {
			t.Fatalf("invalid login flow: %v %+v", err, flow)
		}
		t.Cleanup(func() {
			if f := loginFlows.Take(flow.ID); f != nil {
				f.Close()
			}
		})
		return flow.ID
	}
	complete := func(id, state string, status int) string {
		t.Helper()
		redirect := "http://127.0.0.1:1455/auth/callback?state=" + state + "&code=fixture-code&client_id=fixture-client"
		data, _ := json.Marshal(map[string]string{"flow_id": id, "code": redirect})
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/connections/pi/complete", strings.NewReader(string(data)))
		req.Header.Set("Content-Type", "application/json")
		HandleLoginComplete(w, req)
		if w.Code != status {
			t.Fatalf("complete: %d %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	readRegistrationID := func(expected string) {
		t.Helper()
		dir, err := activePiRegistrationDir(loginRoot())
		if err != nil {
			t.Fatal(err)
		}
		if got, err := readRegistration(dir); err != nil || got != expected {
			t.Fatalf("unexpected registration: %v", err)
		}
	}
	first := start(loginFixture(t, "registered-first"))
	complete(first, "other-state", http.StatusBadRequest)
	if _, err := activePiRegistrationDir(loginRoot()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unrelated callback published a registration")
	}
	receipt := complete(first, "fixture-state", http.StatusOK)
	if replay := complete(first, "fixture-state", http.StatusOK); replay != receipt ||
		!strings.Contains(receipt, `"audit_receipt":`) {
		t.Fatal("duplicate completion changed or lost its audit receipt")
	}
	readRegistrationID("registered-first")
	firstDir, err := activePiRegistrationDir(loginRoot())
	if err != nil || firstDir == loginRoot() {
		t.Fatalf("expected a concrete registration directory: %s %v", firstDir, err)
	}
	oldAlias := filepath.Join(t.TempDir(), "auth.json")
	if err := os.Symlink(filepath.Join(firstDir, "auth.json"), oldAlias); err != nil {
		t.Fatal(err)
	}
	// Token rotation can rewrite the file in place without rotating its registration.
	raw, err := os.ReadFile(filepath.Join(firstDir, "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	refreshed := strings.Replace(string(raw), "fixture-access", "fixture-refreshed", 1)
	if err := os.WriteFile(filepath.Join(firstDir, "auth.json"), []byte(refreshed), 0600); err != nil {
		t.Fatal(err)
	}
	readRegistrationID("registered-first")
	if afterRefresh, err := activePiRegistrationDir(loginRoot()); err != nil || afterRefresh != firstDir {
		t.Fatalf("refresh changed the active registration path: %s %v", afterRefresh, err)
	}
	a := agentImpl{}
	found := a.StoredCredentials(t.Context())
	if len(found) != 1 || found[0].Binding == "" || len(found[0].Routes) != 1 ||
		found[0].Routes[0] != routes.RouteChatGPTSubscription {
		t.Fatalf("missing stored ChatGPT credential: %+v", found)
	}

	second := start(loginFixture(t, "registered-second"))
	readRegistrationID("registered-first")
	secondReceipt := complete(second, "fixture-state", http.StatusOK)
	readRegistrationID("registered-second")
	secondDir, err := activePiRegistrationDir(loginRoot())
	if err != nil || secondDir == firstDir {
		t.Fatalf("replacement kept the previous registration path: %s %v", secondDir, err)
	}
	if _, err := os.Stat(oldAlias); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a retired session's auth link still resolves: %v", err)
	}
	if err := a.RemoveCredential(t.Context(), found[0].ID, found[0].Binding, func([]string, string) bool { return true }); !errors.Is(err, agents.ErrCredentialChanged) {
		t.Fatalf("confirmation for the old login removed its replacement: %v", err)
	}
	readRegistrationID("registered-second")
	current := a.StoredCredentials(t.Context())
	checks := 0
	if err := a.RemoveCredential(t.Context(), current[0].ID, current[0].Binding, func([]string, string) bool {
		checks++
		return checks == 1
	}); !errors.Is(err, agents.ErrCredentialChanged) || checks != 2 {
		t.Fatalf("policy loosened before removal: %v after %d checks", err, checks)
	}
	readRegistrationID("registered-second")
	t.Run("receipt survives policy revocation", func(t *testing.T) {
		store := routepolicy.Open(filepath.Join(t.TempDir(), "policy.json"), "")
		if _, err := store.Accept(routepolicy.Policy{Revision: 1, Restricted: true, Allowed: []string{routes.RouteGeminiAPI}}); err != nil {
			t.Fatal(err)
		}
		routepolicy.WaitListeners()
		old := routepolicy.Active
		routepolicy.Active = func() *routepolicy.Store { return store }
		t.Cleanup(func() { routepolicy.Active = old })
		replay := complete(second, "fixture-state", http.StatusOK)
		if want := strings.Replace(secondReceipt, `"connected":true`, `"connected":false`, 1); replay != want {
			t.Fatal("revoked route must replay the original audit event with connected false")
		}
		complete("unknown-flow", "fixture-state", http.StatusForbidden)
	})
	// Registrations from before binding sidecars still need a durable DELETE retry.
	if err := os.Remove(filepath.Join(secondDir, registrationBindingFile)); err != nil {
		t.Fatal(err)
	}
	if err := clearPiLoginWith(func() bool {
		stamp, err := os.ReadFile(filepath.Join(secondDir, registrationBindingFile))
		if err != nil || string(stamp) != current[0].Binding {
			t.Fatalf("policy recheck ran before the binding was durable: %v", err)
		}
		return false
	}, func(path string) error {
		t.Fatalf("relaxed policy still removed %s", path)
		return nil
	}); !errors.Is(err, agents.ErrCredentialChanged) {
		t.Fatalf("relaxed policy did not stop disconnect: %v", err)
	}
	readRegistrationID("registered-second")
	deleteErr := errors.New("fixture directory deletion failed")
	retiring := retiringPiLoginPath(secondDir)
	retiringAuth := filepath.Join(retiring, "auth.json")
	if err := clearPiLoginWith(func() bool { return true }, func(path string) error {
		if path != retiringAuth {
			t.Fatalf("disconnect selected %q, want %q", path, retiringAuth)
		}
		return deleteErr
	}); !errors.Is(err, deleteErr) {
		t.Fatalf("disconnect hid a deletion failure: %v", err)
	}
	if dir, err := activePiRegistrationDir(loginRoot()); !errors.Is(err, os.ErrNotExist) || dir != secondDir {
		t.Fatalf("failed disconnect lost the registration path: %q %v", dir, err)
	}
	if id, err := readRegistration(retiring); err != nil || id != "registered-second" {
		t.Fatalf("failed disconnect lost the credential to retry: %q, %v", id, err)
	}
	// Simulate exit after removing the token and before unlinking the pointer.
	if err := os.Remove(retiringAuth); err != nil {
		t.Fatal(err)
	}
	if _, binding, state := piLoginState(t.Context()); state != agents.LoginPresent || binding != current[0].Binding {
		t.Fatalf("D14a cannot identify the pending deletion: %s, %v", binding, state)
	}
	if err := a.RemoveCredential(t.Context(), current[0].ID, current[0].Binding, func([]string, string) bool {
		return true
	}); err != nil {
		t.Fatalf("D14a retry: %v", err)
	}
	if _, err := activePiRegistrationDir(loginRoot()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Pi login survived disconnect")
	}
	if _, err := os.Stat(secondDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("active credential directory survived disconnect")
	}
	if _, err := os.Stat(retiring); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("retirement directory survived successful disconnect")
	}
}

func TestPiChatGPTLoginHonorsMemberAndRoutePolicy(t *testing.T) {
	assertRefused := func(t *testing.T, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		handleLoginStart(w, httptest.NewRequest(http.MethodPost, "/connections/pi/start", nil), "/should-not-start")
		if w.Code != want {
			t.Fatalf("got %d %s, want %d", w.Code, w.Body.String(), want)
		}
		if _, err := os.Stat(loginRoot()); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("refused sign-in created a login directory")
		}
	}
	t.Run("member switched off Pi", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		if err := os.MkdirAll(filepath.Dir(uiprefs.Path()), 0700); err != nil {
			t.Fatal(err)
		}
		if err := uiprefs.WriteAtomic([]byte(`{"agentEnabled":{"pi":false}}`)); err != nil {
			t.Fatal(err)
		}
		assertRefused(t, http.StatusConflict)
	})
	t.Run("tenant forbids ChatGPT subscription", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		store := routepolicy.Open(filepath.Join(t.TempDir(), "policy.json"), "")
		if _, err := store.Accept(routepolicy.Policy{Revision: 1, Restricted: true, Allowed: []string{routes.RouteGeminiAPI}}); err != nil {
			t.Fatal(err)
		}
		routepolicy.WaitListeners()
		old := routepolicy.Active
		routepolicy.Active = func() *routepolicy.Store { return store }
		t.Cleanup(func() { routepolicy.Active = old })
		assertRefused(t, http.StatusForbidden)
	})
}

func TestPiChatGPTLoginRejectsOversizedJSON(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, endpoint := range []struct {
		path    string
		handler http.HandlerFunc
	}{
		{"/connections/pi/complete", HandleLoginComplete},
		{"/connections/pi/cancel", HandleLoginCancel},
	} {
		t.Run(endpoint.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, endpoint.path, strings.NewReader(strings.Repeat(" ", 13<<10)))
			req.Header.Set("Content-Type", "application/json")
			req.ContentLength = -1
			rec := httptest.NewRecorder()
			endpoint.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("got %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestPiChatGPTLoginPublishDoesNotBlockPolicy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store := routepolicy.Open(filepath.Join(t.TempDir(), "policy.json"), "")
	old := routepolicy.Active
	routepolicy.Active = func() *routepolicy.Store { return store }
	defer func() {
		routepolicy.WaitListeners()
		routepolicy.Active = old
	}()
	started := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	published := make(chan error, 1)
	if err := os.MkdirAll(loginRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	stage := makePiStagedCredential(t)
	go func() {
		published <- publishPiLogin(context.Background(), stage, func(from, to string) error {
			close(started)
			<-release
			return os.Rename(from, to)
		})
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("publish did not reach the filesystem")
	}
	accepted := make(chan error, 1)
	go func() {
		_, err := store.Accept(routepolicy.Policy{Revision: 1, Restricted: true, Allowed: []string{routes.RouteGeminiAPI}})
		accepted <- err
	}()
	select {
	case err := <-accepted:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		unblock()
		<-published
		<-accepted
		t.Fatal("a blocked Pi rename held the policy lock")
	}
	unblock()
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	err := publishPiLogin(t.Context(), makePiStagedCredential(t), func(string, string) error {
		t.Error("a publish under the denied policy reached the filesystem")
		return nil
	})
	if !errors.Is(err, routepolicy.ErrCancelled) {
		t.Fatalf("publish under denied policy: %v", err)
	}
}

func makePiStagedCredential(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	const credential = `{"openai":{"type":"oauth","clientId":"staged-registration","access":"fixture-access","refresh":"fixture-refresh","expires":1,"scopes":["chatgpt.tokens.use.direct"]}}`
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(credential), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPiChatGPTBindingRecoversAfterStorageReadFailure(t *testing.T) {
	t.Run("binding read failure", func(t *testing.T) { testChatGPTStorageRecovery(t, false) })
	t.Run("active target missing", func(t *testing.T) { testChatGPTStorageRecovery(t, true) })
}

func testChatGPTStorageRecovery(t *testing.T, missingTarget bool) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	root := loginRoot()
	dir := filepath.Join(root, "registration-7df32b2f-4e1c-4a13-8c18-6c82d6c978a0")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(makePiStagedCredential(t), "auth.json"), filepath.Join(dir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(filepath.Base(dir), "auth.json"), filepath.Join(root, "auth.json")); err != nil {
		t.Fatal(err)
	}
	stamp := filepath.Join(dir, registrationBindingFile)
	if err := os.Mkdir(stamp, 0700); err != nil {
		t.Fatal(err)
	}
	parked := filepath.Join(root, "restore-fixture")
	if missingTarget {
		if err := os.Rename(dir, parked); err != nil {
			t.Fatal(err)
		}
	}
	sel := agents.RouteSelection{Route: routes.RouteChatGPTSubscription, Connection: "pi-chatgpt@restored-binding"}
	a := agentImpl{}
	if _, ref := a.BindRoute(sel); ref == nil || ref.Status != http.StatusServiceUnavailable {
		t.Fatalf("a transient read should make the binding temporarily unavailable: %v", ref)
	}
	if ref := a.RouteHeld(session.Meta{Route: &sel}); ref != nil {
		t.Fatalf("a temporary read failure should not stop a session: %v", ref)
	}
	if missingTarget {
		if err := clearPiLogin(nil); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("disconnect did not preserve the active pointer: %v", err)
		}
		if err := os.Rename(parked, dir); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stamp, []byte(sel.Connection), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if bound, ref := a.BindRoute(sel); ref == nil && bound == sel {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("the same registration stayed unavailable after the storage recovered")
		}
	}
}
