package agy

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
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

// tokenJSON is a token file as agy 1.6.4 writes it, cut to what matters: refresh names the sign-in,
// access the last refresh.
func tokenJSON(refresh, access string) string {
	return `{"token":{"access_token":"` + access + `","refresh_token":"` + refresh + `"},"auth_method":"consumer"}`
}

// refreshIn does what agy's refresh does under home: a rename over the token file it reads.
func refreshIn(t *testing.T, home, body string) {
	t.Helper()
	p := TokenPathIn(home)
	writeTestFile(t, p+".tmp", body)
	// Only a newer token is returned, and two quick writes can share a timestamp.
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(p+".tmp", future, future); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p+".tmp", p); err != nil {
		t.Fatal(err)
	}
}

func wantLinkTo(t *testing.T, shared, link string) {
	t.Helper()
	if target, err := os.Readlink(link); err != nil || target != shared {
		t.Fatalf("%s -> %q (%v), want a link to %s", link, target, err, shared)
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
		if err := BorrowLogin(iso); err != nil {
			t.Fatal(err)
		}
		if got := filepath.Base(TokenPathIn(iso)); got != want {
			t.Fatalf("agy there reads %s, want %s", got, want)
		}
		wantLinkTo(t, filepath.Join(cliDirIn(real), want), TokenPathIn(iso))
	}
	writeTestFile(t, legacyIn(real), tokenJSON("A", "1"))
	borrow(legacyTokenName)
	refreshIn(t, iso, tokenJSON("A", "2"))

	writeTestFile(t, unifiedIn(real), tokenJSON("B", "1"))
	writeTestFile(t, unifiedSessionIn(real), "")
	borrow(unifiedTokenName)
	// The member signed in during a run: what that run refreshed belongs to the old file.
	if a, b := readTestFile(t, legacyIn(real)), readTestFile(t, unifiedIn(real)); a != tokenJSON("A", "2") || b != tokenJSON("B", "1") {
		t.Fatalf("the member's tokens: legacy %s, unified %s", a, b)
	}
	if fileExists(legacyIn(iso)) {
		t.Fatal("the previous login's token is still in the isolated home")
	}

	// A token that cannot be linked must change nothing: a run would start signed out.
	if err := os.Remove(unifiedSessionIn(real)); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(legacyIn(iso), "unremovable"), "x")
	if err := BorrowLogin(iso); err == nil || TokenPathIn(iso) != unifiedIn(iso) {
		t.Fatalf("err = %v, agy there reads %s: a failed link must change nothing", err, TokenPathIn(iso))
	}
	if err := os.RemoveAll(legacyIn(iso)); err != nil {
		t.Fatal(err)
	}
	borrow(legacyTokenName)
}

// What the member did while a run was going decides whether the token it refreshed goes back.
func TestRefreshedTokenGoesBackToItsOwnLoginOnly(t *testing.T) {
	signIn := func(t *testing.T, refresh string) {
		stage := t.TempDir()
		writeTestFile(t, unifiedIn(stage), tokenJSON(refresh, "1"))
		writeTestFile(t, unifiedSessionIn(stage), "")
		if _, err := replaceLogin(stage, os.Getenv("HOME")); err != nil {
			t.Fatal(err)
		}
	}
	refreshed := tokenJSON("A", "2")
	for name, c := range map[string]struct {
		during func(t *testing.T)
		left   string // what the run left in the isolated home
		want   string // the member's token; "" for none
	}{
		"nothing":                 {func(*testing.T) {}, refreshed, refreshed},
		"signed in again":         {func(t *testing.T) { signIn(t, "B") }, refreshed, tokenJSON("B", "1")},
		"disconnected":            {func(t *testing.T) { _ = clearLogin() }, refreshed, ""},
		"a token naming no login": {func(*testing.T) {}, tokenJSON("", "2"), tokenJSON("A", "1")},
		"a torn token":            {func(*testing.T) {}, refreshed[:20], tokenJSON("A", "1")},
		"refreshed in a session too": {func(t *testing.T) {
			writeTestFile(t, TokenPath(), tokenJSON("A", "3"))
			later := time.Now().Add(time.Hour)
			if err := os.Chtimes(TokenPath(), later, later); err != nil {
				t.Fatal(err)
			}
		}, refreshed, tokenJSON("A", "3")},
	} {
		// The next run is what finds a token whose Agent was restarted before the run returned it.
		for end, finish := range map[string]func(t *testing.T, iso string){
			"end of run": func(_ *testing.T, iso string) { ReturnLogin(iso) },
			"next run": func(t *testing.T, iso string) {
				if err := BorrowLogin(iso); err != nil {
					t.Fatal(err)
				}
			},
		} {
			t.Run(name+"/"+end, func(t *testing.T) {
				iso := t.TempDir()
				t.Setenv("HOME", t.TempDir())
				signIn(t, "A")
				if err := os.MkdirAll(cliDirIn(iso), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := BorrowLogin(iso); err != nil {
					t.Fatal(err)
				}
				c.during(t)
				refreshIn(t, iso, c.left)
				finish(t, iso)
				if c.want == "" {
					if SignedIn() {
						t.Fatalf("the ended login is back: %s", readTestFile(t, TokenPath()))
					}
					if _, err := os.Lstat(unifiedIn(iso)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("the ended login's token stays in the isolated home (%v)", err)
					}
					return
				}
				if got := readTestFile(t, TokenPath()); got != c.want {
					t.Fatalf("the member's token = %s, want %s", got, c.want)
				}
				wantLinkTo(t, TokenPath(), TokenPathIn(iso))
			})
		}
	}
}

// Two one-shots share an isolated home: the first, on the login before, can refresh its token there
// after the second has borrowed the new one.
func TestRunOnThePreviousLoginInASharedHome(t *testing.T) {
	iso := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(cliDirIn(iso), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{"A", "B"} {
		writeTestFile(t, TokenPath(), tokenJSON(login, "1"))
		if err := BorrowLogin(iso); err != nil {
			t.Fatal(err)
		}
	}
	refreshIn(t, iso, tokenJSON("A", "2"))
	ReturnLogin(iso)
	if got := readTestFile(t, TokenPath()); got != tokenJSON("B", "1") {
		t.Fatalf("the member's token = %s", got)
	}
}

// The same with a sign-in that changes the token's name: the first run then refreshes a name the
// second no longer selects, and its token must not stay in the shared home as a copy.
func TestRunOnThePreviousNameInASharedHome(t *testing.T) {
	iso := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(cliDirIn(iso), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy, unified := TokenPath(), unifiedIn(os.Getenv("HOME"))
	writeTestFile(t, legacy, tokenJSON("A", "1"))
	if err := BorrowLogin(iso); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, unified, tokenJSON("B", "1"))
	writeTestFile(t, unifiedSessionIn(os.Getenv("HOME")), "")
	if err := BorrowLogin(iso); err != nil {
		t.Fatal(err)
	}
	refreshed := tokenJSON("A", "2")
	writeTestFile(t, legacyIn(iso), refreshed)
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(legacyIn(iso), future, future); err != nil {
		t.Fatal(err)
	}
	ReturnLogin(iso)
	if a, b := readTestFile(t, legacy), readTestFile(t, unified); a != refreshed || b != tokenJSON("B", "1") {
		t.Fatalf("the member's tokens: legacy %s, unified %s", a, b)
	}
	if fileExists(legacyIn(iso)) {
		t.Fatal("a copy of the previous login's token stays in the shared home")
	}
	wantLinkTo(t, unified, TokenPathIn(iso))
}

// Another run in a shared home can refresh the token at any moment of a borrow, which must neither
// fail nor leave the home without a token meanwhile.
func TestBorrowLoginWhileAnotherRunRefreshes(t *testing.T) {
	iso := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	writeTestFile(t, TokenPath(), tokenJSON("A", "1"))
	if err := os.MkdirAll(cliDirIn(iso), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := BorrowLogin(iso); err != nil {
		t.Fatal(err)
	}
	// Newer than every refresh below, so that no borrow spends its time on a synced copy.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(TokenPath(), later, later); err != nil {
		t.Fatal(err)
	}
	link, stop, done := TokenPathIn(iso), make(chan struct{}), make(chan error, 1)
	refreshed := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if _, err := os.Lstat(link); err != nil {
				done <- err
				return
			}
			if err := os.WriteFile(link+".tmp", []byte(tokenJSON("A", "2")), 0o600); err != nil {
				done <- err
				return
			}
			if err := os.Rename(link+".tmp", link); err != nil {
				done <- err
				return
			}
			select {
			case refreshed <- struct{}{}:
			default:
			}
		}
	}()
	// Each borrow starts after a refresh, so that it has a file to replace.
	for range 200 {
		select {
		case <-refreshed:
		case err := <-done:
			t.Fatal(err)
		}
		if err := BorrowLogin(iso); err != nil {
			t.Error(err)
			break
		}
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A sign-in and a disconnect wait for the same lock, so a file that never answers must not be opened
// under it: here the session file of the isolated home.
func TestBorrowLoginDoesNotOpenAPipe(t *testing.T) {
	iso := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	writeTestFile(t, unifiedIn(os.Getenv("HOME")), tokenJSON("A", "1"))
	writeTestFile(t, unifiedSessionIn(os.Getenv("HOME")), "")
	if err := os.MkdirAll(cliDirIn(iso), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(unifiedSessionIn(iso), 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() { done <- BorrowLogin(iso) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		wantLinkTo(t, TokenPath(), TokenPathIn(iso))
	case <-time.After(10 * time.Second):
		// Ends the open, which holds the lock the tests after this one need.
		if r, err := os.OpenFile(unifiedSessionIn(iso), os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			<-done
			_ = r.Close()
		}
		t.Fatal("still opening the pipe")
	}
}

// And here the member's token.
func TestReturnLoginDoesNotReadAPipe(t *testing.T) {
	iso := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(cliDirIn(iso), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(TokenPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(TokenPath(), 0o600); err != nil {
		t.Skip(err)
	}
	refreshIn(t, iso, tokenJSON("A", "2"))
	done := make(chan struct{})
	go func() {
		defer close(done)
		ReturnLogin(iso)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		// Ends the read, which holds the lock the tests after this one need.
		if w, err := os.OpenFile(TokenPath(), os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = w.Close()
			<-done
		}
		t.Fatal("still reading the pipe")
	}
}

// The check and the write are one step for a sign-in: whichever comes first, the sign-in stays.
func TestSignInDuringAReturnStays(t *testing.T) {
	home, iso, stage := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(cliDirIn(iso), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, legacyIn(stage), tokenJSON("B", "1"))
	for range 20 {
		writeTestFile(t, legacyIn(home), tokenJSON("A", "1"))
		if err := BorrowLogin(iso); err != nil {
			t.Fatal(err)
		}
		refreshIn(t, iso, tokenJSON("A", "2"))
		done := make(chan struct{})
		go func() {
			defer close(done)
			ReturnLogin(iso)
		}()
		_, err := replaceLogin(stage, home)
		<-done
		if err != nil {
			t.Fatal(err)
		}
		if got := readTestFile(t, legacyIn(home)); got != tokenJSON("B", "1") {
			t.Fatalf("the member's token = %s", got)
		}
	}
}
