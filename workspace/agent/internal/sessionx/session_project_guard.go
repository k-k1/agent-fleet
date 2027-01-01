package sessionx

// Claude's file tools of a project's coordinator (ADR 0158, note of 2027-01-01): a PreToolUse hook
// that refuses a path inside a repository's working copy. Only a coordinator is given the hook, and
// it asks for the role at each call, so the limit ends with the role.
//
// It answers only with a refusal it is sure of. Whatever it cannot read or resolve it lets through:
// it prevents a slip and is no boundary (a shell command still writes anywhere), and a hook that
// refused on doubt would stop every edit of a session.

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/svnx"
)

// guardTempRoots are the temporary folders a coordinator writes in. A variable because tests build
// their repositories under the real ones.
var guardTempRoots = func() []string { return []string{"/tmp", "/var/tmp", os.TempDir()} }

type preToolDeny struct {
	HookSpecificOutput preToolDenyOutput `json:"hookSpecificOutput"`
}

type preToolDenyOutput struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason"`
}

// RunProjectGuardHook is `workspace-agent session-project-guard <session>`. It never fails: exit 2
// would refuse the call.
func RunProjectGuardHook(args []string) { projectGuard(args, os.Stdin, os.Stdout) }

func projectGuard(args []string, stdin io.Reader, stdout io.Writer) {
	var in struct {
		CWD       string `json:"cwd"`
		ToolInput struct {
			FilePath     string `json:"file_path"`
			NotebookPath string `json:"notebook_path"`
		} `json:"tool_input"`
	}
	if len(args) != 1 || !session.ValidName(args[0]) || json.NewDecoder(stdin).Decode(&in) != nil {
		return
	}
	path := in.ToolInput.FilePath
	if path == "" {
		path = in.ToolInput.NotebookPath
	}
	if path == "" {
		return
	}
	m, st := session.ReadMetaState(args[0])
	if st != session.MetaOK {
		return
	}
	if is, err := isCoordinator(m); !is || err != nil {
		return
	}
	if !filepath.IsAbs(path) {
		if !filepath.IsAbs(in.CWD) {
			return
		}
		path = in.CWD + string(filepath.Separator) + path // not Join: `..` is read after links
	}
	copyDir := repositoryTouched(path, m)
	if copyDir == "" {
		return
	}
	_ = json.NewEncoder(stdout).Encode(preToolDeny{preToolDenyOutput{
		HookEventName:      "PreToolUse",
		PermissionDecision: "deny",
		PermissionDecisionReason: "You are the coordinator of a project and you do not change repository files; " +
			path + " is in the working copy " + copyDir + ". Give this change to a child session (create_session) " +
			"in a new worktree of a repository of the project. Your own folder, $AF_WORK_DIR and temporary folders stay writable outside working copies.",
	}})
}

// repositoryTouched is the working copy a write to path would change, "" for none. A path is read
// both ways: as the kernel opens it, and with `..` taken out first, as a CLI can do before it opens.
//
// The nearest working copy decides, also under a temporary folder: a clone there is a repository
// like any other. The one exception is a copy that holds the home directory (dotfiles in git),
// which would otherwise take the coordinator's own folders with it.
func repositoryTouched(path string, m session.Meta) string {
	home := mustPhysical(paths.HomeDir())
	var own []string
	for _, r := range append(guardTempRoots(), m.Dir, paths.SessionWorkDir(m.Name), paths.ClaudeConfigDir()) {
		// A root that holds the home directory would open everything.
		if p, ok := physicalPath(r); ok && !under(p, home) {
			own = append(own, p)
		}
	}
	for _, reading := range []string{path, filepath.Clean(path)} {
		p, ok := physicalPath(reading)
		if !ok {
			continue
		}
		for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
			if gitx.IsGitRepo(dir) || svnx.IsRepo(dir) {
				if under(dir, home) && slices.ContainsFunc(own, func(root string) bool { return under(root, p) }) {
					break
				}
				return dir
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return ""
}

// under reports whether path is dir or inside it.
func under(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func mustPhysical(p string) string {
	if r, ok := physicalPath(p); ok {
		return r
	}
	return filepath.Clean(p)
}

// physicalPath is where a write to an absolute path lands: links are followed one component at a
// time, so that `..` leaves the folder a link leads to, and a link to a file not made yet is
// followed too. What does not exist is kept as written. ok is false for a loop.
func physicalPath(path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	const maxLinks = 40
	sep := string(filepath.Separator)
	at := sep
	rest := strings.Split(path, sep)
	for links := 0; len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, part)
		target, err := os.Readlink(next)
		if err != nil {
			at = next // not a link, or not there
			continue
		}
		if links++; links > maxLinks {
			return "", false
		}
		if filepath.IsAbs(target) {
			at = sep
		}
		rest = append(strings.Split(target, sep), rest...)
	}
	return at, true
}
