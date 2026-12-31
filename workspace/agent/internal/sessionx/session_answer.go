package sessionx

// AskUserQuestion answers and ExitPlanMode plan approve/reject coming from the operator
// (the af_write assistant) (docs/log/30).
//
// POST /sessions/{name}/answer-question {choices:[1,2,…]} — one 1-based option number per
// question, in question order, answering the whole form at once. Unlike the bridge
// (docs/log/37 P2b, one button press = one question, accumulated step by step), the caller
// (the operator's MCP tool) decides every answer up front and hands them over together.
// Applying them shares the bridge's paths:
//   - TUI claude: validate the pending question the hooks recorded, then drive the TUI
//     modal with the same single-select key sequence (buildClaudeSingleSelectKeys) the
//     Console and the bridge use.
//   - managed: re-read the driver's live Interaction and answer structurally (Respond).
// Free text (Other) and multiSelect are out of scope for v1 — the caller is sent to the
// Console (the TUI modal ignores typed characters, so free text is structurally
// impossible there).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// validateAnswerChoices checks a full-form answer against the pending questions:
// one 1-based pick per question, each within its option range, no multi-select
// (v1: single-select only — the TUI key path can't express toggles safely and the
// operator flow relays a single user decision). Returns the picked labels.
func validateAnswerChoices(qs []transcript.Question, choices []int) ([]string, error) {
	if len(qs) == 0 {
		return nil, fmt.Errorf("no pending question")
	}
	if len(choices) != len(qs) {
		return nil, fmt.Errorf("choices must have exactly %d entries (one 1-based pick per question), got %d", len(qs), len(choices))
	}
	labels := make([]string, len(qs))
	for i, q := range qs {
		if q.MultiSelect {
			return nil, fmt.Errorf("question %d is multi-select — answer it from the Console", i+1)
		}
		c := choices[i]
		if c < 1 || c > len(q.Options) {
			return nil, fmt.Errorf("choice %d for question %d is out of range (1..%d)", c, i+1, len(q.Options))
		}
		labels[i] = q.Options[c-1].Label
	}
	return labels, nil
}

// picksOf converts validated 1-based choices to the 0-based per-question pick map
// shared with the bridge key/answer builders.
func picksOf(choices []int) map[int]int {
	picks := map[int]int{}
	for i, c := range choices {
		picks[i] = c - 1
	}
	return picks
}

// applyManagedAnswerAll answers a managed session's pending question form in one
// call: snapshot the live interaction, validate the full-form choices against it,
// Respond. The live re-read (same as the bridge / /respond) makes staleness
// self-guarding — an already-answered or changed form fails validation or Respond.
func applyManagedAnswerAll(h agents.ThreadHandle, name string, choices []int, arrived arrival) ([]string, error) {
	snap, err := h.Snapshot()
	if err != nil {
		return nil, err
	}
	inter := snap.Interaction
	// An approval is a different channel and a different verb: it is answered allow/deny
	// through /respond, not by picking an option. Saying so beats "no pending question",
	// which would read as "nothing is waiting" while the session sits blocked on a tool.
	if inter != nil && inter.Kind == agents.InteractionApproval {
		return nil, errPendingApproval
	}
	if inter == nil || inter.Kind != agents.InteractionQuestion || len(inter.Questions) == 0 {
		return nil, errNoPendingQuestion
	}
	labels, err := validateAnswerChoices(inter.Questions, choices)
	if err != nil {
		return nil, err
	}
	reply := agents.InteractionReply{
		ID: inter.ID, Decision: agents.DecisionAnswer,
		Answers: buildInteractionAnswers(picksOf(choices), len(inter.Questions)),
	}
	if err := giveAnswer(name, arrived, func() error { return h.Respond(reply) }); err != nil {
		return nil, err
	}
	markSessionWorking(name)
	clearBridgeAnswer(name)
	return labels, nil
}

var errNoPendingQuestion = fmt.Errorf("no pending question")

// errPendingApproval tells the operator WHICH modal is open. A tool approval cannot be
// answered by choosing an option; it takes allow or deny.
var errPendingApproval = errors.New("このセッションはツールの承認待ちです（質問ではありません）。Console で許可／拒否を選んでください / " +
	"this session is waiting for a tool approval (not a question); choose allow or deny in the Console")

// HandleSessionAnswerQuestion (POST /sessions/{name}/answer-question) applies a
// full-form AskUserQuestion answer from the operator's MCP tool.
func HandleSessionAnswerQuestion(w http.ResponseWriter, r *http.Request) {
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
		Choices []int `json:"choices"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_body", "invalid JSON body")
		return
	}
	if len(req.Choices) == 0 {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_choices", "choices (1-based option per question) is required")
		return
	}
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	arrived := arrival{}
	if byAssistant(r) {
		arrived = arrival{Time: time.Now()}
	}
	if err := answerAllowed(name, arrived); err != nil {
		writeAnswerRefusal(w, err)
		return
	}
	notePersonAct(name) // a person's answer

	if meta.DriverKind() == session.DriverManaged {
		d, ok := driverOf(meta)
		if !ok {
			httpx.WriteErr(w, http.StatusNotImplemented, "driver_unavailable",
				msgDriverUnavailable)
			return
		}
		h, err := resumeManagedDeliberate(d, meta) // a person's answer
		if err != nil {
			writeRuntimeErr(w, err)
			return
		}
		labels, err := applyManagedAnswerAll(h, name, req.Choices, arrived)
		if err != nil {
			if writeAnswerRefusal(w, err) {
				return
			}
			if err == errNoPendingQuestion {
				httpx.WriteErr(w, http.StatusConflict, "no_question", "no pending question (already answered?)")
				return
			}
			httpx.WriteErr(w, http.StatusConflict, "answer_failed", err.Error())
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"answered": name, "picked": labels})
		return
	}

	// TUI: only claude records a pending question payload (hooks); other TUI kinds
	// have no structured form to answer.
	if !answersPendingQuestion(meta.Kind) {
		httpx.WriteErr(w, http.StatusNotImplemented, "answer_unsupported",
			"この kind の質問は Console から回答してください")
		return
	}
	sid := session.UUID(meta.Dir, meta.Name)
	raw, ok := status.ReadPendingQuestion(sid)
	if !ok || len(raw) == 0 {
		httpx.WriteErr(w, http.StatusConflict, "no_question", "no pending question (already answered?)")
		return
	}
	var qs []transcript.Question
	if err := json.Unmarshal(raw, &qs); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "bad_pending", "could not parse the pending question")
		return
	}
	labels, err := validateAnswerChoices(qs, req.Choices)
	if err != nil {
		httpx.WriteErr(w, http.StatusConflict, "answer_failed", err.Error())
		return
	}
	pane, err := claudePane(name)
	if err != nil {
		httpx.WriteErr(w, http.StatusConflict, "not_running", err.Error())
		return
	}
	if err := pressUnlessPausedFor(name, false, arrived, func() error {
		return sendNamedKeys(pane, buildClaudeSingleSelectKeys(len(qs), picksOf(req.Choices)))
	}); err != nil {
		if writeAnswerRefusal(w, err) {
			return
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", err.Error())
		return
	}
	markSessionWorking(name)
	clearBridgeAnswer(name)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"answered": name, "picked": labels})
}

var planRespondMu sync.Map // session name -> *sync.Mutex

// planDecided remembers, per session, the presentation (status.PendingPlanID) that has been given
// its one decision. Not planPresentation: the plan file path in it moves when a background
// subagent writes a plan file of its own, and the answered plan would take a second decision. Set under planRespondLock once the keys went out; every later decision for
// the same presentation is refused, because the hook that retires the card runs later and until
// then a second Enter or Escape would land on the composer or interrupt the work an approval
// just started.
var planDecided sync.Map // session name -> status.PendingPlanID

// planClicked remembers, per session, the presentation a chat button has sent its key for. After a
// Reject the state stays "plan" until something retires it, so without this a repeated click would
// type a second key into the composer. Read and written under planRespondLock.
var planClicked sync.Map // session name -> status.PendingPlanID

// planKeys remembers, per session id, the presentation (status.PendingPlanID) a key was last typed
// for by a chat click outside the state "plan", and by the Console or /plan-respond.
//
// Such a key has an unknown result until the hook or the transcript retires the plan: a dialog still
// on screen can mean that claude missed the key or that it has not read it yet, and a second key
// would then interrupt the work the first one approved. So after a chat key nothing else decides the
// plan but the session's terminal, and the chat types nothing after a key from elsewhere.
//
// A chat key is recorded on disk before it goes out, so a restarted Agent does not type a second one.
// Until that record is read, a chat key may have gone out.
var (
	planKeysMu sync.Mutex // never held over a file access: it is every session's
	planKeys   = map[string]planKeyState{}
)

type planKeyState struct {
	status.PlanKeys
	loaded bool // the record on disk is in it; until then only Console can be set

	// unnamedAt is when a key last went out with no pending plan on file in a state that allows for
	// one. It counts for a plan captured before it, whose file was missing then.
	unnamedAt time.Time

	// unnamedPlans are the presentations such keys may have decided: those typed in a state where a
	// plan's dialog can be up (permission, plan, or a state that could not be read) belong to the
	// last plan the session's hook wrote (status.LastPlanID). The file of that plan written again is newer
	// than the key, so the time alone passes it; its id does not change. A plan with another id is
	// another presentation. Keys of a session whose hook never wrote a plan are tied to none, and
	// only the time counts for them.
	unnamedPlans []string
}

// maxUnnamedPlans bounds unnamedPlans; the oldest is dropped first.
const maxUnnamedPlans = 8

// planNoteWait bounds what recording a key may add to a stop, which holds the terminal meanwhile.
var planNoteWait = time.Second

// planIOSlots lets one file access at a time run for a session's plan keys.
var planIOSlots sync.Map // sid -> chan struct{}

// planIO runs f, which reads or writes files, and gives up on it once ctx is done: the callers hold
// locks that a stop waits for, and an access to a network disk can hang for any time. The one left
// behind keeps the slot, so retries wait for it instead of piling up more.
func planIO[T any](ctx context.Context, sid string, f func() T) (v T, ok bool) {
	c, _ := planIOSlots.LoadOrStore(sid, make(chan struct{}, 1))
	slot := c.(chan struct{})
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return v, false
	}
	done := make(chan T, 1)
	go func() {
		defer func() { <-slot }()
		done <- f()
	}()
	select {
	case v = <-done:
		return v, true
	case <-ctx.Done():
		return v, false
	}
}

// unknownPlan stands for a pending plan whose record could not be read. It can be any of them, so a
// key recorded for it counts for every plan until a later record replaces it.
const unknownPlan = "?"

func samePlan(a, b string) bool {
	return a != "" && b != "" && (a == b || a == unknownPlan || b == unknownPlan)
}

// loadPlanKeys returns the session's record, known=false when the one on disk could not be read yet.
func loadPlanKeys(ctx context.Context, sid string) (k status.PlanKeys, known bool) {
	planKeysMu.Lock()
	s := planKeys[sid]
	planKeysMu.Unlock()
	if s.loaded {
		return s.PlanKeys, true
	}
	type record struct {
		keys status.PlanKeys
		err  error
	}
	r, ok := planIO(ctx, sid, func() record {
		k, err := status.LoadPlanKeys(sid)
		return record{k, err}
	})
	if !ok || r.err != nil {
		return s.PlanKeys, false
	}
	planKeysMu.Lock()
	defer planKeysMu.Unlock()
	if s = planKeys[sid]; !s.loaded {
		s.Chat, s.loaded = r.keys.Chat, true
		if s.Console == "" {
			s.Console = r.keys.Console
		}
		if s.Decided == "" {
			s.Decided = r.keys.Decided
		}
		planKeys[sid] = s
	}
	return s.PlanKeys, true
}

// setPlanKeys changes the session's record in memory and, when it is all there, on disk.
func setPlanKeys(ctx context.Context, sid string, change func(*status.PlanKeys)) {
	planKeysMu.Lock()
	s := planKeys[sid]
	change(&s.PlanKeys)
	planKeys[sid] = s
	planKeysMu.Unlock()
	if s.loaded {
		// What is current when its turn comes, so that a late write does not bring back an old one.
		planIO(ctx, sid, func() error { return writePlanKeysFromMemory(sid) })
	}
}

// writePlanKeysFromMemory writes the keys the memory holds for the session. Call it from inside a
// planIO slot: that is what orders it against the other writes.
func writePlanKeysFromMemory(sid string) error {
	planKeysMu.Lock()
	k := planKeys[sid].PlanKeys
	planKeysMu.Unlock()
	return status.WritePlanKeys(sid, k)
}

// planIOSettled is planIO for a write the caller may give up on. The one left behind keeps the slot
// as there, and also until the caller has said whether it gave up: when it did, undo runs in that
// slot, before any later access to the session's record. A later access can then neither miss
// the undo nor be undone by it, whatever it writes.
func planIOSettled[T any](ctx context.Context, sid string, f func() T, undo func()) (v T, ok bool) {
	c, _ := planIOSlots.LoadOrStore(sid, make(chan struct{}, 1))
	slot := c.(chan struct{})
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return v, false
	}
	res, kept := make(chan T, 1), make(chan bool, 1)
	go func() {
		defer func() { <-slot }()
		res <- f()
		if !<-kept {
			undo()
		}
	}()
	return settleIO(ctx, res, kept)
}

// settleIO is planIOSettled's wait for the result, and its report to the worker of whether it was
// kept. A result that came together with the deadline came late: select may choose either.
func settleIO[T any](ctx context.Context, res <-chan T, kept chan<- bool) (v T, ok bool) {
	select {
	case v = <-res:
		if ctx.Err() == nil {
			kept <- true
			return v, true
		}
	case <-ctx.Done():
	}
	kept <- false
	return v, false
}

// claimChatPlanKey reserves the presentation id for one chat key. When it fails, sent tells whether a
// chat key is why; otherwise the Console typed one, or may have, or the reservation could not be stored in time.
// The caller keeps every other key for the session out meanwhile.
func claimChatPlanKey(ctx context.Context, sid, id string) (ok, sent bool) {
	return claimPlanKeyWith(ctx, sid, id, status.WritePlanKeys)
}

// claimPlanKeyWith is claimChatPlanKey with the write of the record a parameter, which a test holds
// back to make it outlast the deadline.
func claimPlanKeyWith(ctx context.Context, sid, id string, write func(string, status.PlanKeys) error) (ok, sent bool) {
	k, known := loadPlanKeys(ctx, sid)
	if !known || samePlan(k.Chat, id) || samePlan(k.Console, id) {
		return false, known && samePlan(k.Chat, id)
	}
	k.Chat = id
	planKeysMu.Lock()
	unnamed := planKeys[sid]
	planKeysMu.Unlock()
	// A write that outlasts the deadline can still complete, and then a restarted Agent would read the
	// plan as answered from the chat: it is taken back, in its own slot. Clicks of a session run one
	// at a time, so the memory holds everything the record should say.
	err, ok := planIOSettled(ctx, sid, func() error {
		if at, ok := status.PendingPlanAt(sid); !ok || !at.After(unnamed.unnamedAt) {
			return errors.New("a key from elsewhere may have gone to this plan")
		}
		if slices.ContainsFunc(unnamed.unnamedPlans, func(p string) bool { return samePlan(p, id) }) {
			return errors.New("a key from elsewhere went to the dialog of this plan, whose record was missing then")
		}
		return write(sid, k)
	}, func() {
		if err := writePlanKeysFromMemory(sid); err != nil {
			log.Printf("chat plan button: %s: a reservation given up on may be on disk, and could not be taken back: %v", sid, err)
		}
	})
	if !ok || err != nil {
		log.Printf("chat plan button: %s: no key is sent, because none could be reserved (in time: %v): %v", sid, ok, err)
		return false, false
	}
	planKeysMu.Lock()
	defer planKeysMu.Unlock()
	planKeys[sid] = planKeyState{PlanKeys: k, loaded: true, unnamedAt: unnamed.unnamedAt, unnamedPlans: unnamed.unnamedPlans}
	return true, false
}

// releaseChatPlanKey undoes claimChatPlanKey for a key that certainly never went out, or whose plan
// is closed.
func releaseChatPlanKey(sid string) {
	ctx, cancel := context.WithTimeout(context.Background(), planNoteWait)
	defer cancel()
	setPlanKeys(ctx, sid, func(k *status.PlanKeys) { k.Chat = "" })
}

// notePlanKey records a key typed, or about to be, for the presentation id from anywhere but the
// chat; closes says the key can close the dialog. The memory alone is enough to stop a chat key; the
// file is for a restarted Agent.
func notePlanKey(ctx context.Context, sid, id string, closes bool) {
	if id == "" {
		return
	}
	if k, known := loadPlanKeys(ctx, sid); !known || k.Console != id || (closes && k.Decided != id) {
		setPlanKeys(ctx, sid, func(k *status.PlanKeys) {
			k.Console = id
			if closes {
				k.Decided = id
			}
		})
	}
}

// noteUnnamedPlanKey records a key typed while a plan may have waited whose pending record is missing.
// plan: the presentation whose dialog the key may have decided, "" when none is known.
func noteUnnamedPlanKey(sid string, at time.Time, plan string) {
	planKeysMu.Lock()
	defer planKeysMu.Unlock()
	s := planKeys[sid]
	if at.After(s.unnamedAt) { // a key that was taken longer ago must not move a newer one back
		s.unnamedAt = at
	}
	if plan != "" && !slices.Contains(s.unnamedPlans, plan) {
		// A fresh slice: the one in the map may be held by a claim that is reading it.
		keep := s.unnamedPlans[max(0, len(s.unnamedPlans)-maxUnnamedPlans+1):]
		s.unnamedPlans = append(slices.Clone(keep), plan)
	}
	planKeys[sid] = s
}

// planCallState is claude.PlanCallState for a presentation id, with neither known once ctx is done.
//
// A rejected plan can stay pending if the next plan's hook fails. claude writes the answer before
// it can open another dialog, so check the files after looking at the screen, even when the hook
// supplied the call id before claude wrote it to the transcript.
func planCallState(ctx context.Context, sid, id string) (open, closed bool) {
	call, ok := strings.CutPrefix(id, "call:")
	if !ok {
		return false, false
	}
	type state struct{ open, closed bool }
	s, _ := planIO(ctx, sid, func() state {
		o, c := claude.PlanCallState(sid, call)
		return state{o, c}
	})
	return s.open, s.closed
}

// pendingPlan is status.PendingPlanID with unknownPlan for a record that cannot be read.
func pendingPlan(sid string) string {
	id, err := status.LoadPendingPlanID(sid)
	if err != nil {
		return unknownPlan
	}
	return id
}

// waitingPlan returns the presentation that keys for the session may be deciding, "" when no plan
// is pending or the state rules one out: a plan left over from a rejection in the terminal does not
// count once the session is idle or asks a question. What cannot be read counts as a plan that waits.
// may stays true when only the pending record is missing. dialog: the state allows a plan's dialog to
// be up (permission or plan, or a state that cannot be read), where may alone also holds while a turn
// works. last, for a missing record only: the id of the last plan the hook wrote.
func waitingPlan(ctx context.Context, sid string) (id string, may, dialog bool, last string) {
	type waiting struct {
		id          string
		may, dialog bool
		last        string
	}
	w, ok := planIO(ctx, sid, func() waiting {
		id, may, dialog := readWaitingPlan(sid)
		w := waiting{id: id, may: may, dialog: dialog}
		if may && id == "" {
			w.last = status.LastPlanID(sid)
		}
		return w
	})
	if !ok {
		return unknownPlan, true, true, ""
	}
	return w.id, w.may, w.dialog, w.last
}

func readWaitingPlan(sid string) (id string, may, dialog bool) {
	id = pendingPlan(sid)
	// Not "is it a plan": effectiveModal reads the plan again, and a read that fails only then would
	// answer no.
	st, found, err := status.Load(sid)
	switch {
	case err != nil, st.State == "plan":
		may, dialog = true, true
	case !found:
		may = id != ""
	case st.State == "permission", st.State == "working":
		may = effectiveModal(sid, st.State) != "question"
		dialog = may && st.State == "permission"
	}
	if !may {
		id = ""
	}
	return id, may, dialog
}

// noteWaitingPlanKey records keys that went out for the plan that waits, if one does and unless they
// went elsewhere, within planNoteWait: the disk reads and the lookup given the context share that one
// deadline. When they do not answer in that time, the keys count for any plan.
//
// Keys with no pending record on file count for the next plan unless they went elsewhere, but the
// lookup of that is made only when askUnnamed is set: for a raw key batch it would be a tmux call
// per batch typed while a turn runs, and nearly always there is no plan.
//
// closes: the keys can close the dialog (see notePlanKey). dialogBefore: the state before the keys
// allowed a plan's dialog to be up. The keys themselves can change it (an Enter on a dialog marks the
// session working), so the look after them is not enough.
func noteWaitingPlanKey(meta session.Meta, elsewhere func(context.Context) bool, askUnnamed, closes, dialogBefore bool) {
	if !planRespondSupported(meta.Kind) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), planNoteWait)
	defer cancel()
	sid := session.UUID(meta.Dir, meta.Name)
	switch id, may, dialog, last := waitingPlan(ctx, sid); {
	case may && id == "":
		// The time of the look at the record, not of what follows: a plan published during the
		// lookup is newer than the key, and its first button must pass.
		at := time.Now()
		if !askUnnamed || !elsewhere(ctx) {
			plan := ""
			if dialog || dialogBefore {
				plan = last
			}
			noteUnnamedPlanKey(sid, at, plan)
		}
	case may && !elsewhere(ctx):
		notePlanKey(ctx, sid, id, closes)
	}
}

// planKeyGates keeps the Console's raw keys out of the moment between a chat click's look at the
// dialog and its key: /input holds the session's gate shared while it types, whether or not a plan
// waits yet, and the click takes it exclusively or types nothing. It is not lockTerminal because a
// batch of keys has no deadline, and a stop must not wait for one.
var planKeyGates sync.Map // session name -> *sync.RWMutex

func planKeyGate(name string) *sync.RWMutex {
	mu, _ := planKeyGates.LoadOrStore(name, &sync.RWMutex{})
	return mu.(*sync.RWMutex)
}

// holdForPlanKeys lets raw keys from the Console go to pane, with chat keys kept out until release,
// and notes them for the plan that waits before them or has come by the time they are out. The caller
// calls note right before the first key; without it, no key went out and nothing is noted. When a
// chat key went out for that plan and decides is set (the batch has an Enter or a text step), it
// answers the request instead and returns ok=false. Keys for another pane, or past a plan that was
// closed, are for something else and pass. closes is decides or an Escape: what /plan-respond must not
// type a second key after.
func holdForPlanKeys(w http.ResponseWriter, name, pane string, decides, closes bool) (note, release func(), ok bool) {
	gate := planKeyGate(name)
	gate.RLock() // a click holds it for little more than planKeyTimeout
	meta, state := session.ReadMetaState(name)
	if state == session.MetaUnreadable && decides {
		gate.RUnlock()
		httpx.WriteErr(w, http.StatusServiceUnavailable, "meta_unreadable",
			"the session's meta could not be read, so nothing was typed; send again")
		return nil, nil, false
	}
	if !planRespondSupported(meta.Kind) {
		return func() {}, gate.RUnlock, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), planKeyTimeout)
	defer cancel()
	// Its own window, as raw keys always had: a slow read of the record must not decide where they went.
	lookup := paneElsewhere(name, pane)
	once := sync.OnceValue(func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), planKeyTimeout)
		defer cancel()
		return lookup(ctx)
	})
	elsewhere := func(context.Context) bool { return once() }
	sid := session.UUID(meta.Dir, meta.Name)
	id, may, dialog, _ := waitingPlan(ctx, sid)
	// /plan-respond records its decision while it holds the gate exclusively, so a batch that gets
	// the gate after it sees the record.
	if done, _ := planDecided.Load(name); decides && id != "" && done == id && !elsewhere(ctx) {
		gate.RUnlock()
		httpx.WriteErr(w, http.StatusConflict, "plan_answered",
			"この計画への回答は、Console からすでに送信されています。計画がまだ承認待ちのときは、端末で回答してください / "+
				"a decision for this plan was already sent from the Console; if the plan is still waiting, answer it in the terminal")
		return nil, nil, false
	}
	if may && decides && chatKeyStillOut(ctx, sid, id, elsewhere) {
		gate.RUnlock()
		httpx.WriteErr(w, http.StatusConflict, "plan_key_sent",
			"この計画への回答は、チャットからすでに送信されています。計画がまだ承認待ちのときは、端末で回答してください / "+
				"a decision for this plan was already sent from the chat; if the plan is still waiting, answer it in the terminal")
		return nil, nil, false
	}
	noted := false
	note = func() {
		noted = true
		ctx, cancel := context.WithTimeout(context.Background(), planKeyTimeout)
		defer cancel()
		if id != "" && !elsewhere(ctx) {
			notePlanKey(ctx, sid, id, closes)
		}
	}
	return note, func() {
		if noted {
			noteWaitingPlanKey(meta, elsewhere, false, closes, dialog)
		}
		gate.RUnlock()
	}, true
}

// boundedLookup limits a pane lookup to a part of the deadline it is given, and to waiting for the
// answer that long: a stop holds the terminal while it notes its key, and neither the lookup nor
// tmux's child, which can keep its output pipe for a while after the client is killed
// (tmuxx.WaitDelay), may take what recording the key needs. A late answer is "not elsewhere", so the
// key counts against the plan. Raw keys do not use it: they have a window of their own.
func boundedLookup(elsewhere func(context.Context) bool) func(context.Context) bool {
	return func(ctx context.Context) bool {
		ctx, cancel := context.WithTimeout(ctx, planNoteWait/4)
		defer cancel()
		answer := make(chan bool, 1)
		go func() { answer <- elsewhere(ctx) }()
		select {
		case v := <-answer:
			return v
		case <-ctx.Done():
			return false
		}
	}
}

// findLaunchPane is a var so a test can hold the lookup open.
var findLaunchPane = tmuxx.FindLaunchPane

// paneElsewhere returns a lookup, under the caller's deadline, of whether pane is known to be another
// than the one the session was launched in. A launched pane that cannot be found in time is not
// "elsewhere": the keys then count for the plan, which only ever stops a chat key. Only an answer is
// kept, so a lookup that ran out of time is made again under the next deadline.
func paneElsewhere(name, pane string) func(context.Context) bool {
	var mu sync.Mutex
	var known, elsewhere bool
	return func(ctx context.Context) bool {
		mu.Lock()
		defer mu.Unlock()
		if !known {
			launched, ok := findLaunchPane(ctx, name)
			if !ok {
				return false
			}
			known, elsewhere = true, launched.ID != pane
		}
		return elsewhere
	}
}

// chatKeyStillOut reports whether a deciding key from the Console could meet the one a chat click
// typed for the presentation id, "" when the pending record is missing: not when the transcript shows
// the chat's plan closed, and not when the key goes elsewhere.
func chatKeyStillOut(ctx context.Context, sid, id string, elsewhere func(context.Context) bool) bool {
	k, known := loadPlanKeys(ctx, sid)
	chat := k.Chat
	switch {
	case !known:
		chat = id
	case id != "" && !samePlan(chat, id):
		chat = ""
	}
	if chat == "" || elsewhere(ctx) {
		return false
	}
	_, closed := planCallState(ctx, sid, chat)
	if closed && known {
		releaseChatPlanKey(sid) // or every later Enter would read the transcript again
	}
	return !closed
}

// planGuardKey carries an in-process precondition (planAutoLive for the automatic reject) that
// the handler re-checks under planRespondLock. Unexported, so no request can set it.
type planGuardKey struct{}

func planRespondLock(name string) (unlock func()) {
	mu, _ := planRespondMu.LoadOrStore(name, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// holdPlanKeysOut keeps a stop (the terminal lock) and the Console's raw keys (planKeyGate) away
// from the session until release, waiting up to planLockWait for each. Take it under
// planRespondLock, in this order, as a chat click does. release may be called more than once.
func holdPlanKeysOut(name string) (release func(), ok bool) {
	unlockTerminal, ok := lockTerminal(name, planLockWait)
	if !ok {
		return nil, false
	}
	gate := planKeyGate(name)
	for waited := time.Duration(0); !gate.TryLock(); waited += reclaimPoll {
		if waited >= planLockWait {
			unlockTerminal()
			return nil, false
		}
		time.Sleep(reclaimPoll)
	}
	return sync.OnceFunc(func() {
		gate.Unlock()
		unlockTerminal()
	}), true
}

// planDecisionKey is the key that gives claude's plan approval dialog a decision: Enter takes the
// highlighted row, which is always an approving one; anything else is Escape, which closes the
// dialog on every menu shape. Never reject by row position: the number of rows depends on the CLI
// version, and Down x3 + Enter wrapped around to a "Yes" row on a short menu.
func planDecisionKey(decision string) string {
	if decision == "approve" {
		return "Enter"
	}
	return "Escape"
}

// sendPlanDecision types the decision into the dialog. Only an approval marks the session working:
// an Escape interrupts the turn and returns to the composer, and no hook would clear the mark.
func sendPlanDecision(name, pane, decision string) error {
	if err := sendNamedKeys(pane, []string{planDecisionKey(decision)}); err != nil {
		return err
	}
	if decision == "approve" {
		markSessionWorking(name)
	}
	return nil
}

// answersPendingQuestion reports whether a Terminal session of the kind records a structured
// pending question the Console can answer. The kind is read as stored: an unknown kind has none.
func answersPendingQuestion(kind string) bool {
	if a, ok := agentreg.Lookup(kind); ok {
		if c, ok := a.(agents.PendingQuestionAnswerer); ok {
			return c.AnswersPendingQuestion()
		}
	}
	return false
}

// planRespondSupported: whether the kind has a plan approval to answer (plan mode is claude's).
func planRespondSupported(kind string) bool {
	if a, ok := agentreg.Lookup(kind); ok {
		if c, ok := a.(agents.PlanResponder); ok {
			return c.RespondsToPlan()
		}
	}
	return false
}

// HandleSessionPlanRespond (POST /sessions/{name}/plan-respond {decision, feedback})
// applies the operator's decision to a pending ExitPlanMode approval (claude TUI —
// plan mode is a claude concept).
//
//   - approve: Enter on the approval dialog (planDecisionKey, shared with the chat buttons).
//   - reject: Escape closes the approval dialog and interrupts, then feedback, if any, is
//     sent as a correction once the composer is back. The feedback is
//     delivered here to close the misfire path where a send_to_session issued with the
//     plan modal still open has its text eaten by the modal and its Enter read as an
//     approval.
func HandleSessionPlanRespond(w http.ResponseWriter, r *http.Request) {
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
		Decision string `json:"decision"`
		Feedback string `json:"feedback"`
		// ExpectPlan is set only by the automatic plan review (session_planauto.go): the
		// presentation it was claimed for. The decision is refused unless it is still the one on
		// the card AND its dialog is on screen, checked under planRespondLock.
		ExpectPlan string `json:"expect_plan"`
		// PlanToken is set by the Console's plan card: the planButtonToken of the presentation the
		// card shows. The decision is refused unless that presentation is still the pending one.
		PlanToken string `json:"plan_token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_body", "invalid JSON body")
		return
	}
	if req.Decision != "approve" && req.Decision != "reject" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_decision", "decision must be approve or reject")
		return
	}
	meta, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	arrived := arrival{}
	if byAssistant(r) || req.ExpectPlan != "" {
		arrived = arrival{Time: time.Now()}
	}
	if err := answerAllowed(name, arrived); err != nil {
		writeAnswerRefusal(w, err)
		return
	}
	if req.ExpectPlan == "" { // the automatic plan review sets it; a person's decision does not
		notePersonAct(name)
	}
	if !planRespondSupported(meta.Kind) {
		httpx.WriteErr(w, http.StatusNotImplemented, "plan_unsupported",
			"プラン承認は claude セッションのみ対象です")
		return
	}
	sid := session.UUID(meta.Dir, meta.Name)
	// effectiveModal, not the raw state: ExitPlanMode's own permission_prompt overwrites
	// "plan" with "permission" while its approval dialog is still up (session_status.go),
	// and judging by the raw state refused every decision taken after that hook fired.
	// One decision per session at a time, from the check to the keys: without it a member's
	// approve and an automatic reject both pass the check and send Enter then Escape, and the
	// Escape interrupts the work the approval just started.
	unlock := planRespondLock(name)
	defer unlock()
	// Until the key is out and recorded: a stop or a batch of Console keys typed in between would
	// decide the same plan, and the Escape of the second would interrupt the work an approval started.
	// Taken before anything is read, so a wait for it cannot leave the reads behind.
	releaseKeys, ok := holdPlanKeysOut(name)
	if !ok {
		httpx.WriteErr(w, http.StatusConflict, "plan_busy",
			"このセッションへの送信や停止がまだ終わっていません。少し待ってから回答し直してください / "+
				"a send or a stop is still going to this session; answer again in a moment")
		return
	}
	defer releaseKeys()
	st, _ := status.Read(sid)
	if effectiveModal(sid, st.State) != "plan" {
		httpx.WriteErr(w, http.StatusConflict, "no_plan", "no pending plan approval (already handled?)")
		return
	}
	planID := status.PendingPlanID(sid)
	if req.PlanToken != "" && planButtonToken(planID) != req.PlanToken {
		httpx.WriteErr(w, http.StatusConflict, "plan_changed",
			"the plan waiting now is not the one on the card, so nothing was sent; review the plan that waits now")
		return
	}
	if done, ok := planDecided.Load(name); ok && planID != "" && done == planID {
		httpx.WriteErr(w, http.StatusConflict, "no_plan", "this plan presentation was already answered")
		return
	}
	keyID := pendingPlan(sid) // not planID: a failed read must not pass for "no key was sent"
	keyCtx, cancel := context.WithTimeout(r.Context(), planKeyTimeout)
	defer cancel()
	k, known := loadPlanKeys(keyCtx, sid)
	if !known || samePlan(k.Chat, keyID) {
		httpx.WriteErr(w, http.StatusConflict, "plan_key_sent",
			"この計画への回答は、チャットからすでに送信されています。計画がまだ承認待ちのときは、端末で回答してください / "+
				"a decision for this plan was already sent from the chat; if the plan is still waiting, answer it in the session's terminal")
		return
	}
	// Only a key that can close the dialog: one that decides nothing (a mode toggle, a cursor move)
	// leaves the card able to answer, as before. Exact, not samePlan: a key recorded for a plan that
	// could not be read would otherwise refuse every later plan's decision until another replaced it.
	if keyID != "" && k.Decided == keyID {
		httpx.WriteErr(w, http.StatusConflict, "plan_answered",
			"この計画への回答は、Console からすでに送信されています。計画がまだ承認待ちのときは、端末で回答してください / "+
				"a decision for this plan was already sent from the Console; if the plan is still waiting, answer it in the terminal")
		return
	}
	if g, ok := r.Context().Value(planGuardKey{}).(func() bool); ok && !g() {
		httpx.WriteErr(w, http.StatusConflict, "no_plan", "the automatic review this decision belonged to was changed")
		return
	}
	if req.ExpectPlan != "" {
		if planPresentation(sid) != req.ExpectPlan {
			httpx.WriteErr(w, http.StatusConflict, "no_plan", "the plan on the card is not the one this decision was for")
			return
		}
		if st.State != "permission" {
			httpx.WriteErr(w, http.StatusConflict, "dialog_not_shown", "the approval dialog is not on screen yet")
			return
		}
	}
	pane, err := claudePane(name)
	if err != nil {
		httpx.WriteErr(w, http.StatusConflict, "not_running", err.Error())
		return
	}
	if err := pressUnlessPausedFor(name, false, arrived, func() error {
		// Before the key: one whose tmux call failed may have gone out all the same.
		notePlanKey(keyCtx, sid, keyID, true)
		return sendPlanDecision(name, pane, req.Decision)
	}); err != nil {
		if writeAnswerRefusal(w, err) {
			return
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", err.Error())
		return
	}
	planDecided.Store(name, planID)
	releaseKeys()
	if req.Decision == "approve" {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"responded": name, "decision": "approve"})
		return
	}
	// reject: the dialog is interrupted; deliver the feedback (best-effort) once the
	// composer is back. If the composer never shows, report it so the operator falls
	// back to send_to_session (delivery-confirmed) instead of silently losing text.
	resp := map[string]any{"responded": name, "decision": "reject"}
	if req.Feedback != "" {
		delivered := false
		for i := 0; i < 20; i++ { // ~5s: the dialog closes fast; boot-like stalls don't apply
			time.Sleep(250 * time.Millisecond)
			if tmuxx.AtIdlePrompt(name) {
				delivered = typeLineAndSubmitGuarded(&promptMarks{name: name, prompt: req.Feedback, arrived: arrived, within: true}, pane, nil, nil) == nil
				break
			}
		}
		if delivered {
			markSessionWorking(name)
		}
		resp["feedback_delivered"] = delivered
		if !delivered {
			resp["hint"] = "コンポーザ復帰を確認できませんでした。send_to_session でフィードバックを送ってください"
		}
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}
