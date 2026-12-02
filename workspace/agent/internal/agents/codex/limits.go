package codex

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitobs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// LimitReading is the codex quota for the limit snapshot (ADR 0111 decision 6): per window,
// the newest real observation among the app-server push, the newest rollout and the account
// view's cache. It never fetches — the account view is reported only as far as the chip or
// the usage-limit watch last fetched it.
//
// Windows are reported as recorded, never rolled past their reset: adjustWindow's 0% is the
// chip's guess, and the snapshot carries observations only.
// limitReadHook is a test seam: it is called after the account is named ("identity") and after
// the published account view is consulted ("peeked"), the two points a sign-in can land between.
var limitReadHook func(stage string)

func LimitReading() limitobs.Reading {
	id, email := accountIdentityEmail()
	r := limitobs.Reading{Identity: id, Label: email}
	if limitReadHook != nil {
		limitReadHook("identity")
	}
	var readings []usage
	if u, ok := observedUsage(); ok {
		readings = append(readings, u)
	}
	if u := rolloutUsage(); u.OK {
		readings = append(readings, u)
	}
	// The account view is the one published for the login signed in as id, and only that one: a
	// fetch another account's token made is never offered (peekAccountUsage names its account).
	// It is asked for under the id named at the top, never the id of a second read: a file that
	// went A, B, A in between would otherwise hand B's cache to A.
	if id != "" {
		if u, ok := peekAccountUsage(id); ok && u.OK {
			readings = append(readings, u)
		}
	}
	if limitReadHook != nil {
		limitReadHook("peeked")
	}
	if len(readings) == 0 {
		// Every live source is empty (rollouts cleaned out, nothing pushed or fetched since the
		// Agent started): the reading usagestore kept for this account.
		if u := withStored(id, usage{}); u.OK {
			readings = append(readings, u)
		}
	}
	for _, slot := range []struct {
		unit string
		pick func(usage) *usageWindow
	}{
		{"5h", func(u usage) *usageWindow { return u.FiveHour }},
		{"7d", func(u usage) *usageWindow { return u.SevenDay }},
	} {
		var best limitobs.Window
		for _, u := range readings {
			w := slot.pick(u)
			if w == nil || w.raw.ResetsAt <= 0 {
				continue
			}
			// Each window carries its own observation time where its source reports windows one
			// at a time (a sparse push); the reading's is the fallback. A window kept from before
			// the last push of another one is never given that push's time.
			at := w.raw.ObservedAt
			if at.IsZero() {
				at = u.ObservedAt
			}
			if at.IsZero() || !at.After(best.ObservedAt) {
				continue
			}
			best = limitobs.Window{
				Unit: slot.unit, UsedPct: w.raw.UsedPercent, ResetsAt: time.Unix(w.raw.ResetsAt, 0).UTC(),
				WindowMins: w.raw.WindowMinutes, ObservedAt: at.UTC(),
			}
		}
		if best.Unit != "" {
			r.Windows = append(r.Windows, best)
		}
	}
	// The account was named before the sources were read and is named again after: a switch in
	// between leaves windows that cannot be attributed to either, so nothing is reported.
	if id2, _ := accountIdentityEmail(); id2 != id {
		return limitobs.Reading{NoIdentity: true}
	}
	return r
}

var (
	identityMu    sync.Mutex
	identityLast  string
	identityEmail string
)

// accountIdentity names the codex login; see accountIdentityEmail.
func accountIdentity() string {
	id, _ := accountIdentityEmail()
	return id
}

// accountIdentityEmail names the codex login from auth.json without exec'ing the CLI: the
// ChatGPT account id, else the id_token's e-mail. The e-mail comes from the same parse of the
// file, so the identity and the label always describe one account. "" when signed out or in
// API-key mode. A file that exists but does not parse keeps the last answer: one torn read must
// not look like a sign-in to another account, which would drop every reading.
func accountIdentityEmail() (id, email string) {
	identityMu.Lock()
	defer identityMu.Unlock()
	b, err := os.ReadFile(filepath.Join(paths.HomeDir(), ".codex", "auth.json"))
	if errors.Is(err, fs.ErrNotExist) {
		identityLast, identityEmail = "", ""
		return "", ""
	}
	if err != nil {
		return identityLast, identityEmail
	}
	var a struct {
		Tokens struct {
			AccountID string `json:"account_id"`
			IDToken   string `json:"id_token"`
		} `json:"tokens"`
	}
	if json.Unmarshal(b, &a) != nil {
		return identityLast, identityEmail
	}
	identityEmail, _ = idTokenInfo(a.Tokens.IDToken)
	identityLast = a.Tokens.AccountID
	if identityLast == "" {
		identityLast = identityEmail
	}
	return identityLast, identityEmail
}
