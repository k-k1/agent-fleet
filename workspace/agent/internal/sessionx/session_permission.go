package sessionx

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

var capturePermissionPane = tmuxx.CapturePaneID

// permissionToken identifies the prompt the pending payload describes: the payload file's
// mtime, rewritten by the hook for every new prompt. Legacy cards echo it back so the
// fallback can distinguish a replaced prompt from the one they were drawn for.
func permissionToken(sid string) string {
	at, ok := status.PendingPermissionAt(sid)
	if !ok {
		return ""
	}
	return strconv.FormatInt(at.UnixNano(), 36)
}

// terminalPermissionResponse checks the identity carried by legacy Console and bridge answers.
// The token identifies the hook payload, but Claude's terminal key consumer cannot check that
// token when it handles input. Even a matching payload must fall back to the live terminal.
func terminalPermissionResponse(meta session.Meta, expect string) string {
	sid := session.UUID(meta.Dir, meta.Name)
	st, _ := status.Read(sid)
	token := permissionToken(sid)
	if effectiveModal(sid, st.State) != "permission" || token == "" {
		return "no_permission"
	}
	if expect != token {
		return "permission_changed"
	}
	return "permission_terminal_required"
}

// surfacePermissionPrompt keeps the legacy id consistent with the displayed payload. The token
// is taken before reading that payload, so a replacement cannot give old text a newer id.
func surfacePermissionPrompt(pending map[string]any, sid, before string) {
	if _, ok := pending["pendingPermission"]; !ok {
		return
	}
	if tok := permissionToken(sid); tok != "" && tok == before {
		pending["pendingPermissionId"] = tok
		return
	}
	delete(pending, "pendingPermission")
}

// sweepAnsweredPermission retires a permission prompt that closed without a hook (#3725).
// Claude Code can deny a call by itself (its built-in safety check draws the dialog even under
// bypass permissions, then closes it), and a denied tool fires no PostToolUse. If the turn goes
// on, nothing retires the payload until Stop, and the card keeps live buttons whose answers
// all fail with menu_unreadable.
//
// It runs for the session list too, not only for an open chat: nobody opens the chat of an
// unattended run, and its row would say "waiting for an answer" with nothing to answer.
//
// Retiring a live prompt is the dangerous direction: with the state gone, free text reaches
// the dialog and Enter answers it. So every one of these must hold:
//   - no question or plan payload. AskUserQuestion / ExitPlanMode raise their own permission
//     prompt, which no permtool hook precedes, so its payload carries a stale id; their menu
//     does not parse as a permission dialog either.
//   - the transcript holds the payload call's tool_result, written after the payload. An older
//     result is an earlier call's that needed no prompt.
//   - no other tracked call from before the payload is still open (permissionCallsSettled). The
//     payload's id is the last PreToolUse's, which may be a parallel sibling's. claude's own denial
//     text is no exception: it proves that call was denied, not that it raised this prompt.
//   - a pane captured after the result was read draws the main conversation's input box. A dialog
//     replaces it, one the menu parser cannot read included, and an empty capture is a tmux
//     failure.
//
// Left open: a prompt of a tool with no permtool hook, raised beside a tracked call that finishes
// later, is told apart by the pane alone. A subagent's denied call is never retired here: its
// result is in the subagent's own log. While it is open, or a background call runs, a denied prompt
// beside it stays too: a stale wait is the safe side.
func sweepAnsweredPermission(sid, name string, read func() [][]byte) {
	prompt, ok := status.ReadPermissionPrompt(sid)
	if !ok || prompt.ToolUseID == "" {
		return
	}
	if st, _ := status.Read(sid); st.State != "permission" || st.Rev != prompt.Rev {
		return
	}
	if _, ok := status.ReadPendingQuestion(sid); ok {
		return
	}
	if _, ok := status.ReadPendingPlan(sid); ok {
		return
	}
	lines := read()
	if res, _, found := claude.ToolResultWindow(lines, prompt.ToolUseID); !found || !res.After(prompt.At) {
		return
	}
	if !permissionCallsSettled(sid, prompt.At, lines) {
		return
	}
	pane := capturePermissionPane(tmuxx.SessionPaneID(session.TmuxName(name)))
	if _, up := claude.ParsePermissionMenu(pane); up || !tmuxx.ClaudeMainComposer(pane) {
		return
	}
	status.RetirePermissionIf(sid, prompt)
}

// sweepListedPermission is sweepAnsweredPermission for a list row. While a prompt is up claude
// writes nothing to the log, so the repeated poll stops at a stat.
func sweepListedPermission(m session.Meta) {
	sid := session.UUID(m.Dir, m.Name)
	at, ok := status.PendingPermissionAt(sid)
	if !ok || !claude.TranscriptWrittenSince(sid, at) {
		return
	}
	sweepAnsweredPermission(sid, m.Name, func() [][]byte {
		lines, _, _ := claude.TranscriptPoll(sid)
		return lines
	})
}

// permissionCallsSettled reports whether every tracked call that started before the prompt at
// `at` has ended: by its hook, or by a result in the transcript (a denied call fires no hook).
// An entry that cannot be placed counts as open.
func permissionCallsSettled(sid string, at time.Time, lines [][]byte) bool {
	calls, err := status.ReadToolCallLog(sid)
	if err != nil {
		return false
	}
	for _, c := range calls.InFlight {
		if !c.StartedAt.IsZero() && c.StartedAt.After(at) {
			continue // the turn has moved on to it
		}
		if c.ID == "?" {
			return false
		}
		if _, _, found := claude.ToolResultWindow(lines, c.ID); !found {
			return false
		}
	}
	return true
}

// HandleSessionPermissionRespond classifies replies from older Console cards. Keep the route
// so those clients get a terminal fallback and cannot fall through to the raw /input endpoint.
func HandleSessionPermissionRespond(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	lease, ok := enterSessionGate(w, r, name)
	if !ok {
		return
	}
	defer lease.Release()
	var req struct {
		Choice string `json:"choice"`
		// Expect is the pendingPermissionId the legacy card was drawn for.
		Expect string `json:"expect"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_body", "invalid JSON body")
		return
	}
	switch req.Choice {
	case claude.PermAllow, claude.PermAlways, claude.PermDeny:
	default:
		httpx.WriteErr(w, http.StatusBadRequest, "bad_choice", "choice must be allow, always or deny")
		return
	}
	if req.Expect == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_expect", "expect (the pendingPermissionId) is required")
		return
	}
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	if meta.DriverKind() == session.DriverManaged {
		httpx.WriteErr(w, http.StatusNotImplemented, "permission_unsupported",
			"Managed セッションの承認はカードの許可／拒否で答えてください")
		return
	}
	code := terminalPermissionResponse(meta, req.Expect)
	switch code {
	case "no_permission":
		httpx.WriteErr(w, http.StatusConflict, code, "no pending permission prompt (already handled?)")
	case "permission_changed":
		httpx.WriteErr(w, http.StatusConflict, code, "別の確認に変わりました。ターミナルで内容を確認して回答してください")
	case "permission_terminal_required":
		httpx.WriteErr(w, http.StatusConflict, code, "ターミナルで許可リクエストの内容を確認して回答してください")
	}
}
