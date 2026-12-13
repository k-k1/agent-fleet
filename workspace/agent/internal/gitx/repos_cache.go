package gitx

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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
//	pushed (linked worktrees)      for-each-ref --contains HEAD over refs/remotes, kept with
//	                               the status: refsFP covers HEAD; a fetch or prune that moves
//	                               another remote ref is seen within maxStatusAge
//	dirty                          git status: the INDEX and the TREE      -> refsFP (index) and
//	                               maxStatusAge, because a file edited in the tree changes no
//	                               git metadata at all
//	provider, remote, remotePath   origin URL after url.*.insteadOf: the repo config and the
//	                               global git configs                      -> identFP
//	worktree, parent               where the .git gitfile points           -> identFP
//	createdAt                      mtime of the .git gitfile               -> identFP (it stats it)
//	integration                    worktree HEAD vs the parent's upstream  -> refsFP of BOTH
//	                               copies and the parent's branch label; maxIntegrationAge
//	workingCopyId, createdBy(State), read live on every call (a file read / the lock ledger)
//	locked, path
//
// A fingerprint is taken BEFORE git runs and stored with the result, so a change that lands
// while git is running makes the next call recompute instead of pinning an old answer.
// Anything the fingerprint cannot model (conditional includes, an unresolved upstream, the
// reftable ref backend) makes the copy uncacheable: it is computed live every time. When in
// doubt, answer "recompute".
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
	return os.SameFile(a.fi, b.fi) && a.fi.ModTime().Equal(b.fi.ModTime()) &&
		a.fi.Size() == b.fi.Size() && a.fi.Mode() == b.fi.Mode()
}

// fingerprint is the list of files (paths) and their signatures. Paths are part of it: the
// current branch or its upstream changing names the file to watch differently.
type fingerprint struct {
	paths          []string
	sigs           []fileSig
	mappedUpstream string // when Git supplied the upstream path, integration must confirm it
}

func (f *fingerprint) add(path string) {
	f.record(path, sigOf(path))
}

func (f *fingerprint) record(path string, sig fileSig) {
	f.paths = append(f.paths, path)
	f.sigs = append(f.sigs, sig)
}

// addPath records a path without a signature: the path itself is what is compared. For a
// directory whose own mtime moves with every file created inside it (a common git dir).
func (f *fingerprint) addPath(path string) {
	f.record(path, fileSig{})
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

// gitGlobals is the git configuration outside the repository. simple=false means something
// there (an include, a [branch] section, environment-injected config) can change what a
// repository reports in a way the fingerprint does not follow, so no copy is cached.
type gitGlobals struct {
	paths  []string
	simple bool
	// statusEnv points the poll's `git status` at a local snapshot of the global config
	// (global_snapshot.go); nil means git reads the real files.
	statusEnv []string
	// releaseSnapshot gives the snapshot back; call it through done once every git that
	// used statusEnv has exited.
	releaseSnapshot func()
	// readSigs are the signatures of paths taken just before they were read for the
	// snapshot. A status run through the snapshot is cached only while they still hold.
	readSigs []fileSig
}

// done releases what globalConfigPaths took. Safe to call on any gitGlobals.
func (g gitGlobals) done() {
	if g.releaseSnapshot != nil {
		g.releaseSnapshot()
	}
}

// snapshotCurrent reports whether the global config still is what statusEnv's snapshot was
// made from. Without it, an edit landing between this request's read and its status run
// would cache the old config's answer under the new config's fingerprint.
func (g gitGlobals) snapshotCurrent() bool {
	if g.statusEnv == nil {
		return true
	}
	for i, p := range g.paths {
		if !sigOf(p).equal(g.readSigs[i]) {
			return false
		}
	}
	return true
}

// globalConfigPaths reads the global git configs once per request. The caller must call done
// on the result after its last git has run. url.<base>.insteadOf
// there rewrites `remote get-url`, so their signatures are part of every fingerprint.
func globalConfigPaths() gitGlobals {
	g := gitGlobals{simple: os.Getenv("GIT_CONFIG_COUNT") == "" && os.Getenv("GIT_CONFIG_PARAMETERS") == "" &&
		os.Getenv("GIT_CONFIG_SYSTEM") == "" && os.Getenv("GIT_CONFIG_NOSYSTEM") == ""}
	if v := os.Getenv("GIT_CONFIG_GLOBAL"); v != "" {
		g.paths = []string{"/etc/gitconfig", v}
	} else {
		home := homeDir()
		xdg := os.Getenv("XDG_CONFIG_HOME")
		if xdg == "" {
			xdg = filepath.Join(home, ".config")
		}
		g.paths = []string{"/etc/gitconfig", filepath.Join(home, ".gitconfig"), filepath.Join(xdg, "git", "config")}
	}
	read := map[string][]byte{}
	g.readSigs = make([]fileSig, len(g.paths))
	for i, p := range g.paths {
		g.readSigs[i] = sigOf(p) // taken before the read: an edit in between reads as a change
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		read[p] = b
		if !configFollowable(string(b), true) {
			g.simple = false
		}
	}
	// Set at all, even to "", means the user chose the global config: leave it to git.
	if _, set := os.LookupEnv("GIT_CONFIG_GLOBAL"); !set {
		xdg, home := read[g.paths[2]], read[g.paths[1]]
		if snapshotAllowed(xdg, home) {
			g.statusEnv, g.releaseSnapshot = listGlobalSnapshot.env(xdg, home)
		}
	}
	return g
}

// configFollowable reports whether the fingerprint can follow what this config text says.
// An include pulls in files it does not watch; a global [branch] or [remote] section would name an
// upstream or fetch refspec the repo config does not; refstorage changes where refs live.
func configFollowable(text string, global bool) bool {
	lower := strings.ToLower(text)
	if strings.Contains(lower, "[include") || strings.Contains(lower, "refstorage") || strings.Contains(lower, "worktreeconfig") {
		return false
	}
	return !global || !(strings.Contains(lower, "[branch") || strings.Contains(lower, "[remote"))
}

// gitLocation resolves where a working copy keeps its git data. gitDir holds HEAD and the
// index (per worktree); commonDir holds refs, packed-refs and config (shared by linked
// worktrees). ok=false when dir has no readable .git.
func gitLocation(dir string) (gitDir, commonDir string, ok bool) {
	marker := filepath.Join(dir, ".git")
	fi, err := os.Stat(marker)
	if err != nil {
		return "", "", false
	}
	if fi.IsDir() {
		return marker, marker, true
	}
	body, err := os.ReadFile(marker)
	if err != nil {
		return "", "", false
	}
	gitDir = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(body)), "gitdir:"))
	if gitDir == "" {
		return "", "", false
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(dir, gitDir)
	}
	gitDir = filepath.Clean(gitDir)
	commonDir = gitDir
	if b, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		c := strings.TrimSpace(string(b))
		if c != "" {
			if !filepath.IsAbs(c) {
				c = filepath.Join(gitDir, c)
			}
			commonDir = filepath.Clean(c)
		}
	}
	return gitDir, commonDir, true
}

// upstreamRef names the ref file a branch's ahead/behind is measured against, from the
// repository config text. "" means "no upstream" (nothing to watch). ok=false means the
// mapping cannot be inferred from the config text.
func upstreamRef(config, branch string) (ref string, ok bool) {
	if !configFollowable(config, false) {
		return "", false
	}
	var section, sub, remote, merge string
	fetchOK := true
	for _, raw := range strings.Split(config, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "[") {
			section, sub = parseSectionHeader(line)
			continue
		}
		k, v, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.Trim(strings.TrimSpace(v), `"`)
		switch {
		case section == "branch" && sub == branch && k == "remote":
			remote = v
		case section == "branch" && sub == branch && k == "merge":
			merge = v
		case section == "remote" && k == "fetch":
			// Only the default mapping puts refs/heads/x of remote r at refs/remotes/r/x.
			if v != "+refs/heads/*:refs/remotes/"+sub+"/*" {
				fetchOK = false
			}
		}
	}
	if remote == "" || merge == "" {
		return "", true
	}
	if !fetchOK || !strings.HasPrefix(merge, "refs/heads/") {
		return "", false
	}
	if remote == "." {
		return merge, true
	}
	return "refs/remotes/" + remote + "/" + strings.TrimPrefix(merge, "refs/heads/"), true
}

// parseSectionHeader splits `[branch "x"]` into ("branch", "x"). The section name is
// case-insensitive in git, the subsection is not.
func parseSectionHeader(line string) (section, sub string) {
	line = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, "["), "]"))
	name, rest, _ := strings.Cut(line, " ")
	return strings.ToLower(strings.TrimSpace(name)), strings.Trim(strings.TrimSpace(rest), `"`)
}

// refsFingerprint covers everything `git status --branch` reads from the repository's
// metadata. ok=false when the copy cannot be fingerprinted precisely. Integration can
// pass a nil entry for the parent to look up its entry only if it needs the Git mapping.
func (c *repoCache) refsFingerprint(e *copyEntry, dir string, global gitGlobals) (fp fingerprint, ok bool) {
	gitDir, commonDir, found := gitLocation(dir)
	if !found || !global.simple {
		return fp, false
	}
	fp.add(filepath.Join(dir, ".git"))
	head := filepath.Join(gitDir, "HEAD")
	fp.add(head)
	fp.add(filepath.Join(gitDir, "index"))
	fp.add(filepath.Join(gitDir, "config.worktree"))
	fp.add(filepath.Join(commonDir, "packed-refs"))
	for _, g := range global.paths {
		fp.add(g)
	}
	headBody, err := os.ReadFile(head)
	if err != nil {
		return fp, false
	}
	cfg, included, ok := repoConfigFingerprint(&fp, gitDir, commonDir)
	if !ok {
		return fp, false
	}
	refName, symbolic := strings.CutPrefix(strings.TrimSpace(string(headBody)), "ref: ")
	if !symbolic { // detached: HEAD itself carries the commit
		return fp, true
	}
	refPath := filepath.Join(commonDir, filepath.FromSlash(refName))
	fp.add(refPath)
	if branch, isBranch := strings.CutPrefix(refName, "refs/heads/"); isBranch {
		if included {
			return c.mappedRefsFingerprint(e, dir, global, fp, commonDir, refName, refPath, true)
		}
		up, good := upstreamRef(cfg, branch)
		if !good {
			return c.mappedRefsFingerprint(e, dir, global, fp, commonDir, refName, refPath, false)
		}
		if up != "" {
			fp.add(filepath.Join(commonDir, filepath.FromSlash(up)))
		}
	}
	return fp, true
}

func usesRepositoryGitPaths() bool {
	for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_NAMESPACE"} {
		if _, set := os.LookupEnv(key); set {
			return false
		}
	}
	return true
}

// mappedRefsFingerprint asks Git to resolve upstreams when includes or fetch refspecs
// make the local config insufficient. Moving only the destination ref reuses the mapping.
func (c *repoCache) mappedRefsFingerprint(e *copyEntry, dir string, global gitGlobals, fp fingerprint, commonDir, refName, refPath string, allowNoUpstream bool) (fingerprint, bool) {
	if !usesRepositoryGitPaths() || !directOrPackedRef(refPath) {
		return fp, false
	}
	if e == nil {
		e = c.entry(dir)
	}
	e.mappingMu.Lock()
	defer e.mappingMu.Unlock()
	if !e.mappedUpstream.fresh(fp, maxIdentAge) {
		release := c.gitSlot()
		out, err := runEnv(dir, global.statusEnv, "for-each-ref", "--count=1", "--format=%(refname)%00%(upstream)", refName)
		release()
		if err != nil || !global.snapshotCurrent() {
			return fp, false
		}
		up, found := strings.CutPrefix(out, refName+"\x00")
		e.mappedUpstream.set(fp, upstreamMapping{
			ref:   up,
			known: found && (up == "" || strings.HasPrefix(up, "refs/remotes/")),
		})
	}
	mapping := e.mappedUpstream.val
	if !mapping.known {
		return fp, false
	}
	if mapping.ref == "" {
		return fp, allowNoUpstream
	}
	// The named ref can be absent and created by a later fetch. A symbolic ref could
	// move without that file changing, so keep those comparisons live.
	fp.mappedUpstream = mapping.ref
	path := filepath.Join(commonDir, filepath.FromSlash(fp.mappedUpstream))
	fp.add(path)
	return fp, directOrPackedRef(path)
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
	return ok && isFullSHA(strings.TrimSpace(string(body)))
}

// identFingerprint covers what the identity result reads: the .git marker (its mtime is
// createdAt), the repository config, the commondir file, config.worktree and the global configs.
func identFingerprint(dir string, global gitGlobals) (fp fingerprint, ok bool) {
	gitDir, commonDir, found := gitLocation(dir)
	if !found || !global.simple {
		return fp, false
	}
	fp.add(filepath.Join(dir, ".git"))
	// A commondir that names the git dir itself is a plain copy, and one that names another
	// repository is a worktree: rewriting it in place moves neither .git (a directory) nor the config.
	fp.add(filepath.Join(gitDir, "commondir"))
	// ...and where it resolves to: the path it names can run through a link that is re-pointed
	// without the file changing. Only the resolved path is compared, not its mtime, which moves
	// whenever a ref is written there and would rerun git for every worktree. One that cannot be
	// resolved is not remembered.
	if body, ok := readSmallRegular(filepath.Join(gitDir, "commondir"), smallFileMax); ok {
		resolved, ok := physicalFrom(gitDir, strings.TrimRight(string(body), "\r\n"))
		if !ok {
			return fp, false
		}
		fp.addPath(resolved)
	} else if _, err := os.Lstat(filepath.Join(gitDir, "commondir")); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return fp, false // present but unreadable, or not even lookable
	}
	// The parent check runs git in the main copy, which reads its config.worktree and is refused
	// on anything but a regular file; a pipe planted there changes the answer without touching any
	// other file listed here. The check follows the physical common dir, which can differ from
	// the lexical one above when the git dir is reached through a link. A file whose state cannot
	// be told (a self-looping link) is not remembered: its signature would read as "missing".
	watched := []string{filepath.Join(commonDir, "config.worktree")}
	if _, physical, linked := linkedGitDirs(dir); linked {
		if p := filepath.Join(physical, "config.worktree"); p != watched[0] {
			watched = append(watched, p)
		}
	}
	for _, p := range watched {
		fp.add(p)
		if _, err := os.Stat(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fp, false
		}
	}
	for _, g := range global.paths {
		fp.add(g)
	}
	_, _, ok = repoConfigFingerprint(&fp, gitDir, commonDir)
	return fp, ok
}

// repoIdent is the slow-moving part of a Repo.
type repoIdent struct {
	provider, host, remotePath string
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
		id, complete := computeIdent(dir, global.statusEnv)
		release()
		if identOK && complete && global.snapshotCurrent() {
			e.ident.set(identFP, id)
		} else {
			e.ident = slot[repoIdent]{val: id}
		}
	}
	statusFP, statusOK := c.refsFingerprint(e, dir, global)
	if !statusOK || !e.status.fresh(statusFP, maxStatusAge) {
		release := c.gitSlot()
		st, err := gitStatusEnv(dir, global.statusEnv)
		if err == nil && e.ident.val.worktree && !st.Unborn {
			st.OnRemote, err = headOnRemoteEnv(dir, global.statusEnv)
		}
		release()
		if statusOK && err == nil && global.snapshotCurrent() {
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
	r, _ := worktreeIntegration(parentDir, dir, targetBranch, global.statusEnv)
	release()
	// Failure to resolve an upstream can look like a valid parent-HEAD comparison.
	// When we asked Git for the mapping, only remember comparisons against that upstream.
	confirmed := parFP.mappedUpstream == "" ||
		(r.TargetUpstream && "refs/remotes/"+r.TargetBranch == parFP.mappedUpstream)
	if ok && confirmed && r.Relation != "unknown" && global.snapshotCurrent() {
		e.integ.set(fp, r)
		e.integKey = key
	} else {
		e.integ = slot[RepoIntegration]{val: r}
	}
	return r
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
		repos[i].Pushed = id.worktree && st.OnRemote
		repos[i].Provider, repos[i].Remote, repos[i].RemotePath = id.provider, id.host, id.remotePath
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
