// Stage 6 of a create: the directory the session will run in (createRun, session_create.go).

package sessionx

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// resolveWorkingCopy is stage 6: the directory the session will run in — a fresh worktree, a
// clone, or the dir as sent, resolved against home — then the spawn working-copy check against
// that RESOLVED dir, then the subdir beneath it. It leaves c.req.Dir resolved and sets c.subdir.
//
// Each part below either moves the create on or writes its refusal and returns false. Their order is
// pinned by testdata/create_refusals.golden.
func (c *createRun) resolveWorkingCopy() bool {
	if !c.enterSpace() {
		return false
	}
	c.queueRepo = c.req.QueueDelivery != nil && c.req.Space == nil && strings.TrimSpace(c.req.Dir) != ""
	if !c.queueDirIsRepository() {
		return false
	}
	if c.req.Worktree {
		if !c.startWorktree() {
			return false
		}
	} else if strings.TrimSpace(c.req.RemoteURL) != "" {
		if !c.cloneRepo() {
			return false
		}
	}
	return c.settleDir() && c.claimDir() && c.settleSubdir()
}

// enterSpace names or makes the space the session runs in, when the request asks for one.
//
// Space-then-start (ADR 0142): the session runs in ~/spaces/<folder>, an existing space or
// one made here. validateSpace has refused every other way of naming the dir, so the plain
// dir path below takes it from here (existence, the spawn check, the subdir).
func (c *createRun) enterSpace() bool {
	sp := c.req.Space
	if sp == nil {
		return true
	}
	if sp.Folder != "" {
		// Looked up again: the space can have been removed since validateSpace.
		existing, ok := spacex.Lookup(sp.Folder)
		if !ok {
			httpx.WriteErr(c.w, http.StatusNotFound, "space_not_found", "no such space: "+sp.Folder)
			return false
		}
		// A delete of the space has decided and is moving it away: a session started now would
		// run in a folder that is gone (the same refusal as a lock on it).
		if gitx.UnderDeletion(existing.Dir) {
			httpx.WriteErr(c.w, http.StatusConflict, gitx.ErrCodeDeleteInProgress(), "this space is being deleted")
			return false
		}
		// Two agents in one space edit the same files (#5230): the busy test and this create's
		// entry into the space run once the subdir is judged (reserveSpace).
		c.req.Dir = existing.Dir
	} else {
		made, err := spacex.CreateClaimed(sp.Name, c.reserveNewSpace)
		if err != nil {
			httpx.WriteErr(c.w, http.StatusInternalServerError, "space_create_failed", err.Error())
			return false
		}
		// A create that fails after this point keeps the space it made. Removing it again
		// is not safe: the space is listed from the moment its marker exists, so another
		// create can already have started in it, and a launch that succeeded can still
		// fail to publish its meta. An empty space costs a row in the list, nothing more.
		c.req.Dir = made.Dir
	}
	return true
}

// cloneRepo is clone-then-start: ensure the repo exists and use it as the working dir.
func (c *createRun) cloneRepo() bool {
	dir, err := gitx.EnsureRepo(c.req.RemoteURL, c.req.Branch, c.req.NewBranch, c.req.RepoName)
	if err != nil {
		httpx.WriteErr(c.w, http.StatusBadGateway, "clone_failed", err.Error())
		return false
	}
	c.req.Dir = dir
	return true
}

// settleDir resolves the directory against home and checks it is there.
func (c *createRun) settleDir() bool {
	if c.req.Dir == "" {
		c.req.Dir = homeDir()
	} else if !filepath.IsAbs(c.req.Dir) {
		// A relative dir (e.g. "projects/x" from the New Session directory picker) is
		// resolved against home, mirroring the fs/tree browser's home-relative paths.
		c.req.Dir = filepath.Join(homeDir(), c.req.Dir)
	}
	if fi, err := os.Stat(c.req.Dir); err != nil || !fi.IsDir() {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_dir", "dir does not exist: "+c.req.Dir)
		return false
	}
	if !c.queueDirIsRepository() {
		return false
	}
	if !c.req.Worktree && refuseOrigin(c.w, checkOrigin(c.req.Dir, c.req.WorkItem), "") {
		return false
	}
	return true
}

// claimDir keeps a session's child out of a working copy somebody works in, or lets it in on
// purpose.
func (c *createRun) claimDir() bool {
	// Two agents in one working copy (ADR 0073 decision 7). Checked HERE, against the resolved
	// req.Dir, because that is the directory the session will actually run in: an empty dir
	// becomes home and a relative one is joined onto home in settleDir, so comparing the
	// raw request would let `dir: ""` walk straight past a session already running in home.
	// A worktree launch has replaced req.Dir with the fresh worktree by now. Nobody was in it before
	// it was made, so there are no running sessions to read; one that starts in it by its path
	// before this create does is caught as this one reserves it (spawnNewWorktreeRefusal).
	if c.req.Space != nil && c.req.Space.NewSubdir != "" {
		// In place of the check below: the folder is new, so nobody can be in it, and the parent's
		// own space is the only one it is made in.
		if !c.makeSpaceSubdir() {
			return false
		}
	} else if c.spawnParent != "" && !c.req.Worktree {
		c.launches = gitx.WatchLaunches() // before the check reads anything
		ref, grant := spawnWorkingCopyCheck(c.req.Dir, c.spawnParent, c.req.AllowSharedWorkingCopy)
		if ref != nil {
			httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
			return false
		}
		c.childCopy = grant != nil && len(grant.Siblings) > 0
		c.copyLaunchRefusal = spawnCopyLaunchRefusal(c.launches, c.req.Dir, c.spawnParent, grant)
		if c.copyLaunchRefusal == nil {
			c.closeLaunchWatch()
		}
		if grant != nil {
			// Launch through the canonical spelling so Meta.Dir matches what the delete and
			// checkout guards compare, and tell the child it is not alone in the checkout. Taken
			// from the check's own answer: a second liveness read could disagree.
			c.req.Dir = grant.Dir
			c.req.InitialPrompt = SharedWorkingCopyWarning(c.spawnParent, grant.Siblings, c.req.InitialPrompt)
			c.sharedSiblings = grant.Siblings
		}
	}
	return true
}

// settleSubdir narrows the CWD to the request's subdir and reserves the space it is in.
func (c *createRun) settleSubdir() bool {
	// Subdir (optional): the CWD narrows to a folder beneath the resolved working copy.
	// Validated AFTER Dir so a worktree launch checks the path inside the fresh worktree
	// — the parent may well have a folder the new branch doesn't (or vice versa).
	subdir, subdirOK := session.CleanSubdir(c.req.Subdir)
	if !subdirOK {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_subdir",
			"subdir must be a relative path inside the working copy: "+c.req.Subdir+c.undoCoordinatorsWorktree())
		return false
	}
	if subdir != "" && !session.DirExists(filepath.Join(c.req.Dir, filepath.FromSlash(subdir))) {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_subdir",
			"subdir does not exist: "+filepath.Join(c.req.Dir, filepath.FromSlash(subdir))+c.undoCoordinatorsWorktree())
		return false
	}
	c.subdir = subdir
	// The working copy's physical root, and the space it is, are resolved once here and shared by
	// the subdir check and the reservation: judged on one resolution and reserved on another, a
	// ~/spaces re-pointed between the two would let the request pass on one space and hold
	// another. The launch re-resolves the raw dir itself, so a change after this point is still
	// not caught; closing that needs the driver to start in the verified directory.
	root := launchRootKey(c.req.Dir, subdir)
	folder := ""
	if c.req.Space == nil {
		folder = spacex.FolderOfReal(root)
	}
	// In a space the busy and being-deleted tests looked at the space itself, so a subdir that a
	// symlink leads out of it (into another space, say) would put an agent where neither looked.
	if subdir != "" && (c.req.Space != nil || folder != "") && !subdirInSpace(root, c.req.Dir, subdir) {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_subdir",
			"subdir must stay inside the space; it leads out of it through a symlink: "+subdir)
		return false
	}
	return c.reserveSpace(root, folder)
}

// worktreeRun is the worktree part of a create: the existing branch or the new one it starts on.
type worktreeRun struct {
	c *createRun
	// parent is the working copy the worktree is made from.
	parent string
	// folderSeg is the folder asked for; "" derives it from the branch.
	folderSeg string
	// forge: the create is for an item of a forge, so its origin is compared again (still).
	forge bool

	// dir is the worktree, once made. left is what an undone launch could not remove, for its answer.
	dir, left string
}

// startWorktree is worktree-then-start: spin a git worktree off an existing working copy (req.Dir =
// the parent) and use it as the CWD, so a decided task branches into its own dir +
// session without touching the parent's running sessions. It leaves the worktree in c.req.Dir.
func (c *createRun) startWorktree() bool {
	parent := strings.TrimSpace(c.req.Dir)
	if parent == "" {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_dir", "worktree requires dir (the parent working copy)")
		return false
	}
	if !filepath.IsAbs(parent) {
		parent = filepath.Join(homeDir(), parent)
	}
	if refuseOrigin(c.w, checkOrigin(parent, c.req.WorkItem), "") {
		return false
	}
	// SVN has no worktree analog (docs/log/41): isolate parallel work by checking out a
	// different path into its own folder instead. Refuse a worktree launch here with a
	// clear message rather than letting ensureWorktree fail on the missing .git.
	if isSvnRepo(parent) {
		httpx.WriteErr(c.w, http.StatusBadRequest, "svn_no_worktree",
			"svn working copies have no worktree; check out a different path into its own folder instead")
		return false
	}
	if c.spawnParent != "" {
		c.launches = gitx.WatchLaunches() // before the worktree exists
	}
	w := &worktreeRun{c: c, parent: parent, folderSeg: strings.TrimSpace(c.req.Folder)}
	c.nameQueueBranch(parent)
	w.forge = hasForgePage(c.req.WorkItem)
	start := w.onNewBranch
	if c.req.UseExisting {
		start = w.onExistingBranch
	}
	answered, err := start()
	if answered || !w.answer(err) {
		return false
	}
	c.req.Dir = w.dir
	if c.spawnParent != "" && c.createdWorktree != "" {
		c.copyLaunchRefusal = spawnNewWorktreeRefusal(c.launches, w.dir)
	}
	return true
}

// still returns an error when the parent's origin is no longer the item's.
//
// For an item of a forge, everything is fetched and the origin compared again before the
// worktree is made: the remote can be changed between the two, and a pull in the worktree
// would have moved the branch to another repository's commit by the time it is noticed.
func (w *worktreeRun) still() error {
	afterOriginFetch()
	return checkOrigin(w.parent, w.c.req.WorkItem)
}

// fallBack puts a queue's delivery on a throwaway branch: a derived name never fails a delivery.
func (w *worktreeRun) fallBack() error {
	c := w.c
	if err := checkOrigin(w.parent, c.req.WorkItem); err != nil {
		return err
	}
	slug := randSlug()
	var err error
	w.dir, err = c.ensureWorktree(w.parent, "", "temp/"+slug, "wip-"+slug)
	if err == nil {
		w.left, err = c.checkNewWorktree(w.dir)
	}
	return err
}

// onExistingBranch checks out req.Branch into the worktree. answered: the refusal is written.
func (w *worktreeRun) onExistingBranch() (answered bool, err error) {
	c := w.c
	// "Work on the existing branch": check out req.Branch (local or DWIM-tracked
	// remote) into the worktree. Reached from the launch dialog's existing-branch mode
	// and from the SCM branch actions, as well as from a name collision.
	base := strings.TrimSpace(c.req.Branch)
	// git holds a branch in one worktree at a time. Refuse BEFORE any directory or
	// fetch side effect, naming the copy that has it — worktree add would fail
	// halfway through otherwise, with a message that doesn't say what to do next.
	occ := gitx.WorktreeBranches(w.parent)[base]
	if occ != "" && !c.queueNamed {
		gitx.WriteBranchInUse(c.w, base, occ)
		return true, nil
	}
	if occ != "" {
		// A queue's derived name was taken by another copy since it was chosen (two
		// deliveries for one item): a name never fails a delivery.
		err = w.fallBack()
	} else {
		tip, tipOf := "", "" // origin's commit to start at, and the ref it was read from
		if c.req.BranchFromOrigin {
			tip, err = gitx.EnsureOriginBranch(w.parent, base, w.still)
		} else {
			gitx.EnsureBranchRef(w.parent, base) // branch pushed since our last fetch => fetch once
			if w.forge {
				remote, ref := gitx.UpstreamBranch(w.parent, base)
				if !gitx.GitBranchExists(w.parent, base) { // git makes it from a remote's
					remote, ref = "origin", "refs/heads/"+base
				}
				if remote == "origin" {
					tipOf = ref
					tip, err = gitx.FetchOriginBranch(w.parent, ref, w.still)
				}
				if err == nil {
					err = w.still()
				}
			}
		}
		if err == nil {
			w.dir, err = c.ensureWorktree(w.parent, base, "", "")
		}
		if err == nil {
			w.left, err = c.checkNewWorktree(w.dir)
		}
		if err == nil {
			// Start at the branch's current tip, not a stale one. A review must hold origin's
			// commit, and its branch's upstream can be another remote.
			if c.req.BranchFromOrigin {
				err = gitx.FastForwardToCommit(w.dir, tip, c.createdWorktree != "")
			} else if remote, ref := gitx.UpstreamBranch(w.dir, base); w.forge && remote == "origin" {
				// Like the origin, the upstream can be another one here than in the parent.
				if ref != tipOf {
					here := func() error { return checkOrigin(w.dir, c.req.WorkItem) }
					if tip, err = gitx.FetchOriginBranch(w.dir, ref, here); err == nil {
						err = here() // a fetch that failed has not asked
					}
				}
				if err == nil {
					bringForward(w.dir, tip, c.createdWorktree != "")
				}
			} else {
				gitx.FastForwardWorktree(w.dir, c.createdWorktree != "")
				err = checkOrigin(w.dir, c.req.WorkItem) // the pull took its time
			}
			if err != nil {
				w.left = c.undoWorktree()
			}
		}
	}
	if occ == "" {
		if err != nil && !errors.Is(err, errOriginChanged) && !errors.Is(err, errOriginRewritten) && !errors.Is(err, errQueueDirReplaced) && c.queueNamed {
			err = w.fallBack()
		}
	}
	return false, err
}

// onNewBranch makes a branch for the worktree, off req.Branch or the parent's HEAD. answered: the
// refusal is written.
func (w *worktreeRun) onNewBranch() (answered bool, err error) {
	c := w.c
	// Branch naming is deferred: unless the client sends an explicit name we
	// start on a throwaway branch temp/<slug> in a wip-<slug> folder (same
	// slug). The user (or the LLM suggestion) renames the branch later — the
	// folder stays put, so the session id holds.
	nb := strings.TrimSpace(c.req.NewBranch)
	if nb == "" {
		slug := randSlug() // random → skip the collision check
		nb = "temp/" + slug
		w.folderSeg = "wip-" + slug
	} else if local, remote := gitx.BranchNameStatus(w.parent, nb); (local || remote) && c.queueNamed {
		// The derived name appeared since nameQueueBranch looked (a delivery for the
		// same item ran meanwhile): a name never fails a delivery.
		slug := randSlug()
		nb, w.folderSeg = "temp/"+slug, "wip-"+slug
	} else if local {
		// A same-named local branch: -b would fail anyway, but stop with a clear
		// message rather than git's raw error, and let the user pick another name.
		httpx.WriteErr(c.w, http.StatusConflict, "branch_exists",
			fmt.Sprintf("branch %q already exists locally; choose another name", nb))
		return true, nil
	} else if remote {
		// A same-named PAST remote branch: -b would silently create a divergent
		// local branch that collides at push. Refuse and let the user rename or
		// work on the existing one (use_existing).
		httpx.WriteErr(c.w, http.StatusConflict, "branch_exists_remote",
			fmt.Sprintf("a remote branch %q already exists; rename it or work on the existing branch", nb))
		return true, nil
	}
	var start string
	// Asked for, never read off the ref's shape: a refs/pull/N/head the member fetched is a
	// base like any other local ref.
	reviewHead := c.req.BranchFromOrigin && gitx.IsReviewHeadRef(c.req.Branch)
	if reviewHead {
		start, err = gitx.FetchReviewHead(w.parent, c.req.Branch, w.still)
	} else {
		start, err = gitx.NewWorktreeStartPoint(w.parent, c.req.Branch) // base pushed since our last fetch => fetch once
	}
	if err == nil && strings.TrimSpace(c.req.NewBranch) != "" {
		// The fetch above may have just brought in a same-named remote branch the
		// check before it could not see; ask again (local refs only, no network).
		if _, remote := gitx.BranchNameStatus(w.parent, nb); remote {
			if !c.queueNamed {
				httpx.WriteErr(c.w, http.StatusConflict, "branch_exists_remote",
					fmt.Sprintf("a remote branch %q already exists; rename it or work on the existing branch", nb))
				return true, nil
			}
			slug := randSlug()
			nb, w.folderSeg = "temp/"+slug, "wip-"+slug
		}
	}
	// Start at origin's tip, the same intent as fastForwardWorktree on the existing-branch
	// path. An empty base means the parent's HEAD is the start point, so ask for the
	// parent's current branch name.
	pullBase := strings.TrimSpace(c.req.Branch)
	if pullBase == "" {
		// GitCurrentBranch answers "(detached)" when detached: there is nothing to pull
		// from, so do nothing (passing that as a branch name only produces a confusing log
		// line).
		if b := gitx.GitCurrentBranch(w.parent); b != "(detached)" {
			pullBase = b
		}
	}
	tip := ""
	if err == nil && w.forge && !reviewHead {
		if tip, err = gitx.FetchOriginBranch(w.parent, pullBase, w.still); err == nil {
			err = w.still()
		}
	}
	if err == nil {
		w.dir, err = c.ensureWorktree(w.parent, start, nb, w.folderSeg)
		if err != nil && c.queueNamed {
			// git refused the derived name (an existing branch "feature" blocks
			// "feature/x"): a name never fails a delivery.
			slug := randSlug()
			w.dir, err = c.ensureWorktree(w.parent, start, "temp/"+slug, "wip-"+slug)
		}
	}
	if err == nil {
		w.left, err = c.checkNewWorktree(w.dir)
	}
	switch {
	case err != nil || reviewHead: // a review's head was fetched just now
	case w.forge:
		bringForward(w.dir, tip, c.createdWorktree != "")
	default:
		gitx.FastForwardNewWorktreeToOrigin(w.dir, pullBase, c.createdWorktree != "")
	}
	return false, err
}

// answer writes the refusal of a worktree that was not made, and reports whether it was made.
func (w *worktreeRun) answer(err error) bool {
	c := w.c
	if errors.Is(err, errWorktreeTaken) {
		// The same answers the branch checks give, had the rival been there for them.
		if c.req.UseExisting {
			gitx.WriteBranchInUse(c.w, strings.TrimSpace(c.req.Branch), w.dir)
		} else {
			httpx.WriteErr(c.w, http.StatusConflict, "branch_exists",
				fmt.Sprintf("branch %q already exists locally; choose another name", strings.TrimSpace(c.req.NewBranch)))
		}
		return false
	}
	if errors.Is(err, errQueueDirReplaced) {
		c.refuseQueueDirReplaced(w.left)
		return false
	}
	if refuseOrigin(c.w, err, w.left) {
		return false
	}
	if errors.Is(err, gitx.ErrReviewHeadGone) {
		httpx.WriteErr(c.w, http.StatusConflict, "review_head_gone",
			reviewHeadGone(strings.TrimSpace(c.req.Branch)))
		return false
	}
	if errors.Is(err, gitx.ErrBranchDiverged) {
		httpx.WriteErr(c.w, http.StatusConflict, "branch_diverged",
			fmt.Sprintf("the local branch %q has commits that origin's does not, and is missing some of origin's; rename or delete the local branch, then start again%s", strings.TrimSpace(c.req.Branch), w.left))
		return false
	}
	if err != nil {
		httpx.WriteErr(c.w, http.StatusBadGateway, "worktree_failed", err.Error()+w.left)
		return false
	}
	return true
}
