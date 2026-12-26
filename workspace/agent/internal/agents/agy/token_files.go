package agy

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// The files agy keeps a login in when there is no keyring, in its state dir (measured on 1.6.4):
//
//   - legacyTokenName: the only file of a login made before agy's unified Google sign-in. agy
//     keeps using and refreshing it, so such a login stays under this name.
//   - unifiedTokenName: what a sign-in writes now, once a plan is chosen.
//   - unifiedSessionName: an empty file created right after it. Only its existence decides which
//     token agy reads: with it the unified one, without it the legacy one, and there is no
//     fallback to the other when the chosen one is missing.
//
// A unified sign-in leaves a legacy token where it was, so both can be there.
const (
	legacyTokenName    = "antigravity-oauth-token"
	unifiedTokenName   = legacyTokenName + "-unified"
	unifiedSessionName = unifiedTokenName + "-session"
)

// TokenNames are the names a token file can have.
func TokenNames() []string { return []string{unifiedTokenName, legacyTokenName} }

// cliDirIn is agy's state dir under home.
func cliDirIn(home string) string { return filepath.Join(home, ".gemini", "antigravity-cli") }

// TokenPathIn is the token file agy reads under home, whether or not it exists.
func TokenPathIn(home string) string {
	if _, err := os.Stat(unifiedSessionIn(home)); err == nil {
		return filepath.Join(cliDirIn(home), unifiedTokenName)
	}
	return filepath.Join(cliDirIn(home), legacyTokenName)
}

func unifiedSessionIn(home string) string { return filepath.Join(cliDirIn(home), unifiedSessionName) }

// TokenPath is the token file of the signed-in login (plaintext under home, so it is also on the
// fs denylist).
func TokenPath() string { return TokenPathIn(paths.HomeDir()) }

// selectToken makes agy under home read the token file called name. The session file is only
// created, never opened when it is there: opening a pipe would wait, with loginMu held.
func selectToken(home, name string) error {
	if name == unifiedTokenName {
		f, err := os.OpenFile(unifiedSessionIn(home), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			if fi, serr := os.Stat(unifiedSessionIn(home)); serr == nil && !fi.IsDir() {
				return nil
			}
		}
		if err != nil {
			return err
		}
		return f.Close()
	}
	return removeIfThere(unifiedSessionIn(home))
}

func removeIfThere(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// BorrowLogin makes agy under home, an isolated one, use the member's login: the member's token file
// is linked under the same name there, then that name is selected. In that order a run that starts
// in between, or a failure, still finds the login used before. A token left under the other name is
// from before the member signed in again, and is dropped last. A token an earlier run refreshed and
// nobody returned, as after an Agent restart, is returned first.
func BorrowLogin(home string) error {
	loginMu.Lock()
	defer loginMu.Unlock()
	returnTokens(home)
	name := filepath.Base(TokenPath())
	if err := linkToken(home, name); err != nil {
		return err
	}
	if err := selectToken(home, name); err != nil {
		return err
	}
	return dropOtherToken(home, name)
}

// ReturnLogin ends a run that BorrowLogin prepared home for: a token agy refreshed there goes back
// to the member, and home holds a link again instead of a copy of the token.
func ReturnLogin(home string) {
	loginMu.Lock()
	defer loginMu.Unlock()
	returnTokens(home)
	name := filepath.Base(TokenPathIn(home))
	_ = linkToken(home, name)
	_ = dropOtherToken(home, name)
}

// linkToken makes the token file called name under home a symlink to the member's, or removes it
// when the member has none. The link replaces the file in one step: another run can be using home,
// and it must neither miss the token nor get in the way by refreshing it at that moment.
func linkToken(home, name string) error {
	shared, link := filepath.Join(cliDirIn(paths.HomeDir()), name), filepath.Join(cliDirIn(home), name)
	if target, err := os.Readlink(link); err == nil && target == shared {
		return nil
	}
	if _, err := os.Stat(shared); err != nil {
		return removeIfThere(link)
	}
	next := link + ".link"
	if err := removeIfThere(next); err != nil {
		return err
	}
	if err := os.Symlink(shared, next); err != nil {
		return err
	}
	return os.Rename(next, link)
}

// dropOtherToken removes the token files under home that are not called name.
func dropOtherToken(home, name string) error {
	for _, n := range TokenNames() {
		if n != name {
			if err := removeIfThere(filepath.Join(cliDirIn(home), n)); err != nil {
				return err
			}
		}
	}
	return nil
}

// returnTokens copies each token agy refreshed under the isolated home to the member's file of the
// same name. It looks at both names: in a home that runs share, one that started before the member
// signed in again still refreshes the name that is no longer selected. A refresh such a run makes
// between this and the relinking is dropped with its file; the member's file keeps the refresh
// token, so agy refreshes once more. loginMu must be held, so that no sign-in through the Console
// lands between the check and the write.
func returnTokens(home string) {
	for _, name := range TokenNames() {
		returnToken(filepath.Join(cliDirIn(home), name), filepath.Join(cliDirIn(paths.HomeDir()), name))
	}
}

// returnToken copies link to shared if agy refreshed it: agy does so through a rename, which
// replaces the link with a real file. The copy is made only while the member's file is still the
// same login and older: a member who signed in again or disconnected during the run must not get the
// previous login back. An agy the member runs takes no lock, so what it writes between the check and
// the write is not seen.
func returnToken(link, shared string) {
	li, err := os.Lstat(link)
	if err != nil || !li.Mode().IsRegular() {
		return
	}
	si, err := os.Stat(shared)
	if err != nil || !si.Mode().IsRegular() || !li.ModTime().After(si.ModTime()) {
		return
	}
	refreshed, err := os.ReadFile(link)
	if err != nil {
		return
	}
	current, err := os.ReadFile(shared)
	if err != nil || !sameLogin(refreshed, current) {
		return
	}
	_ = agents.WriteFileAtomic(shared, refreshed, 0o600)
}

// sameLogin reports whether two token files come from one sign-in, which the refresh token tells:
// a sign-in gets its own, and a refresh keeps it (measured on 1.6.4, under both names). The files
// answer by themselves, so it also holds for a token left from before an Agent restart, for two runs
// sharing one isolated home, and for a sign-in made in agy's own screen. When in doubt it is false:
// a refresh that is not copied back costs one more refresh, a wrong copy changes the account.
func sameLogin(a, b []byte) bool {
	t := refreshTokenOf(a)
	return t != "" && t == refreshTokenOf(b)
}

func refreshTokenOf(b []byte) string {
	var f struct {
		Token struct {
			RefreshToken string `json:"refresh_token"`
		} `json:"token"`
	}
	if json.Unmarshal(b, &f) != nil {
		return ""
	}
	return f.Token.RefreshToken
}
