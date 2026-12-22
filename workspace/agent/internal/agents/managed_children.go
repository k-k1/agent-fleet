package agents

import (
	"context"
	"sync"
)

// Managed children outlive their handles when a stop detaches them. Keep the exit
// signals independently so a working-copy delete can see every child, including a
// detached child from an earlier stop or a generation replaced by Resume.
var managedChildren = struct {
	sync.Mutex
	byName map[string]map[<-chan struct{}]struct{}
}{byName: make(map[string]map[<-chan struct{}]struct{})}

// TrackManagedChild registers a per-session child before launch. Release the
// registration after launch fails or the child has been reaped.
func TrackManagedChild(name string, exited <-chan struct{}) (release func()) {
	managedChildren.Lock()
	if managedChildren.byName[name] == nil {
		managedChildren.byName[name] = make(map[<-chan struct{}]struct{})
	}
	managedChildren.byName[name][exited] = struct{}{}
	managedChildren.Unlock()
	return func() {
		managedChildren.Lock()
		delete(managedChildren.byName[name], exited)
		if len(managedChildren.byName[name]) == 0 {
			delete(managedChildren.byName, name)
		}
		managedChildren.Unlock()
	}
}

// managedChildRunning returns the exit signal of any child still running. A closed
// signal may still be registered while the watcher finishes its bookkeeping.
func managedChildRunning(name string) <-chan struct{} {
	managedChildren.Lock()
	defer managedChildren.Unlock()
	return managedChildRunningLocked(name)
}

func managedChildRunningLocked(name string) <-chan struct{} {
	for exited := range managedChildren.byName[name] {
		select {
		case <-exited:
		default:
			return exited
		}
	}
	return nil
}

// ManagedChildRunning reports whether any per-session Managed child still needs
// to exit, independently of the session's displayed liveness.
func ManagedChildRunning(name string) bool { return managedChildRunning(name) != nil }

// ManagedChildMayBeRunning is the nonblocking form for display snapshots.
// Registry contention means the caller cannot confirm that all writers exited.
func ManagedChildMayBeRunning(name string) bool {
	if !managedChildren.TryLock() {
		return true
	}
	defer managedChildren.Unlock()
	return managedChildRunningLocked(name) != nil
}

// WaitManagedChildren waits for the children of name to exit. The caller must
// hold the working-copy delete mark so a new launch cannot race the last check.
func WaitManagedChildren(ctx context.Context, name string) error {
	for exited := managedChildRunning(name); exited != nil; exited = managedChildRunning(name) {
		select {
		case <-exited:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
