package agy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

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

// selectToken makes agy under home read the token file called name.
func selectToken(home, name string) error {
	if name == unifiedTokenName {
		f, err := os.OpenFile(unifiedSessionIn(home), os.O_WRONLY|os.O_CREATE, 0o600)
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

// BorrowLogin makes agy under home, an isolated one, use the member's login: link puts the member's
// token file, shared, at the path of the same name there, then that name is selected. In that order
// a run that starts in between, or a failure, still finds the login used before. A token left under
// the other name is from before the member signed in again, and is dropped last.
func BorrowLogin(home string, link func(shared, link string) error) error {
	shared := TokenPath()
	name := filepath.Base(shared)
	if err := link(shared, filepath.Join(cliDirIn(home), name)); err != nil {
		return err
	}
	if err := selectToken(home, name); err != nil {
		return err
	}
	for _, n := range TokenNames() {
		if n != name {
			if err := removeIfThere(filepath.Join(cliDirIn(home), n)); err != nil {
				return err
			}
		}
	}
	return nil
}

// BorrowedToken is the token file agy reads under the isolated home, and the member's file it
// stands for. agy refreshes a token through a rename, which replaces a link with a real file, so
// the caller copies it back after a run. It goes by the isolated home's own choice: the member may
// have signed in again since BorrowLogin, and a refreshed token must not land under the new name.
func BorrowedToken(home string) (shared, link string) {
	link = TokenPathIn(home)
	return filepath.Join(cliDirIn(paths.HomeDir()), filepath.Base(link)), link
}
