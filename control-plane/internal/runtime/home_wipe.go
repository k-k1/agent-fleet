// home_wipe.go — removing part of a member's home, done by the adapter that knows where
// the home is.
//
// Only the adapter knows that. docker and native keep the home in a directory on the CP's
// own host; ecs keeps it on EFS and ecs-ec2 on a per-user EBS volume, while the CP task's
// data directory is an empty /tmp. A CP that wiped "<data dir>/home" itself would find
// nothing there on AWS, and removing a path that does not exist succeeds — so the member
// would be told their home was cleaned while every byte of it stayed. An adapter that
// cannot reach its home therefore does not claim these ports, the CP refuses before it
// stops anything, and the Console does not offer the button (runtime.go: a button that
// works on one deployment profile and silently does nothing on another is worse than no
// button).
//
// ecs reaches its EFS home through a one-shot task its stack declares
// (runtime_ecs_home_task.go). It claims the ports by type but answers homePortsReady only
// when the stack declares that task, so an older stack keeps refusing.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// HomeWipe says how much of a member's home a wipe removes.
type HomeWipe string

const (
	// HomeWipeRepos removes ~/repos, the working copies: a member's Recreate.
	HomeWipeRepos HomeWipe = "repos"
	// HomeWipeClean removes everything in the home except the logins, connections and
	// identity (home_keep.go): a member's Clean home.
	HomeWipeClean HomeWipe = "clean"
)

// homeWiper is the member's half. The caller has stopped the workspace, calls WipeHome,
// and starts the workspace again at once, all inside one request behind the ingress idle
// timeout (60 s on the AWS deployment). The contract is "the next start does not see what
// was removed", and an adapter claims the port only if it can keep that promise without
// holding that request past the timeout. docker and native remove it in the call; ecs-ec2
// marks the home and its Start removes it before the task runs, because reaching the home
// can mean waking a slot (runtime_ecs_ec2_home_wipe.go).
type homeWiper interface {
	WipeHome(ctx context.Context, what HomeWipe) error
}

// homeEraser is the administrator's half, the offboarding step: remove everything in the
// home except the keep list (home_keep.go) now, and leave the workspace stopped. "Now" is the contract. The
// member is leaving and nobody will start this workspace again, so a removal that waits
// for the next start never happens. It may take as long as Destroy does.
//
// Copies an adapter keeps outside the home (ecs-ec2's backup snapshots) are not part of
// the home and survive; homeBackupKeeper is how they go.
type homeEraser interface {
	EraseHome(ctx context.Context) error
}

// homeBackupKeeper is claimed by the adapters that keep copies of a home outside it
// (ecs-ec2's periodic snapshots, ADR 0045 decision 17). Clean home leaves them on purpose,
// because a copy that outlives the home is what a backup is for. Deleting them is
// therefore a separate, deliberate step, never a side effect of another action.
type homeBackupKeeper interface {
	HomeBackups(ctx context.Context) (HomeBackups, error)
	// DeleteHomeBackups deletes every copy, including one still being captured, and
	// returns how many it deleted.
	DeleteHomeBackups(ctx context.Context) (int, error)
}

// HomeBackups is what an administrator sees before deleting a member's backups.
type HomeBackups struct {
	// Count includes a copy that is still being captured: it will hold the home once it
	// completes.
	Count int `json:"count"`
	// Newest is when the most recent copy was taken; zero when Count is 0.
	Newest time.Time `json:"newest,omitzero"`
	// HomeExists says the home itself is still there. While it is, the backup schedule
	// goes on taking copies of it, so deleting the backups is not the end of them.
	HomeExists bool `json:"home_exists"`
}

// Which adapter claims which port. The claiming direction is pinned here; the adapters
// that must not claim one are pinned in capabilities_test.go.
var (
	_ homeWiper         = (*dockerRuntime)(nil)
	_ homeWiper         = (*nativeRuntime)(nil)
	_ homeWiper         = (*ecsEC2Runtime)(nil)
	_ homeWipeGate      = (*ecsEC2Runtime)(nil)
	_ homeEraser        = (*dockerRuntime)(nil)
	_ homeEraser        = (*nativeRuntime)(nil)
	_ homeEraser        = (*ecsEC2Runtime)(nil)
	_ homeWiper         = (*kubeRuntime)(nil)
	_ homeEraser        = (*kubeRuntime)(nil)
	_ homeBackupKeeper  = (*ecsEC2Runtime)(nil)
	_ homeWiper         = (*ecsRuntime)(nil)
	_ homeEraser        = (*ecsRuntime)(nil)
	_ homePortsGate     = (*ecsRuntime)(nil)
	_ homeWipeGate      = (*ecsRuntime)(nil)
	_ backgroundWiper   = (*ecsRuntime)(nil)
	_ homeTaskDestroyer = (*ecsRuntime)(nil)
	_ homeTaskDestroyer = (*ecsEC2Runtime)(nil)
)

// homePortsGate is claimed by an adapter whose home ports depend on the deployment, not
// on its type: ecs reaches the home only through the task its stack declares. Without the
// gate a CP on an older stack would offer the buttons and fail every press.
type homePortsGate interface {
	homePortsReady() bool
}

// portsReady is false only where rt's gate says the ports cannot be used here.
func portsReady(rt Runtime) bool {
	g, ok := rt.(homePortsGate)
	return !ok || g.homePortsReady()
}

// backgroundWiper is claimed by an adapter whose member wipe takes minutes (ecs: a Fargate
// task, from cold). The CP cannot hold the member's request for that, behind a 60 s
// ingress idle timeout, so it answers `starting` and finishes stop → wipe → start in the
// background. MarkHomeClearing makes State report `starting` and BootPhase "home: clearing"
// from before the stop until release is called after the start, so the Console never sees
// the stopped workspace in between and offers Start on it.
type backgroundWiper interface {
	MarkHomeClearing() (release func())
}

// HomeWipeInBackground reports whether a member's Recreate and Clean home on rt, and an
// administrator's Clean home, run for minutes and so are finished after the
// request has been answered.
func HomeWipeInBackground(rt Runtime) bool {
	_, ok := rt.(backgroundWiper)
	return ok && portsReady(rt)
}

// homeTaskDestroyer is claimed by an adapter whose Destroy may run the stack's home task to
// remove the member's EFS directories: ecs, and ecs-ec2 through the same library, which
// keeps its home on EBS but the Claude state and the keep-list on EFS (#1536). Separate
// from backgroundWiper because ecs-ec2's own wipe and erase fit in the request; only its
// Destroy waits on a Fargate task.
type homeTaskDestroyer interface {
	DestroyRunsHomeTask() bool
}

// DestroyInBackground reports whether Destroy on rt runs for minutes (a Fargate task from
// cold) and so is finished after the administrator's request has been answered. An adapter
// whose wipes run in the background destroys there as well.
func DestroyInBackground(rt Runtime) bool {
	if HomeWipeInBackground(rt) {
		return true
	}
	d, ok := rt.(homeTaskDestroyer)
	return ok && d.DestroyRunsHomeTask()
}

// QueueHomeWipe marks rt as clearing its home until release is called. A no-op on an
// adapter whose wipe fits in the request.
func QueueHomeWipe(rt Runtime) (release func()) {
	if b, ok := rt.(backgroundWiper); ok {
		return b.MarkHomeClearing()
	}
	return func() {}
}

// ErrHomeTaskInFlight refuses a start or another home operation while a task operating on
// this member's home is still running (ecs). It can be one this CP has lost track of — a
// restart, another replica — which is why it is asked of ECS rather than of memory.
var ErrHomeTaskInFlight = errors.New("an operation on this workspace's home is still running; try again once it has finished")

// ErrHomeWipeUnsupported is returned for an adapter that does not claim the port asked
// for. The CP checks CanWipeHome / CanEraseHome before it stops anything, so reaching this
// error means that check was skipped.
var ErrHomeWipeUnsupported = errors.New("this deployment's runtime cannot reach the workspace home")

// homeWipeGate is claimed by an adapter that can be asked for a member's wipe at a moment
// it cannot honour it — ecs-ec2, whose Start finishes in a background half the handler's
// lease does not cover. The handler asks before it stops anything.
type homeWipeGate interface {
	HomeWipeBlocked(ctx context.Context) error
}

// ErrHomeWipeWhileStarting refuses a member's wipe while a Start of the same workspace is
// still converging in the background.
var ErrHomeWipeWhileStarting = errors.New("the workspace is still starting; try again once it has started")

// HomeWipeBlocked is nil when a member's Recreate or Clean home may proceed on rt now.
func HomeWipeBlocked(ctx context.Context, rt Runtime) error {
	if g, ok := rt.(homeWipeGate); ok {
		return g.HomeWipeBlocked(ctx)
	}
	return nil
}

// CanWipeHome reports whether a member's Recreate and Clean home can run on rt.
func CanWipeHome(rt Runtime) bool {
	_, ok := rt.(homeWiper)
	return ok && portsReady(rt)
}

// WipeHome removes what from a stopped workspace's home, for a member's Recreate or Clean
// home.
func WipeHome(ctx context.Context, rt Runtime, what HomeWipe) error {
	w, ok := rt.(homeWiper)
	if !ok || !portsReady(rt) {
		return ErrHomeWipeUnsupported
	}
	return w.WipeHome(ctx, what)
}

// CanEraseHome reports whether an administrator's Clean home can run on rt.
func CanEraseHome(rt Runtime) bool {
	_, ok := rt.(homeEraser)
	return ok && portsReady(rt)
}

// EraseHome removes everything but the keep list from a stopped workspace's home, for an
// administrator's Clean home.
func EraseHome(ctx context.Context, rt Runtime) error {
	e, ok := rt.(homeEraser)
	if !ok || !portsReady(rt) {
		return ErrHomeWipeUnsupported
	}
	return e.EraseHome(ctx)
}

// HomeBackupsOf lists the copies rt keeps of its home. ok=false on a runtime that keeps
// none, which is every runtime but the EC2 slot pool.
func HomeBackupsOf(ctx context.Context, rt Runtime) (HomeBackups, bool, error) {
	k, ok := rt.(homeBackupKeeper)
	if !ok {
		return HomeBackups{}, false, nil
	}
	b, err := k.HomeBackups(ctx)
	return b, true, err
}

// DeleteHomeBackups deletes the copies rt keeps of its home. ok=false as for HomeBackupsOf.
func DeleteHomeBackups(ctx context.Context, rt Runtime) (int, bool, error) {
	k, ok := rt.(homeBackupKeeper)
	if !ok {
		return 0, false, nil
	}
	n, err := k.DeleteHomeBackups(ctx)
	return n, true, err
}

// HomeOperations is which of the operations above a deployment's adapter performs. The
// Console needs the answer before it offers a button, and every workspace of a deployment
// is built by the same factory, so it is asked once per deployment rather than per member.
type HomeOperations struct {
	Wipe    bool // a member's Recreate and Clean home
	Erase   bool // an administrator's Clean home
	Backups bool // listing and deleting a member's backup copies
	// Background: Wipe and Erase take minutes and finish after the request is answered
	// (HomeWipeInBackground).
	Background bool
	// DestroyBackground: Destroy takes minutes and finishes after the request is answered
	// (DestroyInBackground). True wherever Background is, and on ecs-ec2 as well.
	DestroyBackground bool
}

// HomeOperationsOf answers HomeOperations from a runtime the factory builds for an empty
// workspace. That is safe because every factory's New only assembles a value; none of
// them talks to Docker or AWS.
func HomeOperationsOf(f RuntimeFactory) HomeOperations {
	rt := f.New(Workspace{}, SecretKeys{}, nil)
	_, backups := rt.(homeBackupKeeper)
	return HomeOperations{Wipe: CanWipeHome(rt), Erase: CanEraseHome(rt), Backups: backups,
		Background: HomeWipeInBackground(rt), DestroyBackground: DestroyInBackground(rt)}
}

// wipeLocalHome is the docker and native wipe: both keep the home at <dataDir>/home, the
// container's bind-mount source (native's process HOME). The caller has stopped the
// workspace, so nothing is writing into it while it is removed.
func wipeLocalHome(ctx context.Context, dataDir string, what HomeWipe) error {
	// An empty dataDir would turn "home/repos" into a path relative to the CP's working
	// directory.
	if dataDir == "" {
		return errors.New("workspace has no data directory")
	}
	switch what {
	case HomeWipeRepos:
		return RemoveAllContext(ctx, filepath.Join(dataDir, "home", "repos"))
	case HomeWipeClean:
		return cleanHomeContext(ctx, dataDir)
	}
	return fmt.Errorf("unknown home wipe %q", what)
}

// WipeHome — docker: see wipeLocalHome.
func (d *dockerRuntime) WipeHome(ctx context.Context, what HomeWipe) error {
	return wipeLocalHome(ctx, d.dataDir, what)
}

// EraseHome — docker: the same removal as a member's Clean home, which already happens
// before anything could start the container again.
func (d *dockerRuntime) EraseHome(ctx context.Context) error {
	return wipeLocalHome(ctx, d.dataDir, HomeWipeClean)
}

// WipeHome — native: see wipeLocalHome.
func (n *nativeRuntime) WipeHome(ctx context.Context, what HomeWipe) error {
	return wipeLocalHome(ctx, n.dataDir, what)
}

// EraseHome — native: as docker.
func (n *nativeRuntime) EraseHome(ctx context.Context) error {
	return wipeLocalHome(ctx, n.dataDir, HomeWipeClean)
}
