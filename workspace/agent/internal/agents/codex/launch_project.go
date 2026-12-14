package codex

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
	"github.com/pelletier/go-toml/v2"
)

// Why a Default launch's model cannot be told here (launchDefaultsBody.Unknown).
const (
	// The user config sets `profile`, which Codex 0.177 refuses to load at all.
	unknownProfile = "profile"
	// Something about the project layers cannot be resolved without running Codex.
	unknownProject = "project"
)

// A project config is repository content: a link to a device or a huge file must not reach the
// reader.
const maxProjectConfig = 1 << 20

var errUnresolvable = errors.New("unresolvable project config")

// launchPlace is where the launch dialog says the session will start.
type launchPlace struct {
	repo   string // working copy under ~/repos; "" for home and space launches
	subdir string
	space  string // existing space folder; "" for a new space and for home
	// worktree: the session starts in a new worktree of repo, checked out from ref ("" = the
	// copy's HEAD). existing: ref is a branch to check out rather than a base to fork from.
	worktree bool
	existing bool
	ref      string
}

type pins struct{ model, effort string }

// add takes b's values for the keys no nearer layer has set.
func (p *pins) add(b pins) {
	if p.model == "" {
		p.model = b.model
	}
	if p.effort == "" {
		p.effort = b.effort
	}
}

// parsePins reads the two keys from one project layer. A value Codex refuses, or an empty one
// (it overrides the user's and then no model is found), is not something to name.
func parsePins(b []byte) (pins, error) {
	var doc map[string]any
	if toml.Unmarshal(b, &doc) != nil {
		return pins{}, errUnresolvable
	}
	var p pins
	for key, dst := range map[string]*string{"model": &p.model, "model_reasoning_effort": &p.effort} {
		v, ok := doc[key]
		if !ok {
			continue
		}
		s, isString := v.(string)
		if !isString || s == "" {
			return pins{}, errUnresolvable
		}
		*dst = s
	}
	return p, nil
}

// projectPins is what the .codex/config.toml layers of the launch directory pin, and "" or
// unknownProject. Codex 0.177.4 (measured): the layers run from the launch directory up to the
// first directory holding .git, the nearest one winning per key, above the user config. A
// launch trusts its directory (ensureFolderTrusted, and thread/start does the same), so only an
// explicit non-trusted entry disables them.
func projectPins(place launchPlace, userDoc map[string]any) (pins, string) {
	var found pins
	var trustDirs []string
	var err error
	switch {
	case place.repo != "":
		parent, ok := gitx.ResolveRepoDir(place.repo)
		subdir, subdirOK := session.CleanSubdir(place.subdir)
		if !ok || !subdirOK || !session.DirExists(parent) {
			return pins{}, unknownProject
		}
		// Custom root markers move where the layers stop.
		if _, custom := userDoc["project_root_markers"]; custom {
			return pins{}, unknownProject
		}
		if place.worktree {
			found, err = treePins(parent, subdir, place)
			trustDirs = []string{parent}
		} else {
			found, trustDirs, err = filePins(filepath.Join(parent, subdir))
		}
		if main := gitx.WorktreeParent(parent); main != "" {
			trustDirs = append(trustDirs, main)
		}
	case place.space != "":
		sp, ok := spacex.Lookup(place.space)
		if !ok {
			return pins{}, unknownProject
		}
		found, trustDirs, err = filePins(sp.Dir)
	default:
		// Home's only layer is the user config itself, and a new space is empty.
		return pins{}, ""
	}
	if err != nil {
		return pins{}, unknownProject
	}
	if found != (pins{}) && distrusted(userDoc, trustDirs) {
		return pins{}, unknownProject
	}
	return found, ""
}

// filePins reads the layers of an existing directory, and returns the directories whose trust
// entry can govern them.
func filePins(launch string) (pins, []string, error) {
	// Codex sees the resolved working directory.
	if real, err := filepath.EvalSymlinks(launch); err == nil {
		launch = real
	}
	root := launch
	for d := launch; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			root = d
			break
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	home := paths.CodexHome()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	var found pins
	for d := launch; ; d = filepath.Dir(d) {
		dot := filepath.Join(d, ".codex")
		if real, err := filepath.EvalSymlinks(dot); err == nil {
			dot = real
		}
		if dot != home {
			p, err := readPins(filepath.Join(d, ".codex", "config.toml"))
			if err != nil {
				return pins{}, nil, err
			}
			found.add(p)
		}
		if d == root {
			return found, []string{launch, root}, nil
		}
	}
}

func readPins(file string) (pins, error) {
	fi, err := os.Stat(file)
	// ENOTDIR: a .codex that is a plain file holds no layer.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return pins{}, nil
	}
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxProjectConfig {
		return pins{}, errUnresolvable
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return pins{}, errUnresolvable
	}
	return parsePins(b)
}

// distrusted reports a [projects."<dir>"] entry for one of dirs that is not "trusted".
func distrusted(userDoc map[string]any, dirs []string) bool {
	projects, _ := userDoc["projects"].(map[string]any)
	for _, dir := range dirs {
		names := []string{dir}
		if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
			names = append(names, real)
		}
		for _, name := range names {
			entry, _ := projects[name].(map[string]any)
			if level, ok := entry["trust_level"]; ok && level != "trusted" {
				return true
			}
		}
	}
	return false
}

// treePins reads the layers a new worktree will have. The directory does not exist yet, so they
// come from the commit it will be checked out from: only tracked files reach a new worktree.
func treePins(parent, subdir string, place launchPlace) (pins, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	git := func(args ...string) (string, error) {
		out, err := gitx.CmdContext(ctx, parent, append([]string{"--literal-pathspecs"}, args...)...).Output()
		return strings.TrimSuffix(string(out), "\n"), err
	}
	commit, err := startCommit(git, place)
	if err != nil {
		return pins{}, err
	}
	// entry is the tree entry at p: its mode and object, both "" when the commit has none.
	entry := func(p string) (string, string, error) {
		out, err := git("ls-tree", commit, "--", p)
		if err != nil {
			return "", "", errUnresolvable
		}
		meta, _, ok := strings.Cut(out, "\t")
		if !ok {
			return "", "", nil
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return "", "", errUnresolvable
		}
		return fields[0], fields[2], nil
	}
	const treeMode = "040000"
	dirs := []string{""}
	if subdir != "" {
		for _, seg := range strings.Split(filepath.ToSlash(subdir), "/") {
			next := path.Join(dirs[len(dirs)-1], seg)
			mode, _, err := entry(next)
			if err != nil {
				return pins{}, err
			}
			// A symlink or a submodule on the way moves the layers somewhere this commit
			// does not describe.
			if mode != treeMode {
				return pins{}, errUnresolvable
			}
			dirs = append(dirs, next)
		}
	}
	var found pins
	for i := len(dirs) - 1; i >= 0; i-- {
		dot := path.Join(dirs[i], ".codex")
		mode, _, err := entry(dot)
		if err != nil {
			return pins{}, err
		}
		if mode == "120000" || mode == "160000" {
			return pins{}, errUnresolvable
		}
		if mode != treeMode {
			continue
		}
		mode, oid, err := entry(dot + "/config.toml")
		if err != nil {
			return pins{}, err
		}
		if mode == "" {
			continue
		}
		if mode != "100644" && mode != "100755" {
			return pins{}, errUnresolvable
		}
		size, err := git("cat-file", "-s", oid)
		if n, convErr := strconv.Atoi(size); err != nil || convErr != nil || n > maxProjectConfig {
			return pins{}, errUnresolvable
		}
		body, err := git("cat-file", "blob", oid)
		if err != nil {
			return pins{}, errUnresolvable
		}
		p, err := parsePins([]byte(body))
		if err != nil {
			return pins{}, err
		}
		found.add(p)
	}
	return found, nil
}

// startCommit names the commit a new worktree will start at, mirroring the create
// (sessionx resolveWorkingCopy) without its fetch: the answer is as of the copy's last fetch.
func startCommit(git func(...string) (string, error), place launchPlace) (string, error) {
	resolve := func(ref string) string {
		out, err := git("rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
		if err != nil {
			return ""
		}
		return out
	}
	// ahead is to when the create's --ff-only pull would move from to it, else from.
	ahead := func(from, to string) string {
		if to != "" {
			if _, err := git("merge-base", "--is-ancestor", from, to); err == nil {
				return to
			}
		}
		return from
	}
	ref := strings.TrimSpace(place.ref)
	if place.existing && ref == "" {
		return "", errUnresolvable
	}
	if place.existing {
		if local := resolve("refs/heads/" + ref); local != "" {
			return ahead(local, resolve(ref+"@{upstream}")), nil
		}
		if remote := resolve("refs/remotes/origin/" + ref); remote != "" {
			return remote, nil
		}
		return "", errUnresolvable
	}
	start, name := ref, ref
	if ref == "" {
		start = "HEAD"
		name, _ = git("symbolic-ref", "--quiet", "--short", "HEAD")
	}
	commit := resolve(start)
	if commit == "" {
		if commit = resolve("refs/remotes/origin/" + start); commit == "" {
			return "", errUnresolvable
		}
	}
	if name == "" {
		return commit, nil
	}
	return ahead(commit, resolve("refs/remotes/origin/"+name)), nil
}
