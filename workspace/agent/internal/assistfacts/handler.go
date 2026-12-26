package assistfacts

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/awsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

var agentCollector = New(Reads{
	Now:   time.Now,
	Metas: session.ListMetasChecked,
	Rows:  sessionx.SessionRows,
	Ask:   sessionx.PendingAskOf,
	TurnEnd: func(m session.Meta) status.TurnEndRead {
		return status.LatestTurnEndExact(session.UUID(m.Dir, m.Name))
	},
	Answer: func(m session.Meta) (string, bool) {
		turns, ok := sessionx.SessionTurns(m)
		return finalAnswer(turns), ok
	},
	CopyKind: func(dir string) string {
		if gitx.IsGitRepo(dir) {
			return "git"
		}
		if _, err := os.Stat(filepath.Join(dir, ".svn")); err == nil {
			return "svn"
		}
		return ""
	},
	Copy: gitx.CopyFactsOf,
	Servers: func() ([]mcpreg.ServerDef, error) {
		reg, err := mcpreg.Load()
		return reg.Servers, err
	},
	OAuth:   mcpreg.OAuthStatusOf,
	AWS:     awsx.PendingLogins,
	GCP:     gcpx.PendingLogins,
	Problem: memoryx.ReviewTextProblem,
	Ledger:  NewLedger(),
})

// Handle is GET /assistant/facts. Extracts come only with ?extracts=1, so that a caller for which
// they are switched off never holds them.
func Handle(w http.ResponseWriter, r *http.Request) {
	snap, err := agentCollector.Collect(r.Context(), r.URL.Query().Get("extracts") == "1")
	if err != nil {
		log.Printf("assistant facts: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_facts_failed", "the facts could not be collected")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, snap)
}
