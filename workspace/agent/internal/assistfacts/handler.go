package assistfacts

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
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

// CollectTimeout bounds one collection, the wait for the one before it included.
const CollectTimeout = 90 * time.Second

func sidOf(m session.Meta) string { return session.UUID(m.Dir, m.Name) }

var agentCollector = New(Reads{
	Now:       time.Now,
	Sessions:  sessionx.SessionRowsChecked,
	Ask:       sessionx.PendingAskOf,
	TurnEnd:   func(m session.Meta) status.TurnEndRead { return status.LatestTurnEndExact(sidOf(m)) },
	TurnStart: func(m session.Meta) string { return status.LastTurnStart(sidOf(m)) },
	Answer:    finalAnswer,
	Conversation: func(m session.Meta) string {
		if r, ok := sessionx.AgentOf(m.Kind).(agents.FinalAnswerReader); ok {
			return r.Conversation(m)
		}
		return ""
	},
	Current:     current,
	SignInEnded: sessionx.SignInEnded,
	LinkReads:   sessionx.PRLinkReads,
	CopyKind:    copyKind,
	Copy:        gitx.CopyFactsOf,
	Servers: func() ([]mcpreg.ServerDef, error) {
		reg, err := mcpreg.LoadChecked()
		return reg.Servers, err
	},
	OAuth:   mcpreg.OAuthStatusOf,
	AWS:     awsx.PendingLogins,
	GCP:     gcpx.PendingLogins,
	Problem: memoryx.ReviewTextProblem,
	Ledger:  NewLedger(),
})

func finalAnswer(m session.Meta) (ans agents.FinalAnswer, read, has bool) {
	r, has := sessionx.AgentOf(m.Kind).(agents.FinalAnswerReader)
	if !has {
		return ans, false, false
	}
	ans, read = r.FinalAnswer(m)
	return ans, read, true
}

func current(m session.Meta) bool {
	now, ok := session.ReadMeta(m.Name)
	return ok && now.CreatedAt == m.CreatedAt && now.Dir == m.Dir && now.Kind == m.Kind && now.DriverKind() == m.DriverKind() &&
		!now.Archived && now.Moving == "" && now.MovedTo == "" && now.RetiredAt == ""
}

func copyKind(dir string) (string, error) {
	for _, k := range []struct{ entry, kind string }{{".git", "git"}, {".svn", "svn"}} {
		_, err := os.Stat(filepath.Join(dir, k.entry))
		if err == nil {
			return k.kind, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	return "", nil
}

// Collect is one collection of the Agent's facts, with extracts only for a caller that will use them.
func Collect(ctx context.Context, extracts bool) (Snapshot, error) {
	return agentCollector.Collect(ctx, extracts)
}

// Handle is GET /assistant/facts. Extracts come only with ?extracts=1, so that a caller for which
// they are switched off never holds them.
func Handle(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), CollectTimeout)
	defer cancel()
	snap, err := agentCollector.Collect(ctx, r.URL.Query().Get("extracts") == "1")
	if err != nil {
		log.Printf("assistant facts: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_facts_failed", "the facts could not be collected")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, snap)
}
