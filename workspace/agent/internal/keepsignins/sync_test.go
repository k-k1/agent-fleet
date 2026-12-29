package keepsignins

import (
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	awsToken   = ".aws/sso/cache/0a1b.json"
	gcloudCred = ".local/state/agent-fleet/gcloud/credentials.db"
	gcloudConf = ".local/state/agent-fleet/gcloud/configurations/config_af-prod"
	agyLegacy  = ".gemini/antigravity-cli/antigravity-oauth-token"
	agyUnified = ".gemini/antigravity-cli/antigravity-oauth-token-unified"
	agySession = ".gemini/antigravity-cli/antigravity-oauth-token-unified-session"
	agyState   = ".gemini/antigravity-cli/jetski_state.pbtxt"
	agyOnboard = ".gemini/antigravity-cli/cache/onboarding.json"
	grokAuth   = ".grok/auth.json"
	kiroDB     = ".local/share/kiro-cli/data.sqlite3"
	opencodeDB = ".local/share/opencode/opencode.db"
)

// plainFiles are sign-in files a byte copy carries.
var plainFiles = []string{awsToken, gcloudCred, gcloudConf, agyLegacy, agyUnified, agySession, agyState, agyOnboard, grokAuth}

const kiroSchema = `
CREATE TABLE migrations (id INTEGER PRIMARY KEY, version INTEGER NOT NULL);
CREATE TABLE auth_kv (key TEXT PRIMARY KEY, value TEXT);
CREATE TABLE conversations (key TEXT PRIMARY KEY, value TEXT);
INSERT INTO migrations VALUES (1, 1), (2, 2);`

// opencodeSchema has what a schema copy can trip over beside the login: a view, a trigger that
// writes rows, a generated column, an AUTOINCREMENT and a full-text table with its shadows.
const opencodeSchema = `
CREATE TABLE migration (id TEXT PRIMARY KEY, time_completed INTEGER NOT NULL);
CREATE TABLE account (id text PRIMARY KEY, email text NOT NULL, email_len integer AS (length(email)));
CREATE TABLE account_state (id integer PRIMARY KEY, active_account_id text REFERENCES account(id));
CREATE TABLE credential (id text PRIMARY KEY, value text NOT NULL);
CREATE TABLE session_message (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT);
CREATE VIRTUAL TABLE message_fts USING fts5(body);
CREATE TABLE audit (what TEXT);
CREATE INDEX session_message_body ON session_message(body);
CREATE VIEW emails AS SELECT email FROM account;
CREATE TRIGGER on_credential AFTER INSERT ON credential BEGIN INSERT INTO audit VALUES (new.id); END;
INSERT INTO migration VALUES ('0001', 1), ('0002', 2);
PRAGMA user_version = 7;`

func openDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func execDB(t *testing.T, path string, stmts ...string) {
	t.Helper()
	db := openDB(t, path)
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func queryDB(t *testing.T, path, query string) string {
	t.Helper()
	db := openDB(t, path)
	var s sql.NullString
	if err := db.QueryRow(query).Scan(&s); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	db.Close()
	return s.String
}

func put(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "(none)"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// signedInHome is a home with every sign-in and some history.
func signedInHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, f := range plainFiles {
		put(t, filepath.Join(home, f), "mine "+f)
	}
	execDB(t, filepath.Join(home, kiroDB), kiroSchema,
		`INSERT INTO auth_kv VALUES ('kirocli:odic:token', 'kiro-token')`,
		`INSERT INTO conversations VALUES ('c1', 'kiro history')`)
	execDB(t, filepath.Join(home, opencodeDB), `PRAGMA journal_mode = WAL`, opencodeSchema,
		`INSERT INTO account(id, email) VALUES ('a1', 'a@example.com')`,
		`INSERT INTO account_state VALUES (1, 'a1')`,
		`INSERT INTO credential VALUES ('c1', 'opencode-key')`,
		`INSERT INTO session_message(body) VALUES ('opencode history')`,
		`INSERT INTO message_fts VALUES ('opencode history')`)
	return home
}

func mustSync(t *testing.T, home, keep string) {
	t.Helper()
	if err := Sync(home, keep); err != nil {
		t.Fatal(err)
	}
}

func assertSignedIn(t *testing.T, home string) {
	t.Helper()
	for _, f := range plainFiles {
		if got := read(t, filepath.Join(home, f)); got != "mine "+f {
			t.Errorf("~/%s = %q", f, got)
		}
	}
	if got := queryDB(t, filepath.Join(home, kiroDB), `SELECT value FROM auth_kv`); got != "kiro-token" {
		t.Errorf("kiro login = %q", got)
	}
	if got := queryDB(t, filepath.Join(home, opencodeDB),
		`SELECT email || ' ' || (SELECT value FROM credential) FROM account JOIN account_state ON active_account_id = account.id`); got != "a@example.com opencode-key" {
		t.Errorf("opencode login = %q", got)
	}
}

// A home volume that is deleted and built anew gets every sign-in back, and not the history.
func TestANewHomeGetsTheSignInsBack(t *testing.T) {
	keep := t.TempDir()
	mustSync(t, signedInHome(t), keep)

	home := t.TempDir()
	mustSync(t, home, keep)
	assertSignedIn(t, home)
	if got := queryDB(t, filepath.Join(home, kiroDB), `SELECT count(*) FROM conversations`); got != "0" {
		t.Errorf("kiro conversations came along: %s", got)
	}
	oc := filepath.Join(home, opencodeDB)
	for q, want := range map[string]string{
		`SELECT count(*) FROM session_message`:         "0",
		`SELECT count(*) FROM message_fts`:             "0",
		`SELECT count(*) FROM audit`:                   "0",
		`SELECT count(*) FROM migration`:               "2",
		`SELECT group_concat(email) FROM emails`:       "a@example.com",
		`SELECT email_len FROM account`:                "13",
		`SELECT user_version FROM pragma_user_version`: "7",
		`SELECT count(*) FROM sqlite_master WHERE name IN ('session_message_body', 'on_credential')`: "2",
		`PRAGMA integrity_check`: "ok",
	} {
		if got := queryDB(t, oc, q); got != want {
			t.Errorf("restored opencode.db: %s = %q, want %q", q, got, want)
		}
	}
	for _, p := range []string{awsToken, kiroDB, opencodeDB} {
		if fi, err := os.Stat(filepath.Join(home, p)); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("~/%s: %v, %v, want mode 0600", p, fi, err)
		}
	}
	// The restored home is the member's own from now on.
	if err := os.Remove(filepath.Join(home, grokAuth)); err != nil {
		t.Fatal(err)
	}
	mustSync(t, home, keep)
	third := t.TempDir()
	mustSync(t, third, keep)
	if got := read(t, filepath.Join(third, grokAuth)); got != "(none)" {
		t.Errorf("a sign-out in the restored home did not reach the copy: %q", got)
	}
}

// Nothing of the conversations reaches the keep volume.
func TestTheCopiesHoldNoHistory(t *testing.T) {
	keep := t.TempDir()
	mustSync(t, signedInHome(t), keep)
	n := 0
	err := filepath.WalkDir(keep, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		if strings.Contains(read(t, p), "history") {
			t.Errorf("%s holds conversations", p)
		}
		return nil
	})
	if err != nil || n != len(plainFiles)+3 {
		t.Errorf("%d files on the keep volume (%v), want the sign-ins, two databases and the id", n, err)
	}
}

// What the member signed out of does not come back, neither at the next start nor in a new home.
func TestASignOutIsNotUndone(t *testing.T) {
	keep, home := t.TempDir(), signedInHome(t)
	mustSync(t, home, keep)
	for _, f := range []string{awsToken, gcloudCred, agyLegacy, agyUnified, agySession, grokAuth} {
		if err := os.Remove(filepath.Join(home, f)); err != nil {
			t.Fatal(err)
		}
	}
	execDB(t, filepath.Join(home, kiroDB), `DELETE FROM auth_kv`)
	execDB(t, filepath.Join(home, opencodeDB), `DELETE FROM credential`, `DELETE FROM account_state`, `DELETE FROM account`)
	mustSync(t, home, keep)

	fresh := t.TempDir()
	mustSync(t, fresh, keep)
	for _, h := range []string{home, fresh} {
		for _, f := range []string{awsToken, gcloudCred, agyLegacy, agyUnified, agySession, grokAuth} {
			if got := read(t, filepath.Join(h, f)); got != "(none)" {
				t.Errorf("%s came back: %q", f, got)
			}
		}
	}
	for _, db := range []string{kiroDB, opencodeDB} {
		if got := read(t, filepath.Join(fresh, db)); got != "(none)" {
			t.Errorf("%s was restored without a login", db)
		}
	}
}

// Two homes from one golden snapshot carry the same id file. Neither may pass for the other, or
// for the member's own home after an erase.
func TestAHomeFromTheGoldenSnapshotIsNew(t *testing.T) {
	golden := t.TempDir()
	mustSync(t, golden, t.TempDir())
	seed := read(t, filepath.Join(golden, homeStatePath))
	fromGolden := func() string {
		home := t.TempDir()
		put(t, filepath.Join(home, homeStatePath), seed)
		// A CLI that ran in the golden made its database.
		execDB(t, filepath.Join(home, opencodeDB), `PRAGMA journal_mode = WAL`, opencodeSchema,
			`INSERT INTO session_message(body) VALUES ('kept')`)
		return home
	}

	keep, home := t.TempDir(), fromGolden()
	mustSync(t, home, keep)
	if read(t, filepath.Join(home, homeStatePath)) == seed {
		t.Fatal("the member's home kept the golden's id")
	}
	put(t, filepath.Join(home, grokAuth), "mine")
	execDB(t, filepath.Join(home, opencodeDB), `INSERT INTO credential VALUES ('c1', 'opencode-key')`)
	mustSync(t, home, keep)

	again := fromGolden()
	mustSync(t, again, keep)
	if got := read(t, filepath.Join(again, grokAuth)); got != "mine" {
		t.Errorf("grok after an erase = %q", got)
	}
	if got := queryDB(t, filepath.Join(again, opencodeDB),
		`SELECT value || ' ' || (SELECT body FROM session_message) FROM credential`); got != "opencode-key kept" {
		t.Errorf("the rows were not added to the golden's opencode.db: %q", got)
	}
}

// A login newer than the copy stays, and nothing of the copied one is mixed into it: agy would
// read the copied unified token instead of the member's new legacy one.
func TestARestoreLeavesASignedInHomeAlone(t *testing.T) {
	keep := t.TempDir()
	mustSync(t, signedInHome(t), keep)
	home := t.TempDir()
	put(t, filepath.Join(home, agyLegacy), "newer")
	execDB(t, filepath.Join(home, kiroDB), kiroSchema, `INSERT INTO auth_kv VALUES ('kirocli:odic:token', 'newer')`)
	mustSync(t, home, keep)
	if got := read(t, filepath.Join(home, agyLegacy)); got != "newer" {
		t.Errorf("agy token = %q", got)
	}
	if got := read(t, filepath.Join(home, agySession)); got != "(none)" {
		t.Error("the copied agy login was mixed into the newer one")
	}
	if got := queryDB(t, filepath.Join(home, kiroDB), `SELECT group_concat(value) FROM auth_kv`); got != "newer" {
		t.Errorf("kiro login = %q", got)
	}
	if got := read(t, filepath.Join(home, grokAuth)); got != "mine "+grokAuth {
		t.Errorf("grok, not signed in at home, = %q", got)
	}
}

// staleWAL is the -wal of a database that is gone, valid enough for SQLite to replay it into
// whatever database it finds beside it.
func staleWAL(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db")
	db := openDB(t, path)
	for _, s := range []string{`PRAGMA journal_mode = WAL`, kiroSchema, `INSERT INTO auth_kv VALUES ('kirocli:odic:token', 'stale')`} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	return read(t, path+"-wal")
}

// One unit that cannot be restored keeps its copy and is tried again; the others go on, and a
// sign-out of theirs still counts.
func TestAFailedRestoreIsTriedAgainOnItsOwn(t *testing.T) {
	keep := t.TempDir()
	mustSync(t, signedInHome(t), keep)
	home := t.TempDir()
	put(t, filepath.Join(home, kiroDB), "not a database")
	if err := Sync(home, keep); err == nil || !strings.Contains(err.Error(), "kiro") {
		t.Fatalf("err = %v, want one naming kiro", err)
	}
	if got := read(t, filepath.Join(home, grokAuth)); got != "mine "+grokAuth {
		t.Fatalf("grok = %q", got)
	}
	if err := os.Remove(filepath.Join(home, grokAuth)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home, kiroDB)); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(home, kiroDB+"-wal"), staleWAL(t))
	mustSync(t, home, keep)
	if got := queryDB(t, filepath.Join(home, kiroDB), `SELECT value FROM auth_kv`); got != "kiro-token" {
		t.Errorf("kiro login = %q", got)
	}
	if got := read(t, filepath.Join(home, grokAuth)); got != "(none)" {
		t.Error("grok came back with the retry")
	}
}

// A restore cut off halfway by a kill is finished by the next start. Taking the half for a login
// of the member's own would delete the other half from the copies.
func TestAKilledRestoreIsFinished(t *testing.T) {
	keep := t.TempDir()
	mustSync(t, signedInHome(t), keep)
	home := t.TempDir()
	id := strings.TrimSpace(read(t, filepath.Join(keep, keepDir, keepIDName)))
	if err := writeHomeState(home, homeState{ID: id, Pending: []string{"gcloud", "agy", "aws", "grok", "kiro", "opencode"}}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{gcloudCred, agyLegacy} {
		put(t, filepath.Join(home, f), "mine "+f)
	}
	mustSync(t, home, keep)
	assertSignedIn(t, home)
	mustSync(t, home, keep)
	third := t.TempDir()
	mustSync(t, third, keep)
	assertSignedIn(t, third)
}

// A restore that fails leaves nothing of the login in the home, whichever side failed.
func TestAFailedRestoreLeavesNoHalfALogin(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores the file mode this relies on")
	}
	for name, breakIt := range map[string]func(t *testing.T, home, keep string) (mend func()){
		"copy unreadable": func(t *testing.T, home, keep string) func() {
			p := filepath.Join(keep, keepDir, gcloudCred)
			if err := os.Chmod(p, 0); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Chmod(p, 0o600) }
		},
		"home not writable": func(t *testing.T, home, keep string) func() {
			p := filepath.Join(home, gcloudCred)
			if err := os.MkdirAll(p, 0o700); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Remove(p) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			keep, home := t.TempDir(), t.TempDir()
			mustSync(t, signedInHome(t), keep)
			mend := breakIt(t, home, keep)
			if err := Sync(home, keep); err == nil || !strings.Contains(err.Error(), "gcloud") {
				t.Fatalf("err = %v, want one naming gcloud", err)
			}
			if got := read(t, filepath.Join(home, gcloudConf)); got != "(none)" {
				t.Errorf("half a gcloud login was left: %q", got)
			}
			mend()
			mustSync(t, home, keep)
			assertSignedIn(t, home)
		})
	}
}

// Copies whose id is gone are restored, not deleted from a home that lacks them.
func TestCopiesWithoutTheirIDAreRestored(t *testing.T) {
	keep, home := t.TempDir(), t.TempDir()
	mustSync(t, signedInHome(t), keep)
	if err := os.Remove(filepath.Join(keep, keepDir, keepIDName)); err != nil {
		t.Fatal(err)
	}
	mustSync(t, home, keep)
	assertSignedIn(t, home)
	mustSync(t, home, keep)
	assertSignedIn(t, home)
}

// A database that cannot be read does not cost the copy made of it before.
func TestAnUnreadableDatabaseLeavesTheCopy(t *testing.T) {
	keep, home := t.TempDir(), signedInHome(t)
	mustSync(t, home, keep)
	copied := read(t, filepath.Join(keep, keepDir, kiroDB))
	put(t, filepath.Join(home, kiroDB), "not a database")
	if err := Sync(home, keep); err == nil {
		t.Fatal("no error for a broken database")
	}
	if got := read(t, filepath.Join(keep, keepDir, kiroDB)); got != copied {
		t.Error("the copy was changed")
	}
}

// The last commits of a CLI that was killed are in the -wal file.
func TestALoginInTheWALIsCopied(t *testing.T) {
	live, home, keep := t.TempDir(), t.TempDir(), t.TempDir()
	db := openDB(t, filepath.Join(live, "db"))
	for _, s := range []string{`PRAGMA journal_mode = WAL`, opencodeSchema, `INSERT INTO credential VALUES ('c1', 'in the wal')`} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	// Copied with the database open, as a kill would leave them.
	for _, side := range []string{"", "-wal"} {
		put(t, filepath.Join(home, opencodeDB+side), read(t, filepath.Join(live, "db"+side)))
	}
	mustSync(t, home, keep)
	if got := queryDB(t, filepath.Join(keep, keepDir, opencodeDB), `SELECT value FROM credential`); got != "in the wal" {
		t.Errorf("copied login = %q", got)
	}
}

// A start that changes nothing writes nothing to the keep volume.
func TestAnUnchangedHomeWritesNothing(t *testing.T) {
	keep, home := t.TempDir(), signedInHome(t)
	mustSync(t, home, keep)
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	var files []string
	_ = filepath.WalkDir(keep, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, p)
			err = os.Chtimes(p, old, old)
		}
		return err
	})
	mustSync(t, home, keep)
	for _, p := range files {
		if fi, err := os.Stat(p); err != nil || !fi.ModTime().Equal(old) {
			t.Errorf("%s was written again (%v)", p, err)
		}
	}
}

// A pipe or a link inside a copied directory is passed over: reading the one would hang the
// start, and the other can point anywhere.
func TestOnlyPlainFilesAreCopied(t *testing.T) {
	keep, home := t.TempDir(), signedInHome(t)
	secret := filepath.Join(t.TempDir(), "elsewhere")
	put(t, secret, "x")
	if err := os.Symlink(secret, filepath.Join(home, ".aws/sso/cache/link.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(home, grokAuth)); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".aws/sso/cache/pipe.json", grokAuth} {
		if err := syscall.Mkfifo(filepath.Join(home, p), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustSync(t, home, keep)
	if got := read(t, filepath.Join(keep, keepDir, ".aws/sso/cache/link.json")); got != "(none)" {
		t.Errorf("a link was followed: %q", got)
	}
	for _, p := range []string{".aws/sso/cache/pipe.json", grokAuth} {
		if _, err := os.Lstat(filepath.Join(keep, keepDir, p)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a pipe reached the keep volume as %s", p)
		}
	}
}

// The Control Plane's Clean home and this package keep the same sign-ins, and that Clean home
// keeps the file that says the home is the member's own.
func TestTheControlPlaneKeepsTheSameSignIns(t *testing.T) {
	src := "../../../../control-plane/internal/runtime/home_keep.go"
	f, err := parser.ParseFile(token.NewFileSet(), src, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	literals := map[string][]string{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, s := range g.Specs {
			v, ok := s.(*ast.ValueSpec)
			if !ok {
				continue
			}
			ast.Inspect(v, func(n ast.Node) bool {
				if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
					p, _ := strconv.Unquote(l.Value)
					literals[v.Names[0].Name] = append(literals[v.Names[0].Name], p)
				}
				return true
			})
		}
	}
	var mine []string
	for _, u := range units {
		mine = append(mine, u.paths()...)
	}
	theirs := literals["homeKeepSignIns"]
	slices.Sort(mine)
	slices.Sort(theirs)
	if !slices.Equal(mine, theirs) {
		t.Errorf("sign-ins copied here:\n %v\nkept by the Control Plane (%s):\n %v", mine, src, theirs)
	}
	if got := literals["homeKeepID"]; !slices.Equal(got, []string{homeStatePath}) {
		t.Errorf("homeKeepID = %v, want %s", got, homeStatePath)
	}
}
