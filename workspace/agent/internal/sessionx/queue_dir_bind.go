package sessionx

import (
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// A queue names its repository by folder, and the create checks that the folder is one
// (queueDirIsRepository). The CLI is started by path, though: tmux and the Managed runtimes resolve
// it again, so a folder replaced by a link after the check would start the session in the link's
// target, a space of the same name for instance. boundDir ties the two together: it holds the
// directory that was checked, and the launch asks right before the process starts, and again once
// it is up and before the first prompt is sent, whether the path still leads there.

// boundDir is a checked directory, held open. The open handle keeps the inode number from being
// given to a directory made after this one was removed, which os.SameFile could not tell apart.
type boundDir struct {
	dir string // the path it was checked under
	f   *os.File
	fi  os.FileInfo
}

// bindDir opens the directory entry dir names, or answers nil when it is a link, is no directory
// or cannot be looked up or opened. The caller judges the path after binding it and asks at once
// more, so what was judged is what is held.
func bindDir(dir string) *boundDir {
	entry, ok := dirEntry(dir)
	if !ok {
		return nil
	}
	parent, last, ok := splitPhysical(dir)
	if !ok {
		return nil
	}
	// O_PATH, because a directory that may be entered but not read can be started in too.
	f, err := os.OpenFile(filepath.Join(parent, last), unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	// Another directory put there since the entry was read is not the one that was asked for.
	fi, err := f.Stat()
	if err != nil || !os.SameFile(entry, fi) {
		_ = f.Close()
		return nil
	}
	return &boundDir{dir: dir, f: f, fi: fi}
}

// at reports whether dir still names the held directory itself. A link to it is not it: the link
// can be pointed elsewhere.
func (b *boundDir) at(dir string) bool {
	if b == nil {
		return false
	}
	entry, ok := dirEntry(dir)
	return ok && os.SameFile(entry, b.fi)
}

func (b *boundDir) close() {
	if b != nil {
		_ = b.f.Close()
	}
}

// dirEntry reads the directory entry dir names, without following a link in its last element. A
// dir with a trailing "/" or a ".." is split as PlaceOf splits it, so both judge the same entry.
func dirEntry(dir string) (os.FileInfo, bool) {
	parent, last, ok := splitPhysical(dir)
	if !ok {
		return nil, false
	}
	fi, err := os.Lstat(filepath.Join(parent, last))
	if err != nil || !fi.IsDir() {
		return nil, false
	}
	return fi, true
}

// errQueueDirReplaced: the repository a queue's create checked is no longer at its path.
var errQueueDirReplaced = errors.New("the queue's repository was replaced after it was checked")

// queueDirReplaced refuses a queue's launch whose directory is no longer the one that was checked,
// and is nil for every other create.
func (c *createRun) queueDirReplaced() *SpawnRefusal {
	if !c.queueRepo || c.queueDir.at(c.req.Dir) {
		return nil
	}
	log.Printf("queue create %s: %s was replaced after it was checked", c.name, c.req.Dir)
	return &SpawnRefusal{Status: http.StatusBadRequest, Code: "queue_dir_not_repository",
		Message: "the repository was replaced while the session was being started, so it was not started: " + c.req.Dir}
}

// refuseQueueDirReplaced answers the same refusal while the working copy is still being made. left
// is undoWorktree's.
func (c *createRun) refuseQueueDirReplaced(left string) {
	log.Printf("queue create: %s was replaced after it was checked", c.queueDir.dir)
	httpx.WriteErr(c.w, http.StatusBadRequest, "queue_dir_not_repository",
		"the repository was replaced while the session was being started, so it was not started: "+c.queueDir.dir+left)
}

// releaseQueueDir closes the directory this create holds, if any.
func (c *createRun) releaseQueueDir() {
	c.queueDir.close()
	c.queueDir = nil
}
