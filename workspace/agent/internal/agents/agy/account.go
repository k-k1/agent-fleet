package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// Persistence of the account display info (email/plan). agy's token file carries no
// identity (only access/refresh token and auth_method), so on successful auth the
// "email (plan)" line of the main-screen header is scraped and saved, and GET
// /connections' Status() reads it back. Display-only and best-effort — without it
// AgyCard simply degrades.
//
// It holds an email address and a plan name, no credential, so it sits in the state dir with
// the other per-agent stores (ADR 0087 decision 4) — which is where the token it describes
// already lives anyway: ~/.gemini is not one of AF_WS_KEEP_DIRS. Denylisted either way.

type accountInfo struct {
	Email string `json:"email"`
	Plan  string `json:"plan,omitempty"`
}

func accountPath() string {
	return filepath.Join(paths.AgentStateDir(), "agy-account.json")
}

// currentLogin numbers the login in use: every install and every logout moves it. A sign-in reads
// its account line seconds after its install, and by then another one may have replaced the login.
// The number, not the token file, tells the two apart: a refresh rewrites the token, and the token
// may name no account. loginMu holds the login's files, the stored account and the number together,
// and keeps a token returned by a chat or image run (ReturnLogin) from landing on a new login.
// Only this process signs in through the Console, so neither needs to outlive it.
var (
	loginMu      sync.Mutex
	currentLogin uint64
)

// replaceLogin installs the staged sign-in as the login in use and returns its number for
// captureAccount. The stored account goes first: it describes the login being replaced, and an
// install that fails halfway may already have put the new token in place. No account beats another
// person's, so when it cannot be removed the current login stays.
func replaceLogin(stage, home string) (login uint64, err error) {
	loginMu.Lock()
	defer loginMu.Unlock()
	if err := removeAccount(); err != nil {
		return 0, err
	}
	currentLogin++
	return currentLogin, installLogin(stage, home)
}

// captureAccount scrapes the main-screen identity line ("email (plan)" —
// the same line usage.go's planRe matches) from the flow output and persists it, unless login is
// no longer the one in use. The plan suffix can render a few seconds after the main screen, so
// poll briefly.
func captureAccount(f *agents.Flow, login uint64, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if m := planRe.FindStringSubmatch(f.Clean()); m != nil {
			saveAccountOf(login, m[1], m[2])
			return
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// saveAccountOf stores the account of login, or nothing when another login has replaced it.
func saveAccountOf(login uint64, email, plan string) {
	loginMu.Lock()
	defer loginMu.Unlock()
	if login == currentLogin {
		saveAccount(email, plan)
	}
}

func saveAccount(email, plan string) {
	if email == "" {
		return
	}
	b, err := json.MarshalIndent(accountInfo{Email: email, Plan: plan}, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(paths.AgentStateDir(), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(accountPath(), append(b, '\n'), 0o600)
}

func loadAccount() (email, plan string) {
	b, err := os.ReadFile(accountPath())
	if err != nil {
		return "", ""
	}
	var a accountInfo
	if json.Unmarshal(b, &a) != nil {
		return "", ""
	}
	return a.Email, a.Plan
}

func removeAccount() error { return removeIfThere(accountPath()) }
