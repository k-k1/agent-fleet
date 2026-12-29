// home_keep.go — what a Clean home leaves in the home, and the removal around it.
//
// Every adapter removes the same set in its own place: docker and native on the CP's host,
// ecs in its home task, kubernetes and ecs-ec2 through a shell command. The two walkers
// below, one in Go and one generated for sh, read the one keep list.
package runtime

import (
	"context"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

// homeKeep are the top-level ~ entries preserved by a "clean home": connection
// secrets and auth/identity. Claude login also survives because it lives outside home (a
// separate claude-config mount, docs/17 P3-5). ecs-ec2 keeps the same seven on EFS instead
// of in the home (workspace/entrypoint.sh, AF_WS_KEEP), which is why an administrator's
// Clean home there can delete the whole home volume (ecsEC2Runtime.EraseHome).
var homeKeep = map[string]bool{
	".config":          true, // agent-fleet encrypted secrets store (git/agent connections)
	".ssh":             true, // git over SSH
	".git-credentials": true, // git over HTTPS
	".gitconfig":       true, // git identity
	".claude":          true, // Claude CLI state
	".claude.json":     true,
	".codex":           true, // Codex CLI auth
}

// homeKeepSignIns are the sign-ins that sit inside a tree a Clean home removes, as paths
// under ~. Only what a sign-in needs is listed: the trees around it hold history, caches and
// installed tools, which are what a Clean home is for.
//
// Where a volume outlives the home (AF_WS_KEEP), the workspace copies them there at every start
// and puts them back into a home built new, so ecs-ec2's EraseHome keeps them too. That side has
// its own list (workspace/agent/internal/keepsignins), and a test there compares the two.
var homeKeepSignIns = slices.Concat(
	[]string{
		// AWS SSO tokens and client registrations. ~/.aws/config is written again from Settings.
		".aws/sso/cache",
		// The Agent's own gcloud root. All of it is the login: the credentials, and the
		// configurations that say which account each profile signed in with.
		".local/state/agent-fleet/gcloud",
		// agy: the token under either name, the empty file that picks the name, and the two
		// files without which its sessions open on the first-run screens again.
		".gemini/antigravity-cli/antigravity-oauth-token",
		".gemini/antigravity-cli/antigravity-oauth-token-unified",
		".gemini/antigravity-cli/antigravity-oauth-token-unified-session",
		".gemini/antigravity-cli/jetski_state.pbtxt",
		".gemini/antigravity-cli/cache/onboarding.json",
		".grok/auth.json",
	},
	// These two keep the login as rows of the database that also holds their conversations.
	// The file is the smallest unit a removal can keep, so the conversations stay with it.
	sqliteFiles(".local/share/kiro-cli/data.sqlite3"),
	sqliteFiles(".local/share/opencode/opencode.db"),
)

// homeKeepID is the file by which that copying knows the member's own home from a new one. A home
// emptied in place without it would be taken for new, and a login the member signed out of since
// the last start would come back.
const homeKeepID = ".local/state/agent-fleet/keep-home.json"

// sqliteFiles is a database with the files SQLite keeps beside it. A process that was killed
// leaves its last commits in -wal, or a half-done change to undo in -journal: the database
// without them has lost a login, or is corrupt.
func sqliteFiles(db string) []string {
	return []string{db, db + "-wal", db + "-shm", db + "-journal"}
}

// keepNode is one directory of the keep list: an entry with a nil node is kept whole, one
// with children is a directory of which only the children are kept, and the rest goes.
type keepNode map[string]keepNode

var homeKeepTree = newKeepTree()

func newKeepTree() keepNode {
	root := keepNode{}
	for name := range homeKeep {
		root[name] = nil
	}
	for _, p := range append(slices.Clone(homeKeepSignIns), homeKeepID) {
		n := root
		parts := strings.Split(p, "/")
		for _, dir := range parts[:len(parts)-1] {
			if n[dir] == nil {
				n[dir] = keepNode{}
			}
			n = n[dir]
		}
		n[parts[len(parts)-1]] = nil
	}
	return root
}

func (n keepNode) names() []string {
	var out []string
	for name := range n {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// cleanHomeRoot removes everything in the home but homeKeepTree. remove deletes one entry,
// given by its path under the home. A directory on the way to a kept path is entered only
// when it is a real directory: a link or a file in its place holds nothing of the login and
// goes like any other entry. A directory in which nothing was kept goes too.
func cleanHomeRoot(ctx context.Context, home *os.Root, remove func(rel string) error) error {
	_, err := cleanKeeping(ctx, home, ".", homeKeepTree, remove)
	return err
}

func cleanKeeping(ctx context.Context, home *os.Root, dir string, keep keepNode, remove func(rel string) error) (kept bool, err error) {
	entries, err := fs.ReadDir(home.FS(), dir)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		child, listed := keep[e.Name()]
		if listed && child == nil {
			kept = true
			continue
		}
		rel := path.Join(dir, e.Name())
		if listed && e.IsDir() {
			sub, err := cleanKeeping(ctx, home, rel, child, remove)
			if err != nil {
				return false, err
			}
			if sub {
				kept = true
				continue
			}
		}
		if err := remove(rel); err != nil {
			return false, err
		}
	}
	return kept, nil
}

// homeCleanShell is cleanHomeRoot for sh, run where the home can only be reached by a
// command. home is an existing directory. Every step exits 1 on failure instead of relying
// on the caller's set -e, because one caller has none.
func homeCleanShell(home string) string {
	var steps []string
	var walk func(dir string, keep keepNode)
	walk = func(dir string, keep keepNode) {
		var not []string
		for _, name := range keep.names() {
			not = append(not, "! -name "+shellQuote(name))
		}
		d := shellQuote(dir)
		empty := "find " + d + " -mindepth 1 -maxdepth 1 " + strings.Join(not, " ") +
			" -exec rm -rf --one-file-system -- {} + || exit 1"
		if dir == home {
			steps = append(steps, empty)
		} else {
			steps = append(steps, "if [ -d "+d+" ] && [ ! -L "+d+" ]; then "+empty+
				"; else rm -rf --one-file-system -- "+d+" || exit 1; fi")
		}
		for _, name := range keep.names() {
			if keep[name] != nil {
				walk(dir+"/"+name, keep[name])
			}
		}
		if dir != home {
			steps = append(steps, "if [ -d "+d+" ]; then rmdir --ignore-fail-on-non-empty -- "+d+" || exit 1; fi")
		}
	}
	walk(home, homeKeepTree)
	return strings.Join(steps, "; ")
}

// homeKeepPaths are the paths under the home kept whole, sorted.
func homeKeepPaths() []string {
	var out []string
	var walk func(dir string, keep keepNode)
	walk = func(dir string, keep keepNode) {
		for _, name := range keep.names() {
			if p := path.Join(dir, name); keep[name] == nil {
				out = append(out, p)
			} else {
				walk(p, keep[name])
			}
		}
	}
	walk("", homeKeepTree)
	return out
}
