package agy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// stageSignIn is a staging home holding a finished sign-in whose token is body.
func stageSignIn(t *testing.T, body string) string {
	t.Helper()
	stage := t.TempDir()
	writeTestFile(t, filepath.Join(cliDirIn(stage), unifiedTokenName), body)
	writeTestFile(t, unifiedSessionIn(stage), "")
	return stage
}

func mustReplaceLogin(t *testing.T, body string) uint64 {
	t.Helper()
	login, err := replaceLogin(stageSignIn(t, body), paths.HomeDir())
	if err != nil {
		t.Fatal(err)
	}
	return login
}

func wantAccount(t *testing.T, want string) {
	t.Helper()
	if email, _ := loadAccount(); email != want {
		t.Fatalf("stored account = %q, want %q", email, want)
	}
}

// blockFile puts a directory that is not empty at p, so p can be neither written nor removed,
// whoever runs the test.
func blockFile(t *testing.T, p string) {
	t.Helper()
	if err := removeIfThere(p); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(p, "blocked"), "")
}

// accountLineFlow is a sign-in whose account line, a@example.com, has already been printed: a test
// that expects it not to be stored must not pass because it was never read.
func accountLineFlow(t *testing.T) *agents.Flow {
	t.Helper()
	f := scriptedFlow(t, `printf 'a@example.com (Plan A)'; exec sleep 60`)
	if f.WaitFor(planRe, 20*time.Second) == "" {
		t.Fatal("the account line was not printed")
	}
	return f
}

// The stored account describes the previous login: when the new one is not read in time, the
// card must show none rather than the old one.
func TestReplaceLoginDropsThePreviousAccount(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	saveAccount("old@example.com", "Pro")
	wantAccount(t, "old@example.com")
	login := mustReplaceLogin(t, "new")
	captureAccount(scriptedFlow(t, `exec sleep 60`), login, 0)
	wantAccount(t, "")
}

// An install that fails after the token is in place has already replaced the login: the old account
// must be gone, and a sign-in still waiting for its account line must not bring it back.
func TestReplaceLoginDropsTheAccountWhenTheInstallFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := mustReplaceLogin(t, "old")
	saveAccountOf(old, "a@example.com", "Plan A")
	wantAccount(t, "a@example.com")
	stage := stageSignIn(t, "new")
	// A directory where the choice of the token goes makes that step fail.
	blockFile(t, unifiedSessionIn(paths.HomeDir()))
	if _, err := replaceLogin(stage, paths.HomeDir()); err == nil {
		t.Fatal("the install succeeded, want the failure this test is about")
	}
	if got := readTestFile(t, TokenPath()); got != "new" {
		t.Fatalf("token = %q, want the new one in place", got)
	}
	wantAccount(t, "")
	captureAccount(accountLineFlow(t), old, 10*time.Second)
	wantAccount(t, "")
}

// A stored account that cannot be removed would be shown for the new login, so the install is
// refused and the current login stays.
func TestReplaceLoginKeepsTheLoginWhenTheAccountStays(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mustReplaceLogin(t, "old")
	blockFile(t, accountPath())
	if _, err := replaceLogin(stageSignIn(t, "new"), paths.HomeDir()); err == nil {
		t.Fatal("the install succeeded beside an account that could not be removed")
	}
	if got := readTestFile(t, TokenPath()); got != "old" {
		t.Fatalf("token = %q, want the previous login's", got)
	}
}

// A logout that fails after the token in use is gone has still ended that login.
func TestFailedLogoutDropsTheAccount(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	login := mustReplaceLogin(t, "a")
	saveAccountOf(login, "a@example.com", "Plan A")
	blockFile(t, unifiedSessionIn(paths.HomeDir()))
	if err := clearLogin(); !errors.Is(err, errLogoutFailed) {
		t.Fatalf("err = %v, want the failure this test is about", err)
	}
	if SignedIn() {
		t.Fatal("the token is still there")
	}
	wantAccount(t, "")
	captureAccount(accountLineFlow(t), login, 10*time.Second)
	wantAccount(t, "")
}

// A logout that fails before the token in use is gone leaves that login, so its account stays and a
// sign-in still waiting for its line can store it.
func TestFailedLogoutKeepsTheAccountOfAKeptLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	login := mustReplaceLogin(t, "a")
	saveAccountOf(login, "early@example.com", "Plan A")
	blockFile(t, filepath.Join(cliDirIn(paths.HomeDir()), legacyTokenName))
	if err := clearLogin(); !errors.Is(err, errLogoutFailed) {
		t.Fatalf("err = %v, want the failure this test is about", err)
	}
	if got := readTestFile(t, TokenPath()); got != "a" {
		t.Fatalf("token = %q, want the login kept", got)
	}
	wantAccount(t, "early@example.com")
	captureAccount(accountLineFlow(t), login, 10*time.Second)
	wantAccount(t, "a@example.com")
}

// A sign-in's account line can arrive after another sign-in, or a logout, replaced its login.
func TestCaptureAccountOfAReplacedLogin(t *testing.T) {
	t.Run("still in use", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		captureAccount(accountLineFlow(t), mustReplaceLogin(t, "a"), 10*time.Second)
		wantAccount(t, "a@example.com")
	})
	t.Run("another account saved", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		a := mustReplaceLogin(t, "a")
		b := mustReplaceLogin(t, "b")
		saveAccountOf(b, "b@example.com", "Plan B")
		captureAccount(accountLineFlow(t), a, 10*time.Second)
		wantAccount(t, "b@example.com")
	})
	t.Run("another account not read yet", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		a := mustReplaceLogin(t, "a")
		mustReplaceLogin(t, "b")
		captureAccount(accountLineFlow(t), a, 10*time.Second)
		wantAccount(t, "")
	})
	t.Run("logged out", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		a := mustReplaceLogin(t, "a")
		if err := clearLogin(); err != nil {
			t.Fatal(err)
		}
		captureAccount(accountLineFlow(t), a, 10*time.Second)
		wantAccount(t, "")
	})
}

// The two-tab case through the handler: A installs and waits for its account line, B completes,
// then A's line appears. The card names B, whose token is the one installed.
func TestConcurrentSignInsShowTheInstalledAccount(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// Status would otherwise start the host's real agy on a host without RDRAND (RDRANDMasked).
	t.Setenv("AF_AGY_RDRAND_MASK", "0")
	prevStatus, prevWait := agyStatus, accountWait
	agyStatus = func() (bool, string) { return true, "" }
	accountWait = 40 * time.Second
	t.Cleanup(func() { agyStatus, accountWait = prevStatus, prevWait })

	signIn := func(token, script string) (flowID string) {
		f := scriptedFlow(t, `printf ' Signing in...\n ? for shortcuts\n'; `+script+`; exec sleep 60`)
		f.Dir = stageSignIn(t, token)
		id := flows.Put(f)
		t.Cleanup(func() { flows.Take(id) })
		return id
	}
	complete := func(flowID string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(completeReq{FlowID: flowID, Code: testCode})
		rec := httptest.NewRecorder()
		HandleComplete(rec, httptest.NewRequest(http.MethodPost, "/connections/agy/complete", strings.NewReader(string(body))))
		return rec
	}

	gate := filepath.Join(t.TempDir(), "b-done")
	a := signIn(`{"auth_method":"a"}`, `while [ ! -e '`+gate+`' ]; do sleep 0.1; done; printf 'a@example.com (Plan A)'`)
	b := signIn(`{"auth_method":"b"}`, `printf 'b@example.com (Plan B)'`)
	var recA *httptest.ResponseRecorder
	aDone := make(chan struct{})
	startA := time.Now()
	go func() {
		defer close(aDone)
		recA = complete(a)
	}()
	// Whatever ends the test, A must be over before its flow is closed and HOME is restored.
	t.Cleanup(func() {
		_ = os.WriteFile(gate, nil, 0o600)
		<-aDone
	})
	for deadline := time.Now().Add(20 * time.Second); !SignedIn(); {
		select {
		case <-aDone:
			t.Fatalf("A ended before its install: %d %s", recA.Code, recA.Body)
		case <-time.After(20 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("A's sign-in was not installed")
		}
	}
	if rec := complete(b); rec.Code != http.StatusOK {
		t.Fatalf("B: %d %s", rec.Code, rec.Body)
	}
	writeTestFile(t, gate, "")
	<-aDone
	if recA.Code != http.StatusOK {
		t.Fatalf("A: %d %s", recA.Code, recA.Body)
	}
	// An A that waited its time out never read its line, and would prove nothing.
	if took := time.Since(startA); took >= accountWait {
		t.Fatalf("A took %s: it gave up before its account line", took)
	}
	if st := Status(); st["method"] != "b" || st["email"] != "b@example.com" || st["plan"] != "Plan B" {
		t.Fatalf("status = %v, want B's login with B's account", st)
	}
}
