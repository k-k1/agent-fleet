package gitx

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// GET /repos used to fork git five to eight times per working copy on every call (measured:
// 7-9 s for 74 copies, warm or cold). This file caches the per-copy answers behind a stat-based fingerprint, so a
// call that finds nothing changed costs a handful of stat/read calls per copy and no git.
//
// What each field of Repo comes from, and what invalidates it:
//
//	branch, unborn, ahead, behind  git status --branch: HEAD, the current branch's ref, its
//	                               upstream ref, packed-refs, config      -> refsFP; maxStatusAge
//	statusOk                       whether that git status ran; a failed one is never kept
//	pushed (linked worktrees)      for-each-ref --contains HEAD over refs/remotes, kept with
//	                               the status: refsFP covers HEAD; a fetch or prune that moves
//	                               another remote ref is seen within maxStatusAge
//	dirty                          git status: the INDEX and the TREE      -> refsFP (index) and
//	                               maxStatusAge, because a file edited in the tree changes no
//	                               git metadata at all
//	provider, remote, remotePath   origin URL after url.*.insteadOf: the repo config and the
//	                               global git configs                      -> identFP
//	forge                          that origin against the forge connections, matched on every
//	                               call: a connection can be replaced with no git file changed
//	worktree, parent               where the .git gitfile points           -> identFP
//	createdAt                      mtime of the .git gitfile               -> identFP (it stats it)
//	integration                    worktree HEAD vs the parent's upstream  -> refsFP of BOTH
//	                               copies and the parent's branch label; maxIntegrationAge
//	workingCopyId, createdBy(State), read live on every call (a file read / the lock ledger)
//	locked, path
//
// A fingerprint is taken BEFORE git runs and stored with the result, so a change that lands
// while git is running makes the next call recompute instead of pinning an old answer.
// Anything the fingerprint cannot model (conditional includes, an unresolved upstream, a
// symbolic ref, the reftable ref backend) makes the copy uncacheable: it is computed live every
// time. When in doubt, answer "recompute".
const (
	// maxIntegrationAge is a belt for the integration result: ref changes are fingerprinted,
	// so this only bounds a fingerprint blind spot.
	maxIntegrationAge = 5 * time.Minute
	// maxIdentAge likewise bounds the identity result (origin URL, worktree parent).
	maxIdentAge = 5 * time.Minute

	// maxCacheEntries bounds the cache; listRepos also prunes entries whose folder is
	// gone, so the cap only matters for an absurd ~/repos.
	maxCacheEntries = 1024
	// gitParallelism caps the git processes the cache starts at once, across all requests:
	// the host is memory-constrained and N concurrent /repos calls must not multiply it.
	gitParallelism = 4
)

// maxStatusAge bounds how long a status result is served when no git metadata moved. It is
// the staleness a plain file edit (dirty flag) can have; the CP caches /repos for two
// minutes already, so the dialogs tolerate far more than this. A variable only so tests can
// force the age out.
var maxStatusAge = 10 * time.Second

// fileSig is what we compare to decide a file changed: identity (a ref or the index is
// replaced by rename, which gives a new inode), mtime and size. A missing file is the zero
// value with exists=false, so "created" and "removed" are changes too.
type fileSig struct {
	fi os.FileInfo
	// include marks a file a config includes that was not there; waysTo watches for it.
	include bool
	// place marks a git directory, recorded under the path a gitfile or commondir file
	// spells for it. Only which directory that path reaches is compared: a git directory's
	// times move with the work done in it.
	place bool
}

func sigOf(path string) fileSig {
	fi, err := os.Stat(path)
	if err != nil {
		return fileSig{}
	}
	return fileSig{fi: fi}
}

func (a fileSig) equal(b fileSig) bool {
	if a.fi == nil || b.fi == nil {
		return a.fi == nil && b.fi == nil
	}
	if a.place || b.place {
		return os.SameFile(a.fi, b.fi)
	}
	return os.SameFile(a.fi, b.fi) && a.fi.ModTime().Equal(b.fi.ModTime()) &&
		a.fi.Size() == b.fi.Size() && a.fi.Mode() == b.fi.Mode()
}

// untouched is equal plus the change time. A file moved or chmodded away and back has
// every field equal compares, but not the change time.
func (a fileSig) untouched(b fileSig) bool {
	return a.equal(b) && (a.fi == nil || a.place || b.place || changeTime(a.fi) == changeTime(b.fi))
}

func changeTime(fi os.FileInfo) syscall.Timespec {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Ctim
	}
	return syscall.Timespec{}
}

// fingerprint is the list of files (paths) and their signatures. Paths are part of it: the
// current branch or its upstream changing names the file to watch differently.
type fingerprint struct {
	paths []string
	sigs  []fileSig
	// Neither of these is compared; integration checks Git's later answer against them.
	headRef        string // the branch HEAD names, "" when detached
	mappedUpstream string // the remote-tracking ref headRef maps to, when Git or the config says
}

func (f *fingerprint) add(path string) {
	f.record(path, sigOf(path))
}

func (f *fingerprint) watchRegular(path string) bool {
	fi, err := os.Stat(path)
	if (err != nil && !errors.Is(err, fs.ErrNotExist)) || (fi != nil && !fi.Mode().IsRegular()) {
		return false
	}
	f.record(path, fileSig{fi: fi})
	return true
}

func (f *fingerprint) record(path string, sig fileSig) {
	f.paths = append(f.paths, path)
	f.sigs = append(f.sigs, sig)
}

func (a fingerprint) equal(b fingerprint) bool {
	if len(a.paths) != len(b.paths) {
		return false
	}
	for i := range a.paths {
		if a.paths[i] != b.paths[i] || !a.sigs[i].equal(b.sigs[i]) {
			return false
		}
	}
	return true
}

// current reports whether every file f watches has been left alone since f was taken.
func (f fingerprint) current() bool {
	for i, p := range f.paths {
		fi, err := os.Stat(p)
		if (err != nil && !errors.Is(err, fs.ErrNotExist)) || !(fileSig{fi: fi}).untouched(f.sigs[i]) {
			return false
		}
	}
	return true
}

// hold is taken before Git runs for an answer that is remembered under f. It returns the
// check to make after Git, or nil when the answer must not be remembered. Git reads a
// missing config include as empty and exits 0, so its exit code says nothing about this.
// sharedLinkCap is as for waysTo.
func (f fingerprint) hold(sharedLinkCap bool) (held func() bool) {
	// The way is listed before the files are checked: a link already swapped away fails
	// that check, so a single swap cannot fall between the two.
	way, listed := waysTo(f, sharedLinkCap)
	if !listed || !f.current() {
		return nil
	}
	return func() bool { return f.current() && way.current() }
}

// waySigs holds what is met on the way to watched files and can be swapped while the file's
// own signature stays: symbolic links, which os.Stat looks through, and directories, whose
// rename touches nothing below them.
type waySigs struct {
	sigs map[string]fileSig
	// lacking holds, for each declared include that was not there, the directory without
	// the first missing component of its path. Git can read such a file for one run and
	// leave it absent again, which only that directory's change time shows.
	lacking map[string]fileSig
	links   int
}

// maxWatchedLinks bounds the links listed for a lookup. The kernel follows at most 40 per
// path, so counted per path no layout Git can read reaches it.
const maxWatchedLinks = 64

// waysTo lists the links and directories on the way to the files f watches. ok=false when something may
// have been left out: a partial list would let that one be swapped unseen.
//
// sharedLinkCap counts maxWatchedLinks over all the paths together, not per path. Only the
// upstream mapping takes that stricter bound: under it the other answers, cached without a
// mapping on a detached HEAD, would be read again on every listing.
func waysTo(f fingerprint, sharedLinkCap bool) (w waySigs, ok bool) {
	w.sigs, w.lacking = map[string]fileSig{}, map[string]fileSig{}
	// Missing includes go first: a link is followed only once, and behind a dangling one
	// the missing component is found only by following it.
	for _, lacked := range []bool{true, false} {
		for i, p := range f.paths {
			if (f.sigs[i].include && f.sigs[i].fi == nil) != lacked {
				continue
			}
			if !sharedLinkCap {
				w.links = 0
			}
			if !w.walk(p, lacked) {
				return waySigs{}, false
			}
		}
	}
	return w, true
}

// walk records every link and directory among path's components, and among those of the
// links' targets. The path is never cleaned: ".." after a link resolves from the link's target.
// lacked marks a declared include that was not there.
func (w *waySigs) walk(path string, lacked bool) bool {
	for i := 1; i <= len(path); i++ {
		if i < len(path) && path[i] != '/' {
			continue
		}
		prefix := path[:i]
		if _, seen := w.sigs[prefix]; seen {
			continue
		}
		fi, err := os.Lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			if lacked && !w.watchParent(prefix) {
				return false
			}
			continue // a watched file that is absent
		}
		if err != nil {
			return false
		}
		if fi.IsDir() {
			w.sigs[prefix] = fileSig{fi: fi}
			continue
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		if w.links >= maxWatchedLinks {
			return false
		}
		w.links++
		w.sigs[prefix] = fileSig{fi: fi}
		target, err := os.Readlink(prefix)
		if err != nil {
			return false
		}
		if !filepath.IsAbs(target) {
			dir, _ := filepath.Split(prefix)
			target = dir + target
		}
		if !w.walk(target, lacked) {
			return false
		}
	}
	return true
}

// watchParent records the directory that holds no entry for missing. There is nothing to
// record when that directory is not there either: an earlier prefix, or the walk of the
// dangling link in the way, has recorded the one above.
func (w *waySigs) watchParent(missing string) bool {
	dir, _ := filepath.Split(missing)
	if _, seen := w.lacking[dir]; seen {
		return true
	}
	fi, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	w.lacking[dir] = fileSig{fi: fi}
	return true
}

func (w waySigs) current() bool {
	for dir, sig := range w.lacking {
		fi, err := os.Stat(dir)
		if err != nil || !(fileSig{fi: fi}).untouched(sig) {
			return false
		}
	}
	for p, sig := range w.sigs {
		fi, err := os.Lstat(p)
		if err != nil {
			return false
		}
		now := fileSig{fi: fi}
		if sig.fi.IsDir() {
			if !now.unmoved(sig) {
				return false
			}
		} else if !now.untouched(sig) {
			return false
		}
	}
	return true
}

// unmoved reports whether the directory a was read from has not been renamed since b was.
// A directory's change time also moves whenever an entry is created or removed in it, which
// happens beside the watched files all the time, so it cannot be compared alone. Those move
// the mtime to the same instant; a rename of the directory itself moves only the change time.
// Missed: a rename followed, within the same Git run, by a new entry in that directory.
func (a fileSig) unmoved(b fileSig) bool {
	if a.fi == nil || b.fi == nil || !os.SameFile(a.fi, b.fi) || a.fi.Mode() != b.fi.Mode() {
		return false
	}
	ctime := changeTime(a.fi)
	return ctime == changeTime(b.fi) || a.fi.ModTime().Equal(time.Unix(ctime.Unix()))
}

// gitGlobals holds the shared config fingerprint for one listing. When the global
// config can supply tracking settings, Git must resolve the upstream in each copy.
type gitGlobals struct {
	fp           fingerprint
	followable   bool
	needsMapping bool
	// statusEnv points the poll's `git status` at a local snapshot of the global config
	// (global_snapshot.go); nil means git reads the real files.
	statusEnv []string
	// releaseSnapshot gives the snapshot back; call it through done once every git that
	// used statusEnv has exited.
	releaseSnapshot func()
}

// done releases what globalConfigPaths took. Safe to call on any gitGlobals.
func (g gitGlobals) done() {
	if g.releaseSnapshot != nil {
		g.releaseSnapshot()
	}
}

// globalConfigPaths reads the global git configs once per request. The caller must call done
// on the result after its last git has run. url.<base>.insteadOf
// there rewrites `remote get-url`, so their signatures are part of every fingerprint.
func globalConfigPaths() gitGlobals {
	g := gitGlobals{followable: true}
	remaining := maxGitConfigFiles
	read := func(path string) []byte {
		if !filepath.IsAbs(path) {
			g.followable = false // Relative overrides resolve in each git process's cwd.
			return nil
		}
		body, included, ok := walkGitConfig(&g.fp, path, true, 0, &remaining)
		g.followable = g.followable && ok
		lower := strings.ToLower(body)
		g.needsMapping = g.needsMapping || included || strings.Contains(lower, "[branch") || strings.Contains(lower, "[remote")
		return []byte(body)
	}
	system, set := os.LookupEnv("GIT_CONFIG_SYSTEM")
	if !set {
		system = "/etc/gitconfig"
	}
	nosystem := os.Getenv("GIT_CONFIG_NOSYSTEM")
	if system != "" && nosystem == "" {
		read(system)
	}
	if path, set := os.LookupEnv("GIT_CONFIG_GLOBAL"); set {
		if path != "" {
			read(path)
		}
	} else {
		homePath := homeDir()
		if !filepath.IsAbs(homePath) {
			return gitGlobals{}
		}
		xdgDir := os.Getenv("XDG_CONFIG_HOME")
		if xdgDir == "" {
			xdgDir = homePath + "/.config"
		}
		xdg, home := read(xdgDir+"/git/config"), read(homePath+"/.gitconfig")
		if g.followable && snapshotAllowed(xdg, home) {
			g.statusEnv, g.releaseSnapshot = listGlobalSnapshot.env(xdg, home)
		}
	}
	// These overrides can suppress or inject config outside the file graph above.
	g.followable = g.followable && nosystem == "" && os.Getenv("GIT_CONFIG_COUNT") == "" && os.Getenv("GIT_CONFIG_PARAMETERS") == ""
	return g
}

func (g gitGlobals) addTo(fp *fingerprint) {
	fp.paths = append(fp.paths, g.fp.paths...)
	fp.sigs = append(fp.sigs, g.fp.sigs...)
}

// gitPlace is where a working copy keeps its git data. gitDir holds HEAD and the index
// (per worktree); commonDir holds refs, packed-refs and config (shared by linked
// worktrees). Both are physical paths, so the links a gitfile or a commondir file goes
// through show only in the spelled ones, which are "" where no such file names it.
type gitPlace struct {
	gitDir, commonDir         string
	gitSpelled, commonSpelled string
}

// gitLocation resolves the gitPlace of dir. ok=false when dir has no readable .git.
func gitLocation(dir string) (at gitPlace, ok bool) {
	marker := filepath.Join(dir, ".git")
	fi, err := os.Stat(marker)
	if err != nil {
		return gitPlace{}, false
	}
	at.gitDir = marker
	if !fi.IsDir() {
		target, ok := gitfileTarget(dir)
		if !ok {
			return gitPlace{}, false
		}
		if at.gitDir, ok = physicalFrom(dir, target); !ok {
			return gitPlace{}, false
		}
		at.gitSpelled = spelledFrom(dir, target)
	}
	common := filepath.Join(at.gitDir, "commondir")
	if _, err := os.Lstat(common); errors.Is(err, fs.ErrNotExist) {
		at.commonDir = at.gitDir
		return at, true
	} else if err != nil {
		return gitPlace{}, false
	}
	body, ok := readSmallRegular(common, smallFileMax)
	target := strings.TrimRight(string(body), "\r\n")
	if !ok || target == "" || strings.ContainsRune(target, 0) {
		return gitPlace{}, false
	}
	at.commonSpelled = spelledFrom(at.gitDir, target)
	at.commonDir, ok = physicalFrom(at.gitDir, target)
	return at, ok
}

// watchPlaces records the spelled paths of at. waysTo then lists the links on them, and
// current answers false once one reaches another directory than the fingerprinted one.
func (f *fingerprint) watchPlaces(at gitPlace) bool {
	for _, p := range [][2]string{{at.gitSpelled, at.gitDir}, {at.commonSpelled, at.commonDir}} {
		spelled, resolved := p[0], p[1]
		if spelled == "" || spelled == resolved {
			continue
		}
		fi, err := os.Stat(resolved)
		if err != nil {
			return false
		}
		f.record(spelled, fileSig{fi: fi, place: true})
	}
	return true
}

// gitBlank is the white space Git's own parsers strip. strings.TrimSpace also takes
// Unicode spaces, which are part of a ref or remote name.
const gitBlank = " \t\r\n\v\f"

// upstreamRef names the ref file a branch's ahead/behind is measured against, from the
// repository config text. "" means "no upstream" (nothing to watch). ok=false means the
// mapping cannot be inferred from the config text. mapped means a fetch line of the remote
// says Git will name ref as the upstream too.
func upstreamRef(config, branch string) (ref string, mapped, ok bool) {
	lower := strings.ToLower(config)
	if strings.Contains(lower, "[include") || unsupportedConfigLayout(lower) {
		return "", false, false
	}
	var section, sub, remote, merge string
	fetchOK := true
	fetches := map[string]bool{}
	for _, raw := range strings.Split(strings.TrimPrefix(config, "\ufeff"), "\n") {
		line := strings.Trim(raw, gitBlank)
		if strings.HasSuffix(line, `\`) || strings.ContainsRune(line, 0) {
			return "", false, false
		}
		if strings.HasPrefix(line, "[") {
			header := configHeader.FindStringSubmatch(line)
			if header == nil || strings.Contains(header[1], ".") || strings.Contains(header[2], `\`) {
				return "", false, false
			}
			section, sub = strings.ToLower(header[1]), header[2]
			continue
		}
		k, rawValue, _ := strings.Cut(line, "=")
		k = strings.ToLower(strings.TrimSpace(k))
		switch {
		case section == "branch" && sub == branch && k == "remote":
			if remote, ok = simpleConfigValue(rawValue); !ok {
				return "", false, false
			}
		case section == "branch" && sub == branch && k == "merge":
			if merge != "" { // Git uses the first merge entry for ahead/behind.
				return "", false, false
			}
			if merge, ok = simpleConfigValue(rawValue); !ok {
				return "", false, false
			}
		case section == "remote" && k == "fetch":
			fetches[sub] = true
			// Only the default mapping puts refs/heads/x of remote r at refs/remotes/r/x.
			if v, ok := simpleConfigValue(rawValue); !ok || v != "+refs/heads/*:refs/remotes/"+sub+"/*" {
				fetchOK = false
			}
		}
	}
	if remote == "" || merge == "" {
		return "", false, true
	}
	if !fetchOK || !strings.HasPrefix(merge, "refs/heads/") {
		return "", false, false
	}
	if remote == "." {
		return merge, false, true
	}
	return "refs/remotes/" + remote + "/" + strings.TrimPrefix(merge, "refs/heads/"), fetches[remote], true
}

// refsFingerprint covers everything `git status --branch` reads from the repository's
// metadata. ok=false when the copy cannot be fingerprinted precisely. Integration can
// pass a nil entry for the parent to look up its entry only if it needs the Git mapping.
func (c *repoCache) refsFingerprint(e *copyEntry, dir string, global gitGlobals) (fp fingerprint, ok bool) {
	if !global.followable || !usesRepositoryGitPaths() {
		return fp, false
	}
	at, found := gitLocation(dir)
	if !found {
		return fp, false
	}
	gitDir, commonDir := at.gitDir, at.commonDir
	fp.add(filepath.Join(dir, ".git"))
	fp.add(filepath.Join(gitDir, "commondir"))
	if !fp.watchPlaces(at) {
		return fp, false
	}
	head := filepath.Join(gitDir, "HEAD")
	// core.preferSymlinkRefs makes HEAD a link to the branch ref: reading through it
	// looks like a detached commit, and the branch and its upstream would go unwatched.
	if fi, err := os.Lstat(head); err != nil || !fi.Mode().IsRegular() {
		return fp, false
	}
	fp.add(head)
	if !fp.watchRegular(filepath.Join(gitDir, "index")) ||
		!fp.watchRegular(filepath.Join(gitDir, "config.worktree")) ||
		!fp.watchRegular(filepath.Join(commonDir, "packed-refs")) {
		return fp, false
	}
	global.addTo(&fp)
	headBody, ok := readSmallRegular(head, smallFileMax)
	if !ok {
		return fp, false
	}
	cfg, included, ok := repoConfigFingerprint(&fp, gitDir, commonDir)
	if !ok {
		return fp, false
	}
	refName, symbolic := strings.CutPrefix(strings.Trim(string(headBody), gitBlank), "ref: ")
	if !symbolic {
		return fp, isFullSHA(strings.Trim(string(headBody), gitBlank))
	}
	branch, isBranch := strings.CutPrefix(refName, "refs/heads/")
	if !isBranch || branch == "" || strings.Contains(branch, "..") || strings.HasPrefix(branch, "/") {
		return fp, false
	}
	fp.headRef = refName
	refPath := filepath.Join(commonDir, filepath.FromSlash(refName))
	if !fp.watchDirectRef(refPath) {
		return fp, false
	}
	if included || global.needsMapping {
		return c.mappedRefsFingerprint(e, dir, global, fp, commonDir, refName, true)
	}
	up, mapped, good := upstreamRef(cfg, branch)
	if !good {
		return c.mappedRefsFingerprint(e, dir, global, fp, commonDir, refName, false)
	}
	if mapped {
		fp.mappedUpstream = up
	}
	if up != "" {
		return fp, fp.watchDirectRef(filepath.Join(commonDir, filepath.FromSlash(up)))
	}
	return fp, true
}

func usesRepositoryGitPaths() bool {
	for _, key := range []string{
		"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_NAMESPACE",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_SHALLOW_FILE", "GIT_GRAFT_FILE",
	} {
		if _, set := os.LookupEnv(key); set {
			return false
		}
	}
	return true
}

// mappedRefsFingerprint asks Git to resolve upstreams when includes or fetch refspecs
// make the local config insufficient. Moving only the destination ref reuses the mapping.
func (c *repoCache) mappedRefsFingerprint(e *copyEntry, dir string, global gitGlobals, fp fingerprint, commonDir, refName string, allowNoUpstream bool) (fingerprint, bool) {
	if e == nil {
		e = c.entry(dir)
	}
	e.mappingMu.Lock()
	defer e.mappingMu.Unlock()
	if !e.mappedUpstream.fresh(fp, maxIdentAge) {
		release := c.gitSlot()
		held := fp.hold(true)
		if held == nil {
			release()
			return fp, false
		}
		out, err := refOutput(dir, global.statusEnv, "for-each-ref", "--count=1", "--format=%(refname)%00%(upstream)", refName)
		release()
		// The mapping outlives this request, so the local config and its includes are
		// checked as well as the global ones: fp holds both.
		if err != nil || !held() {
			return fp, false
		}
		up, found := strings.CutPrefix(out, refName+"\x00")
		e.mappedUpstream.set(fp, upstreamMapping{
			ref:   up,
			known: found && (up == "" || strings.HasPrefix(up, "refs/remotes/") || strings.HasPrefix(up, "refs/heads/")),
		})
	}
	mapping := e.mappedUpstream.val
	if !mapping.known {
		return fp, false
	}
	if mapping.ref == "" {
		return fp, allowNoUpstream
	}
	if strings.HasPrefix(mapping.ref, "refs/remotes/") {
		fp.mappedUpstream = mapping.ref
	}
	return fp, fp.watchDirectRef(filepath.Join(commonDir, filepath.FromSlash(mapping.ref)))
}

// watchDirectRef watches the ref file at path, which may be absent until a later fetch
// or live in packed-refs. A symbolic ref moves with its target while its own file stays
// the same, so it answers false and the comparison stays live.
func (f *fingerprint) watchDirectRef(path string) bool {
	return f.watchRegular(path) && directOrPackedRef(path)
}

func directOrPackedRef(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	if !fi.Mode().IsRegular() {
		return false
	}
	body, ok := readSmallRegular(path, 128)
	return ok && isFullSHA(strings.ToLower(strings.TrimSpace(string(body))))
}

// lacksRef reports whether ref did not exist when f was taken: f saw no loose file, and
// the packed-refs it saw does not list it. Git is not asked, because it leaves a ref it
// cannot read out of its listing and still exits 0. Any doubt answers false, including a
// file that has changed since: it may only be away for a moment and come back unchanged.
func (f fingerprint) lacksRef(commonDir, ref string) bool {
	loose, watched := f.sig(filepath.Join(commonDir, filepath.FromSlash(ref)))
	if !watched || loose.fi != nil {
		return false
	}
	packedPath := filepath.Join(commonDir, "packed-refs")
	packed, watched := f.sig(packedPath)
	if !watched || packed.fi == nil {
		return watched
	}
	file, err := os.OpenFile(packedPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	if fi, err := file.Stat(); err != nil || !(fileSig{fi: fi}).equal(packed) {
		return false
	}
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		// Split where Git does: one ASCII blank after the object ID. The rest is the name,
		// which may hold Unicode spaces.
		line := lines.Text()
		if i := strings.IndexAny(line, " \t\r"); i >= 0 && line[i+1:] == ref {
			return false
		}
	}
	return lines.Err() == nil
}

func (f fingerprint) sig(path string) (fileSig, bool) {
	i := slices.Index(f.paths, path)
	if i < 0 {
		return fileSig{}, false
	}
	return f.sigs[i], true
}

// identFingerprint covers what the identity result reads: the .git marker (its mtime is
// createdAt), the repository config, the commondir file, config.worktree and the global configs.
func identFingerprint(dir string, global gitGlobals) (fp fingerprint, ok bool) {
	if !global.followable || !usesRepositoryGitPaths() {
		return fp, false
	}
	at, found := gitLocation(dir)
	if !found {
		return fp, false
	}
	gitDir, commonDir := at.gitDir, at.commonDir
	fp.add(filepath.Join(dir, ".git"))
	fp.add(filepath.Join(gitDir, "commondir"))
	if !fp.watchPlaces(at) {
		return fp, false
	}
	// Parent discovery checks this file in the physical common directory. A pipe or
	// an unresolvable link there makes it decline the parent, even with the extension disabled.
	if !fp.watchRegular(filepath.Join(commonDir, "config.worktree")) {
		return fp, false
	}
	global.addTo(&fp)
	_, _, ok = repoConfigFingerprint(&fp, gitDir, commonDir)
	return fp, ok
}

// repoIdent is the slow-moving part of a Repo.
type repoIdent struct {
	provider, host, remotePath string
	forgeOrigin                string // originPage of the origin; matched to a connection on every list
	worktree                   bool
	parent                     string // folder name of the main working copy; "" when none is confirmed
	parentDir                  string
	createdAt                  string
}

type slot[T any] struct {
	valid bool
	fp    fingerprint
	at    time.Time
	val   T
}

// fresh reports whether the slot answers for a request whose fingerprint is fp.
func (s *slot[T]) fresh(fp fingerprint, maxAge time.Duration) bool {
	return s.valid && s.fp.equal(fp) && time.Since(s.at) < maxAge
}

func (s *slot[T]) set(fp fingerprint, v T) {
	s.valid, s.fp, s.at, s.val = true, fp, time.Now(), v
}

// copyEntry is one working copy's cache. mu is held while git runs for it, which is the
// single-flight: concurrent callers for the same copy queue on it and then find the slot
// fresh, so git never runs twice for one copy at once.
type copyEntry struct {
	mu       sync.Mutex
	lastUsed time.Time
	ident    slot[repoIdent]
	status   slot[RepoStatus]
	integ    slot[RepoIntegration]
	integKey string // parent dir + target label the integration slot was computed for
	// Integration also consults the parent's mapping while holding its own e.mu.
	mappingMu      sync.Mutex
	mappedUpstream slot[upstreamMapping]
}

// upstreamMapping distinguishes a branch with no tracking ref from a missing
// branch or an upstream whose layout we cannot follow.
type upstreamMapping struct {
	ref   string
	known bool
}

type repoCache struct {
	mu      sync.Mutex
	entries map[string]*copyEntry
	sem     chan struct{}
	max     int // entry cap
}

var listCache = &repoCache{entries: map[string]*copyEntry{}, sem: make(chan struct{}, gitParallelism), max: maxCacheEntries}

func (c *repoCache) entry(dir string) *copyEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[dir]
	if e == nil {
		if len(c.entries) >= c.max {
			c.evictOldestLocked()
		}
		e = &copyEntry{}
		c.entries[dir] = e
	}
	e.lastUsed = time.Now()
	return e
}

func (c *repoCache) evictOldestLocked() {
	var oldest string
	var at time.Time
	for k, e := range c.entries {
		if oldest == "" || e.lastUsed.Before(at) {
			oldest, at = k, e.lastUsed
		}
	}
	delete(c.entries, oldest)
}

// prune drops entries whose folder is no longer listed.
func (c *repoCache) prune(live map[string]bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if !live[k] {
			delete(c.entries, k)
		}
	}
}

// gitSlot runs fn under the process-wide git concurrency cap.
func (c *repoCache) gitSlot() func() {
	c.sem <- struct{}{}
	return func() { <-c.sem }
}

// inspect returns the status and identity of the git working copy at dir.
func (c *repoCache) inspect(dir string, global gitGlobals) (RepoStatus, repoIdent) {
	e := c.entry(dir)
	e.mu.Lock()
	defer e.mu.Unlock()

	identFP, identOK := identFingerprint(dir, global)
	if !identOK || !e.ident.fresh(identFP, maxIdentAge) {
		release := c.gitSlot()
		var held func() bool
		if identOK {
			held = identFP.hold(false)
		}
		id, complete := computeIdent(dir, global.statusEnv)
		release()
		if complete && held != nil && held() {
			e.ident.set(identFP, id)
		} else {
			e.ident = slot[repoIdent]{val: id}
		}
	}
	statusFP, statusOK := c.refsFingerprint(e, dir, global)
	if !statusOK || !e.status.fresh(statusFP, maxStatusAge) {
		release := c.gitSlot()
		var held func() bool
		if statusOK {
			// A local include that is away for this one status gives no upstream, and
			// so an ahead/behind of 0.
			held = statusFP.hold(false)
		}
		st, err := gitStatusEnv(dir, global.statusEnv)
		// Set from the status read alone: a failed pushed lookup below leaves dirty and
		// ahead as good as they were.
		st.Unread = err != nil
		if err == nil && e.ident.val.worktree && !st.Unborn {
			st.OnRemote, err = headOnRemoteEnv(dir, global.statusEnv)
		}
		release()
		if err == nil && held != nil && held() {
			e.status.set(statusFP, st)
		} else {
			e.status = slot[RepoStatus]{val: st}
		}
	}
	return e.status.val, e.ident.val
}

// computeIdent returns the identity and whether every git call it made gave a real answer.
// A git that failed (killed, a lock, a transient error) is not the same as "no origin" or
// "not a worktree", and must not be remembered as if it were: complete=false keeps the
// result out of the cache so the next call asks again.
//
// env is appended to git's environment: the list request's global-config snapshot, which
// carries the same url.*.insteadOf as the real files; nil reads the real files. The caller
// keeps its snapshot lease until this returns.
func computeIdent(dir string, env []string) (id repoIdent, complete bool) {
	complete = true
	// Cmd directly: Run flattens the error and loses the exit code.
	cmd := Cmd(dir, "remote", "get-url", "origin")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.Output()
	switch {
	case err == nil:
		origin := strings.TrimSpace(string(out))
		id.provider, id.host = gitProviderHost(origin)
		id.remotePath = gitRemotePath(origin)
		id.forgeOrigin = originPage(origin)
	case !isNoSuchRemote(err):
		complete = false
	}
	// The rev-parse names no field below: it is the "git answers here" guard, so a git that failed
	// is kept out of the cache rather than stored as "not a worktree", and its answer is the
	// cross-check for the file reads that follow.
	abs, err := runEnv(dir, env, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return id, false
	}
	// The same rule as the session's stored place (sessionx.PlaceOf): a parent is named only for
	// a main copy directly under ~/repos that owns the common git directory. Guessing it from the
	// folder above the common dir would nest a worktree under an unrelated clone of the same name
	// and name a folder that is no working copy for a bare or --separate-git-dir repository.
	rootFailed := false
	underRepos := func(main string) bool {
		ok, answered := directlyUnderRepos(main)
		rootFailed = rootFailed || !answered
		return ok
	}
	main, linked, answered := linkedWorktreeMain(dir, underRepos)
	// ~/repos can be re-pointed while git confirms the parent (as PlaceOf asks again): a parent
	// that is no longer directly under it is not named, and the answer is not remembered.
	if main != "" {
		if ok, resolved := directlyUnderRepos(main); !ok || !resolved {
			main, complete = "", false
		}
	}
	// A read that failed is an answer of "not a worktree" or "no parent" to the code above, and
	// remembering it would hold the row wrong for minutes after the disk recovers. git's own
	// view is the check: a linked worktree's git dir is <common>/worktrees/<name> and holds a
	// commondir file, so that shape without an accepted read means a read went wrong, and a git
	// dir that cannot be looked into leaves the answer open. The row keeps the flag git's guard
	// gave it (a worktree whose parent is unconfirmed), as it does when only a later git call
	// fails; both signals are asked for the flag, so a lone commondir file in a plain copy
	// (git resolves "." to the git dir itself) does not make one.
	inWorktrees := filepath.Base(filepath.Dir(abs)) == "worktrees"
	has, unsure := hasCommondir(abs)
	gitLinked := inWorktrees && has
	if !answered || rootFailed || unsure || (!linked && gitLinked) {
		complete = false
	}
	if linked || gitLinked || (unsure && inWorktrees) {
		id.worktree = true
		id.createdAt = worktreeCreatedAt(dir)
	}
	if linked && main != "" {
		id.parentDir = main
		id.parent = filepath.Base(main)
	}
	return id, complete
}

// hasCommondir reports whether git dir abs holds a commondir file that names another directory,
// which is what every linked worktree's does. A file that resolves to abs itself (git reads "."
// that way) names no other repository, so it does not make a plain copy a worktree; one that
// cannot be read or resolved still counts, since git accepted the git dir and the caller must
// not remember a plain copy then. unsure is true when the file could not be looked up at all
// (anything but "no such file"), which is no answer.
func hasCommondir(abs string) (has, unsure bool) {
	path := filepath.Join(abs, "commondir")
	body, ok := readSmallRegular(path, smallFileMax)
	if !ok {
		_, err := os.Lstat(path)
		switch {
		case err == nil:
			return true, false
		case errors.Is(err, fs.ErrNotExist):
			return false, false
		default:
			return false, true
		}
	}
	target := strings.TrimRight(string(body), "\r\n")
	if target == "" {
		return true, false
	}
	common, resolved := physicalFrom(abs, target)
	self, selfResolved := physicalFrom(abs, ".")
	return !(resolved && selfResolved && common == self), false
}

// directlyUnderRepos reports whether main, a physical path, is a folder directly under ~/repos
// (itself resolved, so a symlinked ~/repos still matches). answered is false when ~/repos could
// not be resolved, which says nothing about main.
func directlyUnderRepos(main string) (ok, answered bool) {
	root, err := filepath.EvalSymlinks(ReposRoot())
	if err != nil {
		return false, false
	}
	return filepath.Dir(main) == root, true
}

// isNoSuchRemote: `git remote get-url` exits 2 for a remote that is not configured.
func isNoSuchRemote(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == 2
}

// integration returns the linked worktree's comparison with its parent's upstream.
func (c *repoCache) integration(dir, parentDir, targetBranch string, global gitGlobals) RepoIntegration {
	e := c.entry(dir)
	e.mu.Lock()
	defer e.mu.Unlock()

	var fp fingerprint
	wtFP, wtOK := c.refsFingerprint(e, dir, global)
	parFP, parOK := c.refsFingerprint(nil, parentDir, global)
	ok := wtOK && parOK
	if ok {
		fp = fingerprint{
			paths: append(append([]string{}, wtFP.paths...), parFP.paths...),
			sigs:  append(append([]fileSig{}, wtFP.sigs...), parFP.sigs...),
		}
	}
	key := parentDir + "\x00" + targetBranch
	if ok && e.integKey == key && e.integ.fresh(fp, maxIntegrationAge) {
		return e.integ.val
	}
	release := c.gitSlot()
	var held func() bool
	if ok {
		held = fp.hold(false)
	}
	r, _ := worktreeIntegration(parentDir, dir, targetBranch, global.statusEnv)
	cacheable := held != nil && r.Relation != "unknown" && targetConfirmed(r, parentDir, parFP, global.statusEnv)
	release()
	if cacheable && held() {
		e.integ.set(fp, r)
		e.integKey = key
	} else {
		e.integ = slot[RepoIntegration]{val: r}
	}
	return r
}

// targetConfirmed reports whether r was measured against the target par's fingerprint
// stands for. A failed upstream lookup looks like a valid parent-HEAD comparison, so that
// one needs the parent's branch (none when detached) to have no remote-tracking upstream,
// or one whose ref does not exist. Any Git or read error answers false.
func targetConfirmed(r RepoIntegration, parentDir string, par fingerprint, env []string) bool {
	if r.TargetUpstream {
		return par.mappedUpstream == "" || "refs/remotes/"+r.TargetBranch == par.mappedUpstream
	}
	if par.headRef == "" {
		return true
	}
	out, err := refOutput(parentDir, env, "for-each-ref", "--count=1", "--format=%(refname)%00%(upstream)", par.headRef)
	if err != nil {
		return false
	}
	up, found := strings.CutPrefix(out, par.headRef+"\x00")
	if !found || (par.mappedUpstream != "" && up != par.mappedUpstream) {
		return false
	}
	if !strings.HasPrefix(up, "refs/remotes/") {
		return true
	}
	at, located := gitLocation(parentDir)
	return located && par.lacksRef(at.commonDir, up)
}

// fillGitFacts fills the git-derived fields of repos[i] for every i in idx, in two phases:
// each copy's own status and identity, then the linked worktrees' integration, which needs
// the parent's branch label from the first phase. The parent directory travels in a
// per-call snapshot rather than being read back from the cache: the cache is capped, and an
// eviction between the phases must change performance only, never the answer.
func fillGitFacts(c *repoCache, repos []Repo, idx []int, global gitGlobals) {
	parents := make([]string, len(repos))
	parallel(idx, func(i int) {
		dir := repos[i].Path
		st, id := c.inspect(dir, global)
		repos[i].WorkingCopyID = WorkingCopyID(dir)
		repos[i].Branch, repos[i].Dirty, repos[i].Ahead, repos[i].Behind, repos[i].Unborn = st.Branch, st.Dirty, st.Ahead, st.Behind, st.Unborn
		statusOK := !st.Unread
		repos[i].StatusOK = &statusOK
		repos[i].Pushed = id.worktree && st.OnRemote
		repos[i].Provider, repos[i].Remote, repos[i].RemotePath = id.provider, id.host, id.remotePath
		repos[i].Forge = repoForgeOf(id.forgeOrigin)
		if id.worktree {
			repos[i].Worktree, repos[i].Parent, repos[i].CreatedAt = true, id.parent, id.createdAt
			repos[i].CreatedBy, repos[i].CreatedByState = ReadWorktreeCreatorState(dir)
			parents[i] = id.parentDir
		}
	})
	// Compare linked worktrees only after the full list is available, so the
	// target label comes from the already-read parent status. The actual commit
	// comparison uses the parent path reported by Git rather than trusting names.
	byName := make(map[string]Repo, len(repos))
	for _, repo := range repos {
		byName[repo.Name] = repo
	}
	var wtIdx []int
	for _, i := range idx {
		if repos[i].Worktree {
			wtIdx = append(wtIdx, i)
		}
	}
	parallel(wtIdx, func(i int) {
		if parents[i] == "" {
			return // no confirmed parent, nothing to compare against
		}
		targetBranch := ""
		if parent, ok := byName[repos[i].Parent]; ok {
			targetBranch = parent.Branch
		}
		integration := c.integration(repos[i].Path, parents[i], targetBranch, global)
		repos[i].Integration = &integration
	})
}

// parallel runs fn for every index with at most gitParallelism calls in flight. The cap
// that bounds git processes is the cache's semaphore; this one only bounds goroutines.
func parallel(idx []int, fn func(i int)) {
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < gitParallelism*2 && w < len(idx); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				fn(i)
			}
		}()
	}
	for _, i := range idx {
		next <- i
	}
	close(next)
	wg.Wait()
}
