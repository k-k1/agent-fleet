package main

// Only the ui-prefs accessors that depend on main's own feature code (chatProviders /
// defaultAutoTurns / modelHidden / materializeMCPAll / agentOf), plus the HTTP handlers, live
// here. Reading and writing the prefs themselves, and every accessor that depends on nothing,
// call internal/uiprefs directly.

import (
	"encoding/json"
	"errors"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/muse"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/settingsbackup"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

// skipPermissionsPref is the per-kind default for "skip the permission prompt" (Settings >
// Agents > each card, ui-prefs agentLaunchDefaults[<kind>].skipPermissions — docs/log/76).
// ok=false means "no setting for that kind"; the default value itself belongs to
// agents.SkipPermissions (true, as before).
//
// Read in-process rather than over HTTP so the same default applies to the launch paths that
// are not the Console — MCP's create_session, scheduled execution, restarting a stopped
// session, fork/recreate. Resolving it on the Console side alone produces "I turned it off in
// the settings, yet the session the schedule started runs with bypass".
func skipPermissionsPref(kind string) (bool, bool) {
	k := sessionx.NormalizeKind(kind)
	// Kinds whose pending approvals cannot be answered from the Console (codex / opencode) are
	// not eligible for the choice. Even if an old or corrupt prefs file wrote false for such a
	// kind, drop it here and launch with bypass as before — reliably better than wedging on an
	// approval dialog nobody can answer.
	if !sessionx.AgentOf(k).Caps().PermissionChoice {
		return false, false
	}
	defs, ok := uiprefs.Read()["agentLaunchDefaults"].(map[string]any)
	if !ok {
		return false, false
	}
	row, ok := defs[k].(map[string]any)
	if !ok {
		return false, false
	}
	v, ok := row["skipPermissions"].(bool)
	return v, ok
}

// internal/agents does not read main's settings files itself, so this is handed over as a hook,
// the same way opencode.UsagePref and mcpreg.PeerMessagingEnabled are.
func init() {
	agents.SkipPermissionsPref = skipPermissionsPref
	codex.RememberLaunchDefaults = func() bool {
		v, ok := uiprefs.Read()["codexRememberDefaults"].(bool)
		return !ok || v
	}
	muse.ModelHidden = func(id string) bool { return sessionx.ModelHidden(session.KindMuse, id) }
}

// agentOrderPref normalizes a stored priority list into a TOTAL order: unknown kinds
// and dupes are dropped, and kinds missing from the stored list are appended in the
// built-in default order — so a partial or stale list (e.g. written before a new
// backend existed) still ranks every backend. Read live per call (like
// chatOutputLanguage) so a change applies to the next conversation / one-shot without
// a restart.
//
// keys is a first-wins fallback chain (new key → old key). It is a chain rather than a single
// list so that, once chat and AI-assist generation got separate priorities (docs/log/84), the
// assist side still inherits from a prefs file that only has the old single list.
func agentOrderPref(keys ...string) []string {
	prefs := uiprefs.Read()
	out := make([]string, 0, len(chatx.DefaultHeadlessOrder))
	seen := map[string]bool{}
	add := func(k string) {
		if _, ok := chatx.ChatProviders[k]; ok && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	stored := false
	for _, key := range keys {
		raw, ok := prefs[key].([]any)
		if !ok {
			continue
		}
		for _, v := range raw {
			if s, ok := v.(string); ok {
				add(s)
			}
		}
		stored = true
		break
	}
	if !stored {
		// legacy pin ("auto" is not a kind, so it falls through to the default)
		if pin, _ := prefs["assistantAgent"].(string); pin != "" {
			add(pin)
		}
	}
	for _, k := range chatx.DefaultHeadlessOrder {
		add(k)
	}
	return out
}

// assistantAgentOrderPref is the priority for assistant-CHAT conversations
// (the AssistantTab reordering UI, ui-prefs assistantAgentOrder).
func assistantAgentOrderPref() []string { return agentOrderPref("assistantAgentOrder") }

// aiAssistOrderPref is the priority for the AI-assist one-shots — titles, branch
// names, reply chips, edit suggestions, plan updates (Settings > AI assist, ui-prefs
// aiAssistOrder). Separate from the chat because the two want opposite things: the
// chat wants the strongest CLI, these run constantly and want the cheapest that
// works. Falls back to assistantAgentOrder, which is where both used to live.
func aiAssistOrderPref() []string { return agentOrderPref("aiAssistOrder", "assistantAgentOrder") }

// assistantModelPref returns a per-backend model selected in AssistantTab. The
// boolean distinguishes a missing (pre-feature) map from an explicit empty value:
// empty means "let this CLI choose its default", while missing keeps the historical
// backend-specific defaults.
func assistantModelPref(key, kind string) (string, bool) {
	raw, ok := uiprefs.Read()[key].(map[string]any)
	if !ok {
		return "", false
	}
	v, ok := raw[kind].(string)
	if !ok {
		return "", false
	}
	// A value hidden by "models not to use" is never adopted, even if it is still in the prefs
	// (model_deny.go). Dropping it to "unset" makes the caller fall back to the recommended
	// model or the CLI default. "recommended" is a sentinel rather than a real model id, so it
	// passes through untouched.
	if v != chatx.AssistantRecommendedModel && sessionx.ModelHidden(kind, v) {
		return "", false
	}
	return v, true
}

func assistantChatModelPref(kind string) (string, bool) {
	return assistantModelPref("assistantModels", kind)
}

// aiShortModelPref / aiProseModelPref split the AI-assist model in two by purpose
// (Settings > AI assist, docs/log/84): short is for short labels (titles, branch names, reply
// suggestions), prose is for text a person reads and adopts (file edit suggestions, plan
// updates).
//
// BOTH inherit from the old assistantUtilityModels key, which covered the two at once and,
// under a name that only spoke of titles and suggestions, also replaced the prose-side default
// (sonnet class). Inheriting it on both sides is what carries the pre-split behaviour over
// unchanged; the point of the split is that the two can now move independently.
func aiShortModelPref(kind string) (string, bool) {
	return aiModelPref("aiShortModels", kind)
}

func aiProseModelPref(kind string) (string, bool) {
	return aiModelPref("aiProseModels", kind)
}

// A kind with no usable entry reads as "recommended", mirroring the Console (settings.ts's
// migrateAiAssistPrefs + fillRecommendedModelMaps): the legacy map stands in only when the new
// key is absent altogether — the Console copies it over whole then — and a kind missing from
// whichever map applies, or hidden there, is "recommended", which is what the settings row
// shows for it. Before this a missing entry was a third state the screen could not name: the
// row said the CLI default while the one-shot ran a per-kind historical default or
// AF_TITLE_MODEL_* (#972 review, round 3).
func aiModelPref(key, kind string) (string, bool) {
	prefs := uiprefs.Read()
	src := key
	if _, ok := prefs[key].(map[string]any); !ok {
		if _, legacy := prefs["assistantUtilityModels"].(map[string]any); legacy {
			src = "assistantUtilityModels"
		}
	}
	if v, ok := assistantModelPref(src, kind); ok {
		return v, true
	}
	return chatx.AssistantRecommendedModel, true
}

// aiFeatureAgentPref is the per-feature agent pin (Settings > AI assist, docs/log/103 decision
// 1, ui-prefs aiFeatureAgents[feature]). "" ⇒ no pin — the caller falls through to the shared
// priority order (aiAssistOrderPref). Unlike a model, an agent kind has no hidden-models list
// to filter against.
func aiFeatureAgentPref(feature string) string {
	raw, ok := uiprefs.Read()["aiFeatureAgents"].(map[string]any)
	if !ok {
		return ""
	}
	v, _ := raw[feature].(string)
	return v
}

// aiFeatureModelPref is the per-feature, per-backend model override (Settings > AI assist,
// docs/log/103 decision 4, ui-prefs aiFeatureModels[feature][kind]). Same (value, ok) contract
// and the same hidden-models filtering as assistantModelPref: a model excluded by "models not
// to use" falls back to unset rather than being adopted anyway.
func aiFeatureModelPref(feature, kind string) (string, bool) {
	raw, ok := uiprefs.Read()["aiFeatureModels"].(map[string]any)
	if !ok {
		return "", false
	}
	byKind, ok := raw[feature].(map[string]any)
	if !ok {
		return "", false
	}
	v, ok := byKind[kind].(string)
	if !ok {
		return "", false
	}
	if v != chatx.AssistantRecommendedModel && sessionx.ModelHidden(kind, v) {
		return "", false
	}
	return v, true
}

// chatAutoTurnLimit is the per-conversation ceiling on unattended auto turns
// (docs/log/30, Settings > Assistant, "auto-reply limit"). Missing/invalid ⇒
// defaultAutoTurns; always clamped to [1, maxAutoTurnLimit] — there is no
// unlimited mode, the clamp is the runaway stop.
func chatAutoTurnLimit() int {
	v, ok := uiprefs.Read()["assistantAutoTurnLimit"].(float64)
	if !ok {
		return chatx.DefaultAutoTurns
	}
	n := int(v)
	if n < 1 {
		return 1
	}
	if n > chatx.MaxAutoTurnLimit {
		return chatx.MaxAutoTurnLimit
	}
	return n
}

// chatAutoTurnModel is the dedicated model for the operator's automatic turns
// (Settings > Assistant, "auto-reply model"). Empty = keep the conversation's model. Checking
// and summarising a report is routine work, so it can be moved to a light model (haiku and
// the like) — auto turns outnumber user turns (measured: 121 vs 107 over 5 days), so the unit
// price here goes straight to the bill. Applies to claude conversations only (codex/opencode
// read c.Model directly and have no override point — gated in runReportAutoTurn).
func chatAutoTurnModel() string {
	v, _ := uiprefs.Read()["assistantAutoTurnModel"].(string)
	// A claude-only setting, so it is judged against claude's hidden-model list. Hidden ⇒ empty,
	// i.e. keep the conversation's model (model_deny.go).
	return sessionx.VisibleModel(session.KindClaude, strings.TrimSpace(v))
}

// memoryConsolidationNeedsMark says whether replacing `before` with `after` switches the memory
// consolidator on (memoryConsolidation, ADR 0130): it sends memory text to a model and spends
// tokens unattended, so turning it on is the member's decision and not a session's. Only a boolean
// true is on, the reading uiprefs.MemoryConsolidation applies. Turning it off needs nothing.
func memoryConsolidationNeedsMark(before, after map[string]any) bool {
	on := func(m map[string]any) bool { b, _ := m["memoryConsolidation"].(bool); return b }
	return on(after) && !on(before)
}

// memoryLintScheduleNeedsMark says whether replacing `before` with `after` switches the scheduled
// lint --apply on (memoryLintSchedule, ADR 0130 decision 5): it publishes commits into the memory
// store unattended, so turning it on is the member's decision and not a session's. Only a boolean
// true is on, the reading uiprefs.MemoryLintSchedule applies. Turning it off needs nothing.
func memoryLintScheduleNeedsMark(before, after map[string]any) bool {
	on := func(m map[string]any) bool { b, _ := m["memoryLintSchedule"].(bool); return b }
	return on(after) && !on(before)
}

// agentSkillCurationNeedsMark says whether replacing `before` with `after` switches the skill
// curator on (agentSkillCuration, #1562): it moves skill directories unattended, so turning it on
// is the member's decision and not a session's. Only a boolean true is on, the reading
// uiprefs.AgentSkillCuration applies. Turning it off needs nothing.
func agentSkillCurationNeedsMark(before, after map[string]any) bool {
	on := func(m map[string]any) bool { b, _ := m["agentSkillCuration"].(bool); return b }
	return on(after) && !on(before)
}

// museContributorNeedsMark says whether replacing `before` with `after` switches Muse Code's
// contributor mode on (museContributorMode, #2535). Only a boolean true is on, the reading
// uiprefs.MuseContributorMode applies, so a write of any other value cannot slip past as "not on".
func museContributorNeedsMark(before, after map[string]any) bool {
	on := func(m map[string]any) bool { b, _ := m["museContributorMode"].(bool); return b }
	return on(after) && !on(before)
}

// retiredPrefKeys are ui-prefs keys of removed features.
var retiredPrefKeys = []string{"memoryReview", "memoryReviewAuto"}

// With ?strict=1 a file that cannot be read is an error rather than no preferences, for the reads a
// download and a comparison are made from.
func handleGetUIPrefs(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("strict") != "" {
		prefs, err := settingsbackup.ReadStored()
		if err != nil {
			httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", "the preferences could not be read")
			return
		}
		answerPrefs(w, prefs, nil)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, uiprefs.Read())
}

// handlePutUIPrefs refuses the save of the whole preferences: it compares nothing, so a page opened
// before the Console saved by edit would undo what was changed elsewhere since (ADR 0160 decision 3).
// Such a page shows a failed save as "could not be saved". The route stays registered, and the Control
// Plane goes on relaying it: a Console reads a missing edit route as an older Agent, which it saves to
// this way.
func handlePutUIPrefs(w http.ResponseWriter, r *http.Request) {
	httpx.WriteErr(w, http.StatusGone, "reload_required", "this page is older than the workspace: reload it to save settings")
}

func answerPrefs(w http.ResponseWriter, prefs map[string]any, err error) {
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, prefs)
}

// handleEditUIPrefs changes only the places the request names, and only while each still holds the
// value the member saw (ADR 0160 decision 3). It answers the whole preferences as they are now, so
// that the sender's next edit starts from them. Values are not checked against the settings list:
// the Console comes with the Control Plane and can be newer than this Agent, and a refusal of a
// value only it knows would leave that setting unsaved until the workspace restarts.
func handleEditUIPrefs(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, uiprefs.MaxEditBytes+1))
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "read failed")
		return
	}
	if len(body) > uiprefs.MaxEditBytes {
		httpx.WriteErr(w, http.StatusRequestEntityTooLarge, "too_large", "prefs too large")
		return
	}
	var req struct {
		Changes []uiprefs.Change `json:"changes"`
	}
	if json.Unmarshal(body, &req) != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_json", "body must be a JSON object with changes")
		return
	}
	next, err := editPrefsLocked(w, r, body, req.Changes)
	if next == nil && err == nil {
		return // refused, and answered
	}
	answerPrefs(w, next, err)
}

// editPrefsLocked carries out handleEditUIPrefs's edit under the write lock and returns the new
// preferences, or nil and nil when it has answered a refusal (a short one: it fits the response
// buffer, so it is sent after the lock is released).
func editPrefsLocked(w http.ResponseWriter, r *http.Request, body []byte, changes []uiprefs.Change) (map[string]any, error) {
	defer settingsbackup.Serialize()()
	defer uiprefs.Lock()()
	prev, broken, err := uiprefs.ReadForWrite()
	if err != nil {
		log.Printf("ui-prefs: cannot read the preferences for an edit: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", "the preferences could not be read")
		return nil, nil
	}
	next, err := uiprefs.Apply(prev, changes)
	var conflict *uiprefs.ConflictError
	if errors.As(err, &conflict) {
		httpx.WriteErr(w, http.StatusConflict, "prefs_conflict", "the preferences were changed since they were read")
		return nil, nil
	}
	var out []byte
	if err == nil {
		for _, k := range retiredPrefKeys {
			delete(next, k) // nothing reads them any more, and a stale Console may still send them
		}
		out, err = uiprefs.Encode(next)
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "the changes are not valid")
		return nil, nil
	}
	if len(out) > uiprefs.MaxBytes {
		httpx.WriteErr(w, http.StatusRequestEntityTooLarge, "too_large", "prefs too large")
		return nil, nil
	}
	if prefsNeedMark(prev, next) && !memberorigin.RequireBody(w, r, body) {
		return nil, nil
	}
	done := settingsbackup.BeforePrefs(prev, broken, next)
	var kept *uiprefs.Kept
	if broken != nil {
		// Nothing else holds these bytes: without a copy of them there is no save.
		if kept, err = uiprefs.Keep(uiprefs.BrokenPath(), broken); err != nil {
			return nil, err
		}
	}
	if err := storePrefs(prev, next, out); err != nil {
		if kept != nil {
			kept.Drop()
		}
		return nil, err
	}
	if kept != nil {
		log.Printf("ui-prefs: the preferences were not JSON (copy kept at %s)", kept.Commit())
	}
	done()
	return next, nil
}

// prefsNeedMark says whether replacing prev with next takes a decision that is the member's and not
// a session's. AGENT_TOKEN, which every session's shell holds, can call the routes that write
// preferences, so such a write needs the Control Plane's mark (ADR 0113), which the CP puts on every
// one it relays: Muse Code's contributor mode (on, the vendor may use the member's conversations to
// improve its product), the memory consolidator (memoryConsolidation, ADR 0130: on, it sends memory
// text to a model and spends tokens unattended), the scheduled lint (memoryLintSchedule: on, it
// publishes commits into the memory store unattended) and the skill curator.
// The mark is not asked for on every write: an Agent refuses marks for the first seconds of its life
// (memberorigin's restart fence), and no setting could be saved in that time.
// It guards the routes, not ui-prefs.json: a session that can write the file can set the same
// switches without it (07-security §7.5.1, Limits).
func prefsNeedMark(prev, next map[string]any) bool {
	return museContributorNeedsMark(prev, next) || memoryConsolidationNeedsMark(prev, next) ||
		memoryLintScheduleNeedsMark(prev, next) || agentSkillCurationNeedsMark(prev, next)
}

// maxRestoreBytes bounds a restore: what an edit of the preferences may send, and the instructions
// before and after.
const maxRestoreBytes = uiprefs.MaxEditBytes + 4*userinstr.MaxBytes

// restoreWire is the POST /settings-restore response. A write that failed part way answers with it
// too, so that the member knows what stands.
type restoreWire struct {
	Error *restoreError `json:"error,omitempty"`
	// Made names the copy made before the write; empty when nothing a copy holds changed.
	Made string `json:"made,omitempty"`
	// Restored and NotRestored name the parts of the request, "preferences" and "instructions".
	Restored    []string `json:"restored"`
	NotRestored []string `json:"not_restored"`
}

type restoreError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// storeRestored is storePrefs, replaced by a test that needs it to fail after the instructions.
var storeRestored = storePrefs

// handleSettingsRestore writes what the member ticked on the restore and import screen (ADR 0160
// decisions 3 and 9): the preferences and the instructions, each change with the value the screen
// showed. The route is behind memberorigin.Require and holds its own rules: every place and value
// is checked against the list, and the copy of what is replaced is made under the same lock as the
// write. One refusal writes nothing.
func handleSettingsRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Prefs        []uiprefs.Change   `json:"prefs"`
		Instructions *userinstr.Changes `json:"instructions"`
		Confirmed    []string           `json:"confirmed"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRestoreBytes))
	if dec.Decode(&req) != nil || len(req.Prefs) == 0 && req.Instructions == nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "the changes are not valid")
		return
	}
	if c := req.Instructions; c != nil {
		for kind := range c.Targets {
			if _, ok := instrOpsOf(kind); !ok {
				httpx.WriteErr(w, http.StatusBadRequest, "not_restorable", "instructions are not delivered to "+kind)
				return
			}
		}
	}
	settingsbackup.Normalize(req.Prefs)
	local := settingsbackup.Local{RoutesOf: sessionx.RoutesOf, Catalog: opencode.CatalogPref}
	switch err := settingsbackup.CheckRestore(req.Prefs, req.Instructions, req.Confirmed, local); {
	case errors.Is(err, settingsbackup.ErrUnconfirmed):
		httpx.WriteErr(w, http.StatusBadRequest, "needs_confirmation", err.Error())
		return
	case err != nil:
		httpx.WriteErr(w, http.StatusBadRequest, "not_restorable", err.Error())
		return
	}
	defer settingsbackup.Serialize()()
	defer uiprefs.Lock()()
	prev, broken, err := uiprefs.ReadForWrite()
	if err != nil || broken != nil {
		log.Printf("settings restore: cannot read the preferences: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", "the preferences could not be read")
		return
	}
	next, out := prev, []byte(nil)
	if len(req.Prefs) > 0 {
		next, err = uiprefs.Apply(prev, req.Prefs)
		var conflict *uiprefs.ConflictError
		if errors.As(err, &conflict) {
			httpx.WriteErr(w, http.StatusConflict, "prefs_conflict", "the preferences were changed since they were read")
			return
		}
		if err == nil {
			out, err = uiprefs.Encode(next)
		}
		if err != nil {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "the changes are not valid")
			return
		}
		if !effortsFit(req.Prefs, next) {
			httpx.WriteErr(w, http.StatusBadRequest, "not_restorable", "the model does not take that effort")
			return
		}
		if len(out) > uiprefs.MaxBytes {
			httpx.WriteErr(w, http.StatusRequestEntityTooLarge, "too_large", "prefs too large")
			return
		}
	}
	made, ok := restoreLocked(w, prev, next, req.Instructions)
	if !ok {
		return
	}
	res := restoreWire{Made: made, Restored: []string{}, NotRestored: []string{}}
	if req.Instructions != nil {
		res.Restored = append(res.Restored, "instructions")
	}
	if out != nil {
		// The preferences are still as the request saw them: asking again without the
		// instructions, as the screen's fresh differences do, finishes the job.
		if err := storeRestored(prev, next, out); err != nil {
			log.Printf("settings restore: the preferences were not written: %v", err)
			res.NotRestored = append(res.NotRestored, "preferences")
			res.Error = &restoreError{Code: "write_failed", Message: "the preferences could not be written"}
			if req.Instructions != nil {
				res.Error.Code = "restore_incomplete"
			}
			httpx.WriteJSON(w, http.StatusInternalServerError, res)
			return
		}
		res.Restored = append(res.Restored, "preferences")
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

// restoreLocked checks the instructions, makes the copy and writes the instructions, in that order:
// their write can still refuse, and then the preferences are not written either. The caller holds
// settingsbackup.Serialize and uiprefs.Lock; false means the refusal is answered.
func restoreLocked(w http.ResponseWriter, prev, next map[string]any, c *userinstr.Changes) (made string, ok bool) {
	instrMu.Lock()
	defer instrMu.Unlock()
	var old, after userinstr.State
	var err, unread error
	if c != nil {
		if old, after, err = userinstr.Check(*c); err != nil {
			writeInstructionsErr(w, err)
			return "", false
		}
		// An edit takes a value that is already the wanted one; a restore writes only onto what the
		// screen showed, so that one stale value refuses all of it.
		if !sawAll(*c, old) {
			writeInstructionsErr(w, userinstr.ErrConflict)
			return "", false
		}
	} else {
		old, unread = userinstr.Read()
		after = old
	}
	before := settingsbackup.State{Prefs: prev, Instructions: old, Err: unread}
	will := before
	will.Prefs, will.Instructions = next, after
	changes := settingsbackup.Differs(before, will)
	if changes && !settingsbackup.Preserves(before, will) {
		httpx.WriteErr(w, http.StatusBadRequest, "not_preserved", "a value the copy would leave out cannot be replaced")
		return "", false
	}
	if changes {
		if made, err = settingsbackup.Before(settingsbackup.ReasonRestore, before); err != nil {
			httpx.WriteErr(w, http.StatusInternalServerError, "backup_failed", "no copy of the settings could be made")
			return "", false
		}
	}
	if c != nil && !writeInstructionsLocked(w, *c) {
		return "", false
	}
	if changes {
		settingsbackup.Changed()
	}
	return made, true
}

// effortsFit holds a restore that touches an agent's default model or effort to a pair that agent
// takes, where it has a list of its own to say so.
func effortsFit(changes []uiprefs.Change, next map[string]any) bool {
	all, _ := next["agentLaunchDefaults"].(map[string]any)
	for _, c := range changes {
		if len(c.Path) != 3 || c.Path[0] != "agentLaunchDefaults" || c.Path[2] != "model" && c.Path[2] != "effort" {
			continue
		}
		a, _ := sessionx.RegisteredAgent(c.Path[1])
		list, ok := a.(agents.EffortLister)
		if !ok {
			continue
		}
		row, _ := all[c.Path[1]].(map[string]any)
		model, _ := row["model"].(string)
		effort, _ := row["effort"].(string)
		if effort != "" && !slices.Contains(list.EffortsFor(model), effort) {
			return false
		}
	}
	return true
}

// sawAll reports whether every value c says it saw is the one in s.
func sawAll(c userinstr.Changes, s userinstr.State) bool {
	if c.Text != nil && string([]rune(s.Text)) != *c.Text.Was {
		return false
	}
	if c.Enabled != nil && s.Enabled() != *c.Enabled.Was {
		return false
	}
	for kind, t := range c.Targets {
		if s.TargetOn(kind) != *t.Was {
			return false
		}
	}
	return true
}

// storePrefs replaces the preferences prev with obj, whose JSON is body, and carries out what the
// change means for the rest of the Agent. The caller holds uiprefs.Lock.
func storePrefs(prev, obj map[string]any, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(uiprefs.Path()), 0o700); err != nil {
		return err
	}
	// Only a write that shrinks accumulated data keeps a copy of the previous version. Copying on
	// every write would flush the version worth restoring on the very next one — what matters is
	// holding on to the state just before the accident.
	lost := uiprefs.ShrunkKeys(prev, obj)
	var kept *uiprefs.Kept
	if len(lost) > 0 {
		old, err := os.ReadFile(uiprefs.Path())
		if err == nil {
			kept, err = uiprefs.Keep(uiprefs.BackupPath(), old)
		}
		if err != nil {
			log.Printf("ui-prefs: no copy of the preferences before accumulated keys are dropped: %v", err)
		}
	}
	before := uiprefs.OpencodeCatalog()
	peerBefore := uiprefs.PeerMessaging()
	imageGenBefore := uiprefs.ImageGeneration()
	fleetSpawnBefore := uiprefs.FleetSpawn()
	sessionSearchBefore := uiprefs.SessionSearch()
	agentMemoryBefore := uiprefs.AgentMemory()
	if err := uiprefs.WriteAtomic(body); err != nil {
		if kept != nil {
			kept.Drop()
		}
		return err
	}
	if kept != nil {
		log.Printf("ui-prefs: incoming prefs dropped accumulated keys %v (previous copy kept at %s)", lost, kept.Commit())
	}
	// Toggling peer messaging (docs/log/58) changes the launch argument of the session-side af
	// server (--peer-messaging). Each CLI's native MCP config is written at materialize time, so
	// without rewriting it here the toggle does nothing at all. Sessions already running have
	// read their config, so it takes effect from the next session launched (which is what the UI
	// text says too).
	// Image generation (ADR 0069) is the same shape: --image-gen is a launch argument of the
	// session-side af server, so the toggle does nothing until each CLI's native MCP config is
	// rewritten. Both toggles share one re-materialize — it is idempotent, and writing the
	// configs twice for a PUT that flipped both would be pure noise in the log.
	// Session steering (ADR 0073) joins them for the same reason: --fleet-spawn is the third
	// launch argument of that one server. (Fleet observation was the fourth until it stopped
	// being a setting at all.) Past-session search (ADR 0110) is --session-search, the same shape,
	// and so is AF memory (ADR 0108, --agent-memory).
	if uiprefs.PeerMessaging() != peerBefore || uiprefs.ImageGeneration() != imageGenBefore ||
		uiprefs.FleetSpawn() != fleetSpawnBefore || uiprefs.SessionSearch() != sessionSearchBefore ||
		uiprefs.AgentMemory() != agentMemoryBefore {
		mcpx.MaterializeAll()
	}
	// The memory guidance block follows the same switch (ADR 0108 decision 5): written while it
	// is on, removed when it goes off. Sessions already running have read their instructions.
	if uiprefs.AgentMemory() != agentMemoryBefore {
		reconcileAgentInstructions()
		// The import (on) or write-back (off) of claude's native memory follows the switch
		// (#1972). Only the phase moves here, before the answer; the work runs in the background.
		memoryx.AutoSyncWake()
	}
	// Switching the tier changes the env that is injected (the free tier drops
	// OPENCODE_API_KEY). Treated like a key change: without recreating the running serve, it
	// keeps the old environment.
	if after := uiprefs.OpencodeCatalog(); after != before {
		opencode.ApplyUsageChange(before + " → " + after)
	}
	return nil
}
