package agy

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func legacyIn(home string) string  { return filepath.Join(cliDirIn(home), legacyTokenName) }
func unifiedIn(home string) string { return filepath.Join(cliDirIn(home), unifiedTokenName) }

func readTestFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// agy's own rule, traced on 1.6.4: only the session file decides, and the other token is no
// fallback. A looser rule would show a login agy does not use.
func TestTokenPathFollowsTheSessionFile(t *testing.T) {
	for name, c := range map[string]struct {
		files    []string
		want     string
		signedIn bool
	}{
		"nothing":                    {nil, legacyTokenName, false},
		"legacy":                     {[]string{legacyTokenName}, legacyTokenName, true},
		"unified, not committed":     {[]string{unifiedTokenName}, legacyTokenName, false},
		"unified":                    {[]string{unifiedTokenName, unifiedSessionName}, unifiedTokenName, true},
		"unified beside a legacy":    {[]string{legacyTokenName, unifiedTokenName, unifiedSessionName}, unifiedTokenName, true},
		"session file, legacy token": {[]string{legacyTokenName, unifiedSessionName}, unifiedTokenName, false},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			for _, f := range c.files {
				writeTestFile(t, filepath.Join(cliDirIn(home), f), `{"id_token_email":"`+f+`@example.com"}`)
			}
			if got := filepath.Base(TokenPath()); got != c.want {
				t.Errorf("token file = %s, want %s", got, c.want)
			}
			if SignedIn() != c.signedIn || Status()["connected"] != c.signedIn {
				t.Errorf("SignedIn = %v, Status = %v, want %v", SignedIn(), Status()["connected"], c.signedIn)
			}
			if want := c.want + "@example.com"; c.signedIn && accountEmail() != want {
				t.Errorf("account = %q, want %q", accountEmail(), want)
			}
		})
	}
}

// The staged sign-in must be the login afterwards, whichever kind the home had before.
func TestInstallLoginSelectsTheStagedToken(t *testing.T) {
	stageUnified := func(t *testing.T) string {
		stage := t.TempDir()
		writeTestFile(t, unifiedIn(stage), "new-unified")
		writeTestFile(t, unifiedSessionIn(stage), "")
		return stage
	}
	t.Run("unified over a legacy login", func(t *testing.T) {
		home := t.TempDir()
		writeTestFile(t, legacyIn(home), "old-legacy")
		if err := installLogin(stageUnified(t), home); err != nil {
			t.Fatal(err)
		}
		if got := readTestFile(t, TokenPathIn(home)); got != "new-unified" {
			t.Fatalf("login = %q", got)
		}
		// Running agy sessions still refresh the login they started with.
		if got := readTestFile(t, legacyIn(home)); got != "old-legacy" {
			t.Fatalf("legacy token = %q", got)
		}
	})
	t.Run("unified again", func(t *testing.T) {
		home := t.TempDir()
		writeTestFile(t, unifiedIn(home), "old-unified")
		writeTestFile(t, unifiedSessionIn(home), "")
		if err := installLogin(stageUnified(t), home); err != nil {
			t.Fatal(err)
		}
		if got := readTestFile(t, TokenPathIn(home)); got != "new-unified" {
			t.Fatalf("login = %q", got)
		}
	})
	t.Run("legacy over a unified login", func(t *testing.T) {
		stage, home := t.TempDir(), t.TempDir()
		writeTestFile(t, legacyIn(stage), "new-legacy")
		writeTestFile(t, unifiedIn(home), "old-unified")
		writeTestFile(t, unifiedSessionIn(home), "")
		if err := installLogin(stage, home); err != nil {
			t.Fatal(err)
		}
		if got := readTestFile(t, TokenPathIn(home)); got != "new-legacy" {
			t.Fatalf("login = %q", got)
		}
	})
	t.Run("a stage without a login changes nothing", func(t *testing.T) {
		stage, home := t.TempDir(), t.TempDir()
		writeTestFile(t, unifiedIn(stage), "never committed")
		writeTestFile(t, unifiedIn(home), "old-unified")
		writeTestFile(t, unifiedSessionIn(home), "")
		if err := installLogin(stage, home); err == nil {
			t.Fatal("installed a sign-in that was not committed")
		}
		if got := readTestFile(t, TokenPathIn(home)); got != "old-unified" {
			t.Fatalf("login = %q", got)
		}
	})
}

// A disconnect that left one token would connect again as soon as the session file is gone.
func TestClearLoginRemovesEveryFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	files := []string{legacyIn(home), unifiedIn(home), unifiedSessionIn(home)}
	for _, p := range files {
		writeTestFile(t, p, "x")
	}
	if err := clearLogin(); err != nil {
		t.Fatal(err)
	}
	for _, p := range files {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there (%v)", filepath.Base(p), err)
		}
	}
	if err := clearLogin(); err != nil {
		t.Errorf("a second disconnect: %v", err)
	}
}

func TestClearLoginKeepsTheChoiceWhenTheTokenStays(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeTestFile(t, filepath.Join(unifiedIn(home), "unremovable"), "x")
	writeTestFile(t, unifiedSessionIn(home), "")
	if err := clearLogin(); !errors.Is(err, errLogoutFailed) {
		t.Fatalf("err = %v", err)
	}
	if TokenPath() != unifiedIn(home) {
		t.Fatal("the token that could not be removed is no longer the login")
	}
}

// An isolated home keeps its files between runs, so it must follow the member's next sign-in.
func TestBorrowLoginFollowsTheMember(t *testing.T) {
	real, iso := t.TempDir(), t.TempDir()
	t.Setenv("HOME", real)
	if err := os.MkdirAll(cliDirIn(iso), 0o700); err != nil {
		t.Fatal(err)
	}
	borrow := func(want string) {
		t.Helper()
		var shared, link string
		before := TokenPathIn(iso)
		err := BorrowLogin(iso, func(s, l string) error {
			shared, link = s, l
			// agy may start in a shared home right now: it must still read the login used before.
			if TokenPathIn(iso) != before {
				t.Error("the new name was selected before its token was there")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if shared != filepath.Join(cliDirIn(real), want) || link != filepath.Join(cliDirIn(iso), want) || TokenPathIn(iso) != link {
			t.Fatalf("shared %s, link %s, agy there reads %s", shared, link, TokenPathIn(iso))
		}
		if s, l := BorrowedToken(iso); s != shared || l != link {
			t.Fatalf("BorrowedToken = %s, %s", s, l)
		}
	}
	writeTestFile(t, legacyIn(real), "legacy")
	borrow(legacyTokenName)
	writeTestFile(t, legacyIn(iso), "left by a run")

	writeTestFile(t, unifiedIn(real), "unified")
	writeTestFile(t, unifiedSessionIn(real), "")
	// The member signed in during a run: what that run refreshed belongs to the old file.
	if s, l := BorrowedToken(iso); s != legacyIn(real) || l != legacyIn(iso) {
		t.Fatalf("BorrowedToken = %s, %s", s, l)
	}
	borrow(unifiedTokenName)
	if fileExists(legacyIn(iso)) {
		t.Fatal("the previous login's token is still in the isolated home")
	}

	if err := os.Remove(unifiedSessionIn(real)); err != nil {
		t.Fatal(err)
	}
	if err := BorrowLogin(iso, func(string, string) error { return errors.New("no link") }); err == nil || TokenPathIn(iso) != unifiedIn(iso) {
		t.Fatalf("err = %v, agy there reads %s: a failed link must change nothing", err, TokenPathIn(iso))
	}
	borrow(legacyTokenName)
}
