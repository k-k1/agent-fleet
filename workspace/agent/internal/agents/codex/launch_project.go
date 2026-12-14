package codex

import (
	"context"
	"errors"
	"io"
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
	// newSpace: the launch makes a space. branch: the name a new worktree's branch is given; ""
	// when the Agent mints one.
	newSpace bool
	branch   string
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
// explicit non-trusted entry disables them. asFetched says a new worktree's pins were read from a
// fetched tip that the checked-out copy does not have yet: the create falls back to the local
// commit when its pull fails.
func projectPins(place launchPlace, userDoc map[string]any) (found pins, asFetched bool, unknown string) {
	var trustDirs []string
	var err error
	// Custom root markers move where the layers stop.
	if _, custom := userDoc["project_root_markers"]; custom && (place.repo != "" || place.space != "" || place.newSpace) {
		return pins{}, false, unknownProject
	}
	switch {
	case place.repo != "":
		parent, ok := gitx.ResolveRepoDir(place.repo)
		subdir, subdirOK := session.CleanSubdir(place.subdir)
		if !ok || !subdirOK || !session.DirExists(parent) {
			return pins{}, false, unknownProject
		}
		if place.worktree {
			found, asFetched, err = treePins(parent, subdir, place)
			trustDirs = append(newWorktreeDirs(parent, subdir, place), parent)
		} else {
			found, trustDirs, err = filePins(filepath.Join(parent, subdir))
		}
		if err == nil {
			if main := gitx.WorktreeParent(parent); main != "" {
				trustDirs = append(trustDirs, main)
			}
		}
	case place.space != "":
		dir := filepath.Join(spacex.Root(), place.space)
		if !isSpace(place.space, dir) {
			return pins{}, false, unknownProject
		}
		found, trustDirs, err = filePins(dir)
	case place.newSpace:
		// The space will be empty, so its layers are those above it: from ~/spaces up to the
		// repository holding it, and none when no repository does.
		root := resolvedSpacesRoot()
		if _, ok := repoRoot(root); !ok {
			return pins{}, false, ""
		}
		found, trustDirs, err = filePins(root)
	default:
		// Home's only layer is the user config itself.
		return pins{}, false, ""
	}
	if err != nil {
		return pins{}, false, unknownProject
	}
	if found != (pins{}) && distrusted(userDoc, trustDirs) {
		return pins{}, false, unknownProject
	}
	return found, asFetched, ""
}

// isSpace is spacex.Lookup's test without its repair of a missing marker: a preview writes
// nothing, so a space that still needs the repair is "cannot tell" here.
func isSpace(folder, dir string) bool {
	if !spacex.ValidFolder(folder) {
		return false
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return false
	}
	fi, err := os.Lstat(filepath.Join(dir, spacex.MarkerFile))
	return err == nil && fi.Mode().IsRegular()
}

// resolvedSpacesRoot is spacex.Root as Codex will see it, also before the first space exists.
func resolvedSpacesRoot() string {
	root := spacex.Root()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		return real
	}
	if home, err := filepath.EvalSymlinks(filepath.Dir(root)); err == nil {
		return filepath.Join(home, filepath.Base(root))
	}
	return root
}

// newWorktreeDirs are the paths of the worktree a launch will add that a trust entry can name. A
// branch the Agent mints has a random folder, which no entry can name yet.
func newWorktreeDirs(parent, subdir string, place launchPlace) []string {
	branch := strings.TrimSpace(place.branch)
	if place.existing {
		branch = strings.TrimSpace(place.ref)
	}
	if branch == "" {
		return nil
	}
	_, dir, ok := gitx.WorktreeTarget(parent, branch)
	if !ok {
		return nil
	}
	dirs := []string{dir}
	// The folder does not exist yet, so its resolved spelling comes from the one above it.
	if real, err := filepath.EvalSymlinks(filepath.Dir(dir)); err == nil && real != filepath.Dir(dir) {
		dirs = append(dirs, filepath.Join(real, filepath.Base(dir)))
	}
	if subdir != "" {
		for _, d := range dirs {
			dirs = append(dirs, filepath.Join(d, subdir))
		}
	}
	return dirs
}

// filePins reads the layers of an existing directory, and returns the directories whose trust
// entry can govern them.
func filePins(launch string) (pins, []string, error) {
	// Codex sees the resolved working directory.
	if real, err := filepath.EvalSymlinks(launch); err == nil {
		launch = real
	}
	root, ok := repoRoot(launch)
	if !ok {
		root = launch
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

// repoRoot is the first directory from dir upwards that holds .git.
func repoRoot(dir string) (string, bool) {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d, true
		}
		if filepath.Dir(d) == d {
			return "", false
		}
	}
}

// readPins reads one layer's file, following a link as Codex does (measured: a config.toml
// linked outside the repository applies). The checks are on the opened file, so what was checked
// is what is read; O_NONBLOCK keeps a FIFO from holding the request.
func readPins(file string) (pins, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	// ENOTDIR: a .codex that is a plain file holds no layer.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return pins{}, nil
	}
	if err != nil {
		return pins{}, errUnresolvable
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return pins{}, errUnresolvable
	}
	b, err := io.ReadAll(io.LimitReader(f, maxProjectConfig+1))
	if err != nil || len(b) > maxProjectConfig {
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
func treePins(parent, subdir string, place launchPlace) (pins, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	git := func(args ...string) (string, error) {
		cmd := gitx.CmdContext(ctx, parent, append([]string{"--literal-pathspecs"}, args...)...)
		// A partial clone would otherwise fetch a missing object from its remote and store it.
		cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1")
		out, err := cmd.Output()
		return strings.TrimSuffix(string(out), "\n"), err
	}
	_, originErr := git("remote", "get-url", "origin")
	hasOrigin := originErr == nil
	commit, local, others, err := startCommit(git, place, hasOrigin)
	if err != nil {
		return pins{}, false, err
	}
	found, err := commitPins(git, commit, subdir)
	for _, other := range others {
		if p, otherErr := commitPins(git, other, subdir); err == nil && (otherErr != nil || p != found) {
			err = errUnresolvable
		}
	}
	if err != nil || local == commit {
		return found, false, err
	}
	before, err := commitPins(git, local, subdir)
	return found, err != nil || before != found, nil
}

// commitPins reads the layers a checkout of commit has at subdir.
func commitPins(git func(...string) (string, error), commit, subdir string) (pins, error) {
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

// trackedRef is the ref git itself takes for branch of remote under the fetch refspecs: what
// worktree add looks at when it guesses a remote. Git is asked through the config of a branch
// that need not exist. "" when it takes none, or the ref does not exist.
func trackedRef(git func(...string) (string, error), remote, branch string) string {
	// A name no repository configures: a merge entry of its own would be read before ours.
	probe := "af-tracking-probe-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	out, err := git("-c", "branch."+probe+".remote="+remote, "-c", "branch."+probe+".merge=refs/heads/"+branch,
		"rev-parse", "--symbolic-full-name", probe+"@{upstream}")
	if err != nil {
		return ""
	}
	return out
}

// fullRefspecs reports that every fetch refspec of remote names full refs on both sides. A short
// source or a missing destination is read one way by git's tracking lookup and another by its
// fetch, so where a pull records the tip cannot be asked.
func fullRefspecs(git func(...string) (string, error), remote string) bool {
	out, err := git("config", "--get-all", "remote."+remote+".fetch")
	if err != nil {
		return true // none configured
	}
	for _, spec := range strings.Split(out, "\n") {
		if strings.HasPrefix(spec, "^") {
			continue
		}
		from, to, _ := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
		if !strings.HasPrefix(from, "refs/") || !strings.HasPrefix(to, "refs/") {
			return false
		}
	}
	return true
}

// guessRemote is the commit `git worktree add <dir> <branch>` starts at when only remotes have
// the branch (measured, git 2.47): checkout.defaultRemote's if it has one, else the only one.
// Several with no default make the add fail, so "" then.
func guessRemote(git func(...string) (string, error), resolve func(string) string, branch string) string {
	preferred, _ := git("config", "--get", "checkout.defaultRemote")
	names, err := git("remote")
	if err != nil {
		return ""
	}
	var found []string
	// One name a line: a remote's name may hold a Unicode space.
	for _, name := range strings.Split(names, "\n") {
		commit := resolve(trackedRef(git, name, branch))
		if commit == "" {
			continue
		}
		if name == preferred {
			return commit
		}
		found = append(found, commit)
	}
	if len(found) != 1 {
		return ""
	}
	return found[0]
}

// startCommit names the commit a new worktree will start at, mirroring the create
// (sessionx resolveWorkingCopy) without its fetch: the answer is as of the copy's last fetch.
// local is where the worktree stays if the create's pull fails; it equals commit when there is
// nothing to pull. others are further commits the pull may turn out to reach: all have to agree
// with commit for anything to be named.
func startCommit(git func(...string) (string, error), place launchPlace, hasOrigin bool) (commit, local string, others []string, err error) {
	resolve := func(ref string) string {
		if ref == "" {
			return ""
		}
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
		return "", "", nil, errUnresolvable
	}
	if place.existing {
		if local = resolve("refs/heads/" + ref); local != "" {
			return ahead(local, resolve(ref+"@{upstream}")), local, nil, nil
		}
		// `git worktree add` guesses a remote only for a name that resolves to no commit: a
		// same-named tag wins over the remote branch.
		commit = resolve(ref)
		if commit == "" {
			commit = guessRemote(git, resolve, ref)
		}
		if commit == "" {
			return "", "", nil, errUnresolvable
		}
		return commit, commit, nil, nil
	}
	start, name := ref, ref
	if ref == "" {
		start = "HEAD"
		name, _ = git("symbolic-ref", "--quiet", "--short", "HEAD")
	}
	local = resolve(start)
	if local == "" {
		if local = resolve("refs/remotes/origin/" + start); local == "" {
			return "", "", nil, errUnresolvable
		}
	}
	// FastForwardNewWorktreeToOrigin pulls nothing without an origin, whatever refs are left.
	if name == "" || !hasOrigin {
		return local, local, nil, nil
	}
	// The pull goes to origin's tip, whatever the refspecs say, and a fetch records that tip in the
	// ref git tracks the branch with.
	if !fullRefspecs(git, "origin") {
		return "", "", nil, errUnresolvable
	}
	standard := "refs/remotes/origin/" + name
	tracked := trackedRef(git, "origin", name)
	commit = ahead(local, resolve(tracked))
	// Tracked elsewhere or nowhere, what the pull reaches is less certain (a tag of origin's that
	// was never fetched can win the name): staying put and a ref left at the standard location
	// have to agree with it.
	if tracked != standard {
		others = append(others, local, ahead(local, resolve(standard)))
	}
	// The pull takes a bare name for a tag before a branch, where origin has that tag too.
	if tag := resolve("refs/tags/" + name); tag != "" {
		others = append(others, local, ahead(local, tag))
	}
	return commit, local, others, nil
}
