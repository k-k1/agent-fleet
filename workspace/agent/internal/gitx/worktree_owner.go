package gitx

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// worktreeOwner is the entry a repository keeps for a linked worktree (<git dir>/worktrees/<id>),
// held open since the worktree was added. The worktree's .git file names the entry by path, so
// moving the repository away leaves the worktree with a link to nothing, or to whatever is at that
// path now. The open handle tells where the entry is after a move, and keeps its inode number from
// being given to another directory, which os.SameFile could not tell apart.
type worktreeOwner struct {
	f    *os.File
	fi   os.FileInfo
	link string // what the worktree's .git file held
}

// errOwnerGone: the repository a worktree was added to is no longer on this filesystem.
var errOwnerGone = errors.New("the repository it was made from is gone")

// errOwnerOther: the worktree is linked to an entry that is not the one held.
var errOwnerOther = errors.New("it belongs to another repository, or was made again")

// holdWorktreeOwner holds the entry the worktree at dir is linked to, or answers nil when it cannot
// be read. Call it right after `git worktree add`: it trusts the link it finds.
func holdWorktreeOwner(dir string) *worktreeOwner {
	link, entry, err := readWorktreeLink(dir)
	if err != nil {
		return nil
	}
	f, err := os.OpenFile(entry, unix.O_PATH|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil
	}
	return &worktreeOwner{f: f, fi: fi, link: link}
}

// readWorktreeLink reads the .git file of the worktree at dir: its content, and the entry it names.
func readWorktreeLink(dir string) (link, entry string, err error) {
	p := filepath.Join(dir, ".git")
	fi, err := os.Lstat(p)
	if err != nil {
		return "", "", err
	}
	if !fi.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s is not a file", p)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", "", err
	}
	link = string(b)
	entry, ok := strings.CutPrefix(strings.TrimRight(link, "\r\n"), "gitdir: ")
	if !ok || entry == "" {
		return "", "", fmt.Errorf("%s names no git directory", p)
	}
	if !filepath.IsAbs(entry) { // worktree.useRelativePaths
		entry = filepath.Join(dir, entry)
	}
	return link, entry, nil
}

// entry is the path the held entry is at now.
func (o *worktreeOwner) entry() (string, error) {
	p, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", o.f.Fd()))
	if err != nil {
		return "", err
	}
	// The kernel's answer is only a name: a removed directory has one too.
	if fi, err := os.Lstat(p); err != nil || !os.SameFile(fi, o.fi) {
		return "", errOwnerGone
	}
	return p, nil
}

func (o *worktreeOwner) close() {
	if o != nil {
		_ = o.f.Close()
	}
}

// ownedWorktree is a worktree together with the entry that was shown to own it.
type ownedWorktree struct {
	dir   string
	entry string // where the entry is now
	// link is the content of a .git file that leads nowhere, because the repository was moved; ""
	// while the file leads to the entry.
	link string
}

// owned finds the repository w was made from by what was held, not by path. A worktree linked to
// any other entry is refused, a copy of the repository at its old path included. It answers nil
// without an error when there is nothing to compare, and w.Parent is all there is to go by.
func (w NewWorktree) owned() (*ownedWorktree, error) {
	if w.owner == nil {
		return nil, nil
	}
	link, at, err := readWorktreeLink(w.Dir)
	if err != nil {
		return nil, nil
	}
	fi, err := os.Stat(at)
	switch {
	case err == nil && !os.SameFile(fi, w.owner.fi):
		return nil, errOwnerOther
	case err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.ENOTDIR):
		return nil, nil
	case err != nil && link != w.owner.link:
		return nil, errOwnerOther
	}
	entry, entryErr := w.owner.entry()
	if entryErr != nil {
		return nil, entryErr
	}
	o := &ownedWorktree{dir: w.Dir, entry: entry}
	if err != nil {
		o.link = link
	}
	return o, nil
}

// args are git's arguments for a command run in the worktree. One whose link leads nowhere is no
// working copy to git, which is told both directories instead.
func (o *ownedWorktree) args(args ...string) []string {
	if o == nil || o.link == "" {
		return args
	}
	return append([]string{"--git-dir=" + o.entry, "--work-tree=" + o.dir}, args...)
}

// gitDir is the git directory of the repository the entry belongs to.
func (o *ownedWorktree) gitDir() string { return filepath.Dir(filepath.Dir(o.entry)) }

// repo is that repository as parentLock names it.
func (o *ownedWorktree) repo() string {
	if d := o.gitDir(); filepath.Base(d) != ".git" {
		return d
	}
	return filepath.Dir(o.gitDir())
}

// remove runs `git worktree remove` in the owning repository. git removes only a worktree whose
// link leads back to its entry, so a dead link is pointed at the entry first, and put back when
// git refuses. `git worktree repair` is not the way: it rewrites the links of every other worktree
// of the repository as well.
func (o *ownedWorktree) remove() (string, error) {
	file := filepath.Join(o.dir, ".git")
	if o.link != "" {
		if err := os.WriteFile(file, []byte("gitdir: "+o.entry+"\n"), 0o644); err != nil {
			return "", err
		}
	}
	out, err := Combined(o.gitDir(), "--git-dir="+o.gitDir(), "worktree", "remove", o.dir)
	if err != nil && o.link != "" {
		if fi, statErr := os.Lstat(file); statErr == nil && fi.Mode().IsRegular() {
			_ = os.WriteFile(file, []byte(o.link), 0o644)
		}
	}
	return out, err
}
