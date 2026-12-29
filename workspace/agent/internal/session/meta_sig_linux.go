package session

import (
	"io/fs"
	"syscall"
	"time"
)

// metaSig tells one written state of a file from another. The change time is what a writer cannot
// set back, and a rename from a temporary file brings another inode.
type metaSig struct {
	dev, ino     uint64
	size         int64
	mtime, ctime int64
}

func metaSigOf(fi fs.FileInfo) (metaSig, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return metaSig{}, false
	}
	return metaSig{dev: uint64(st.Dev), ino: st.Ino, size: st.Size, mtime: st.Mtim.Nano(), ctime: st.Ctim.Nano()}, true
}

// settled is false for a time ahead of now too: the clock was set back, so nothing says how long ago
// the file was written.
func (s metaSig) settled(now time.Time) bool {
	limit := now.Add(-metaSettled).UnixNano()
	return s.mtime < limit && s.ctime < limit
}
