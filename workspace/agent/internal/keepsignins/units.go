// Package keepsignins carries the member's sign-ins between the home and the volume that
// outlives it (AF_WS_KEEP: ecs-ec2 and kubernetes). An administrator's Clean home on ecs-ec2
// deletes the home volume; the top-level credentials survive it as links into that volume
// (workspace/entrypoint.sh), and what is listed here survives as copies.
//
// Copies and not links, because none of these files can be a link: gcloud's root is refused as
// one (cloudexec.PrivateDir), agy replaces its token by rename and signs out by removing it,
// which would remove the link alone, and two are SQLite databases, which must not be used over
// NFS.
package keepsignins

import (
	"bytes"
	"os"
	"path/filepath"
)

// unit is one sign-in: the files that are only valid together, restored together or not at all.
type unit struct {
	name string
	// files are copied byte for byte, tree is a directory copied whole, and db is a database of
	// which only the login is copied. All are paths under the home.
	files []string
	tree  string
	db    *database
	// login are the paths any one of which says this home is signed in: a file, or a directory
	// with a file in it. Unused for a database, whose rows say it.
	login []string
}

// database is a sign-in kept as rows beside the conversations. The copy has the whole schema,
// so the CLI can open it in a home that has no database yet, and the rows of these tables only.
type database struct {
	path string
	// login are the tables that hold the sign-in, extra the ones that go with it.
	login, extra []string
	// migrations is where the CLI notes which schema changes it has made. Without its rows the
	// CLI would make them all again on the copied schema, and fail.
	migrations string
}

// units has to name what the Control Plane's Clean home keeps
// (control-plane/internal/runtime/home_keep.go, homeKeepSignIns); a test compares the two.
var units = []unit{
	{name: "aws", tree: ".aws/sso/cache", login: []string{".aws/sso/cache"}},
	{name: "gcloud", tree: ".local/state/agent-fleet/gcloud",
		login: []string{".local/state/agent-fleet/gcloud/credentials.db"}},
	{name: "agy",
		files: []string{
			".gemini/antigravity-cli/antigravity-oauth-token",
			".gemini/antigravity-cli/antigravity-oauth-token-unified",
			".gemini/antigravity-cli/antigravity-oauth-token-unified-session",
			".gemini/antigravity-cli/jetski_state.pbtxt",
			".gemini/antigravity-cli/cache/onboarding.json",
		},
		login: []string{
			".gemini/antigravity-cli/antigravity-oauth-token",
			".gemini/antigravity-cli/antigravity-oauth-token-unified",
		}},
	{name: "grok", files: []string{".grok/auth.json"}, login: []string{".grok/auth.json"}},
	{name: "kiro", db: &database{
		path:       ".local/share/kiro-cli/data.sqlite3",
		login:      []string{"auth_kv"},
		migrations: "migrations",
	}},
	{name: "opencode", db: &database{
		path:       ".local/share/opencode/opencode.db",
		login:      []string{"credential", "account", "control_account"},
		extra:      []string{"account_state"},
		migrations: "migration",
	}},
}

// homeStatePath, under the home, says which keep volume this home belongs to. The Control
// Plane's Clean home keeps it (homeKeepID): a home emptied in place is still the member's own.
const homeStatePath = ".local/state/agent-fleet/keep-home.json"

// The copies and the id sit in one directory of the keep volume, beside the entries the
// entrypoint links to.
const (
	keepDir    = ".sign-ins"
	keepIDName = "home-id"
)

func (u unit) paths() []string {
	switch {
	case u.db != nil:
		return []string{u.db.path}
	case u.tree != "":
		return []string{u.tree}
	}
	return u.files
}

// ownLogin reports a login in home that did not come from the copies. Login files equal to the
// copied ones are what a restore that was killed halfway left, and the rest has to follow.
func (u unit) ownLogin(home, copies string) (bool, error) {
	if u.db != nil {
		return u.db.signedIn(filepath.Join(home, u.db.path))
	}
	for _, p := range u.login {
		files, err := regularFiles(filepath.Join(home, p))
		if err != nil {
			return false, err
		}
		for _, f := range files {
			mine, err := os.ReadFile(filepath.Join(home, p, f))
			if err != nil {
				return false, err
			}
			copied, err := os.ReadFile(filepath.Join(copies, p, f))
			if err != nil && !missing(err) {
				return false, err
			}
			if err != nil || !bytes.Equal(mine, copied) {
				return true, nil
			}
		}
	}
	return false, nil
}
