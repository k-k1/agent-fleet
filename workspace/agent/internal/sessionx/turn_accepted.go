package sessionx

import "github.com/k-k1/agent-fleet/workspace/agent/internal/agents"

// acceptedTurns remembers the client message ids /turn has handed to a Managed driver. A retry
// after a lost HTTP response must be answered without reaching the handler's "working" write: the
// driver's ledger refuses to run the input again, so no turn would ever clear that state. Kept in
// memory only: after an Agent restart the ledger still stops the second run.
var acceptedTurns agents.RecentIDs
