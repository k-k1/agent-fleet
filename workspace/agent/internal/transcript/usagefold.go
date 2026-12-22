package transcript

import (
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// UsageFacts reduces a normalized transcript to the overview card's context fill and per-reply
// token spends, with the same arithmetic as the mirror, so a card and its chat draw the same
// numbers. It is the one place both sessionx (a kind read through Transcript()) and a kind that
// parses its own store (agents.AnswerReader) get them from.
//
//   - A reply is the run of assistant turns between two turns a person sent (the Console's
//     groupTurns). Its spend is output SUMMED over the run plus the uncached input and
//     newly-cached tokens of the LAST turn that recorded any — each turn re-states the whole
//     prompt, so summing input would count the context once per tool call.
//   - The context fill is the newest reply's prompt breakdown.
//   - A subagent's sidechain turn is skipped: it reports the subagent's context, not this
//     session's, and the mirror hides it.
//
// A user turn with neither text nor parts is not a person speaking, so it does not split a
// reply. At most maxSpends newest spends are returned.
func UsageFacts(turns []Turn, maxSpends int) (*session.ContextUsage, []int) {
	var ctx *session.ContextUsage
	var spends []int
	var out, in, read, create int
	var model string
	var window int
	inReply := false
	flush := func() {
		if !inReply {
			return
		}
		if n := in + create + out; n > 0 {
			spends = append(spends, n)
		}
		if in+read+create > 0 {
			ctx = &session.ContextUsage{Read: read, Create: create, Fresh: in, Model: model, Window: window}
			if window > 0 {
				ctx.WindowSource = "recorded"
			}
		}
		out, in, read, create, model, window = 0, 0, 0, 0, "", 0
		inReply = false
	}
	for _, t := range turns {
		if t.Sidechain {
			continue
		}
		if t.Role != "assistant" {
			if len(t.Parts) > 0 || strings.TrimSpace(t.Text) != "" {
				flush()
			}
			continue
		}
		inReply = true
		out += t.OutTok
		if t.InTok+t.CacheRead+t.CacheCreate > 0 {
			in, read, create = t.InTok, t.CacheRead, t.CacheCreate
		}
		if model == "" {
			model = t.Model
		}
		if t.CtxWindow > 0 {
			window = t.CtxWindow
		}
	}
	flush()
	if snapshot := LatestContextSnapshot(turns); snapshot != nil {
		ctx = nil
		if !snapshot.Unknown {
			ctx = &session.ContextUsage{Fresh: snapshot.Tokens, Model: snapshot.Model, Window: snapshot.Window, WindowSource: snapshot.WindowSource}
		}
	}
	if len(spends) > maxSpends {
		spends = spends[len(spends)-maxSpends:]
	}
	return ctx, spends
}
