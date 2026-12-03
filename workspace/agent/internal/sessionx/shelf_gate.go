package sessionx

// An archive's shelf mark and the local clean-up that follows it (the held inputs, the pending
// peer spool, the graph row) run with the session's lifecycle gate held, and a restore takes that
// gate exclusively. Without it a restore, and a start right after it, that land between the mark
// and the clean-up have the clean-up applied to the restored session: its held inputs dropped,
// or the graph showing it archived. The Control Plane cancellation of the usage-limit bookings
// stays outside the gate: it can wait out its timeout, and it is built to leave a restore that
// lands meanwhile alone (cancelArchivedResume, cancelShelvedBookings).

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
)

// shelfGateWait bounds how long an archive or a restore waits for the session's gate. Only a
// move, a route switch or the stopped-only archive holds it for long, and each of those is
// bounded itself.
var shelfGateWait = 10 * time.Second

// errCodeSessionArchived refuses a start of a session that is on the shelf: it is restored first.
const errCodeSessionArchived = "session_archived"

// errSessionArchived is a launch refused because the session is on the shelf: /start, and a
// Managed input that would resume a stopped session (resumeManagedAs).
var errSessionArchived = errors.New("the session is archived; restore it before starting it")

// shelvedRestoreGateWait is the whole wait of a working-copy restore for its sessions' gates
// (ShelvedRestoreBudget): it runs under the deletion gate and the cleanup lock, which every other
// delete and lock in the workspace waits behind.
var shelvedRestoreGateWait = 2 * time.Second

// enterForShelf takes name's gate shared for ArchiveSession's mark and clean-up. Shared is
// enough: a restore waits for every lease, and the archive does not wait for an input or a start
// already admitted. When the gate cannot be had (a move or a route switch closed the input, the
// meta cannot be read, or a move held it past the wait) the archive goes ahead without it, as it
// always has: the single archive is never refused for the gate. The answer may be nil, which
// Release accepts.
func enterForShelf(name string) *lifegate.Lease {
	ctx, cancel := context.WithTimeout(context.Background(), shelfGateWait)
	defer cancel()
	l, err := lifegate.Enter(ctx, name)
	if err != nil {
		log.Printf("archive %s: shelved without the lifecycle gate: %v", name, err)
		return nil
	}
	return l
}

// lockForRestore takes name's gate exclusively for a restore, waiting at most shelfGateWait
// within ctx: an archive's mark and clean-up, or an input or start in flight, finish first.
// A gate won after ctx ended is given back, so a restore answered as refused writes nothing
// (lifegate.Lock does not look at ctx when the gate is free). Never call it while holding a
// lease on name.
func lockForRestore(ctx context.Context, name string) (*lifegate.Exclusive, error) {
	ctx, cancel := context.WithTimeout(ctx, shelfGateWait)
	defer cancel()
	x, err := lifegate.Lock(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		x.Unlock()
		return nil, err
	}
	return x, nil
}

// beforeShelfCleanUp is a test seam: it runs once an archive's mark is written, before the
// clean-up, with the gate still held.
var beforeShelfCleanUp func(name string)

// dropShelvedInputs is the local clean-up after an archive's shelf mark, run with the gate held.
// Dropping inputs is irreversible, so it runs only once the mark is written.
func dropShelvedInputs(name string) {
	if beforeShelfCleanUp != nil {
		beforeShelfCleanUp(name)
	}
	agents.DropHeld(name, agents.DropArchived)
	dropPendingPeers(name, "archived")
	fleetgraph.RecordArchived(name, true) // write site ④, part 2: AFTER the death, never before
}

// writeRestoreBusy answers a restore that could not take the session's gate in time.
func writeRestoreBusy(w http.ResponseWriter) {
	httpx.WriteErr(w, http.StatusServiceUnavailable, "restore_busy",
		"the session is busy (being archived, moved or started), so it was not restored; try again")
}
