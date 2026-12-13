package memoryx

import (
	"os"
	"path/filepath"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
	"golang.org/x/sys/unix"
)

// agentMemOpenImportSpace checks the marker through the same handle Muse will read from.
// Discovery does not repair markers or follow a symlink in place of a space or its marker.
func agentMemOpenImportSpace(root *os.File, folder string) (*os.File, bool) {
	if !spacex.ValidFolder(folder) || !agentMemCleanText(folder) {
		return nil, false
	}
	fd, err := unix.Openat(int(root.Fd()), folder, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, false
	}
	var marker unix.Stat_t
	if err := unix.Fstatat(fd, spacex.MarkerFile, &marker, unix.AT_SYMLINK_NOFOLLOW); err != nil || marker.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, false
	}
	return os.NewFile(uintptr(fd), folder), true
}

// agentMemEachImportSpace visits direct children of the member's spaces root. The member may
// relocate the root with a symlink, so native stores can be keyed by either spelling of a path.
func agentMemEachImportSpace(visit func(folder string, paths []string)) {
	path := spacex.Root()
	root, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return
	}
	defer root.Close()
	ents, err := root.ReadDir(-1)
	if err != nil {
		return
	}
	real, _ := filepath.EvalSymlinks(path)
	if real != "" && real != path {
		pinned, pinErr := root.Stat()
		resolved, statErr := os.Stat(real)
		if pinErr != nil || statErr != nil || !os.SameFile(pinned, resolved) {
			return
		}
	}
	for _, d := range ents {
		if !d.IsDir() {
			continue
		}
		space, ok := agentMemOpenImportSpace(root, d.Name())
		if !ok {
			continue
		}
		space.Close()
		paths := []string{filepath.Join(path, d.Name())}
		if real != "" && real != path {
			paths = append(paths, filepath.Join(real, d.Name()))
		}
		visit(d.Name(), paths)
	}
}
