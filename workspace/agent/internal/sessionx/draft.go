package sessionx

// A launch from the Assistant's draft (ADR 0159 decision 7).

import (
	"errors"
	"net/http"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// DraftRef names the Assistant's proposal a create was opened from.
type DraftRef = agents.DraftRef

// A Managed queue asks again as the prompt leaves it (agents/draftlapse.go).
func init() {
	agents.DraftHolds = func(message, key string) bool { return draftHolds(&DraftRef{Message: message, Key: key}) == nil }
}

// draftPromptIDPrefix marks the input id of a drafted first prompt outside a project, which counts
// as delivered only once the runtime has it.
const draftPromptIDPrefix = "ad_"

func noteDraftPrompt(name, state string) {
	UpdateSessionMeta(name, func(m *session.Meta) bool {
		if m.InitialPromptState != session.InitialPromptPending && m.InitialPromptState != session.InitialPromptUnknown {
			return false
		}
		m.InitialPromptState = state
		return true
	})
}

// AssistantDraftStarting says whether the draft still holds; the returned function records the
// session it started. Set by the Assistant, which sessionx does not import. Unset, no draft holds.
var AssistantDraftStarting func(message, key string) (started func(session, created string), err error)

// initialGates holds, by session name, what has to hold as its first prompt is typed.
var initialGates sync.Map // name -> func() error

var errDraftLapsed = errors.New("the draft the first prompt was made from has lapsed")

// draftStillHolds is nil for a create that names no draft.
func (c *createRun) draftStillHolds() error { return draftHolds(c.req.AssistantDraft) }

// draftHolds is asked by everything that sends a draft's text: the create, and a later delivery of
// the prompt it stored.
func draftHolds(ref *DraftRef) error {
	if ref == nil {
		return nil
	}
	if AssistantDraftStarting != nil {
		if _, err := AssistantDraftStarting(ref.Message, ref.Key); err == nil {
			return nil
		}
	}
	return errDraftLapsed
}

// checkDraft refuses a create from a draft that has lapsed. It is asked early and again right before
// the launch, because preparing a working copy takes time.
func (c *createRun) checkDraft() bool {
	ref := c.req.AssistantDraft
	if ref == nil {
		return true
	}
	if AssistantDraftStarting != nil {
		if started, err := AssistantDraftStarting(ref.Message, ref.Key); err == nil {
			c.draftStarted = started
			return true
		}
	}
	writeDraftLapsed(c.w)
	return false
}

func writeDraftLapsed(w http.ResponseWriter) {
	httpx.WriteErr(w, http.StatusConflict, "assistant_draft_lapsed", "what this draft was made from has changed; open it again from the Assistant")
}
