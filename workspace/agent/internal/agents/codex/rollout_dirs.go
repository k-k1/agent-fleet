package codex

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// dateDirs remembers what the date directories of the sessions tree list. An id without a rollout
// is searched for on every look (rolloutMemo never remembers a miss), and one search listed every
// date directory: 27 ms of CPU with 147 of them, about 11 times a second (#7430).
//
// A listing is reused only while the directory's inode and modification time are the ones it was
// read at: adding, removing or renaming an entry moves that time, so an absence is still looked up
// every time. A directory changed less than dirSettled before the read is not remembered, because
// two changes in one clock tick leave the same time behind.
type dateDirs struct {
	mu   sync.Mutex
	seen map[string]dirListing
}

type dirListing struct {
	fi    os.FileInfo
	names []string // never changed once stored
}

const dirSettled = 2 * time.Second

var rolloutDirs dateDirs

// rolloutReadDir is the read seam; tests count its calls.
var rolloutReadDir = os.ReadDir

// list returns the names in dir, nil when it is no directory or cannot be read.
func (d *dateDirs) list(dir string) []string {
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		d.keep(dir, nil)
		return nil
	}
	d.mu.Lock()
	have, ok := d.seen[dir]
	d.mu.Unlock()
	if ok && os.SameFile(have.fi, fi) && have.fi.ModTime().Equal(fi.ModTime()) {
		return have.names
	}
	// fi is from before the read: a change during it leaves an older time here and is read again.
	settled := time.Since(fi.ModTime()) >= dirSettled
	ents, err := rolloutReadDir(dir)
	names := make([]string, len(ents))
	for i, e := range ents {
		names[i] = e.Name()
	}
	if err != nil || !settled {
		d.keep(dir, nil)
		return names
	}
	d.keep(dir, &dirListing{fi, names})
	return names
}

func (d *dateDirs) keep(dir string, l *dirListing) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if l == nil {
		delete(d.seen, dir)
		return
	}
	if d.seen == nil {
		d.seen = map[string]dirListing{}
	}
	d.seen[dir] = *l
}

// findRollouts returns root/<Y>/<M>/<D>/rollout-*<id>.jsonl, in name order. Like filepath.Glob it
// passes over a directory it cannot read.
func findRollouts(root, id string) (out []string) {
	dirs := []string{root}
	for range 3 {
		var next []string
		for _, d := range dirs {
			for _, n := range rolloutDirs.list(d) {
				next = append(next, filepath.Join(d, n))
			}
		}
		dirs = next
	}
	for _, d := range dirs {
		for _, n := range rolloutDirs.list(d) {
			if rest, ok := strings.CutPrefix(n, "rollout-"); ok && strings.HasSuffix(rest, id+".jsonl") {
				out = append(out, filepath.Join(d, n))
			}
		}
	}
	return out
}
