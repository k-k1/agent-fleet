package gitx

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/rmtree"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Repositories are plain working copies under ~/repos/<name>. The folder name
// is the repo id — there is no metadata store in this phase (docs/09 §9.6).
// git auth uses the user's ~/.ssh keys; the Control Plane never holds keys and
// delegates every operation here (docs/06 §6.4, docs/07 §7.3).

// repoNameRe constrains a repo (folder) name; it doubles as path-traversal guard.
// The charset is Unicode letters/numbers (\p{L}\p{N}) so a folder can be named in
// Japanese (or any script) — an SVN checkout target, say — plus "." "_" "@" "-" in
// the body; "@" lets a worktree folder be named "<repo>@<branch>" (branch slashes
// are sanitized to "-" by the caller). The first char must be a letter/number, and
// neither "/" nor a leading "." is allowed, so a name can never form ".." or "/" —
// traversal stays blocked. Length is 96 runes to fit repo@branch without truncating.
var repoNameRe = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}._@-]{0,95}$`)

func ReposRoot() string { return filepath.Join(homeDir(), "repos") }

// ResolveRepoDir maps a validated name to its working-copy path.
func ResolveRepoDir(name string) (string, bool) {
	if !repoNameRe.MatchString(name) {
		return "", false
	}
	return filepath.Join(ReposRoot(), name), true
}

func IsGitRepo(dir string) bool {
	fi, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil && (fi.IsDir() || fi.Mode().IsRegular()) // dir, or a file for worktrees/submodules
}

// Repo is the list-view representation of a working copy.
type Repo struct {
	Name string `json:"name"`
	// WorkingCopyID identifies this filesystem generation. Re-creating a folder with
	// the same name yields a different id, so a dynamic share never resurrects.
	WorkingCopyID string `json:"workingCopyId"`
	Path          string `json:"path"`
	Branch        string `json:"branch"`
	Dirty         bool   `json:"dirty"`
	Ahead         int    `json:"ahead"`
	Behind        int    `json:"behind"`
	// StatusOK says whether `git status` (`svn status` for SVN) could be read for this copy.
	// When false, Branch, Dirty, Ahead, Behind and Unborn say nothing (zero values, or for SVN
	// the last Dirty that was read): a client must never take such a copy for clean. Set on
	// every copy of the repository list.
	StatusOK *bool  `json:"statusOk,omitempty"`
	Pushed   bool   `json:"pushed,omitempty"`   // linked worktrees: HeadOnRemote
	Provider string `json:"provider,omitempty"` // origin host slug: github/bitbucket/gitlab, or the bare host
	Remote   string `json:"remote,omitempty"`   // origin host (for a tooltip); no path/token
	// RemotePath is the repository's path on that host ("owner/name"), credentials stripped
	// (gitRemotePath). Remote + RemotePath is the identity two clones of ONE repository
	// share and two clones of different repositories never do — folder names cannot say
	// either. The Console groups the sessions overview by it (ADR 0078). Empty for a remote
	// with no path and for a working copy with no origin at all.
	RemotePath string `json:"remotePath,omitempty"`
	// Forge is the connected GitLab or Gitea / Forgejo origin is a repository of (RepoForge), absent
	// for any other origin. Remote and RemotePath cannot say it: they carry neither the port nor
	// where the server's base path ends.
	Forge *RepoForge `json:"forge,omitempty"`
	// Vcs discriminates the working-copy kind: "git" (default/omitted) or "svn"
	// (docs/log/41). SVN copies are flat — no branches/ahead/behind/worktree — so the
	// Console gates git-only actions on it; Revision/URL carry the svn-side facts.
	Vcs      string `json:"vcs,omitempty"`
	Revision string `json:"revision,omitempty"` // SVN: current working-copy revision
	URL      string `json:"url,omitempty"`      // SVN: repository URL of the working copy
	// Unborn marks a git working copy with no commit yet — a folder created by
	// POST /repos/init, or a clone of an empty remote. `git worktree add` cannot
	// resolve HEAD there, so the Console offers in-place launch only until the
	// first commit exists.
	Unborn bool `json:"unborn,omitempty"`
	// Worktree marks a linked git worktree (from `git worktree add`) rather than a
	// standalone clone, so the Console can badge it; Parent is the folder name of the
	// main working copy it hangs off (for a tooltip). Both empty/false for a plain clone.
	Worktree bool   `json:"worktree,omitempty"`
	Parent   string `json:"parent,omitempty"`
	// CreatedAt is the linked worktree's creation time (RFC3339), taken from the
	// mtime of its `.git` gitfile — written once by `git worktree add` and left
	// untouched by ordinary work, so it is a stable creation-order key. The Console
	// orders a base's worktrees by it (folder/slug order was effectively random for
	// temp/<slug> worktrees). Empty for plain clones (their `.git` is a directory
	// whose mtime churns) and when the stat fails.
	CreatedAt string `json:"createdAt,omitempty"`
	// CreatedBy is the name of the session whose launch ran `git worktree add` for this
	// linked worktree (WriteWorktreeCreator). It is what lets the Console prove who made a
	// copy: the first session still listed in a folder is only a guess once the creator was
	// archived. Empty for a worktree made before the field existed, one made outside a
	// session launch, and plain clones; a client must read empty as "unknown", never as "nobody".
	CreatedBy string `json:"createdBy,omitempty"`
	// CreatedByState qualifies an empty CreatedBy: "none" (a launch created the copy and no session
	// owns it, e.g. the launch failed after `git worktree add`) or "unreadable" (a record exists
	// but cannot be read). Absent: never recorded. Clients treat "none" and "unreadable" as "not
	// provably anyone's", never as the never-recorded guess.
	CreatedByState string `json:"createdByState,omitempty"`
	// Integration describes the linked worktree's commit relationship to the
	// upstream of the parent working copy's branch (parent HEAD when it has none).
	// It is deliberately separate from Ahead/Behind above, which describe this
	// branch's own upstream.
	Integration *RepoIntegration `json:"integration,omitempty"`
	// Locked marks the working copy as pinned against deletion (docs/log/45, locks.go):
	// DELETE /repos/{name} is refused even with force=true, and the automatic
	// worktree prune skips it. Toggled by POST /repos/{name}/lock.
	Locked bool `json:"locked,omitempty"`
}

func WorkingCopyID(dir string) string {
	marker, err := workingCopyMarkerPath(dir)
	if err == nil {
		if id := ReadWorkingCopyID(marker); id != "" {
			return id
		}
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err == nil {
			id := "wc_" + hex.EncodeToString(buf)
			f, openErr := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if openErr == nil {
				_, writeErr := f.WriteString(id + "\n")
				closeErr := f.Close()
				if writeErr == nil && closeErr == nil {
					return id
				}
				_ = os.Remove(marker)
			} else if os.IsExist(openErr) {
				if id := ReadWorkingCopyID(marker); id != "" {
					return id
				}
			}
		}
	}

	// Sharing must fail closed when the persistent random marker cannot be
	// created/read. A device+inode fallback can be reused after delete/recreate and
	// would silently resurrect an old repo/worktree ACL on a different copy.
	return ""
}

func workingCopyMarkerPath(dir string) (string, error) {
	gitMarker := filepath.Join(dir, ".git")
	fi, err := os.Lstat(gitMarker)
	if err == nil && fi.IsDir() {
		return filepath.Join(gitMarker, "agent-fleet-working-copy-id"), nil
	}
	if err == nil && fi.Mode().IsRegular() {
		body, readErr := os.ReadFile(gitMarker)
		if readErr != nil {
			return "", readErr
		}
		gitDir := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(body)), "gitdir:"))
		if gitDir == "" {
			return "", fmt.Errorf("empty gitdir")
		}
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(dir, gitDir)
		}
		return filepath.Join(filepath.Clean(gitDir), "agent-fleet-working-copy-id"), nil
	}
	svnMarker := filepath.Join(dir, ".svn")
	if svnInfo, svnErr := os.Stat(svnMarker); svnErr == nil && svnInfo.IsDir() {
		return filepath.Join(svnMarker, "agent-fleet-working-copy-id"), nil
	}
	return "", fmt.Errorf("working-copy metadata not found")
}

// MetadataDir is where a working copy keeps its version control data, "" when there is none. The
// copy's directory can stay the same while its .git names other data.
func MetadataDir(dir string) string {
	if fi, err := os.Stat(filepath.Join(dir, ".git")); err == nil && fi.IsDir() {
		return filepath.Join(dir, ".git") // workingCopyMarkerPath does not follow a link
	}
	marker, err := workingCopyMarkerPath(dir)
	if err != nil {
		return ""
	}
	return filepath.Dir(marker)
}

// worktreeCreatorFile sits beside the working-copy id in the worktree's own git dir, so it
// goes away with the worktree and is never shared with the parent.
const worktreeCreatorFile = "agent-fleet-created-by"

// worktreeCreatorNone is the marker body for "this launch created the copy, no session owns it
// (yet)". It is written the moment the worktree exists, ahead of any later validation, so a launch
// that fails afterwards still leaves a record; WriteWorktreeCreator replaces it with the session.
// A session name never contains "-" alone, so the two cannot be confused.
const worktreeCreatorNone = "-"

// Values of Repo.CreatedByState. Absent means no record was ever made (a copy from before the
// record, or one made outside a launch), which clients answer with their older guess.
const (
	// CreatorStateNone: a launch created the copy and no session took it over.
	CreatorStateNone = "none"
	// CreatorStateUnreadable: a record exists but cannot be read back. A client must not guess
	// an owner from it, and must not read it as "never recorded".
	CreatorStateUnreadable = "unreadable"
)

func worktreeCreatorPath(dir string) string {
	id, err := workingCopyMarkerPath(dir)
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(id), worktreeCreatorFile)
}

// Test seams for the two publication paths.
var (
	linkWorktreeCreator   = os.Link
	renameWorktreeCreator = os.Rename
)

func publishWorktreeCreator(p, body string) error {
	// Keep the lock file until Git removes the worktree's metadata. Unlinking it after
	// a write would let newcomers lock a different inode from writers already waiting.
	lockPath := p + ".lock"
	lock, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if st, err := lock.Stat(); err != nil {
		return err
	} else if !st.Mode().IsRegular() {
		return fmt.Errorf("worktree creator lock is not a regular file: %s", lockPath)
	}
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("lock worktree creator %s: %w", p, err)
	}

	// Both initial publication and upgrading a placeholder need the same writer lock.
	// A damaged marker still counts as existing and must retain its unreadable state.
	_, statErr := os.Lstat(p)
	newMarker := os.IsNotExist(statErr)
	if !newMarker {
		if statErr != nil {
			return statErr
		}
		if !canUpgradeWorktreeCreator(p, body) {
			return nil
		}
	}

	tmp, err := os.CreateTemp(filepath.Dir(p), worktreeCreatorFile+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.WriteString(body + "\n"); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if newMarker {
		// Where hard links are available, even a writer unaware of the lock cannot be
		// overwritten by an initial publication.
		err := linkWorktreeCreator(tmp.Name(), p)
		switch {
		case err == nil:
			return nil
		case os.IsExist(err):
			if !canUpgradeWorktreeCreator(p, body) {
				return nil
			}
		case errors.Is(err, syscall.EOPNOTSUPP), errors.Is(err, syscall.ENOTSUP),
			errors.Is(err, syscall.EPERM), errors.Is(err, syscall.ENOSYS), errors.Is(err, syscall.EMLINK):
			// A locked rename publishes the complete marker without a hard link.
		default:
			return err
		}
	}
	return renameWorktreeCreator(tmp.Name(), p)
}

func canUpgradeWorktreeCreator(p, body string) bool {
	if body == worktreeCreatorNone {
		return false
	}
	cur, ok := readCreatorFile(p)
	return ok && cur == worktreeCreatorNone
}

// RecordWorktreeCreated marks the linked worktree at dir as created by a launch with no owning
// session yet. Write-once, like WriteWorktreeCreator.
func RecordWorktreeCreated(dir string) error {
	p := worktreeCreatorPath(dir)
	if p == "" {
		return fmt.Errorf("no worktree metadata for %s", dir)
	}
	return publishWorktreeCreator(p, worktreeCreatorNone)
}

// WriteWorktreeCreator records the session whose launch created the linked worktree at dir.
// The first creator stays, so a later call can never re-attribute a copy; the one exception is
// the "no session yet" record of RecordWorktreeCreated, which the launch's own session replaces.
func WriteWorktreeCreator(dir, session string) error {
	p := worktreeCreatorPath(dir)
	session = strings.TrimSpace(session)
	if p == "" || session == "" || session == worktreeCreatorNone {
		return fmt.Errorf("no worktree metadata for %s", dir)
	}
	return publishWorktreeCreator(p, session)
}

// readCreatorFile returns the trimmed marker body; ok is false when it cannot be read, is empty,
// or is not a small regular file (readSmallRegular: the delete path reads it while holding the
// deletion gate, so a named pipe in its place must never block it).
func readCreatorFile(p string) (string, bool) {
	b, ok := readSmallRegular(p, smallFileMax)
	if !ok {
		return "", false
	}
	v := strings.TrimSpace(string(b))
	return v, v != ""
}

// ReadWorktreeCreatorState returns the recorded creator session and the record's state: an empty
// state with a name or nothing at all, CreatorStateNone for a copy no session took over, and
// CreatorStateUnreadable for a record that exists but cannot be read.
func ReadWorktreeCreatorState(dir string) (session, state string) {
	p := worktreeCreatorPath(dir)
	if p == "" {
		return "", ""
	}
	if _, err := os.Lstat(p); os.IsNotExist(err) {
		return "", ""
	}
	v, ok := readCreatorFile(p)
	switch {
	case !ok:
		return "", CreatorStateUnreadable
	case v == worktreeCreatorNone:
		return "", CreatorStateNone
	}
	return v, ""
}

// ReadWorktreeCreator returns the recorded creator session, "" when none.
func ReadWorktreeCreator(dir string) string {
	session, _ := ReadWorktreeCreatorState(dir)
	return session
}

// RestoreWorktreeCreator puts back a creator record taken from a tombstone (see
// WorktreeTombstone.Creator) on a worktree recreated at dir. Write-once; the error is the caller's to report.
func RestoreWorktreeCreator(dir, raw string) error {
	switch raw {
	case "":
		return nil
	case worktreeCreatorNone:
		return RecordWorktreeCreated(dir)
	}
	return WriteWorktreeCreator(dir, raw)
}

// worktreeCreatorRaw is the marker body as stored: "" when there is none, "-" for a record no
// session owns or one that cannot be read. A tombstone keeps it so a restore can put the same record back.
func worktreeCreatorRaw(dir string) string {
	session, state := ReadWorktreeCreatorState(dir)
	if state != "" {
		// An unreadable record is kept as "no session": the copy stays unprovable instead of
		// reverting to "never recorded" (and its guess) once it is restored.
		return worktreeCreatorNone
	}
	return session
}

func ReadWorkingCopyID(path string) string {
	// Restore can read this while holding the deletion gate.
	body, ok := readSmallRegular(path, smallFileMax)
	if !ok {
		return ""
	}
	id := strings.TrimSpace(string(body))
	if !strings.HasPrefix(id, "wc_") || len(id) != 35 {
		return ""
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(id, "wc_")); err != nil {
		return ""
	}
	return id
}

// RepoIntegration is a local-only comparison; it never fetches. TargetUnique is
// the number of commits reachable only from the target, while WorktreeUnique is
// the number reachable only from the linked worktree HEAD.
//
// The target is the upstream of the parent's branch (e.g. origin/develop) when it
// resolves, because a merged PR advances origin while the parent clone stays put
// until someone fast-forwards it — and the policy is never to fast-forward the
// parent. TargetUpstream says which one was used; TargetBranch is then its name.
type RepoIntegration struct {
	TargetBranch   string `json:"targetBranch,omitempty"`
	TargetUpstream bool   `json:"targetUpstream,omitempty"`
	TargetUnique   int    `json:"targetUnique"`
	WorktreeUnique int    `json:"worktreeUnique"`
	Relation       string `json:"relation"` // same | contained | unmerged | diverged | unknown
}

// gitRemotePath derives the repository's path on its host ("owner/name") from an origin
// remote URL: the part after the host, with any userinfo, a trailing ".git" and surrounding
// slashes removed. "" when the URL carries no path.
//
// Host + this path is the only STABLE identity a working copy has: the folder name is the
// user's (two clones of one repository can be "app" and "app-review"), and a linked worktree
// is a third folder again. The Console groups the sessions overview by it (ADR 0078), which
// folder names cannot do. Deliberately no credentials: Remote above is documented as
// carrying no token and this keeps that promise — an scp-form URL's "git@" userinfo is
// dropped by SSHToHTTPS, and any remaining "user:pass@" is cut with the host.
func gitRemotePath(remote string) string {
	u := SSHToHTTPS(strings.TrimSpace(remote))
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	if i := strings.IndexByte(u, '/'); i >= 0 {
		if strings.ContainsRune(u[:i], '@') {
			u = u[strings.IndexByte(u, '@')+1:] // userinfo before the first slash
		}
	} else if strings.ContainsRune(u, '@') {
		u = u[strings.IndexByte(u, '@')+1:]
	}
	if strings.HasPrefix(u, "[") { // past an IPv6 host, whose colons do not end it
		u = u[strings.IndexByte(u, ']')+1:]
	}
	i := strings.IndexAny(u, "/:")
	if i < 0 {
		return "" // host only, no path
	}
	path := strings.Trim(u[i+1:], "/")
	path = strings.TrimSuffix(path, ".git")
	if q := strings.IndexAny(path, "?#"); q >= 0 {
		path = path[:q]
	}
	return strings.Trim(path, "/")
}

// GitHubRepoOf returns "owner/name" when origin points at github.com itself, "" for any other
// host — GitHub Enterprise included, which the Connections token does not reach.
func GitHubRepoOf(origin string) string {
	if _, host := gitProviderHost(origin); host != "github.com" {
		return ""
	}
	p := gitRemotePath(origin)
	if strings.Count(p, "/") != 1 {
		return ""
	}
	return p
}

// BitbucketRepoOf is GitHubRepoOf for bitbucket.org: "workspace/repo", "" for any other host.
func BitbucketRepoOf(origin string) string {
	if _, host := gitProviderHost(origin); host != "bitbucket.org" {
		return ""
	}
	p := gitRemotePath(origin)
	if strings.Count(p, "/") != 1 {
		return ""
	}
	return p
}

// gitProviderHost derives (provider slug, host) from an origin remote URL. Known SaaS
// hosts collapse to a short slug the Console can badge/icon; anything else returns the
// bare host as the slug so self-hosted remotes still identify. ("", "") when no host.
func gitProviderHost(remote string) (string, string) {
	u := SSHToHTTPS(strings.TrimSpace(remote))
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	if i := strings.IndexAny(u, "/@"); i >= 0 && strings.ContainsRune(u[:i+1], '@') {
		u = u[strings.IndexByte(u, '@')+1:] // strip any leftover userinfo
	}
	hostport := u
	if i := strings.IndexByte(hostport, '/'); i >= 0 {
		hostport = hostport[:i]
	}
	hostport = forgehost.Canon(hostport)
	host := hostport
	if v6 := strings.IndexByte(host, ']'); strings.HasPrefix(host, "[") && v6 >= 0 {
		host = host[:v6+1] // the colons of an IPv6 address are not a port's
	} else if i := strings.IndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	if host == "" {
		return "", ""
	}
	// A connected GitLab or Gitea / Forgejo recorded its kind: that, not the host name, says
	// what it is. The lookup carries the port, which is part of the connection's key.
	if k := forgeKindOf(hostport); k != "" {
		return k, host
	}
	// The tenant's self-hosted git (docs/reference/internal-git-provider) has a
	// deployment-specific host, so match it dynamically from the CP-injected env
	// and badge it as "internal" rather than the bare host.
	if isInternalGitHostName(host) {
		return "internal", host
	}
	switch {
	case strings.Contains(host, "github."):
		return "github", host
	case strings.Contains(host, "bitbucket."):
		return "bitbucket", host
	case strings.Contains(host, "gitlab."):
		return "gitlab", host
	default:
		return host, host
	}
}

// isInternalGitHostName reports whether host (no port) is the internal git provider's:
// its public host, or — where the Agent rewrites the workspace's git onto the CP's
// workspace listener (ADR 0106 decision 8) — the listener's, which is what
// `git remote get-url` reports once url.<base>.insteadOf applies.
func isInternalGitHostName(host string) bool {
	host = strings.Trim(host, "[]")
	if ih := internalGitHostName(); ih == "" {
		return false
	} else if strings.EqualFold(host, ih) {
		return true
	}
	if u, err := url.Parse(cpurl.Internal()); err == nil && u.Hostname() != "" {
		return strings.EqualFold(host, u.Hostname())
	}
	return false
}

// internalGitHostName is the internal git host without its port. The injected value
// carries the port (it is the credential key, matching git's `host=`), while
// gitProviderHost reduces every remote to its bare host name.
func internalGitHostName() string {
	ih := forgehost.Canon(internalGitHost())
	if h, _, err := net.SplitHostPort(ih); err == nil {
		return h
	}
	return strings.Trim(ih, "[]")
}

// RepoStatus mirrors docs/06 §6.4's status response shape.
type RepoStatus struct {
	Branch string `json:"branch"`
	// Unborn marks a repository whose current branch has no commit yet (`git init`,
	// or a clone of an empty remote). The branch NAME exists, so Branch is filled —
	// but HEAD does not resolve, which is what breaks `git worktree add`.
	Unborn    bool `json:"unborn,omitempty"`
	Detached  bool `json:"detached"`
	Dirty     bool `json:"dirty"`
	Ahead     int  `json:"ahead"`
	Behind    int  `json:"behind"`
	Staged    int  `json:"staged"`
	Unstaged  int  `json:"unstaged"`
	Untracked int  `json:"untracked"`
	// OnRemote is HeadOnRemote, filled only by the repository list for linked worktrees (the
	// list caches it with the status); GitStatus leaves it false.
	OnRemote bool `json:"-"`
	// Unread marks the zero value the repository list holds when `git status` failed. Only the
	// list sets it; GitStatus callers get the error instead.
	Unread bool `json:"-"`
}

// HeadOnRemote reports whether the commit checked out in dir is reachable from a remote-
// tracking ref, i.e. a fetch saw it on a remote. Ahead 0 cannot say that: a branch with no
// upstream, one tracking a local branch (branch.<b>.remote = "."), and a detached HEAD all
// read 0. Any error answers false: this is the evidence that deleting the copy loses no
// commit, so when in doubt it is absent.
func HeadOnRemote(dir string) bool {
	onRemote, _ := headOnRemoteEnv(dir, nil)
	return onRemote
}

func headOnRemoteEnv(dir string, env []string) (bool, error) {
	out, err := runEnv(dir, env, "for-each-ref", "--count=1", "--contains=HEAD", "--format=%(refname)", "refs/remotes/")
	return err == nil && strings.TrimSpace(out) != "", err
}

// GitStatus parses `git status --porcelain=v2 --branch` into a RepoStatus.
// porcelain=v2 is stable across git versions and unambiguous to parse, unlike
// the human-readable output.
func GitStatus(dir string) (RepoStatus, error) { return gitStatusEnv(dir, nil) }

// gitStatusEnv is GitStatus with env added to git's environment.
func gitStatusEnv(dir string, env []string) (RepoStatus, error) {
	var s RepoStatus
	// Not trimmed: "# branch.head" can be the last line, and a branch name may end in a
	// Unicode space that trimming would drop.
	out, err := runRaw(dir, env, "status", "--porcelain=v2", "--branch")
	if err != nil {
		return s, err
	}
	return parseGitStatus(out), nil
}

func parseGitStatus(out string) (s RepoStatus) {
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "# branch.head "):
			h := strings.TrimPrefix(line, "# branch.head ")
			if h == "(detached)" {
				s.Detached = true
			} else {
				s.Branch = h
			}
		case strings.HasPrefix(line, "# branch.oid "):
			// "(initial)" is git's marker for an unborn branch (no commit yet).
			s.Unborn = strings.TrimSpace(strings.TrimPrefix(line, "# branch.oid ")) == "(initial)"
		case strings.HasPrefix(line, "# branch.ab "):
			// "# branch.ab +N -M"
			if f := strings.Fields(strings.TrimPrefix(line, "# branch.ab ")); len(f) == 2 {
				s.Ahead, _ = strconv.Atoi(strings.TrimPrefix(f[0], "+"))
				s.Behind, _ = strconv.Atoi(strings.TrimPrefix(f[1], "-"))
			}
		case strings.HasPrefix(line, "1 "), strings.HasPrefix(line, "2 "):
			// "<1|2> <XY> ..." — X=staged, Y=worktree; '.' means unchanged.
			if f := strings.Fields(line); len(f) >= 2 && len(f[1]) == 2 {
				if f[1][0] != '.' {
					s.Staged++
				}
				if f[1][1] != '.' {
					s.Unstaged++
				}
			}
		case strings.HasPrefix(line, "u "):
			s.Unstaged++ // unmerged path needs attention
		case strings.HasPrefix(line, "? "):
			s.Untracked++
		}
	}
	if s.Detached {
		s.Branch = "(detached)"
	}
	s.Dirty = s.Staged+s.Unstaged+s.Untracked > 0
	return s
}

// worktreeIntegrationTarget resolves the commit a linked worktree is compared
// against and fast-forwarded to: the upstream of the parent's branch, else the
// parent's HEAD. Both are resolved in parentDir and by object ID: linked worktrees
// share refs but have separate HEADs, so "HEAD" or "@{upstream}" evaluated in the
// worktree would name the worktree's own.
//
// Only a remote-tracking upstream counts. A branch tracking a local branch
// (branch.<name>.remote = ".") would otherwise be labelled with a bare branch name
// that reads exactly like the parent-HEAD fallback. Commits the parent has not
// pushed are deliberately outside the comparison: they are not in the base yet.
//
// env is appended to git's environment (nil: git reads the real global config).
func worktreeIntegrationTarget(parentDir string, env []string) (oid, upstream string, err error) {
	if ref, err := refOutput(parentDir, env, "rev-parse", "--symbolic-full-name", "@{upstream}"); err == nil && strings.HasPrefix(ref, "refs/remotes/") {
		if oid, err := runEnv(parentDir, env, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil && oid != "" {
			return oid, strings.TrimPrefix(ref, "refs/remotes/"), nil
		}
	}
	oid, err = runEnv(parentDir, env, "rev-parse", "--verify", "HEAD")
	return oid, "", err
}

// GitWorktreeIntegration compares the worktree's HEAD with worktreeIntegrationTarget.
// targetBranch labels the parent-HEAD fallback; an upstream labels itself.
func GitWorktreeIntegration(parentDir, worktreeDir, targetBranch string) RepoIntegration {
	r, _ := worktreeIntegration(parentDir, worktreeDir, targetBranch, nil)
	return r
}

// worktreeIntegration also returns the target's object ID, so a fast-forward goes
// exactly where the relation was measured even if a fetch moves the ref meanwhile.
// env is as for worktreeIntegrationTarget.
func worktreeIntegration(parentDir, worktreeDir, targetBranch string, env []string) (RepoIntegration, string) {
	r := RepoIntegration{TargetBranch: targetBranch, Relation: "unknown"}
	target, upstream, err := worktreeIntegrationTarget(parentDir, env)
	if err != nil {
		return r, ""
	}
	if upstream != "" {
		r.TargetBranch, r.TargetUpstream = upstream, true
	}
	worktreeHead, err := runEnv(worktreeDir, env, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return r, ""
	}
	out, err := runEnv(worktreeDir, env, "rev-list", "--left-right", "--count", target+"..."+worktreeHead)
	if err != nil {
		return r, ""
	}
	fields := strings.Fields(out)
	if len(fields) != 2 {
		return r, ""
	}
	r.TargetUnique, err = strconv.Atoi(fields[0])
	if err != nil {
		return r, ""
	}
	r.WorktreeUnique, err = strconv.Atoi(fields[1])
	if err != nil {
		return r, ""
	}
	switch {
	case r.TargetUnique == 0 && r.WorktreeUnique == 0:
		r.Relation = "same"
	case r.WorktreeUnique == 0:
		r.Relation = "contained"
	case r.TargetUnique == 0:
		r.Relation = "unmerged"
	default:
		r.Relation = "diverged"
	}
	return r, target
}

// repoIDWire is a row of GET /repos?view=ids.
type repoIDWire struct {
	Name          string `json:"name"`
	WorkingCopyID string `json:"workingCopyId"`
	Worktree      bool   `json:"worktree,omitempty"`
}

// HandleListRepos answers GET /repos. With ?view=ids it answers only which working copy each folder
// holds, and runs no git: the full list can take seconds with many copies, too long for a check that
// a dialog waits on. An Agent without the view answers the full list, which has the same fields.
func HandleListRepos(w http.ResponseWriter, r *http.Request) {
	var repos any
	var err error
	if r.URL.Query().Get("view") == "ids" {
		repos, err = listRepoIDs()
	} else {
		repos, err = listRepos()
	}
	if err != nil {
		// 5xx, never an empty 200: the Console treats a 200 as "this is the whole list" and
		// would blank the rail on a read error that says nothing about what is on disk.
		httpx.WriteErr(w, http.StatusInternalServerError, "repos_read_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

// listRepoIDs lists the folders listRepos does. It knows a linked worktree by the rule of
// linkedWorktreeByGitDir, on the path the gitfile spells instead of the one git prints.
func listRepoIDs() ([]repoIDWire, error) {
	rows := []repoIDWire{}
	entries, err := os.ReadDir(ReposRoot())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		dir := filepath.Join(ReposRoot(), e.Name())
		if !e.IsDir() || repoJobActive(e.Name()) || (!IsGitRepo(dir) && !isSvnRepo(dir)) {
			continue
		}
		marker, _ := workingCopyMarkerPath(dir)
		linked := strings.Contains(filepath.ToSlash(marker), "/.git/worktrees/")
		rows = append(rows, repoIDWire{Name: e.Name(), WorkingCopyID: WorkingCopyID(dir), Worktree: linked})
	}
	return rows, nil
}

// listRepos builds the GET /repos list. The per-copy git answers come from listCache
// (repos_cache.go), which says which field is invalidated by what.
// A missing ~/repos is an empty list; any other read error is returned.
func listRepos() ([]Repo, error) {
	repos := []Repo{}
	global := globalConfigPaths()
	defer global.done()
	live := map[string]bool{}
	entries, err := os.ReadDir(ReposRoot())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var gitIdx []int // positions in repos that still need their git facts
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if repoJobActive(e.Name()) {
			// Being imported right now (docs/log/78). A half-written working copy must not
			// appear here: the list is what can be launched in, updated, deleted — and
			// for svn every entry costs an `svn status` over the whole tree, which
			// fights the running checkout for the same wc.db lock. The Console draws
			// this folder from GET /repos/jobs instead.
			continue
		}
		dir := filepath.Join(ReposRoot(), e.Name())
		if !IsGitRepo(dir) {
			// An SVN working copy (docs/log/41) is a flat folder with a .svn dir; surface it
			// with revision/URL so it shows in the tree and can host a session. Anything
			// else (a plain folder) is skipped.
			if isSvnRepo(dir) {
				repos = append(repos, svnRepoEntry(e.Name(), dir))
			}
			continue
		}
		live[dir] = true
		gitIdx = append(gitIdx, len(repos))
		repos = append(repos, Repo{Name: e.Name(), Path: dir})
	}
	listCache.prune(live)
	fillGitFacts(listCache, repos, gitIdx, global)
	// Delete lock (docs/log/45): one ledger read for the whole list, not one per row.
	if locked := lockedRepoDirs(); len(locked) > 0 {
		for i := range repos {
			repos[i].Locked = locked[absPath(repos[i].Path)]
		}
	}
	return repos, nil
}

type cloneReq struct {
	RemoteURL string `json:"remote_url"`
	Branch    string `json:"branch"`
	Name      string `json:"name"`
	// NewBranch, when set, is a branch to CREATE off Branch (the base) right after the
	// clone and switch to — "clone at base, fork a fresh branch". Empty = no new branch.
	NewBranch string `json:"new_branch"`
}

// deriveRepoName turns a clone URL into a folder name: last path segment minus
// a trailing ".git" (handles both scp-like and URL forms).
func deriveRepoName(remote string) string {
	s := strings.TrimSuffix(strings.TrimRight(remote, "/"), ".git")
	if i := strings.LastIndexAny(s, "/:"); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// sanitizeSeg makes a branch name usable as part of a folder name (repoNameRe
// charset). Mirrors the console's sanitizeSeg (console/src/features/repos/reponame.ts).
func sanitizeSeg(s string) string {
	s = sanitizeSegRe.ReplaceAllString(s, "-")
	s = strings.TrimLeft(s, "-")
	if len(s) > 59 {
		s = s[:59]
	}
	if s == "" {
		return "branch"
	}
	return s
}

var sanitizeSegRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// gitClone clones remoteURL into dir (optionally at branch). When newBranch is set,
// it is created off the just-cloned base branch and switched to (git checkout -b).
// GIT_TERMINAL_PROMPT=0 fails fast instead of blocking on an interactive
// credential/host-key prompt. A failed clone leaves no half-written directory behind.
func gitClone(dir, remoteURL, branch, newBranch string) error {
	return gitCloneCtx(context.Background(), nil, dir, remoteURL, branch, newBranch)
}

// gitCloneCtx is gitClone bound to a context, optionally reporting progress into a
// repo-import job's sink (docs/log/78). With a sink, `git clone` is asked for --progress
// (it stays silent when stderr is not a terminal) and its output is streamed rather
// than buffered, so the Console can show a live line instead of a spinner that says
// nothing for twenty minutes.
func gitCloneCtx(ctx context.Context, sink RepoJobSink, dir, remoteURL, branch, newBranch string) error {
	if err := os.MkdirAll(ReposRoot(), 0o755); err != nil {
		return err
	}
	// The parent clone must NOT use --recurse-submodules: a submodule pinned to an
	// SSH URL (git@host:) with no SSH key fails "Host key verification failed" and
	// would abort the whole clone. Clone the parent first, then fetch submodules
	// best-effort (over HTTPS via the token helper; see gitSubmodulesUpdate).
	run := func(withBranch string) (string, error) {
		args := []string{"clone"}
		if sink != nil {
			args = append(args, "--progress")
		}
		if withBranch != "" {
			args = append(args, "--branch", withBranch)
		}
		args = append(args, "--", remoteURL, dir)
		if sink == nil {
			return Combined("", args...)
		}
		err := Stream(ctx, sink, "", nil, args...)
		return sink.Tail(), err
	}
	b := strings.TrimSpace(branch)
	if strings.HasPrefix(b, "-") {
		b = ""
	}
	out, err := run(b)
	// A commit-less remote (a freshly created internal repo) has zero refs, so
	// `--branch` fails with "Remote branch X not found in upstream". Verify the
	// remote really is empty (not a typo'd branch on a populated repo), then retry
	// plain: the clone lands on the remote HEAD's unborn branch, and the first
	// push will create it.
	if err != nil && b != "" && remoteHasNoBranches(remoteURL) {
		_ = os.RemoveAll(dir)
		out, err = run("")
	}
	// An import job can keep a copy whose LFS checkout failed, because its row says what is
	// missing. Without a sink (clone-then-start) nothing would, so a session would start on
	// pointer files unknowingly: that path still fails.
	lfsFailed := false
	if err != nil {
		if sink != nil && ctx.Err() == nil && lfsCheckoutFailed(dir, out) {
			lfsFailed = checkoutWithoutLFS(ctx, sink, dir) == nil
		}
		if !lfsFailed {
			_ = os.RemoveAll(dir)
			return fmt.Errorf("%v: %s", err, out)
		}
	}
	// Fork a fresh branch off the base and switch to it, before submodules (a new
	// branch at the same commit shares the base's submodule pins).
	if nb := strings.TrimSpace(newBranch); nb != "" {
		if err := gitCheckoutNewBranch(dir, nb); err != nil {
			_ = os.RemoveAll(dir)
			return err
		}
	}
	var incomplete error
	if lfsFailed {
		if incomplete = pullLFS(ctx, sink, dir); errors.Is(incomplete, context.Canceled) {
			_ = os.RemoveAll(dir) // a cancelled clone is discarded, as the confirmation says
			return incomplete
		}
	}
	gitSubmodulesEnsure(dir) // clone-then-start lands a session here too
	scratchAutoRelocate(dir) // artifact dirs onto the working disk while the tree is still empty
	return incomplete
}

// remoteHasNoBranches reports whether the remote advertises zero branch refs —
// i.e. a freshly created, commit-less repository. Used to tell "empty repo" apart
// from "requested branch missing on a populated repo" before retrying a clone.
func remoteHasNoBranches(remoteURL string) bool {
	out, err := Run("", "ls-remote", "--heads", "--", remoteURL)
	return err == nil && out == ""
}

// unbornHead returns the branch name HEAD symbolically points at when the working
// copy has no commits yet (a fresh clone of an empty remote), or "" when HEAD
// resolves to a commit (the normal case).
func unbornHead(dir string) string {
	if OK(dir, "rev-parse", "--verify", "-q", "HEAD") {
		return ""
	}
	out, err := Run(dir, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return out
}

// gitCheckoutNewBranch creates newBranch at the current HEAD (the just-cloned or
// checked-out base branch) and switches to it. A pre-existing branch of that name
// (e.g. a reused working copy) is switched to instead of erroring.
func gitCheckoutNewBranch(dir, newBranch string) error {
	b := strings.TrimSpace(newBranch)
	if b == "" || strings.HasPrefix(b, "-") {
		return fmt.Errorf("new branch name is required and must not start with '-'")
	}
	args := []string{"checkout"}
	if !branchExists(dir, b) {
		args = append(args, "-b") // create it; else fall through to a plain switch
	}
	args = append(args, b)
	if out, err := Combined(dir, args...); err != nil {
		return fmt.Errorf("create branch %s: %v: %s", b, err, out)
	}
	return nil
}

// IsLinkedWorktree reports whether dir is a linked worktree (from `git worktree
// add`), as opposed to a normal/main working copy. A linked worktree's git dir lives
// under the parent's common dir (…/.git/worktrees/<name>). A git that fails or does not
// answer in time reads as false.
func IsLinkedWorktree(dir string) bool {
	linked, _ := linkedWorktreeByGitDir(dir)
	return linked
}

// linkedWorktreeByGitDir is IsLinkedWorktree plus whether git answered, so a caller can tell git
// failing from a git directory the "/.git/worktrees/" rule does not match: git prints the
// physical directory, so a registry entry moved by hand behind a link (worktrees/<id> ->
// records/<id>, or the whole registry elsewhere) misses the rule while git reads it fine. The run
// is bounded (mainCopyTimeout): a commondir that is a named pipe holds git's read of it forever,
// and the delete asks this inside the deletion gate, which every delete and lock waits on.
func linkedWorktreeByGitDir(dir string) (linked, answered bool) {
	ctx, cancel := context.WithTimeout(context.Background(), gitDirTimeout)
	defer cancel()
	cmd := gitDirCmd(ctx, dir)
	cmd.WaitDelay = time.Second // a child holding stdout must not outlive the bound either
	out, err := cmd.Output()
	if err != nil || ctx.Err() != nil {
		return false, false
	}
	return strings.Contains(filepath.ToSlash(strings.TrimSpace(string(out))), "/.git/worktrees/"), true
}

// gitDirTimeout and gitDirCmd are linkedWorktreeByGitDir's bound and git run; tests replace them
// to hold the run past a shorter bound.
var (
	gitDirTimeout = mainCopyTimeout
	gitDirCmd     = func(ctx context.Context, dir string) *exec.Cmd {
		return CmdContext(ctx, dir, "rev-parse", "--absolute-git-dir")
	}
)

// worktreeCreatedAt returns a linked worktree's creation time (RFC3339) from the
// mtime of its `.git` gitfile. `git worktree add` writes that file once and normal
// work never rewrites it, so its mtime is a stable creation-order key — unlike the
// folder name (a temp/<slug> worktree sorts randomly) or the working dir's own mtime
// (which churns on every checkout/write). Returns "" if the file can't be stat'd.
func worktreeCreatedAt(dir string) string {
	fi, err := os.Stat(filepath.Join(dir, ".git"))
	if err != nil {
		return ""
	}
	return fi.ModTime().UTC().Format(time.RFC3339)
}

// WorktreeParent returns the main working copy a linked worktree belongs to (the
// directory holding the shared .git), so `git worktree remove` can be run from it.
func WorktreeParent(dir string) string {
	out, err := Run(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return ""
	}
	return filepath.Dir(out) // …/repos/app/.git -> …/repos/app
}

// worktreeHome is where git runs for the repository the linked worktree dir belongs to, the way
// a delete records it as its tombstone's Parent: the folder above a common git directory called
// .git (WorktreeParent), or the common git directory itself for a repository with no working
// copy of its own (a bare repository, a --separate-git-dir copy), whose parent folder is no
// repository at all. "" when git does not answer. git is kept to dir's own repository: a
// worktree that has just lost its .git must not answer with a repository around it, which a
// recreate would then write to.
func worktreeHome(dir string) string {
	raw, err := ownRepoCmd(context.Background(), dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	// Only git's line end is dropped: a directory name may end in a space.
	out := strings.TrimSuffix(string(raw), "\n")
	if err != nil || out == "" {
		return ""
	}
	if filepath.Base(out) == ".git" {
		return filepath.Dir(out)
	}
	return realPath(out)
}

// IsRepositoryHome reports whether git can run at p for a repository: a working copy
// (IsGitRepo), or a git directory itself, which is where a repository without a working copy of
// its own is run from (worktreeHome).
func IsRepositoryHome(p string) bool {
	return p != "" && (IsGitRepo(p) || isGitDirectory(p))
}

// isGitDirectory asks of p what git asks of a directory before it takes it for a git directory:
// a HEAD file, objects/ and refs/. Nothing runs git.
func isGitDirectory(p string) bool {
	if fi, err := os.Stat(filepath.Join(p, "HEAD")); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	for _, d := range []string{"objects", "refs"} {
		if fi, err := os.Stat(filepath.Join(p, d)); err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}

// isBareRepository reports whether git reads dir as a bare repository. Its HEAD then names a
// branch that no worktree has checked out: git lets a worktree take it.
func isBareRepository(dir string) bool {
	out, err := Run(dir, "rev-parse", "--is-bare-repository")
	return err == nil && out == "true"
}

// sameRepository reports whether a and b are places git runs for one repository: the same
// folder, or two that share a common git directory (a --separate-git-dir copy and that
// directory itself, where its worktree delete recorded it). Both must be such places: git run in
// a folder that is not one walks up to whatever repository holds it.
func sameRepository(a, b string) bool {
	if !IsRepositoryHome(a) || !IsRepositoryHome(b) {
		return false
	}
	if realPath(a) == realPath(b) {
		return true
	}
	ca := commonGitDir(a)
	return ca != "" && ca == commonGitDir(b)
}

// LinkedWorktreeMain reports whether dir is a linked worktree (`git worktree add`) and, when it
// is, the main working copy it hangs off. Whether dir is a linked worktree is read from the
// .git gitfile and commondir the way git reads them, without running git; a submodule's
// gitfile has no commondir and is not a linked worktree. Only naming the parent may run git
// (one short rev-parse run under a timeout, ownsCommonDir).
//
// wantParent, when non-nil, is asked about the candidate main copy before that git run, and a
// false answer means no parent and no git run: a caller that would discard the parent anyway
// (PlaceOf keeps one only directly under ~/repos) must not pay git's up-to-3-second bound on a
// slow directory for an answer it throws away. nil asks for every candidate.
//
// main is "" whenever the folder above the common git directory is not, as git reads it, a
// working copy that owns it: a --separate-git-dir, a bare repository (whatever its directory
// is called), a core.worktree that points elsewhere, or a git that does not answer. A parent
// named there would be invented, so when in doubt there is none.
func LinkedWorktreeMain(dir string, wantParent func(candidate string) bool) (main string, linked bool) {
	main, linked, _ = linkedWorktreeMain(dir, wantParent)
	return main, linked
}

// linkedWorktreeMain is LinkedWorktreeMain plus whether an empty main is an answer: answered is
// false when git was asked to confirm the candidate and did not answer (killed, timed out, a
// lock, a transient error), so a caller that remembers results can leave this one out.
func linkedWorktreeMain(dir string, wantParent func(candidate string) bool) (main string, linked, answered bool) {
	_, common, linked := linkedGitDirs(dir)
	if !linked {
		return "", false, true
	}
	// A common dir not called .git is never a working copy's own; skip the git run for it.
	main = filepath.Dir(common) // …/repos/app/.git -> …/repos/app
	if filepath.Base(common) != ".git" || (wantParent != nil && !wantParent(main)) {
		return "", true, true
	}
	owns, answered := ownsCommonDir(main, common)
	if !owns {
		return "", true, answered
	}
	return main, true, true
}

// linkedGitDirs is the file-only half of the rule: whether dir is a linked worktree, and its
// physical git directory and common git directory when it is. Nothing here runs git, so nothing can wait on it.
func linkedGitDirs(dir string) (gitDir, common string, linked bool) {
	gitDir, ok := gitfileDir(dir)
	if !ok {
		return "", "", false
	}
	c, ok := readSmallRegular(filepath.Join(gitDir, "commondir"), smallFileMax)
	if !ok {
		return "", "", false
	}
	rest := strings.TrimRight(string(c), "\r\n")
	if rest == "" {
		return "", "", false
	}
	common, ok = physicalFrom(gitDir, rest)
	if !ok || common == gitDir {
		return "", "", false
	}
	return gitDir, common, true
}

// gitfileDir is the physical git directory dir's .git gitfile names, and false when dir has no
// such gitfile (a .git directory, as a main copy has, none, or not a regular file).
func gitfileDir(dir string) (string, bool) {
	rest, ok := gitfileTarget(dir)
	if !ok {
		return "", false
	}
	return physicalFrom(dir, rest)
}

// gitfileTarget is the path dir's .git gitfile spells.
func gitfileTarget(dir string) (string, bool) {
	body, ok := readSmallRegular(filepath.Join(dir, ".git"), smallFileMax)
	if !ok {
		return "", false
	}
	// git accepts a gitfile only as "gitdir: <path>", dropping trailing line ends alone.
	rest, ok := strings.CutPrefix(strings.TrimRight(string(body), "\r\n"), "gitdir: ")
	if !ok || rest == "" {
		return "", false
	}
	return rest, true
}

// linkedGitDirsByGit is linkedGitDirs for a git directory whose commondir file that rule refused
// (over smallFileMax, say) while git, which reads the file whole, may still take dir for a linked
// worktree: git is asked for the common directory then. Without it the delete took such a
// worktree for a plain copy and counted the worktree itself as one hanging off it. answered is
// false when the commondir file is there and git gave no common directory. Git runs only for a
// regular commondir file the rule could not read (one over the size limit): one it read and found
// naming no other directory, or none at all, keeps the rule's answer, and anything but a regular
// file is no answer without a git run, which could block on a pipe there. The run is bounded
// (mainCopyTimeout) because it runs inside the deletion gate, which every delete and lock waits on.
func linkedGitDirsByGit(dir string) (gitDir, common string, linked, answered bool) {
	gitDir, ok := gitfileDir(dir)
	if !ok {
		return "", "", false, true
	}
	path := filepath.Join(gitDir, "commondir")
	if _, ok := readSmallRegular(path, smallFileMax); ok {
		return "", "", false, true
	}
	// git follows a link to a regular file, so the type is that of the target (Stat); a link that
	// does not resolve is there for git (it dies reading it), and no answer.
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", "", false, true
	} else if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
		return "", "", false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), commonDirTimeout)
	defer cancel()
	cmd := commonDirCmd(ctx, dir)
	cmd.WaitDelay = time.Second // a child holding stdout must not outlive the bound either
	raw, err := cmd.Output()
	// Only the line end git adds is dropped: Run's TrimSpace would also take spaces that end the
	// path itself and name another folder.
	out := strings.TrimSuffix(string(raw), "\n")
	if err != nil || ctx.Err() != nil || out == "" {
		return "", "", false, false
	}
	common, err = filepath.EvalSymlinks(out)
	if err != nil {
		return "", "", false, false
	}
	if common == gitDir {
		return "", "", false, true
	}
	return gitDir, common, true, true
}

// commonDirTimeout and commonDirCmd are linkedGitDirsByGit's bound and git run; tests replace
// them to hold the run past a shorter bound.
var (
	commonDirTimeout = mainCopyTimeout
	commonDirCmd     = func(ctx context.Context, dir string) *exec.Cmd {
		return CmdContext(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	}
)

// registeredWorktree reports whether the common git directory registers dir as one of its
// worktrees, the way `git worktree list` reads it: gitDir is an entry of <common>/worktrees (that
// folder, or the entry alone, may be a link) and the entry's gitdir file points back at dir's .git.
// A hand-made commondir that merely names a repository, or an entry nothing points back from, is
// not one.
//
// unreadable is true when the entry's gitdir file exists but cannot be read (a permission, a
// pipe): git may still register the worktree then, so the caller must not take it for a plain copy.
func registeredWorktree(dir, gitDir, common string) (registered, unreadable bool) {
	registry, err := filepath.EvalSymlinks(filepath.Join(common, "worktrees"))
	if err != nil || !inRegistry(registry, gitDir) {
		return false, false
	}
	backPath := filepath.Join(gitDir, "gitdir")
	back, ok := readSmallRegular(backPath, smallFileMax)
	if !ok {
		_, err := os.Lstat(backPath)
		return false, err == nil
	}
	target, ok := physicalFrom(gitDir, strings.TrimRight(string(back), "\r\n"))
	if !ok {
		return false, false
	}
	own, err := filepath.EvalSymlinks(filepath.Join(dir, ".git"))
	return err == nil && target == own, false
}

// registeredLinkedWorktree reports whether dir is a linked worktree its common git directory
// registers, read from the files alone (linkedGitDirs, registeredWorktree): the rule that also
// finds a worktree of a repository with no working copy of its own, which IsLinkedWorktree's
// "/.git/worktrees/" substring misses.
func registeredLinkedWorktree(dir string) bool {
	gitDir, common, linked := linkedGitDirs(dir)
	if !linked {
		return false
	}
	registered, _ := registeredWorktree(dir, gitDir, common)
	return registered
}

// inRegistry reports whether gitDir (a physical path) is an entry of registry, the resolved
// <common>/worktrees, as git lists them: by reading each entry's name and following it, so an
// entry that is a link (worktrees/<id> -> records/<id>) counts as the folder it resolves to.
func inRegistry(registry, gitDir string) bool {
	if filepath.Dir(gitDir) == registry {
		return true
	}
	entries, err := os.ReadDir(registry)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Type()&os.ModeSymlink == 0 {
			continue // a real folder resolves to itself, which the check above already compared
		}
		if real, err := filepath.EvalSymlinks(filepath.Join(registry, e.Name())); err == nil && real == gitDir {
			return true
		}
	}
	return false
}

// physicalFrom resolves p, taken relative to base when it is not absolute, to its physical
// path, the way git reads the relative paths in a gitfile and in commondir: with ~/repos a
// symlink, "../../x" leaves from the link's target, not from its spelling. The two are joined
// as text, never through filepath.Join, whose Clean would fold the ".." lexically first;
// EvalSymlinks resolves each component before it applies a ".." that follows.
func physicalFrom(base, p string) (string, bool) {
	real, err := filepath.EvalSymlinks(spelledFrom(base, p))
	return real, err == nil
}

// spelledFrom is p taken relative to base when it is not absolute, joined as text.
func spelledFrom(base, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return base + string(filepath.Separator) + p
}

// mainCopyTimeout bounds the git run that confirms a parent. It reads only local
// files and answers in milliseconds; the bound is for a named pipe planted where git reads, which
// would otherwise hold the create (and a recreate, after it stopped the old slot) forever.
const mainCopyTimeout = 3 * time.Second

// ownsCommonDir reports whether candidate is, as git itself reads it, a non-bare working copy
// whose top level is candidate and whose common git directory is common. git is asked rather
// than the config parsed here: core.bare and core.worktree follow git's full config syntax
// (comments, subsections, includes), and a parser of our own that misread one would name a
// folder that holds no working copy. answered is false when git (or the filesystem) failed to
// give an answer, as opposed to answering no.
func ownsCommonDir(candidate, common string) (owns, answered bool) {
	// The main copy's own config.worktree is read by this run and by nothing the worktree's
	// session needs (its git reads the worktree's own), so a fault there must not cost the
	// create even the timeout: anything but a regular file means no parent and no git run.
	if fi, err := os.Stat(filepath.Join(common, "config.worktree")); err == nil && !fi.Mode().IsRegular() {
		return false, false // a pipe planted there: no git run, and no answer to remember
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), mainCopyTimeout)
	defer cancel()
	// One git process answers all three questions, so they come from one reading of the
	// repository: separate runs can see the metadata at different moments, and a mix of two
	// states (top level from one, common dir from the other) may match when neither does.
	// Git itself reads commondir twice inside that process (once to check the repository
	// format, again once the working tree is decided), so the metadata it decides from is read
	// before and after the run: any change means the answer may mix two states and is none.
	tok, ok := newSplitToken()
	if !ok {
		return false, false
	}
	before, ok := readCommonDirMeta(common)
	if !ok {
		return false, false
	}
	// A folder name may hold a newline, so the paths cannot be split at line ends. rev-parse
	// echoes an option it does not know as its own line, which puts a random line between them
	// that no path can spell (the token is drawn per call). It also prints each answer before
	// it fails on the next, so a bare repository (--show-toplevel fails there) still leaves its
	// "true" on stdout.
	out, err := CmdContext(ctx, candidate, "rev-parse", "--path-format=absolute",
		"--is-bare-repository", tok, "--show-toplevel", tok, "--git-common-dir", tok).Output()
	if revParseSeen != nil {
		revParseSeen(out, err)
	}
	if after, ok := readCommonDirMeta(common); !ok || !before.equal(after) {
		return false, false
	}
	bare, top, cd, ok := splitRevParse(string(out), tok)
	if bare == "true" && !ok {
		// Only git's own die() (exit 128) after the bare answer is "bare repository", and its
		// stdout is then exactly "true" plus one token line (splitRevParse's !ok shape). A run
		// that printed all three records, or was killed or timed out after the answer, is no
		// answer, as in any other failure.
		var ee *exec.ExitError
		return false, errors.As(err, &ee) && ee.ExitCode() == 128 && ctx.Err() == nil
	}
	if err != nil || !ok || bare != "false" || top == "" || cd == "" {
		return false, false
	}
	cand, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return false, false
	}
	realTop, err := filepath.EvalSymlinks(top)
	if err != nil {
		return false, false
	}
	realCD, err := filepath.EvalSymlinks(cd)
	if err != nil {
		return false, false
	}
	return realTop == cand && realCD == common, true
}

// revParseSeen, set only by tests, receives the output and error of ownsCommonDir's git run, so
// a test can tell a refusal from the snapshot apart from one git itself caused.
var revParseSeen func(out []byte, err error)

// commonDirMeta is what git reads of a candidate's own git directory to decide its common dir,
// top level and bareness, and what can change under one git run: commondir (its text compared
// too, since a rewrite of the same length within one mtime tick keeps the signature, and the
// physical path that text resolves to, since a symlink on that path can be swapped while the
// text stays), config and config.worktree.
type commonDirMeta struct {
	commondir                      []byte
	target                         string
	commondirSig, config, worktree fileSig
}

// readCommonDirMeta reads commondir only when its stat says it is a regular file, so a pipe found
// there is never opened (one swapped in after the stat is caught by readSmallRegular's
// non-blocking open and its check of the opened file). ok is false when commondir exists but
// cannot be read whole or resolved: git reads it with no size limit, so a text or target this
// side could not see would hide a swap of the path it names. It has no deadline of its own: a hung mount under
// the git directory stalls it, as it stalls linkedGitDirs' read of the same kind of file.
func readCommonDirMeta(common string) (m commonDirMeta, ok bool) {
	p := filepath.Join(common, "commondir")
	fi, err := os.Stat(p)
	switch {
	case err == nil:
		if !fi.Mode().IsRegular() {
			return m, false
		}
		m.commondirSig = fileSig{fi: fi}
		if m.commondir, ok = readSmallRegular(p, smallFileMax); !ok {
			return m, false
		}
		// A text this side cannot resolve may still resolve for git (it stops a path at a NUL
		// byte), so a swap of what it names would be invisible: no answer either.
		if rest := strings.TrimRight(string(m.commondir), "\r\n"); rest != "" {
			if m.target, ok = physicalFrom(common, rest); !ok {
				return m, false
			}
		}
	case !errors.Is(err, fs.ErrNotExist):
		return m, false
	}
	m.config = sigOf(filepath.Join(common, "config"))
	m.worktree = sigOf(filepath.Join(common, "config.worktree"))
	return m, true
}

func (a commonDirMeta) equal(b commonDirMeta) bool {
	return bytes.Equal(a.commondir, b.commondir) && a.target == b.target &&
		a.commondirSig.equal(b.commondirSig) && a.config.equal(b.config) && a.worktree.equal(b.worktree)
}

// newSplitToken returns an unguessable option-shaped argument for rev-parse to echo.
func newSplitToken() (string, bool) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", false
	}
	return "--af-split-" + hex.EncodeToString(b[:]), true
}

// splitRevParse splits the output of `git rev-parse <bare> tok <top> tok <common> tok`, the
// three flags of ownsCommonDir. A path may hold newlines, so only the token lines split it: each
// answer is followed by "\n<tok>\n", and the output must hold exactly three of them. A run that
// failed after the bare answer (a bare repository has no top level) leaves just that answer
// and a token, returned with ok false. Any other shape (a token missing or repeated, a stray
// line) is refused whole.
func splitRevParse(out, tok string) (bare, top, common string, ok bool) {
	sep := "\n" + tok + "\n"
	if n := strings.Count(out, tok); n != 3 {
		if rest, found := strings.CutSuffix(out, sep); found && n == 1 && !strings.Contains(rest, "\n") {
			return rest, "", "", false
		}
		return "", "", "", false
	}
	parts := strings.Split(out, sep)
	if len(parts) != 4 || parts[3] != "" {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// smallFileMax bounds a gitfile, a commondir or a creator marker: each holds one path or one
// session name.
const smallFileMax = 4096

// readSmallRegular reads p only when it is a regular file of at most max bytes. The open is
// non-blocking and the type is checked on the opened descriptor, so a named pipe or device in
// its place (or swapped in after a stat) never blocks the reader. One byte over the limit is
// read so a longer file is refused rather than taken truncated.
func readSmallRegular(p string, max int64) ([]byte, bool) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) > max {
		return nil, false
	}
	return b, true
}

// LinkedWorktreeCount returns how many linked worktrees hang off dir (0 for a plain
// clone). Deleting a main working copy with linked worktrees would break them, so the
// delete handler refuses while this is > 0.
func LinkedWorktreeCount(dir string) int {
	out, err := Run(dir, "worktree", "list", "--porcelain")
	if err != nil {
		return 0
	}
	total := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "worktree ") {
			total++ // one block per worktree; the first is the main one
		}
	}
	if total > 0 {
		return total - 1
	}
	return 0
}

// GitCurrentBranch returns dir's checked-out branch name, "(detached)" on a
// detached HEAD, or "" when dir isn't a resolvable git working tree. Cheaper than
// GitStatus (a single rev-parse, no porcelain parse) — used to stamp a session's
// start branch at create and to detect later drift on the session list.
func GitCurrentBranch(dir string) string {
	out, err := Run(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	b := out
	if b == "HEAD" {
		return "(detached)"
	}
	return b
}

// GitBranchExists reports whether a local branch of that name exists in dir.
func GitBranchExists(dir, branch string) bool {
	return OK(dir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
}

// GitBranchSHA returns the tip commit of a local branch, or "" if absent.
func GitBranchSHA(dir, branch string) string {
	out, err := Run(dir, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		return ""
	}
	return out
}

// runOwnRepo runs git on dir's own repository and reports success: a missing or broken .git
// must not send it up into an enclosing one (ownRepoCmd). Use it for the call that reads or
// writes, because a separate check beforehand leaves a gap.
func runOwnRepo(dir string, args ...string) bool {
	return ownRepoCmd(context.Background(), dir, args...).Run() == nil
}

// GitOwnBranchExists is GitBranchExists asked of dir's own repository only.
func GitOwnBranchExists(dir, branch string) bool {
	return runOwnRepo(dir, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
}

// GitCreateBranch creates a local branch at sha in dir's own repository (restore path).
// Reports success.
func GitCreateBranch(dir, branch, sha string) bool {
	return runOwnRepo(dir, "branch", branch, sha)
}

// MergedLocalBranches returns dir's local branches that are contained in HEAD and that
// `git branch -d` accepts, for the cleanup survey (merged temp/* branches left behind by
// removed worktrees). The survey preselects these rows, so when in doubt leave one out.
//
// Never returned: a branch checked out in any worktree (the current one included); main,
// master, develop and whatever origin/HEAD names, since a long-lived branch is often
// "merged" without being finished; and a branch ahead of its upstream, which `-d` refuses
// even when HEAD contains it.
func MergedLocalBranches(dir string) []string {
	// for-each-ref, not `branch --merged`: a bare --merged takes the next argument as its
	// commit, and branch also lists a detached HEAD as a pseudo row. lstrip=2, not :short,
	// which answers "heads/x" when a tag is also named x. runRaw, because the last row may
	// end in empty fields that trimming would remove along with their tabs.
	out, err := runRaw(dir, nil, "for-each-ref", "--merged=HEAD",
		"--format=%(refname:lstrip=2)%09%(if)%(worktreepath)%(then)+%(end)%09%(upstream:trackshort)",
		"refs/heads/")
	if err != nil {
		return nil
	}
	// Empty when the clone has no origin/HEAD, which matches no branch name.
	ref, _ := refOutput(dir, nil, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD")
	defaultBranch := strings.TrimPrefix(ref, "refs/remotes/origin/")
	var names []string
	for _, ln := range strings.Split(out, "\n") {
		f := strings.Split(ln, "\t")
		if len(f) != 3 {
			continue
		}
		name, inWorktree, track := f[0], f[1] != "", f[2]
		switch name {
		case "", "main", "master", "develop", defaultBranch:
			continue
		}
		if inWorktree || strings.Contains(track, ">") { // ">" ahead, "<>" diverged
			continue
		}
		names = append(names, name)
	}
	return names
}

// GitDirInfo returns dir's current branch AND whether it's a linked worktree in a
// single rev-parse (branch line + absolute-git-dir line), so the session list can
// enrich every row. "" branch / false for a non-repo. The common cases are answered
// from the repository's files (no process: every git start reads the global config,
// which is an NFS round trip per poll in production); anything those files cannot
// settle falls back to the rev-parse (see gitDirInfoFromFiles).
func GitDirInfo(dir string) (branch string, worktree bool) {
	if b, wt, ok := gitDirInfoFromFiles(dir); ok {
		return b, wt
	}
	out, err := Run(dir, "rev-parse", "--abbrev-ref", "HEAD", "--absolute-git-dir")
	if err != nil {
		return "", false
	}
	lines := strings.Split(out, "\n")
	if len(lines) >= 1 {
		branch = strings.TrimSpace(lines[0])
		if branch == "HEAD" {
			branch = "(detached)"
		}
	}
	if len(lines) >= 2 {
		worktree = strings.Contains(filepath.ToSlash(strings.TrimSpace(lines[1])), "/.git/worktrees/")
	}
	return
}

// branchExists reports whether dir already has a local branch named branch.
func branchExists(dir, branch string) bool {
	return OK(dir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
}

// BranchNameStatus reports whether name already exists as a local branch and/or as a
// remote-tracking branch (on any remote). This catches a worktree/rename name that
// would otherwise SILENTLY create a divergent branch: `git worktree add -b X` (and
// `git branch -m X`) happily make a fresh local X when only a past remote X exists,
// which then collides at push time. Callers refuse and offer the user a choice.
func BranchNameStatus(dir, name string) (local, remote bool) {
	local = branchExists(dir, name)
	// Lines are compared untrimmed: "x" plus a Unicode space is a branch other than "x".
	out, err := refOutput(dir, nil, "for-each-ref", "--format=%(refname:short)", "refs/remotes")
	if err == nil {
		suffix := "/" + name
		for _, ln := range strings.Split(out, "\n") {
			if strings.HasSuffix(ln, suffix) {
				remote = true
				break
			}
		}
	}
	return
}

// WorktreeBranches maps a branch name to the working copy that has it checked out,
// for every worktree of dir's repository EXCEPT dir itself.
//
// git allows a branch to be checked out in only ONE worktree at a time — both
// `git checkout X` and `git worktree add … X` refuse with
// "fatal: 'X' is already checked out at <path>" (verified). Only two things get
// past that: a detached checkout (holds no branch ref, so it never lands in this
// map) and the explicit --ignore-other-worktrees escape hatch, which we never use
// because two working copies sharing one branch ref silently revert each other's
// commits. Knowing the occupancy UP FRONT lets the pickers disable those targets
// and offer to open the occupying copy, instead of surfacing git's raw fatal after
// a launch has already started creating directories.
//
// Best-effort: an unreadable worktree list yields an empty map, i.e. nothing is
// blocked and git's own refusal remains the backstop.
func WorktreeBranches(dir string) map[string]string {
	out, err := Run(dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil
	}
	self := realPath(dir)
	m := map[string]string{}
	cur := ""
	for _, ln := range strings.Split(out, "\n") {
		ln = strings.TrimSpace(ln)
		switch {
		case strings.HasPrefix(ln, "worktree "):
			cur = strings.TrimSpace(strings.TrimPrefix(ln, "worktree "))
		case strings.HasPrefix(ln, "branch "):
			name := strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(ln, "branch ")), "refs/heads/")
			if name == "" || cur == "" || realPath(cur) == self {
				continue // unnamed, or dir itself — that's "current", not "occupied"
			}
			m[name] = cur
		}
	}
	return m
}

// WriteBranchInUse answers a request for a branch that is live in another working
// copy. Beyond the stable code it carries that copy's FOLDER name, because the only
// useful next step is "open it" — a bare failure leaves the user guessing which of
// their worktrees holds the branch.
func WriteBranchInUse(w http.ResponseWriter, branch, path string) {
	folder := filepath.Base(path)
	httpx.WriteJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{
		"code":     errCodeBranchInUse,
		"message":  fmt.Sprintf("branch %q is already checked out in working copy %q", branch, folder),
		"worktree": folder,
	}})
}

// worktreeSyncTimeout bounds each NETWORK step of an existing-branch worktree launch
// (the pre-create fetch and the post-create fast-forward). Both are best-effort, so a
// slow or unreachable remote degrades to "launched, possibly not at the newest tip"
// instead of wedging the create request past its client deadline.
const worktreeSyncTimeout = 30 * time.Second

// EnsureBranchRef makes base resolvable before `git worktree add` runs. A branch
// pushed after this copy's last fetch exists on the remote but in NO local ref, and
// worktree add fails outright with "invalid reference" — the user asked to work on a
// branch that demonstrably exists, so a failed launch is the wrong answer. One bounded
// fetch fixes it. Skipped when the name already resolves locally or as a remote-tracking
// ref (the common case), so an ordinary launch pays no network cost.
func EnsureBranchRef(dir, base string) {
	if base = strings.TrimSpace(base); base == "" {
		return
	}
	if local, remote := BranchNameStatus(dir, base); local || remote {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), worktreeSyncTimeout)
	defer cancel()
	_ = CmdContext(ctx, dir, "fetch", "--prune").Run()
}

// NewWorktreeStartPoint resolves the base a new-branch worktree forks from into a start
// point `git worktree add -b` accepts, fetching once (EnsureBranchRef) only when base
// resolves to nothing — the handover recipient's case, whose clone has never fetched the
// sender's branch. A base that already resolves costs no network round trip.
//
// A base that exists only as origin/<base> is returned as the full remote-tracking ref.
// Passing the bare name does not work: worktree add then either fails with "invalid
// reference" or, when origin/<base> is known, DWIMs to a checkout of a new local <base>
// and drops -b (measured, git 2.47). An empty base (the parent's HEAD) is returned as is.
func NewWorktreeStartPoint(dir, base string) (string, error) {
	base = strings.TrimSpace(base)
	if base == "" || strings.HasPrefix(base, "-") {
		return base, nil // EnsureWorktree refuses the '-' case with its own message
	}
	resolves := func(ref string) bool { return OK(dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}") }
	// A local branch, tag, commit or full ref keeps the start point the bare name has
	// always had; only a name that resolves to nothing falls back to origin.
	if branchExists(dir, base) || resolves(base) {
		return base, nil
	}
	tracking := "refs/remotes/origin/" + base
	if !resolves(tracking) {
		EnsureBranchRef(dir, base)
	}
	if resolves(tracking) {
		return tracking, nil
	}
	return "", fmt.Errorf("base %q exists neither in this working copy nor on origin", base)
}

// FastForwardWorktree brings a just-created existing-branch worktree up to its
// upstream tip (git pull --ff-only). "Start work on branch X" means X as it is NOW,
// not as of this copy's last fetch — without this the session silently begins on a
// stale checkout, which is the failure the whole existing-branch flow exists to avoid.
//
// Best-effort on purpose: --ff-only fails cleanly, and every way it fails (no upstream
// on a local-only branch, unpushed local commits, real divergence) is a state the user
// still wants a session in — resolving it is the session's job. A fast-forward that
// actually moved HEAD re-syncs submodules, whose pinned commits differ per commit.
//
// fresh says the caller has just made dir: its pull then leaves pointers for the LFS objects
// that cannot be downloaded, instead of stopping part way. An older copy is never given them.
func FastForwardWorktree(dir string, fresh bool) {
	before, _ := Run(dir, "rev-parse", "HEAD")
	ctx, cancel := context.WithTimeout(context.Background(), worktreeSyncTimeout)
	defer cancel()
	cmd := CmdContext(ctx, dir, "pull", "--ff-only")
	if fresh {
		cmd.Env = append(cmd.Env, lfsSkipDownloadErrors)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Not an error path — log it so a "why am I behind?" question is answerable.
		log.Printf("worktree %s: fast-forward skipped: %v: %s", filepath.Base(dir), err, strings.TrimSpace(string(out)))
		return
	}
	if after, _ := Run(dir, "rev-parse", "HEAD"); after != before {
		afterFastForward(dir, string(out))
		gitSubmodulesUpdate(dir)
	}
}

// FastForwardNewWorktreeToOrigin is the new-branch twin of FastForwardWorktree: it
// advances a just-forked worktree from the parent's LOCAL <base> to origin/<base>.
//
// Why it is needed at all: `git worktree add -b temp/x <dir> <base>` resolves <base>
// against the parent clone's local refs, and nothing in this product ever moves a
// local branch — the auto-fetch loop (fetch_loop.go) only refreshes origin/*. So a
// parent cloned weeks ago forks every later session off a weeks-old base, silently.
//
// Why the fix lands HERE rather than on the parent: fast-forwarding the parent clone
// would move HEAD under whatever session is working in it, and a dirty tree does not
// stop that — `pull --ff-only` aborts only when the incoming commits touch a locally
// modified file; with unrelated edits it succeeds and swaps the files out (measured).
// Pulling into the new worktree instead touches nobody else's checkout: the parent's
// local <base> stays exactly where it was, only refs/remotes/origin/* advances.
//
// Best-effort, and every failure mode is the right outcome, decided by git rather than
// by us (all measured): no origin/<base> → "couldn't find remote ref"; local <base>
// ahead or diverged → "Not possible to fast-forward, aborting" (the user's unpushed
// work is the base they meant); no origin at all → nothing to do. HEAD is left alone in
// each case. `pull` with an explicit refspec sets no upstream, so the new branch keeps
// the same tracking state (none) it has today.
//
// fresh is as in FastForwardWorktree.
func FastForwardNewWorktreeToOrigin(dir, base string, fresh bool) {
	base = strings.TrimSpace(base)
	if base == "" || strings.HasPrefix(base, "-") {
		return
	}
	if _, ok := GitOriginURL(dir); !ok {
		return // local-only working copy (internal scratch repo, git init): nothing newer exists
	}
	before, _ := Run(dir, "rev-parse", "HEAD")
	ctx, cancel := context.WithTimeout(context.Background(), worktreeSyncTimeout)
	defer cancel()
	cmd := CmdContext(ctx, dir, "pull", "--ff-only", "origin", base)
	if fresh {
		cmd.Env = append(cmd.Env, lfsSkipDownloadErrors)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Not an error path — log it so "why did my branch start behind?" is answerable.
		log.Printf("worktree %s: base fast-forward to origin/%s skipped: %v: %s",
			filepath.Base(dir), base, err, strings.TrimSpace(string(out)))
		return
	}
	if after, _ := Run(dir, "rev-parse", "HEAD"); after != before {
		afterFastForward(dir, string(out))
		gitSubmodulesUpdate(dir) // submodule pins differ per commit
	}
}

// realPath canonicalizes a path for identity comparison (git prints resolved,
// absolute worktree paths; our dirs can arrive with symlinks — /home vs a
// bind-mounted home — or as ".."-laden relatives). Falls back to a lexical clean
// when the path does not exist.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(r)
	}
	return filepath.Clean(p)
}

// submoduleInsteadOfArgs builds `-c url.<https>.insteadOf=<ssh>` flags for every distinct
// host referenced by dir's top-level .gitmodules, so a recursive submodule fetch rewrites
// SSH URLs to HTTPS at ALL nesting levels (nested submodules are almost always on the same
// host, and the child git clones inherit these -c settings). Returns nil when there are no
// SSH-form submodule URLs, leaving the command untouched.
func submoduleInsteadOfArgs(dir string) []string {
	out, err := Run(dir, "config", "-f", ".gitmodules", "--get-regexp", `^submodule\..*\.url$`)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var args []string
	for _, line := range strings.Split(out, "\n") {
		_, url, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		host, ok := sshURLHost(url)
		if !ok || seen[host] {
			continue
		}
		seen[host] = true
		https := "https://" + host + "/"
		// Cover both SSH spellings: scp-like (git@host:) and ssh:// (ssh://git@host/).
		args = append(args,
			"-c", "url."+https+".insteadOf=git@"+host+":",
			"-c", "url."+https+".insteadOf=ssh://git@"+host+"/",
		)
	}
	return args
}

// sshURLHost returns the host of an SSH git URL (scp-like or ssh://), ok=false for anything
// else (HTTPS, local paths). Mirrors SSHToHTTPS's matching so the two stay consistent.
func sshURLHost(url string) (string, bool) {
	u := strings.TrimSpace(url)
	if m := scpURLRe.FindStringSubmatch(u); m != nil {
		return m[1], true
	}
	if m := sshURLRe.FindStringSubmatch(u); m != nil {
		return m[1], true
	}
	return "", false
}

// rewriteSubmoduleSSHURLs replaces SSH-form submodule URLs in .git/config with their
// HTTPS equivalents (so the token credential helper applies). Operates on the URLs
// `submodule init` materialized; nested submodules are handled best-effort by the
// recursive update.
func rewriteSubmoduleSSHURLs(dir string) {
	out, err := Run(dir, "config", "--get-regexp", `^submodule\..*\.url$`)
	if err != nil {
		return // no submodules / no config
	}
	for _, line := range strings.Split(out, "\n") {
		key, url, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if https := SSHToHTTPS(url); https != url {
			_ = Cmd(dir, "config", key, https).Run()
		}
	}
}

var (
	// scp-like form: user@host:owner/repo(.git). "https://…" is not matched because
	// it contains '/' before any ':', which [^@/] rejects.
	scpURLRe = regexp.MustCompile(`^[^@/\s]+@(\[[0-9A-Fa-f:.]+\]|[^:/\s]+):(.+)$`)
	// ssh://[user@]host[:port]/owner/repo(.git)
	sshURLRe = regexp.MustCompile(`^ssh://(?:[^@/\s]+@)?(\[[0-9A-Fa-f:.]+\]|[^:/\s]+)(?::\d+)?/(.+)$`)
)

// SSHToHTTPS converts an SSH git URL to HTTPS (returns the input unchanged if it is
// not SSH). Mirrors CodeLeaf's sshToHttps. Host-agnostic, so self-hosted providers
// work too.
func SSHToHTTPS(url string) string {
	u := strings.TrimSpace(url)
	if m := scpURLRe.FindStringSubmatch(u); m != nil {
		return "https://" + m[1] + "/" + strings.TrimPrefix(m[2], "/")
	}
	if m := sshURLRe.FindStringSubmatch(u); m != nil {
		return "https://" + m[1] + "/" + m[2]
	}
	return u
}

// GitOriginURL returns dir's origin remote URL (ok=false when there is none).
func GitOriginURL(dir string) (string, bool) {
	out, err := Run(dir, "remote", "get-url", "origin")
	if err != nil {
		return "", false
	}
	return out, true
}

// GitOriginURLs is GitOriginURL for several working copies at once, for a caller that asks
// about a whole list (the session list's origin lookup). Each git runs on a snapshot of the
// global config taken once for the batch, so the real ~/.gitconfig (on EFS: NFS opens, three
// per git) is read once instead of once per working copy. The snapshot keeps url.*.insteadOf,
// so the answers equal GitOriginURL's. Directories without an origin are absent from the result.
func GitOriginURLs(dirs []string) map[string]string {
	out := make(map[string]string, len(dirs))
	if len(dirs) == 0 {
		return out
	}
	g := globalConfigPaths()
	defer g.done()
	for _, dir := range dirs {
		if origin, err := runEnv(dir, g.statusEnv, "remote", "get-url", "origin"); err == nil {
			out[dir] = origin
		}
	}
	return out
}

// normalizeRemote canonicalizes a clone URL for equality comparison: SSH→HTTPS,
// drop a trailing ".git"/slash, lowercase (hosts and GitHub/Bitbucket owner/repo
// are case-insensitive). Good enough to tell "same repo" from "different repo".
func normalizeRemote(u string) string {
	u = SSHToHTTPS(strings.TrimSpace(u))
	u = strings.TrimSuffix(strings.TrimRight(u, "/"), ".git")
	return strings.ToLower(u)
}

// EnsureRepo guarantees a working copy for remoteURL exists under ~/repos and
// returns its path, so a session can launch with that dir as CWD.
//
// name is the target folder. An explicit name (e.g. "<repo>-<branch>") lets two
// branches of the same repo live side by side as independent clones; an empty
// name derives the bare repo name, keeping back-compat with existing
// ~/repos/<repo> clones. An existing copy is reused (checked out to branch when
// one is given) only when it is the SAME remote; otherwise it is cloned at
// branch. This is the "clone-then-start" path for session.create.
//
// newBranch, when set, is created off branch (the base) and switched to — a fresh
// working branch to start the session on. On a reused copy it forks from the base
// only when it does not already exist (otherwise it is simply switched to).
func EnsureRepo(remoteURL, branch, newBranch, name string) (string, error) {
	remoteURL = strings.TrimSpace(remoteURL)
	if remoteURL == "" || strings.HasPrefix(remoteURL, "-") {
		return "", fmt.Errorf("remote_url is required and must not start with '-'")
	}
	if name = strings.TrimSpace(name); name == "" {
		name = deriveRepoName(remoteURL)
	}
	dir, ok := ResolveRepoDir(name)
	if !ok {
		return "", fmt.Errorf("repo name is invalid: %q", name)
	}
	if IsGitRepo(dir) {
		// Reuse only when the existing clone is the SAME remote; otherwise two
		// distinct repos sharing a derived name (alice/app vs bob/app) would
		// silently collide on one directory. Mismatch => the caller must
		// disambiguate by passing an explicit, distinct name.
		if origin, ok := GitOriginURL(dir); ok && normalizeRemote(origin) != normalizeRemote(remoteURL) {
			return "", fmt.Errorf("repo %q already exists for a different remote (%s); choose a different name", name, origin)
		}
		nb := strings.TrimSpace(newBranch)
		// Move onto the base branch when we're about to fork a new branch from it (skip
		// if the new branch already exists — then we just switch to it below), or when a
		// plain base checkout was requested and no new branch is wanted.
		if b := strings.TrimSpace(branch); b != "" && !strings.HasPrefix(b, "-") && (nb == "" || !branchExists(dir, nb)) {
			// A reused clone of a still-empty remote sits on an unborn branch with no
			// ref to check out; when it's already the requested one there is nothing to do.
			if unbornHead(dir) != b {
				if out, err := Combined(dir, "checkout", b); err != nil {
					return "", fmt.Errorf("checkout %s: %v: %s", b, err, out)
				}
			}
		}
		if nb != "" {
			if err := gitCheckoutNewBranch(dir, nb); err != nil {
				return "", err
			}
		}
		gitSubmodulesUpdate(dir)
		return dir, nil
	}
	if err := gitClone(dir, remoteURL, branch, newBranch); err != nil {
		return "", err
	}
	applyGitIdentity(dir) // bake the provider's commit identity into the fresh clone
	return dir, nil
}

// EnsureWorktree creates (or reuses) a git worktree of an existing working copy
// (parentDir) under ~/repos/<repo>@<branch> and returns its path, so a session can
// launch with that dir as CWD — the "worktree-then-start" path for session.create.
//
// This is the safe alternative to switching the parent's branch out from under its
// running sessions: the new branch gets its OWN directory. newBranch, when set, is
// created off base (git worktree add -b); otherwise the worktree checks out the
// existing base branch. Submodules are populated into the worktree's own per-worktree
// gitdir, seeded from the parent's copy of them where it has one (git_submodule_seed.go)
// and otherwise over the token-authed HTTPS path (see gitSubmodulesUpdate); neither
// disturbs the parent's submodules. git refuses to check out a branch already live in
// another worktree, which the error surfaces as-is.
func EnsureWorktree(parentDir, base, newBranch, folderSeg string) (string, error) {
	dir, _, err := EnsureWorktreeNew(parentDir, base, newBranch, folderSeg)
	return dir, err
}

// EnsureWorktreeNew is EnsureWorktree that also reports whether this call ran
// `git worktree add`; false means an existing worktree was reused, which the caller did not create.
func EnsureWorktreeNew(parentDir, base, newBranch, folderSeg string) (string, bool, error) {
	w, created, err := EnsureWorktreeHeld(parentDir, base, newBranch, folderSeg)
	w.Close()
	return w.Dir, created, err
}

// EnsureWorktreeHeld is EnsureWorktreeNew for a caller that may have to take the worktree back
// (NewWorktree.Undo): the repository a new one was added to stays held until Close. MadeAt is the
// caller's to fill in. A reused worktree has only its Dir.
func EnsureWorktreeHeld(parentDir, base, newBranch, folderSeg string) (NewWorktree, bool, error) {
	if !IsGitRepo(parentDir) {
		return NewWorktree{}, false, fmt.Errorf("not a git working copy: %s", parentDir)
	}
	base = strings.TrimSpace(base)
	newBranch = strings.TrimSpace(newBranch)
	// The branch the worktree ends up on names its folder: the new branch when forking,
	// else the base being checked out.
	target := newBranch
	if target == "" {
		target = base
	}
	if target == "" || strings.HasPrefix(base, "-") || strings.HasPrefix(newBranch, "-") {
		return NewWorktree{}, false, fmt.Errorf("a base or new branch is required and must not start with '-'")
	}
	// folderSeg lets the folder name diverge from the branch (e.g. an auto branch
	// temp/<slug> living in a wip-<slug> folder); default to the branch-derived name.
	seg := strings.TrimSpace(folderSeg)
	if seg == "" {
		seg = target
	}
	name, dir, ok := WorktreeTarget(parentDir, seg)
	if !ok {
		return NewWorktree{}, false, fmt.Errorf("worktree name is invalid: %q", name)
	}
	// Reuse an existing worktree at that path (idempotent re-launch); a non-git path of
	// the same name is a conflict the caller must resolve with a different branch.
	if _, err := os.Stat(dir); err == nil {
		if IsGitRepo(dir) {
			// Folder names are flat (<repo>@<seg>), so two parents can ask for the same
			// name. Only the worktree already on this branch is the idempotent re-launch;
			// anything else belongs to another session and must not be handed over.
			if !sameRepoWorktree(parentDir, dir) {
				return NewWorktree{}, false, fmt.Errorf("%s already exists and is not a worktree of %s: pick a different folder name", name, filepath.Base(parentDir))
			}
			if cur := GitCurrentBranch(dir); cur != target {
				return NewWorktree{}, false, fmt.Errorf("worktree %s already exists on branch %q, not %q: pick a different folder name", name, cur, target)
			}
			// A previous launch may have left submodules unfetched or wedged (the sync is
			// time-boxed, and a killed clone does not resume by itself — git_submodule.go).
			// Nothing else on the relaunch path ever retries, so the session would keep
			// landing in the same broken checkout; retry here instead.
			if len(submoduleGaps(dir)) > 0 {
				seedSubmodulesFromParent(dir, parentDir)
				gitSubmodulesEnsure(dir)
			}
			return NewWorktree{Dir: dir}, false, nil
		}
		return NewWorktree{}, false, fmt.Errorf("path already exists and is not a worktree: %s", name)
	}
	spec := worktreeSpec{checkout: base}
	if newBranch != "" {
		// --no-track: a start point that is a remote-tracking ref (NewWorktreeStartPoint)
		// would otherwise become the new branch's upstream, and `git push` would then aim
		// at the base instead of creating the new branch.
		spec = worktreeSpec{newBranch: newBranch, from: base, track: "--no-track"}
	}
	lfsOutput, err := addWorktree(parentDir, dir, spec)
	if err != nil {
		return NewWorktree{}, false, err
	}
	// Before anything else, so that the parent has the least time to be moved unseen.
	w := NewWorktree{Parent: parentDir, Dir: dir, Branch: target, owner: holdWorktreeOwner(dir)}
	// Before the submodule and scratch work below, which a killed Agent can interrupt: a copy
	// that exists is known to have no owning session until a launch names one.
	if err := RecordWorktreeCreated(dir); err != nil {
		log.Printf("recording the creation of %s: %v", dir, err)
	}
	finishNewWorktree(dir, parentDir)
	if lfsOutput != "" {
		reportLFSPointers(dir, lfsFallback{output: lfsOutput})
	}
	return w, true, nil
}

// WorktreeTarget is the folder a worktree created from parentDir lands in, seg being the branch
// it will be on (or the folder segment a create overrides it with).
func WorktreeTarget(parentDir, seg string) (name, dir string, ok bool) {
	name = worktreeNamePrefix(parentDir) + "@" + sanitizeSeg(seg)
	dir, ok = ResolveRepoDir(name)
	return name, dir, ok
}

// worktreeNamePrefix is the folder-name prefix for a worktree created from parentDir:
// the main working copy's name, so a worktree made from a linked worktree is still
// <repo>@<seg> rather than nesting (<repo>@a@b). Falls back to parentDir's own name
// when it is a main copy or the main copy cannot be resolved.
func worktreeNamePrefix(parentDir string) string {
	if IsLinkedWorktree(parentDir) {
		if main := WorktreeParent(parentDir); main != "" {
			return filepath.Base(main)
		}
	}
	return filepath.Base(parentDir)
}

// sameRepoWorktree reports whether dir is a linked worktree sharing parentDir's
// repository (same resolved --git-common-dir). A flat folder name can land on a clone
// or another repo's worktree that merely sits on the same branch name.
func sameRepoWorktree(parentDir, dir string) bool {
	if !IsLinkedWorktree(dir) {
		return false
	}
	a, b := commonGitDir(parentDir), commonGitDir(dir)
	return a != "" && a == b
}

func commonGitDir(dir string) string {
	raw, err := Cmd(dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	// Only git's line end is dropped: a directory name may end in a space, and trimmed it names
	// another folder.
	out := strings.TrimSuffix(string(raw), "\n")
	if err != nil || out == "" {
		return ""
	}
	if r, err := filepath.EvalSymlinks(out); err == nil {
		return r
	}
	return filepath.Clean(out)
}

// finishNewWorktree is what every freshly added worktree needs before a session runs in it.
// Only call it right after `git worktree add`: the scratch relocation below must not run on
// an existing worktree.
func finishNewWorktree(dir, parentDir string) {
	forgetLFSPointers(dir)
	applyGitIdentity(dir) // commit identity for the worktree (config is shared, but explicit)
	// A worktree's submodules live in their own object store, so without this they are fetched
	// from the remote all over again — see git_submodule_seed.go. Seed from the parent's copy
	// first; the ensure below then only has to cover what the parent did not have.
	seedSubmodulesFromParent(dir, parentDir)
	gitSubmodulesEnsure(dir) // per-worktree submodule checkout; parent untouched (verified)
	// A new worktree starts without target/ or build/, which is exactly when
	// relocating them is free. Only on creation: an existing worktree may already hold
	// a populated tree on EFS, and moving that on a relaunch would stall the session.
	scratchAutoRelocate(dir)
}

func HandleCloneRepo(w http.ResponseWriter, r *http.Request) {
	var req cloneReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	req.RemoteURL = strings.TrimSpace(req.RemoteURL)
	if req.RemoteURL == "" || strings.HasPrefix(req.RemoteURL, "-") {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_url", "remote_url is required and must not start with '-'")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = deriveRepoName(req.RemoteURL)
		// When forking a new branch, default the folder to <repo>-<newbranch> so it lands
		// beside (not on top of) the base clone. Clients usually send an explicit name.
		if nb := strings.TrimSpace(req.NewBranch); nb != "" {
			name += "-" + sanitizeSeg(nb)
		}
	}
	dir, ok := ResolveRepoDir(name)
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "name must start with a letter or number, may contain letters/numbers plus . _ @ -, and be at most 96 characters")
		return
	}
	if _, err := os.Stat(dir); err == nil {
		httpx.WriteErr(w, http.StatusConflict, "exists", "repo already exists: "+name)
		return
	}
	if repoJobActive(name) {
		httpx.WriteErr(w, http.StatusConflict, "job_running", "an import is already running for: "+name)
		return
	}
	// The clone runs as a background job (docs/log/78), same as an SVN checkout: cloning a
	// large repository outlives the proxies in front of this handler, and answering
	// "done" from a request that merely survived is how a half-written working copy got
	// reported as a finished one.
	job := startRepoJob("git", name, dir, req.RemoteURL, func(ctx context.Context, sink RepoJobSink) error {
		return gitCloneCtx(ctx, sink, dir, req.RemoteURL, req.Branch, req.NewBranch)
	})
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"job": job})
}

type initRepoReq struct {
	Name string `json:"name"`
}

// gitInitDefaultBranch is the branch `git init` should start on: the user's own
// init.defaultBranch when they set one, else "main". Left to git's built-in
// default it would be "master" plus an advice banner — and the name is baked into
// the folder for good, so it is worth being explicit.
func gitInitDefaultBranch() string {
	// Read from the repos root, not the new folder: this runs before init, so there
	// is no repo yet and only global/system config can answer.
	out, err := Run(ReposRoot(), "config", "--get", "init.defaultBranch")
	if b := strings.TrimSpace(out); err == nil && b != "" {
		return b
	}
	return "main"
}

// HandleInitRepo creates a brand-new working copy under ~/repos and runs `git init`
// in it — the "start something that doesn't exist anywhere yet" path, next to the
// clone (POST /repos) and SVN checkout (POST /repos/svn) import paths.
//
// Unlike those two this is synchronous: mkdir + git init touch no network and
// finish in milliseconds, so there is nothing for a job (docs/log/78) to observe and
// no proxy timeout to outlive. It answers with the same Repo shape GET /repos
// returns, so the Console can hand the folder straight to the launch dialog.
//
// git init rather than a bare folder: GET /repos lists only working copies (a plain
// folder is skipped above), so an uninitialized folder would exist on disk while
// being invisible in the rail — launchable by path, but with no row, no worktrees,
// no diff view and no delete. The repository starts empty and commit-less; that is
// what Repo.Unborn reports.
func HandleInitRepo(w http.ResponseWriter, r *http.Request) {
	var req initRepoReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	dir, ok := ResolveRepoDir(name)
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "name must start with a letter or number, may contain letters/numbers plus . _ @ -, and be at most 96 characters")
		return
	}
	if _, err := os.Stat(dir); err == nil {
		httpx.WriteErr(w, http.StatusConflict, "exists", "repo already exists: "+name)
		return
	}
	if repoJobActive(name) {
		httpx.WriteErr(w, http.StatusConflict, "job_running", "an import is already running for: "+name)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "mkdir_failed", err.Error())
		return
	}
	branch := gitInitDefaultBranch()
	if out, err := Combined(dir, "init", "-b", branch); err != nil {
		// The folder is ours — the stat above proved it did not exist — so clearing it
		// leaves no half-made working copy behind for the next attempt to trip over.
		_ = os.RemoveAll(dir)
		httpx.WriteErr(w, http.StatusInternalServerError, "git_failed", fmt.Sprintf("%v: %s", err, out))
		return
	}
	// No applyGitIdentity here: with no remote there is no provider to resolve an
	// identity from, and it would only unset keys that don't exist. Adding a remote
	// later goes through the identity sync like any other working copy.
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"repo": Repo{
		Name: name, WorkingCopyID: WorkingCopyID(dir), Path: dir, Branch: branch, Unborn: true,
	}})
}

// RepoDirFromPath validates {name} and ensures the working copy exists.
func RepoDirFromPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	dir, ok := ResolveRepoDir(r.PathValue("name"))
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid repo name")
		return "", false
	}
	if !IsGitRepo(dir) {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such repo: "+r.PathValue("name"))
		return "", false
	}
	return dir, true
}

// RepoAnyDirFromPath validates {name} and ensures it is a working copy of EITHER
// kind (git or svn). Used by the vcs-agnostic endpoints (delete); the git-only
// endpoints keep RepoDirFromPath so they never run git on an svn folder.
func RepoAnyDirFromPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	dir, ok := ResolveRepoDir(r.PathValue("name"))
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid repo name")
		return "", false
	}
	if !IsGitRepo(dir) && !isSvnRepo(dir) {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such repo: "+r.PathValue("name"))
		return "", false
	}
	return dir, true
}

func HandleRepoStatus(w http.ResponseWriter, r *http.Request) {
	dir, ok := repoViewDir(w, r)
	if !ok {
		return
	}
	st, err := GitStatus(dir)
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "git_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, st)
}

// BranchInfo describes one checkout target for the branch-switch modal.
type BranchInfo struct {
	Name   string `json:"name"`   // checkout name (remote prefix stripped → DWIM tracking)
	Remote bool   `json:"remote"` // remote-only (no local branch of this name)
	// RemoteName is the remote a remote-only entry was taken from (the one whose
	// tip Unix/Subject describe). Clients echo it back on checkout so a branch that
	// exists on two remotes tracks the one the picker showed.
	RemoteName string `json:"remote_name,omitempty"`
	Unix       int64  `json:"unix"`    // last-commit time, for newest-first sorting
	Date       string `json:"date"`    // last-commit ISO date (display/tooltip)
	Subject    string `json:"subject"` // last-commit subject
	Current    bool   `json:"current"` // currently checked out
	// WorktreePath is the OTHER working copy that already has this branch checked
	// out ("" = free). git permits a branch in one worktree only, so the pickers
	// disable these rows and offer to open that copy instead (see WorktreeBranches).
	WorktreePath string `json:"worktree_path,omitempty"`
}

func HandleRepoBranches(w http.ResponseWriter, r *http.Request) {
	dir, ok := RepoDirFromPath(w, r)
	if !ok {
		return
	}
	st, _ := GitStatus(dir)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"branches": gitBranchInfos(dir, st.Branch), "current": st.Branch})
}

// gitBranchInfos lists local branches plus remote-only branches (those without a
// local counterpart), each with its last-commit time and subject, sorted newest
// commit first. Remote-only entries use the short branch name (remote prefix
// stripped) so `git checkout <name>` creates a tracking branch (DWIM). Every local
// entry also carries the other worktree holding it, if any, so pickers can rule out
// a target git would refuse anyway (remote-only names have no local ref, so they are
// never occupied).
func gitBranchInfos(dir, current string) []BranchInfo {
	occupied := WorktreeBranches(dir)
	const sep = "\x1f" // unit separator: absent from ref names, dates, and subjects
	// Full refnames: %(refname:short) abbreviates refs/remotes/origin/HEAD to "origin",
	// which no HEAD check on the short form can catch.
	format := strings.Join([]string{
		"%(refname)", "%(committerdate:unix)", "%(committerdate:iso8601)", "%(contents:subject)",
	}, sep)
	infos := []BranchInfo{}
	seen := map[string]bool{}
	rank := remoteRank(dir, current)
	remotes := remoteNames(dir)
	// Local first so a local branch wins over its remote duplicate; remotes are
	// then ordered so origin wins over a same-named branch on another remote.
	for _, ns := range []string{"refs/heads", "refs/remotes"} {
		out, err := Run(dir, "for-each-ref", "--format="+format, ns)
		if err != nil {
			continue
		}
		isRemote := ns == "refs/remotes"
		type entry struct {
			remote string
			f      []string
			name   string
		}
		var entries []entry
		for _, line := range strings.Split(out, "\n") {
			if line == "" {
				continue
			}
			f := strings.Split(line, sep)
			if len(f) < 4 {
				continue
			}
			rest := strings.TrimPrefix(f[0], ns+"/")
			if !isRemote {
				entries = append(entries, entry{f: f, name: rest})
				continue
			}
			remote, name, ok := splitRemoteRef(remotes, rest)
			if !ok || name == "HEAD" {
				continue // refs/remotes/<remote>/HEAD, or a ref under no configured remote: not a branch
			}
			entries = append(entries, entry{remote: remote, f: f, name: name})
		}
		sort.SliceStable(entries, func(i, j int) bool { return rank(entries[i].remote) < rank(entries[j].remote) })
		for _, e := range entries {
			if seen[e.name] {
				continue
			}
			seen[e.name] = true
			unix, _ := strconv.ParseInt(e.f[1], 10, 64)
			infos = append(infos, BranchInfo{
				Name: e.name, Remote: isRemote, RemoteName: e.remote, Unix: unix, Date: e.f[2], Subject: e.f[3],
				Current: e.name == current, WorktreePath: occupied[e.name],
			})
		}
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Unix > infos[j].Unix })
	return infos
}

// remoteRank orders remotes for picking between same-named branches: origin, then
// the remote the current branch tracks, then everything else (stable, so
// for-each-ref's alphabetical order breaks the tie).
func remoteRank(dir, current string) func(remote string) int {
	upstream := ""
	if current != "" {
		if out, err := Run(dir, "config", "--get", "branch."+current+".remote"); err == nil {
			upstream = strings.TrimSpace(out)
		}
	}
	return func(remote string) int {
		switch remote {
		case "":
			return 0 // local entries: single group
		case "origin":
			return 0
		case upstream:
			return 1
		}
		return 2
	}
}

func refExists(dir, ref string) bool {
	_, err := Run(dir, "rev-parse", "--verify", "--quiet", ref)
	return err == nil
}

// remoteNames lists the configured remotes (`git remote`). A remote name may
// contain slashes, so refs/remotes/<...> cannot be split without it.
func remoteNames(dir string) []string {
	out, err := Run(dir, "remote")
	if err != nil {
		return nil
	}
	return strings.Fields(out)
}

// splitRemoteRef splits the part of a refs/remotes/ name into configured remote
// and branch. Remote names can contain slashes (`team/upstream`) and so can
// branch names, so the longest matching remote wins.
func splitRemoteRef(remotes []string, rest string) (remote, branch string, ok bool) {
	for _, r := range remotes {
		if b, found := strings.CutPrefix(rest, r+"/"); found && b != "" && len(r) > len(remote) {
			remote, branch, ok = r, b, true
		}
	}
	return remote, branch, ok
}

// remotesWithBranch lists the configured remotes that have a remote-tracking ref
// for name, best first (see remoteRank).
func remotesWithBranch(dir, name, current string) []string {
	out, err := Run(dir, "for-each-ref", "--format=%(refname)", "refs/remotes")
	if err != nil {
		return nil
	}
	configured := remoteNames(dir)
	var remotes []string
	for _, ref := range strings.Split(out, "\n") {
		remote, b, ok := splitRemoteRef(configured, strings.TrimPrefix(ref, "refs/remotes/"))
		if ok && b == name && !slices.Contains(remotes, remote) {
			remotes = append(remotes, remote)
		}
	}
	rank := remoteRank(dir, current)
	sort.SliceStable(remotes, func(i, j int) bool { return rank(remotes[i]) < rank(remotes[j]) })
	return remotes
}

type checkoutReq struct {
	Branch string `json:"branch"`
	// Remote (optional) names the remote to track when Branch exists only as a
	// remote-tracking branch. Absent from older clients: the agent then picks one.
	Remote string `json:"remote,omitempty"`
	Ref    string `json:"ref"`
	Create bool   `json:"create"`
}

func HandleRepoCheckout(w http.ResponseWriter, r *http.Request) {
	dir, ok := RepoDirFromPath(w, r)
	if !ok {
		return
	}
	var req checkoutReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	// A working copy with running sessions is pinned to its branch: switching it
	// out from under live agents corrupts them (see liveSessionsInDir). Refuse and
	// steer the user to open the branch as its own working copy instead. This blocks
	// the Console footgun; agent/manual `git checkout` inside a session still bypasses
	// it (no pre-checkout hook exists) and is caught by branch-drift detection.
	if running := liveSessionsInDir(dir); len(running) > 0 {
		httpx.WriteErr(w, http.StatusConflict, errCodeSessionsRunning,
			fmt.Sprintf("%d session(s) are running in this working copy (%s); switching branches here would corrupt them. Open the branch as a new working copy instead.",
				len(running), strings.Join(running, ", ")))
		return
	}
	var args []string
	if req.Create {
		// Create a branch: `checkout -b <name> [<start-point>]`. Branch is the new name;
		// Ref (optional) is a start point (e.g. a commit sha) — "new branch at this commit".
		name := strings.TrimSpace(req.Branch)
		if name == "" || strings.HasPrefix(name, "-") {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_ref", "branch name is required and must not start with '-'")
			return
		}
		args = []string{"checkout", "-b", name}
		if start := strings.TrimSpace(req.Ref); start != "" {
			if strings.HasPrefix(start, "-") {
				httpx.WriteErr(w, http.StatusBadRequest, "bad_ref", "start ref must not start with '-'")
				return
			}
			args = append(args, start)
		}
	} else {
		ref := strings.TrimSpace(req.Branch)
		if ref == "" {
			ref = strings.TrimSpace(req.Ref)
		}
		if ref == "" || strings.HasPrefix(ref, "-") {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_ref", "branch/ref is required and must not start with '-'")
			return
		}
		// git would refuse a branch already live in another worktree with a raw fatal.
		// Answer with the stable code instead, so the Console can point at the copy that
		// holds it rather than dead-ending on git's message. A sha (detached checkout)
		// never matches a branch name here, so that path is unaffected.
		if occ := WorktreeBranches(dir)[ref]; occ != "" {
			WriteBranchInUse(w, ref, occ)
			return
		}
		args = []string{"checkout", ref}
		// A picked branch (not a free-form ref: tags and HEAD keep plain `git checkout`)
		// with no local ref is created from a remote-tracking one. Bare-name DWIM fails
		// (exit 128) when two remotes have it, so track one explicitly — by full ref,
		// since `origin/main` is ambiguous when a local branch or tag has that name,
		// and with -b, since --track alone names the branch after what follows the
		// remote (`upstream/main` for a remote called `team/upstream`).
		if strings.TrimSpace(req.Branch) != "" && !refExists(dir, "refs/heads/"+ref) {
			st, _ := GitStatus(dir)
			remotes := remotesWithBranch(dir, ref, st.Branch)
			remote := strings.TrimSpace(req.Remote)
			if remote != "" && !slices.Contains(remotes, remote) {
				remote = ""
			}
			if remote == "" && len(remotes) > 1 {
				remote = remotes[0]
			}
			if remote != "" {
				args = []string{"checkout", "-b", ref, "--track", "refs/remotes/" + remote + "/" + ref}
			}
		}
	}
	if out, err := Combined(dir, args...); err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "checkout_failed", fmt.Sprintf("%v: %s", err, out))
		return
	}
	gitSubmodulesUpdate(dir)
	st, _ := GitStatus(dir)
	httpx.WriteJSON(w, http.StatusOK, st)
}

// RenameBranchReq is the body for the session-scoped branch rename (session_title.go).
type RenameBranchReq struct {
	Name string `json:"name"`
}

// HandleRepoFF fast-forwards the current branch to its upstream (git pull --ff-only):
// fetches the tracked remote branch and advances the local branch only if it's a strict
// fast-forward (no merge commit). Fails cleanly when there's no upstream or the branch
// has diverged.
func HandleRepoFF(w http.ResponseWriter, r *http.Request) {
	dir, ok := RepoDirFromPath(w, r)
	if !ok {
		return
	}
	var req ffReq
	_ = json.NewDecoder(r.Body).Decode(&req) // empty body is fine
	if req.RemoveStaleLock {
		removeStaleIndexLock(dir)
	}
	if out, err := Combined(dir, "pull", "--ff-only"); err != nil {
		if writeIfStaleIndexLock(w, dir, out) {
			return
		}
		httpx.WriteErr(w, http.StatusBadGateway, "ff_failed", out)
		return
	}
	gitSubmodulesUpdate(dir)
	st, _ := GitStatus(dir)
	httpx.WriteJSON(w, http.StatusOK, st)
}

// fastForwardWorktreeFromParent brings a linked worktree up to the same target its
// sync chip compares against (worktreeIntegrationTarget), so the chip's "can
// fast-forward" and this action never disagree. It accepts only a strict ancestor
// relationship, so it can never create a merge commit or resolve a divergence
// implicitly.
func fastForwardWorktreeFromParent(parent, dir string) error {
	integration, target := worktreeIntegration(parent, dir, "", nil)
	if integration.Relation != "contained" {
		name := "the parent HEAD"
		if integration.TargetUpstream {
			name = integration.TargetBranch
		}
		return fmt.Errorf("the worktree is not strictly behind %s (relation: %s)", name, integration.Relation)
	}
	if out, err := Combined(dir, "merge", "--ff-only", target); err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	gitSubmodulesUpdate(dir)
	return nil
}

// HandleRepoParentFF is the local-only counterpart to HandleRepoFF: it brings a
// linked worktree up to its parent's upstream (or parent HEAD), without fetching. The
// relationship is re-checked server-side so an old Console row stays safe.
func HandleRepoParentFF(w http.ResponseWriter, r *http.Request) {
	dir, ok := RepoDirFromPath(w, r)
	if !ok {
		return
	}
	if !IsLinkedWorktree(dir) {
		httpx.WriteErr(w, http.StatusBadRequest, "not_worktree", "parent fast-forward is only available for linked worktrees")
		return
	}
	parent := WorktreeParent(dir)
	if parent == "" || !IsGitRepo(parent) {
		httpx.WriteErr(w, http.StatusNotFound, "parent_not_found", "cannot resolve the parent working copy")
		return
	}
	var req ffReq
	_ = json.NewDecoder(r.Body).Decode(&req) // empty body is fine
	if req.RemoveStaleLock {
		removeStaleIndexLock(dir)
	}
	if err := fastForwardWorktreeFromParent(parent, dir); err != nil {
		if writeIfStaleIndexLock(w, dir, err.Error()) {
			return
		}
		httpx.WriteErr(w, http.StatusConflict, "parent_ff_not_possible", err.Error())
		return
	}
	st, _ := GitStatus(dir)
	httpx.WriteJSON(w, http.StatusOK, st)
}

type fetchReq struct {
	Prune bool `json:"prune"`
}

func HandleRepoFetch(w http.ResponseWriter, r *http.Request) {
	dir, ok := RepoDirFromPath(w, r)
	if !ok {
		return
	}
	var req fetchReq
	_ = json.NewDecoder(r.Body).Decode(&req) // empty body is fine
	args := []string{"fetch"}
	if req.Prune {
		args = append(args, "--prune")
	}
	if out, err := Combined(dir, args...); err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "fetch_failed", fmt.Sprintf("%v: %s", err, out))
		return
	}
	st, _ := GitStatus(dir)
	httpx.WriteJSON(w, http.StatusOK, st)
}

// HandleDeleteRepo deletes a working copy. Only the decision runs inside the deletion gate,
// which the lock endpoints take too: the guards, and the "being deleted" mark (delete_mark.go).
// A lock set on the working copy or on a session in it while the delete is in flight either
// lands before the guards read it (and the delete is refused) or meets the mark and is refused
// itself — it can no longer be "accepted" and then deleted anyway (ADR 0101). The slow work
// (tombstone, trash, `git worktree remove`) runs after the gate is released, so deletes of
// different copies overlap.
func HandleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	named, ok := RepoAnyDirFromPath(w, r)
	if !ok {
		return
	}
	stop, ok := deleteStopNames(w, r)
	if !ok {
		return
	}
	expect := deleteExpectNames(r)
	tm := newDeleteTimer(named)
	defer tm.log()

	dir, linkOnly, ofWorktree, ok := deleteTarget(w, named)
	if !ok {
		return
	}
	fireDeleteHook("pre-gate", dir)
	var (
		end         func()
		parent      string
		linked, svn bool
	)
	tm.step("gate", func() {
		withDeletionGate(func() {
			tm.step("guards", func() {
				svn = !IsGitRepo(dir) && isSvnRepo(dir)
				gitAnswered := false
				if !svn && !linkOnly { // a link alone goes as the link: no git run inside the gate
					linked, gitAnswered = linkedWorktreeByGitDir(dir)
				}
				if linked {
					parent = WorktreeParent(dir)
				}
				if !linked && !svn && !linkOnly {
					gitDir, common, wt := linkedGitDirs(dir)
					if !wt {
						var answered bool
						if gitDir, common, wt, answered = linkedGitDirsByGit(dir); !answered {
							httpx.WriteErr(w, http.StatusServiceUnavailable, "delete_failed",
								"could not tell what this working copy is, so it was left as it is; try again in a moment")
							return
						}
					}
					registered, unreadable := false, false
					if wt {
						registered, unreadable = registeredWorktree(dir, gitDir, common)
					}
					if registered || unreadable {
						// A worktree the common git directory itself registers, which the git-dir
						// substring rule above did not call linked. Taken for a plain copy it would
						// answer has_worktrees or be removed behind git's back. A copy whose
						// commondir names a repository that does not register it is no worktree and
						// goes on as before.
						switch {
						case unreadable || !gitAnswered: // !gitAnswered: the substring rule's git run failed just now
							httpx.WriteErr(w, http.StatusServiceUnavailable, "delete_failed",
								"could not tell again what this worktree is, so it was left as it is; try again in a moment")
							return
						case filepath.Base(common) != ".git":
							// A repository with no working copy of its own (a bare repository, a
							// --separate-git-dir copy): git runs in the common git directory itself,
							// which is also where the trash entry's pin lives, what a restore adds the
							// worktree back from, and what the delete marks are keyed by.
							linked, parent = true, common
						default:
							// git read the worktree and printed a git directory the substring rule
							// misses: its registry entry, or the whole registry, was moved by hand
							// behind a link. It is deleted as the same layout without the link is, a
							// linked worktree of the folder above .git (WorktreeParent's rule), rather
							// than answering "try again" on every try.
							linked, parent = true, filepath.Dir(common)
						}
					}
				}
				if ofWorktree && !linked {
					// Classified as a worktree a moment ago and not now (git failing, say): taken
					// for a plain folder it would be removed without its status or tombstone.
					httpx.WriteErr(w, http.StatusServiceUnavailable, "delete_failed",
						"could not tell again what this worktree is, so it was left as it is; try again in a moment")
					return
				}
				end = decideDeleteRepo(w, r, dir, parent, linked, stop, expect)
			})
		})
	})
	if end == nil {
		return
	}
	defer end()
	deleteRepoMarked(w, r, dir, parent, linked, svn, linkOnly, stop, expect, tm)
}

// deleteTarget is the folder a delete of the entry named works on, and what kind of entry it is. It
// answers the refusal itself.
func deleteTarget(w http.ResponseWriter, named string) (dir string, linkOnly, ofWorktree, ok bool) {
	// The physical path is taken here, once, and the whole delete runs on it (guards, mark, status,
	// tombstone, sessions, the remove): ~/repos is resolved first and the entry looked up in what it
	// resolved to, so ~/repos or a link above it re-pointed meanwhile sends no step to another folder
	// of the same name. A restore accepts this spelling too (IsReposEntryPath).
	root, err := filepath.EvalSymlinks(ReposRoot())
	if err != nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, "delete_failed",
			"could not resolve the repositories folder, so this working copy was left as it is; try again in a moment")
		return "", false, false, false
	}
	dir = filepath.Join(root, filepath.Base(named))

	// An entry that is itself a link. One to a linked worktree deletes the worktree it points at
	// (`git worktree remove` would follow it anyway), by that worktree's physical path, so the link
	// re-pointed meanwhile changes nothing either. It must be an entry of the repositories folder
	// (reposEntryOf), which a restore finds it by. Any other link is removed as the link alone, and
	// only what is spelt through it is settled (linkOnly): that one keeps the spelling it was named
	// by, which is the only way a session's path names the link itself, and os.Remove takes no folder
	// with work in it wherever ~/repos leads by then.
	if fi, err := os.Lstat(dir); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(dir)
		switch {
		case err != nil:
			httpx.WriteErr(w, http.StatusConflict, "delete_failed",
				"this entry is a link that does not resolve, so it was left as it is: "+err.Error())
			return "", false, false, false
		// The second rule is the one for a repository with no working copy of its own, whose git
		// directory the first does not match.
		case IsLinkedWorktree(real) || registeredLinkedWorktree(real):
			if _, ok := reposEntryOf(real); !ok {
				httpx.WriteErr(w, http.StatusConflict, "delete_failed",
					"this entry is a link to a worktree that is not itself an entry of the repositories folder, so it could not be restored from the trash; it was left as it is")
				return "", false, false, false
			}
			dir, ofWorktree = real, true
		default:
			dir, linkOnly = named, true
		}
	}
	return dir, linkOnly, ofWorktree, true
}

// HandleRepoDeleteSessions lists the sessions a delete of the working copy would settle or be
// refused for (DirSessions.ForDelete), judged on the folder the delete would work on.
func HandleRepoDeleteSessions(w http.ResponseWriter, r *http.Request) {
	named, ok := RepoAnyDirFromPath(w, r)
	if !ok {
		return
	}
	dir, _, _, ok := deleteTarget(w, named)
	if !ok {
		return
	}
	sessions, err := ReadDirSessions(dir)
	if err != nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, errCodeSessionsUnobservable,
			"could not tell which sessions live in this working copy: "+err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, deleteSessionsResponse{Sessions: sessions.ForDelete()})
}

type deleteSessionsResponse struct {
	Sessions []DeleteSession `json:"sessions"`
}

// sessionsRefusal is a delete's refusal that names the sessions it is about, so the client can show
// which ones (the message is English and names them by title).
type sessionsRefusal struct {
	Error struct {
		Code     string   `json:"code"`
		Message  string   `json:"message"`
		Sessions []string `json:"sessions"`
	} `json:"error"`
}

func writeSessionsErr(w http.ResponseWriter, status int, code, msg string, names []string) {
	var body sessionsRefusal
	body.Error.Code, body.Error.Message, body.Error.Sessions = code, msg, names
	httpx.WriteJSON(w, status, body)
}

// refuseUnlisted refuses, answering itself, when the delete would settle a session the client did
// not name in ?expect=: the dialog shows that list as what the delete takes along.
func refuseUnlisted(w http.ResponseWriter, sessions DirSessions, expect map[string]bool) bool {
	extra := sessions.Unlisted(expect)
	if len(extra) == 0 {
		return false
	}
	writeSessionsErr(w, http.StatusConflict, errCodeWorkingCopySessionsChanged,
		fmt.Sprintf("this working copy holds session(s) the request did not list (%s), so it was left as it is; review them and try again", strings.Join(extra, ", ")), extra)
	return true
}

// deleteExpectNames is a delete's ?expect= list: the sessions the client showed as going with the
// copy. nil when the parameter is absent (no restriction); "expect=" means it showed none.
func deleteExpectNames(r *http.Request) map[string]bool {
	q := r.URL.Query()
	if !q.Has("expect") {
		return nil
	}
	expect := map[string]bool{}
	for _, v := range q["expect"] {
		for _, n := range strings.Split(v, ",") {
			expect[n] = true
		}
	}
	return expect
}

// deleteStopNames is a delete's ?stop= list: the running sessions the client showed and asks the
// delete to stop, given as repeated or comma-separated names. Only these may be running when the
// delete is decided. They are stopped once the refusals that need nothing stopped are answered,
// and before the worktree's status and snapshot are read; a refusal after that (what they wrote
// dirtied the worktree, a nested repository, the trash entry, the removal) leaves them stopped,
// never shelved. Archiving them in the client first left them shelved under a copy the Agent then
// refused to delete, and off its tombstone (#5639).
func deleteStopNames(w http.ResponseWriter, r *http.Request) (map[string]bool, bool) {
	stop := map[string]bool{}
	for _, v := range r.URL.Query()["stop"] {
		for _, n := range strings.Split(v, ",") {
			if n == "" {
				continue
			}
			if !session.ValidName(n) {
				httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name in stop: "+n)
				return nil, false
			}
			stop[n] = true
		}
	}
	return stop, true
}

// reposEntryOf is the entry of the repositories folder that real (a resolved path) is, spelt
// under ReposRoot as a restore looks it up (ResolveRepoDir), and false when real is not directly
// in the repositories folder, or that entry is a link or names another folder.
func reposEntryOf(real string) (string, bool) {
	root, err := filepath.EvalSymlinks(ReposRoot())
	if err != nil || filepath.Dir(real) != root {
		return "", false
	}
	entry, ok := ResolveRepoDir(filepath.Base(real))
	if !ok {
		return "", false
	}
	if fi, err := os.Lstat(entry); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		return "", false
	}
	if again, err := filepath.EvalSymlinks(entry); err != nil || again != real {
		return "", false
	}
	return entry, true
}

// IsReposEntryPath reports whether p is the entry name of the repositories folder, spelt under
// ReposRoot or under its resolved path: a delete records the physical one.
func IsReposEntryPath(p, name string) bool {
	entry, ok := ResolveRepoDir(name)
	if !ok {
		return false
	}
	p = filepath.Clean(p)
	if p == entry {
		return true
	}
	root, err := filepath.EvalSymlinks(ReposRoot())
	return err == nil && p == filepath.Join(root, name)
}

// decideDeleteRepo is the part of a delete that runs inside the gate. It returns the function
// that clears the mark, or nil after answering the refusal itself.
func decideDeleteRepo(w http.ResponseWriter, r *http.Request, dir, parent string, linked bool, stop, expect map[string]bool) (end func()) {
	// An import in flight is writing into this very folder; deleting it underneath
	// leaves the git/svn process writing into a removed tree. Cancel the job first
	// (DELETE /repos/jobs/{id}) — then the folder is an ordinary working copy again.
	if repoJobActive(filepath.Base(dir)) {
		httpx.WriteErr(w, http.StatusConflict, "job_running",
			"this working copy is still being imported; cancel the import first")
		return nil
	}
	release, ok := decideAgainstLaunches(w, dir, parent, linked, stop, expect)
	if !ok {
		return nil
	}
	handedOver := false
	defer func() {
		if !handedOver { // a panic below must not leave the mark behind
			release()
		}
	}()
	// Existence is read only once the mark is held: a delete of this same copy that finished
	// before the mark was taken has taken the folder with it, and this one answers 404 as it did
	// before the gate was narrowed. Read before the mark, that delete could finish in between and
	// both would answer 200. (The kind of copy was read before the mark; a gone folder reads as
	// neither, which the recheck then turns into the 404.) It is read at dir, never looked up by
	// name again: ~/repos may name another folder by now.
	if !IsGitRepo(dir) && !isSvnRepo(dir) {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such repo: "+r.PathValue("name"))
		return nil
	}
	handedOver = true
	return release
}

// decideAgainstLaunches is the part of decideDeleteRepo that launches race with: the running
// sessions, the locks, and the mark. The running sessions are read outside the launch gate (the
// read waits for tmux); the reservations, the releases since that read and the mark are taken
// inside it, so a launch either meets the mark or is seen by the delete (ReserveLaunch).
func decideAgainstLaunches(w http.ResponseWriter, dir, parent string, linked bool, stop, expect map[string]bool) (release func(), ok bool) {
	for reread := 0; ; reread++ {
		epoch := LaunchEpoch()
		// One read decides the guards and the names the mark records, outside the launch gate: it
		// waits for tmux and reads every meta.
		sessions, err := ReadDirSessions(dir)
		if err != nil {
			httpx.WriteErr(w, http.StatusServiceUnavailable, errCodeSessionsUnobservable,
				"could not tell which sessions live in this working copy, so it was left as it is: "+err.Error())
			return nil, false
		}
		if !guardsBeforeMark(w, dir, parent, linked, sessions, stop, expect) {
			return nil, false
		}
		end, out, why := MarkAgainstLaunches(dir, parent, epoch, sessions.Names())
		switch {
		case out == MarkReread && reread < MaxLaunchRereads:
			continue
		case out == MarkLaunching:
			httpx.WriteErr(w, http.StatusConflict, runningCode(stop),
				"a session is starting in this working copy; deleting it would break it. Stop that session first.")
			return nil, false
		case out == MarkReread:
			httpx.WriteErr(w, http.StatusConflict, runningCode(stop),
				"sessions kept starting while the delete checked this working copy; try again in a moment.")
			return nil, false
		case out == MarkBusy:
			httpx.WriteErr(w, http.StatusConflict, errCodeDeleteInProgress, why)
			return nil, false
		}
		return end, true
	}
}

// runningCode is the code of a delete refused for a running or starting session. A delete that named
// sessions to stop gets its own code: the Console reads the shared one, which an Agent that does not
// know ?stop= answers to that same request, as the sign to stop the sessions itself and ask again.
func runningCode(stop map[string]bool) string {
	if len(stop) > 0 {
		return errCodeSessionsRunningUnlisted
	}
	return errCodeSessionsRunningDelete
}

// guardsBeforeMark refuses, answering itself, while a session the client did not ask to stop runs
// in dir or a lock protects it.
func guardsBeforeMark(w http.ResponseWriter, dir, parent string, linked bool, sessions DirSessions, stop, expect map[string]bool) bool {
	// Deleting the working copy out from under live sessions is even worse than a
	// branch switch: their cwd vanishes mid-flight. Refuse while any session runs
	// there — the user must stop/archive them first (same guard as checkout), or name them in
	// stop for the delete to stop them once nothing else refuses it.
	if running := sessions.RunningExcept(stop); len(running) > 0 {
		writeSessionsErr(w, http.StatusConflict, runningCode(stop),
			fmt.Sprintf("%d session(s) are running in this working copy (%s); deleting it would break them. Stop those sessions first.",
				len(running), strings.Join(running, ", ")), sessions.RunningNamesExcept(stop))
		return false
	}
	// Deletion lock (docs/log/45): the working copy's own lock, and locked sessions living
	// in it being taken down with it. Neither is passable with force=true — unlocking is the
	// only way through.
	if repoLocked(dir) {
		httpx.WriteErr(w, http.StatusForbidden, errCodeLocked,
			"working copy is locked against deletion; unlock it first")
		return false
	}
	if locked := sessions.Locked(); len(locked) > 0 {
		httpx.WriteErr(w, http.StatusForbidden, errCodeLockedSessions,
			fmt.Sprintf("%d locked session(s) live in this working copy (%s); deleting it would strand them. Unlock them first.",
				len(locked), strings.Join(locked, ", ")))
		return false
	}
	if refuseUnlisted(w, sessions, expect) {
		return false
	}
	if linked && parent == "" {
		httpx.WriteErr(w, http.StatusInternalServerError, "delete_failed", "cannot resolve worktree parent")
		return false
	}
	fireDeleteHook("pre-mark", dir)
	return true
}

func underPath(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

// deleteRepoMarked is the rest of a delete, outside the gate, with dir marked as being deleted.
// linkOnly removes dir as a link and nothing else.
func deleteRepoMarked(w http.ResponseWriter, r *http.Request, dir, parent string, linked, svn, linkOnly bool, stop, expect map[string]bool, tm *deleteTimer) {
	// The sessions this delete settles are read once with the mark held, as late as the steps
	// allow (after the worktree's status and tombstone are prepared): the tombstone's shelf list,
	// the shells trashed before the removal and the sessions settled after it come from that read.
	var settle []session.Meta
	done := func() {
		// With ?expect=, nothing the client was not shown is settled: a session that turns up in the
		// folder after the settling read stays as it is.
		if err := tm.stepErr("shelve", func() error { return settleAfterRemoval(dir, settle, expect != nil) }); err != nil {
			httpx.WriteErr(w, http.StatusInternalServerError, "delete_failed",
				"the working copy was deleted; retry the remaining session operations: "+err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": r.PathValue("name")})
	}
	// halt stops the sessions named in stop. Each kind of copy calls it once the refusals that
	// need nothing stopped are answered, and before anything reads what those sessions could still
	// write (the worktree's status and its snapshot for the trash): a file written between the
	// snapshot and the stop would not come back with a restore. The mark keeps the stopped ones
	// from being resumed. A failure after it (a dirty status, the trash entry, the removal) leaves
	// them stopped, not shelved.
	halt := func() bool {
		if len(stop) == 0 {
			return true
		}
		ok := false
		tm.step("halt", func() {
			sessions, err := ReadDirSessions(dir)
			if err != nil {
				httpx.WriteErr(w, http.StatusServiceUnavailable, errCodeSessionsUnobservable,
					"could not tell which sessions live in this working copy, so it was left as it is: "+err.Error())
				return
			}
			// The guards again, on this read: a session can have come to live here since the
			// decision (a link re-pointed into the folder), and it is neither stopped nor passed over.
			if locked := sessions.Locked(); len(locked) > 0 {
				httpx.WriteErr(w, http.StatusForbidden, errCodeLockedSessions,
					fmt.Sprintf("%d locked session(s) live in this working copy (%s); deleting it would strand them. Unlock them first.",
						len(locked), strings.Join(locked, ", ")))
				return
			}
			if running := sessions.RunningExcept(stop); len(running) > 0 {
				writeSessionsErr(w, http.StatusConflict, runningCode(stop),
					fmt.Sprintf("%d session(s) are running in this working copy (%s); deleting it would break them. Stop those sessions first.",
						len(running), strings.Join(running, ", ")), sessions.RunningNamesExcept(stop))
				return
			}
			// Before anything is stopped: a session that came to live here since the decision is one
			// the client did not show.
			if refuseUnlisted(w, sessions, expect) {
				return
			}
			if name, err := sessions.haltNamed(r.Context(), stop); err != nil {
				httpx.WriteErr(w, http.StatusInternalServerError, errCodeSessionsStopFailed,
					fmt.Sprintf("could not stop session %s, so the working copy was left as it is: %v", name, err))
				return
			}
			ok = true
		})
		return ok
	}
	readSettle := func() bool {
		sessions, err := ReadDirSessions(dir)
		if err != nil {
			httpx.WriteErr(w, http.StatusServiceUnavailable, errCodeSessionsUnobservable,
				"could not tell which sessions live in this working copy, so it was left as it is: "+err.Error())
			return false
		}
		// A halt can answer without having stopped anything (tmux not answering whether the pane
		// is there), and ToSettle passes over a running session: without this the folder would go
		// with the session still running in it, and off the shelf and the tombstone.
		if running := sessions.Running(); len(stop) > 0 && len(running) > 0 {
			writeSessionsErr(w, http.StatusInternalServerError, errCodeSessionsStopFailed,
				fmt.Sprintf("session(s) %s still run after being stopped, so the working copy was left as it is", strings.Join(running, ", ")),
				sessions.RunningNames())
			return false
		}
		// The read the delete settles by, so the list the client showed is held to it here too.
		if refuseUnlisted(w, sessions, expect) {
			return false
		}
		settle = sessions.ToSettle()
		return true
	}

	// An entry that is a link (not to a linked worktree) goes as the link alone: the stopped
	// sessions spelt through it are settled (SessionLivesIn takes only the link's own spelling for a
	// folder that is a link), and what it points at is left as it is.
	if linkOnly {
		if !halt() || !readSettle() {
			return
		}
		if removeRepoWithSessions(w, dir, settle, tm, func() error { return os.Remove(dir) }, "") {
			done()
		}
		return
	}

	// An SVN working copy has no worktree registry — just a folder with a .svn dir.
	// Remove it directly (after the session guard above); the git worktree logic below
	// applies only to git working copies.
	if svn {
		if !halt() || !readSettle() {
			return
		}
		if removeRepoWithSessions(w, dir, settle, tm, func() error { return rmtree.RemoveAll(dir) }, "") {
			done()
		}
		return
	}
	force := r.URL.Query().Get("force") == "true" || r.URL.Query().Get("force") == "1"

	// A linked worktree can't be dropped with os.RemoveAll (it would orphan the parent's
	// worktree registry) nor with a plain `git worktree remove` (git refuses when the
	// worktree has submodules). Use `remove --force`, but gate it on our own dirty/ahead
	// check so uncommitted or unpushed work isn't silently destroyed — the client must
	// re-request with force=true to override.
	if linked {
		// git's own lock refuses the removal (`worktree remove --force` needs a second --force for
		// it). Without sessions to stop that refusal comes from git at the end, as it always has;
		// with them it is answered here, before they are stopped.
		if len(stop) > 0 && worktreeLocked(parent, dir) {
			httpx.WriteErr(w, http.StatusConflict, errCodeWorktreeRemoveFailed,
				"git has this worktree locked (git worktree lock), or could not say whether it has; unlock it first. Nothing was stopped or deleted")
			return
		}
		// A status that cannot be read refuses the delete: git failing in the worktree alone (a
		// broken config.worktree) would otherwise read as clean, and `worktree remove --force`,
		// run from the parent where git still works, would take the uncommitted work with it.
		clean := func() bool {
			if force {
				return true
			}
			dirty := false
			var err error
			tm.step("status", func() {
				var st RepoStatus
				st, err = GitStatus(dir)
				dirty = err == nil && (st.Dirty || st.Ahead > 0)
			})
			switch {
			case dirty:
				httpx.WriteErr(w, http.StatusConflict, errCodeWorktreeDirty,
					"worktree has uncommitted or unpushed changes; pass force=true to delete anyway")
				return false
			case err != nil:
				httpx.WriteErr(w, http.StatusServiceUnavailable, "delete_failed",
					"could not read the worktree's status, so it was left as it is: "+err.Error())
				return false
			}
			return true
		}
		// Checked before the sessions named in stop are stopped, so a dirty worktree refuses with
		// them still running, and again after, for what they wrote until they stopped.
		if !clean() {
			return
		}
		if len(stop) > 0 {
			err := tm.stepErr("nested-repos", func() error {
				head, err := worktreeHead(dir)
				if err != nil {
					return err
				}
				return checkUntrackedNestedRepos(dir, head)
			})
			if err != nil {
				writeWorktreeSnapshotError(w, err)
				return
			}
		}
		if !halt() || (len(stop) > 0 && !clean()) {
			return
		}
		// Record it in the trash before anything is removed, so the delete can be taken back:
		// its commit pinned, its uncommitted work (untracked files included) snapshotted.
		// Failing that, nothing is deleted — the same rule as the shell sessions below.
		var finish func(bool)
		if !tm.stepOK("tombstone", func() bool {
			var ok bool
			finish, ok = recordWorktreeTombstone(w, dir, parent, readSettle, &settle)
			return ok
		}) {
			return
		}
		ranRemove := false
		// Once git has run, keep the tombstone even on failure: the remove can take files
		// or the registration before it fails.
		defer func() { finish(ranRemove) }()
		if removeRepoWithSessions(w, dir, settle, tm, func() error {
			ranRemove = true
			if out, err := removeWorktree(parent, dir); err != nil {
				return fmt.Errorf("%w: %s", err, out)
			}
			return nil
		}, errCodeWorktreeRemoveFailed) {
			done()
		}
		return
	}

	// A main working copy with linked worktrees must not be removed — os.RemoveAll would
	// break every worktree hanging off it. Refuse and let the user delete the worktrees
	// first. (A worktree being deleted right now is refused by BeginDelete.)
	if n := LinkedWorktreeCount(dir); n > 0 {
		httpx.WriteErr(w, http.StatusConflict, errCodeHasWorktrees,
			fmt.Sprintf("this working copy has %d worktree(s) branched off it; delete those first", n))
		return
	}
	if !halt() || !readSettle() {
		return
	}
	if removeRepoWithSessions(w, dir, settle, tm, func() error { return rmtree.RemoveAll(dir) }, "") {
		done()
	}
}

// recordWorktreeTombstone writes the trash entry for a worktree about to be deleted and returns
// the function completing the entry. It answers 500 itself when the entry cannot be
// written. A worktree with no commit yet has nothing to pin and is deleted unrecorded. The
// sessions to settle are read (readSettle, into *settle) once the tombstone is prepared, right
// before the shelf list is taken from them; a read that fails has answered itself.
func recordWorktreeTombstone(w http.ResponseWriter, dir, parent string, readSettle func() bool, settle *[]session.Meta) (finish func(bool), ok bool) {
	t, has, err := PrepareTombstone(dir, parent)
	if err == nil && !readSettle() {
		return nil, false
	}
	if err == nil && !has {
		return func(bool) {}, true
	}
	if err == nil {
		for _, m := range *settle {
			if m.Kind != session.KindShell && m.Kind != session.KindSSM {
				t.Shelved = append(t.Shelved, m.Name)
			}
		}
		finish, err = recordDeletedWorktree(t)
	}
	if err != nil {
		writeWorktreeSnapshotError(w, err)
		return nil, false
	}
	return finish, true
}

func writeWorktreeSnapshotError(w http.ResponseWriter, err error) {
	if IsNestedRepos(err) {
		httpx.WriteErr(w, http.StatusConflict, errCodeWorktreeNestedRepo,
			err.Error()+"; move or delete them first, and the worktree was left as it is")
		return
	}
	httpx.WriteErr(w, http.StatusInternalServerError, errCodeWorktreeArchiveFailed,
		fmt.Sprintf("could not record the worktree in the trash, so it was left as it is: %v", err))
}

func removeRepoWithSessions(w http.ResponseWriter, dir string, settle []session.Meta, tm *deleteTimer, remove func() error, removeCode string) bool {
	fireDeleteHook("trash-shell", dir)
	name, err := RemoveWithShellTrash(dir, settle, func() error { return tm.stepErr("remove", remove) })
	switch {
	case err == nil:
		return true
	case name != "":
		httpx.WriteErr(w, http.StatusInternalServerError, errCodeSessionsTrashFailed,
			fmt.Sprintf("could not move session %s to the trash, so the working copy was left as it is: %v", name, err))
	case removeCode != "" && !errors.Is(err, errDeleteNotRecorded):
		httpx.WriteErr(w, http.StatusBadGateway, removeCode, err.Error())
	default:
		httpx.WriteErr(w, http.StatusInternalServerError, "delete_failed", err.Error())
	}
	return false
}

// sessionsToSettleUnder lists the sessions a delete of dir settles: living in dir
// (SessionLivesIn), not running, not locked, not already on the shelf. It fails when it cannot
// tell (ReadDirSessions), and the delete then removes nothing.
func sessionsToSettleUnder(dir string) ([]session.Meta, error) {
	sessions, err := ReadDirSessions(dir)
	if err != nil {
		return nil, err
	}
	return sessions.ToSettle(), nil
}
