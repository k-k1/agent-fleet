package gitx

// Keeping git on one directory's own repository. git walks up from a folder whose .git is missing
// or broken and acts on whatever repository encloses it (~/repos can be one), and a check made
// beforehand leaves a gap. A discovery ceiling closes it, not --git-dir: an explicit git dir also
// skips git's safe.directory ownership check.

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

var ownRepoPins = struct {
	sync.Mutex
	held map[string]int
}{held: map[string]int{}}

// PinOwnRepo keeps every git that Cmd and CmdContext build for dir on dir's own repository until
// release is called. It is for an operation that runs many commands at a base clone, any of which
// may come after the clone's .git is gone. dir is matched as spelled, and must not be empty.
// Holders stack, and another caller's git at dir is kept the same way meanwhile, which is never
// wrong for a repository's home.
func PinOwnRepo(dir string) (release func()) {
	ownRepoPins.Lock()
	defer ownRepoPins.Unlock()
	ownRepoPins.held[dir]++
	return sync.OnceFunc(func() {
		ownRepoPins.Lock()
		defer ownRepoPins.Unlock()
		if ownRepoPins.held[dir]--; ownRepoPins.held[dir] <= 0 {
			delete(ownRepoPins.held, dir)
		}
	})
}

func ownRepoPinned(dir string) bool {
	ownRepoPins.Lock()
	defer ownRepoPins.Unlock()
	return ownRepoPins.held[dir] > 0
}

// ownRepoCmd is CmdContext kept to dir's own repository. When that cannot be arranged the command
// fails to start, rather than run without it.
func ownRepoCmd(ctx context.Context, dir string, args ...string) *exec.Cmd {
	// git looks for the ceiling above its physical cwd, which for a link is the target's,
	// and ignores a relative one. Links first: Abs would cancel a ".." against a link's name.
	real, err := filepath.EvalSymlinks(dir)
	if err == nil {
		real, err = filepath.Abs(real)
	}
	ceiling := filepath.Dir(real)
	// The ceiling variable is a list with no escape for its separator, so such a parent cannot
	// be written and nothing is run. Do not name it some other way: a descriptor, a temporary
	// link and /proc/self/cwd each leave a case where git drops the ceiling or a hook, which
	// inherits it, breaks.
	if err == nil && strings.ContainsRune(ceiling, filepath.ListSeparator) {
		err = fmt.Errorf("cannot keep git to %s: the path above it holds %q", real, filepath.ListSeparator)
	}
	if err != nil {
		cmd := plainCmd(ctx, dir, args...)
		cmd.Err = err
		return cmd
	}
	cmd := plainCmd(ctx, real, args...)
	// Either of these would name a repository in place of the one found from dir.
	cmd.Env = slices.DeleteFunc(cmd.Env, func(kv string) bool {
		return strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_COMMON_DIR=")
	})
	cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+ceiling)
	return cmd
}
