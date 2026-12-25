package agy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// An install that fails after the token is in place has already replaced the login, so the old
// account must be gone then too.
func TestReplaceLoginDropsTheAccountWhenTheInstallFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	saveAccount("old@example.com", "Pro")
	stage := stageSignIn(t, "new")
	// A directory where the choice of the token goes makes that step fail.
	if err := os.MkdirAll(unifiedSessionIn(paths.HomeDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := replaceLogin(stage, paths.HomeDir()); err == nil {
		t.Fatal("the install succeeded, want the failure this test is about")
	}
	if got := readTestFile(t, TokenPath()); got != "new" {
		t.Fatalf("token = %q, want the new one in place", got)
	}
	wantAccount(t, "")
}

// A sign-in's account line can arrive after another sign-in, or a logout, replaced its login.
func TestCaptureAccountOfAReplacedLogin(t *testing.T) {
	const line = `printf 'a@example.com (Plan A)'; exec sleep 60`
	t.Run("still in use", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		captureAccount(scriptedFlow(t, line), mustReplaceLogin(t, "a"), 10*time.Second)
		wantAccount(t, "a@example.com")
	})
	t.Run("another account saved", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		a := mustReplaceLogin(t, "a")
		b := mustReplaceLogin(t, "b")
		saveAccountOf(b, "b@example.com", "Plan B")
		captureAccount(scriptedFlow(t, line), a, 10*time.Second)
		wantAccount(t, "b@example.com")
	})
	t.Run("another account not read yet", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		a := mustReplaceLogin(t, "a")
		mustReplaceLogin(t, "b")
		captureAccount(scriptedFlow(t, line), a, 10*time.Second)
		wantAccount(t, "")
	})
	t.Run("logged out", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		a := mustReplaceLogin(t, "a")
		if err := clearLogin(); err != nil {
			t.Fatal(err)
		}
		captureAccount(scriptedFlow(t, line), a, 10*time.Second)
		wantAccount(t, "")
	})
}

// The two-tab case through the handler: A installs and waits for its account line, B completes,
// then A's line appears. The card names B, whose token is the one installed.
func TestConcurrentSignInsShowTheInstalledAccount(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	signIn := func(token, script string) (flowID string) {
		f := scriptedFlow(t, `printf ' Signing in...\n ? for shortcuts\n'; `+script+`; exec sleep 60`)
		f.Dir = stageSignIn(t, token)
		return flows.Put(f)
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
	aDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { aDone <- complete(a) }()
	for deadline := time.Now().Add(20 * time.Second); !SignedIn(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("A's sign-in was not installed")
		}
	}
	if rec := complete(b); rec.Code != http.StatusOK {
		t.Fatalf("B: %d %s", rec.Code, rec.Body)
	}
	writeTestFile(t, gate, "")
	if rec := <-aDone; rec.Code != http.StatusOK {
		t.Fatalf("A: %d %s", rec.Code, rec.Body)
	}
	if st := Status(); st["method"] != "b" || st["email"] != "b@example.com" || st["plan"] != "Plan B" {
		t.Fatalf("status = %v, want B's login with B's account", st)
	}
}
