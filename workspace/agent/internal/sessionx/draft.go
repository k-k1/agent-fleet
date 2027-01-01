package sessionx

// A launch from the Assistant's draft (ADR 0159 decision 7).

import (
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
)

// DraftRef names the Assistant's proposal a create was opened from.
type DraftRef struct {
	Message string `json:"message"`
	Key     string `json:"key"`
}

// AssistantDraftStarting says whether the draft still holds; the returned function records the
// session it started. Set by the Assistant, which sessionx does not import. Unset, no draft holds.
var AssistantDraftStarting func(message, key string) (started func(session, created string), err error)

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
	httpx.WriteErr(c.w, http.StatusConflict, "assistant_draft_lapsed", "what this draft was made from has changed; open it again from the Assistant")
	return false
}
