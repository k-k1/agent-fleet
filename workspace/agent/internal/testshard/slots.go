package testshard

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// hostSlots is how many extra children all runs on one host may have together. Several sessions
// share a workspace, and with four children to every run three of them put a dozen test processes
// on a host with four cores.
const hostSlots = 3

// slotPoll is how often a worker without a slot looks again.
const slotPoll = 200 * time.Millisecond

// slots hands out the right to run an extra child, as locks on files every run on the host shares.
// A lock belongs to the open file, so a run that is killed gives its slots back.
//
// A run's first worker never asks for one: each run goes on, whatever the others do.
type slots struct{ dir string }

// slotsDirEnv names another directory for the locks and turns the slots on whatever else is set; the
// runner's own tests use it.
const slotsDirEnv = "AF_TEST_SHARD_SLOTS_DIR"

// hostSlotsFor returns the slots a run has to use, nil for none: a count the user chose is meant as
// it is, and a CI runner is one run's own machine.
func hostSlotsFor(dir, shards, ci string) *slots {
	if dir != "" {
		return &slots{dir}
	}
	if shards != "" || ci != "" {
		return nil
	}
	// Not os.TempDir: a session may have a TMPDIR of its own, and the runs would not meet.
	dir = filepath.Join("/tmp", "af-test-shards-"+strconv.Itoa(os.Getuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	return &slots{dir}
}

// try takes a free slot and returns the func that gives it back, or nil when all are taken. When
// the lock files cannot be used it lets the child run: a broken /tmp must not stop the tests.
func (s *slots) try() (release func()) {
	if s == nil {
		return func() {}
	}
	for i := range hostSlots {
		f, err := os.OpenFile(filepath.Join(s.dir, fmt.Sprintf("slot-%d", i)), os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return func() {}
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return func() { _ = f.Close() }
		}
		_ = f.Close()
	}
	return nil
}
