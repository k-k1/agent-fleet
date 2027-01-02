package sessionx

// A session started from a project (ADR 0158 decisions 4 to 6). The launch is a create with two
// more fields, on a route that takes only the member's own request. Its first prompt is stored
// before anything is sent, under an id, so that a retry can name it: one that may have arrived is
// sent again only on the member's word, as for a moved session (session_move_deliver.go).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// projectPrompt is the first prompt of a session started from a project.
type projectPrompt struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	// Block is the text about the project, "" for a task it must not stand in front of.
	Block string `json:"block,omitempty"`
	Task  string `json:"task,omitempty"`
	// Reset is the block a reset composed (blockForNewThread).
	Reset *resetPromptBlock `json:"reset,omitempty"`
	// Files are the attachments the prompt was sent with.
	Files []string `json:"files,omitempty"`
	// Attempts counts the deliveries begun. Until the first, the prompt waits for its
	// attachments and the session's InitialPromptState says nothing about it.
	Attempts int `json:"attempts"`
	// Spawn is the session whose create_session started this one, "" for a launch by the member. Its
	// envelope stays in front of the block (SpawnEnvelope).
	Spawn string `json:"spawn,omitempty"`
	// Opening says that Task is the Agent's own (projectx.CoordinatorOpening), not the member's words:
	// a member can write the same sentence.
	Opening bool `json:"opening,omitempty"`
	// Replaces is the coordinator the member saw and wants replaced by this session, "" for none.
	Replaces string `json:"replaces,omitempty"`
	// Doubt: an attempt before the last one ended with no known outcome. The session's state tells
	// of the last one only, which can have been refused before anything was sent. Read it with
	// mayHaveArrived. It is written with every repeat, false included.
	Doubt *bool `json:"doubt,omitempty"`
	// Draft is the Assistant's suggestion Task was drafted from, checked again by every delivery.
	Draft *DraftRef `json:"draft,omitempty"`
}

type resetPromptBlock struct {
	From  string `json:"from"`
	Block string `json:"block"`
}

var projectPrompts = fstore.JSON[projectPrompt](paths.AgentStateDir, "session-project-prompt", ".json")

// slashCommand matches a task the CLI reads as a command. Text in front of it would make it an
// ordinary message.
var slashCommand = regexp.MustCompile(`^/[A-Za-z][\w:.-]*(\s|$)`)

// prompt is the text to send for a kind; attachments the driver takes beside the text are not
// in it.
func (p projectPrompt) prompt(kind string, managed bool) string {
	task := p.Task
	if len(p.Files) > 0 && !managed {
		// The Console's buildImagePrompt: one line, and claude's own wording.
		instr := "Look at the following file(s):"
		a, _ := RegisteredAgent(kind)
		if own, ok := a.(agents.AttachmentInstructor); ok {
			instr = own.AttachmentInstruction()
		}
		task = strings.TrimSpace(task + " " + instr + " " + strings.Join(p.Files, " "))
	}
	if p.Block == "" {
		return SpawnEnvelope(p.Spawn, task)
	}
	return projectx.Compose(spawnLine(p.Spawn), p.Block, task).Text
}

// source is the badge of the prompt in the mirror.
func (p projectPrompt) source() string {
	switch {
	case p.Spawn != "":
		return TurnSourceSpawn
	case p.Opening:
		return TurnSourceNotice // the Agent's words, not the member's
	}
	return ""
}

const projectPromptIDPrefix = "pp_"

// messageID names one attempt at sending the prompt to a Managed session.
func (p projectPrompt) messageID() string { return fmt.Sprintf("%s_%d", p.ID, p.Attempts) }

// sentAs reports whether id names one of the attempts made so far.
func (p projectPrompt) sentAs(id string) bool {
	for p.Attempts > 0 {
		if p.messageID() == id {
			return true
		}
		p.Attempts--
	}
	return false
}

// WireProjectPrompts makes a first prompt count as delivered once the session's runtime has it.
// Called once at boot.
func WireProjectPrompts() {
	agents.OnInputTaken = func(name, id string) {
		if strings.HasPrefix(id, projectPromptIDPrefix) {
			go noteProjectPromptTaken(name, id) // the caller can hold a driver's lock
		}
		if strings.HasPrefix(id, draftPromptIDPrefix) {
			go noteDraftPrompt(name, session.InitialPromptDelivered)
		}
	}
	agents.OnInputNotTaken = func(name, id string, unsent bool) {
		if strings.HasPrefix(id, projectPromptIDPrefix) {
			go noteProjectPromptNotTaken(name, id, unsent)
		}
		if unsent && strings.HasPrefix(id, draftPromptIDPrefix) {
			go noteDraftPrompt(name, session.InitialPromptFailed)
		}
	}
}

// noteProjectPromptNotTaken settles the session name as failed when id is the last attempt at its
// first prompt and certainly did not arrive: a Managed queue accepts what the runtime can still
// refuse, and what a stop can drop.
func noteProjectPromptNotTaken(name, id string, unsent bool) {
	defer appointing.CompareAndDelete(name, id) // last: until then nothing else moves the role
	last := func() bool {
		p, ok := projectPrompts.Read(name)
		return ok && p.messageID() == id
	}
	if !unsent || !last() {
		return
	}
	_ = unappoint(name)
	UpdateSessionMeta(name, func(m *session.Meta) bool {
		if m.ProjectID == "" || !last() || m.InitialPromptState != session.InitialPromptPending && m.InitialPromptState != session.InitialPromptUnknown {
			return false
		}
		m.InitialPromptState = session.InitialPromptFailed
		m.InitialPromptReason, m.InitialPromptDetail = "", ""
		return true
	})
}

// noteProjectPromptTaken settles the session name when id is an attempt at its own first prompt.
// Any attempt counts: the task arrived, also when a later one is on its way.
func noteProjectPromptTaken(name, id string) {
	defer appointing.CompareAndDelete(name, id)
	unsentAttempts.CompareAndDelete(name, id)
	if p, ok := projectPrompts.Read(name); !ok || !p.sentAs(id) {
		return
	}
	UpdateSessionMeta(name, func(m *session.Meta) bool {
		if m.ProjectID == "" || m.InitialPromptState == session.InitialPromptDelivered {
			return false
		}
		m.InitialPromptState = session.InitialPromptDelivered
		m.InitialPromptReason, m.InitialPromptDetail = "", ""
		return true
	})
}

// HandleProjectLaunch is POST /projects/launch: a create in a repository of a project, or of its
// coordinator.
func HandleProjectLaunch(w http.ResponseWriter, r *http.Request) {
	if _, ok := memberorigin.FromContext(r.Context()); !ok {
		httpx.WriteErr(w, http.StatusForbidden, memberorigin.CodeRequired, "this route accepts only a member's request relayed by the Control Plane")
		return
	}
	var req CreateReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	// The project names the place, and the member is the origin: nothing else may.
	if req.ProjectID == "" || req.ProjectRepo == "" && !req.Coordinator || req.CoordinatorReplaces != "" && !req.Coordinator || req.Dir != "" || req.RemoteURL != "" || req.Space != nil ||
		req.Source != "" || req.ReportTo != "" || req.ScheduleID != "" || req.QueueDelivery != nil || req.Studio != "" ||
		req.Origin != "" && req.Origin != session.OriginUser {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "a launch from a project takes project_id and project_repo, and no other place or origin")
		return
	}
	switch NormalizeKind(req.Kind) {
	case session.KindShell, session.KindSSM:
		httpx.WriteErr(w, http.StatusBadRequest, "project_kind_refused", "a shell cannot be started from a project")
		return
	}
	var block string
	if req.Coordinator {
		if ref := checkCoordinatorLaunch(&req); ref != nil {
			httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
			return
		}
		dir, b, err := projectx.ForCoordinator(r.Context(), req.ProjectID)
		if err != nil {
			writeProjectLaunchErr(w, err)
			return
		}
		req.Dir, block, req.coordinator = dir, b, true
	} else {
		launch, err := projectx.ForLaunch(r.Context(), req.ProjectID, req.ProjectRepo)
		if err != nil {
			writeProjectLaunchErr(w, err)
			return
		}
		req.Dir, block, req.projectStill = launch.Dir, launch.Block, launch.Still
	}
	req.projectID = req.ProjectID
	task := strings.TrimSpace(req.InitialPrompt)
	req.InitialPrompt = ""
	opening := req.Coordinator && task == "" && !req.ProjectFiles
	if opening {
		task = projectx.CoordinatorOpening
	}
	if task != "" || req.ProjectFiles {
		p := projectPrompt{ID: newProjectPromptID(), Project: req.ProjectID, Replaces: req.CoordinatorReplaces, Block: block, Task: task, Opening: opening, Draft: req.AssistantDraft}
		if slashCommand.MatchString(task) {
			p.Block = ""
		}
		if !req.ProjectFiles {
			p.Attempts = 1
			req.InitialPrompt = p.prompt(NormalizeKind(req.Kind), req.Driver == session.DriverManaged)
		}
		req.projectPrompt = &p
	}
	createSession(w, r, req)
}

func writeProjectLaunchErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, projectx.ErrNotFound):
		httpx.WriteErr(w, http.StatusNotFound, "project_not_found", err.Error())
	case errors.Is(err, projectx.ErrNotListed):
		httpx.WriteErr(w, http.StatusConflict, "project_repo_not_listed", err.Error())
	case errors.Is(err, projectx.ErrRepoNotUsable):
		httpx.WriteErr(w, http.StatusConflict, "project_repo_not_usable", err.Error())
	default:
		httpx.WriteErr(w, http.StatusInternalServerError, "projects_unavailable", err.Error())
	}
}

// UndeliveredProjectPrompt is the stored first prompt of a session while it is not known to have
// arrived: the only copy of what the member wrote, which a delete that can be undone has to keep.
// data is nil when there is none.
func UndeliveredProjectPrompt(m session.Meta) (path string, data []byte, err error) {
	if m.ProjectID == "" {
		return "", nil, nil
	}
	path = projectPrompts.Path(m.Name)
	data, err = os.ReadFile(path)
	var p projectPrompt
	if errors.Is(err, os.ErrNotExist) || err == nil && json.Unmarshal(data, &p) == nil && p.arrived(m) {
		return "", nil, nil
	}
	return path, data, err
}

// RemoveProjectPrompt drops a deleted session's stored first prompt.
func RemoveProjectPrompt(name string) {
	noteStore.Remove(name)
	projectPrompts.Remove(name)
	repositoryBlocks.Remove(name)
}

func newProjectPromptID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return projectPromptIDPrefix + hex.EncodeToString(b[:])
}

// injection is the mirror's record of the prompt as text.
func (p projectPrompt) injection(text string, managed bool) injectedPrompt {
	in := injectedPrompt{Text: strings.TrimSpace(text), Block: p.Block, Source: p.source()}
	if managed {
		in.Files = p.Files
	}
	return in
}

// memberTask is the task the member wrote, "" when the Agent supplied its own: that one is not
// recorded or mirrored as the member's words.
func (p projectPrompt) memberTask() string {
	if p.Opening {
		return ""
	}
	return p.Task
}

// noteProjectPrompt records the composed text for the mirror, before it is sent. A Managed
// driver takes the files beside the text; a Terminal prompt names them in it.
func noteProjectPrompt(name string, p projectPrompt, text string, managed bool) {
	if p.Block != "" {
		storeInjection(name, p.injection(text, managed))
	}
	if p.memberTask() != "" && p.Spawn == "" { // the edge from a parent is the birth itself (noteCreateOrigin)
		fleetgraph.RecordInstruct("user", name, "", p.Task)
	}
}

// placeReplaced refuses a launch whose repository is no longer the one that was checked: a
// queue's, or the one of a project. It is nil for every other create.
func (c *createRun) placeReplaced() *SpawnRefusal {
	if c.req.projectStill != nil && !c.req.projectStill() {
		return &SpawnRefusal{Status: http.StatusConflict, Code: "project_repo_not_usable", Message: projectx.ErrRepoNotUsable.Error()}
	}
	return c.queueDirReplaced()
}

// hasProjectPrompt reports whether m has a stored first prompt, whose state its
// InitialPromptState then is.
func hasProjectPrompt(m session.Meta) bool {
	if m.ProjectID == "" {
		return false
	}
	_, err := os.Stat(projectPrompts.Path(m.Name))
	return !errors.Is(err, os.ErrNotExist)
}

// readFirstPrompt is the stored first prompt of m. An attempt is counted before the session's state
// says "pending", and begins after both: with no state yet, a first one was not begun.
func readFirstPrompt(m session.Meta) (projectPrompt, bool) {
	p, ok := projectPrompts.Read(m.Name)
	if p.Attempts == 1 && m.InitialPromptState == "" {
		p.Attempts = 0
	}
	return p, ok
}

// arrived reports whether m's runtime has the prompt. Nothing that was not attempted has arrived,
// whatever the session's state says.
func (p projectPrompt) arrived(m session.Meta) bool {
	return p.Attempts > 0 && m.InitialPromptState == session.InitialPromptDelivered
}

// mayHaveArrived reports whether an attempt before the last one ended with no known outcome. A
// repeat stored without a word on it is from a build that did not keep track, so it may have.
func (p projectPrompt) mayHaveArrived() bool {
	if p.Doubt == nil {
		return p.Attempts > 1
	}
	return *p.Doubt
}

// projectPromptWire is a first prompt that has not arrived as far as the Agent knows, nil when
// there is nothing to send.
func projectPromptWire(m session.Meta) *session.ProjectPrompt {
	if m.ProjectID == "" {
		return nil
	}
	p, ok := readFirstPrompt(m)
	if !ok || p.arrived(m) {
		return nil
	}
	w := &session.ProjectPrompt{ID: p.ID, Waiting: p.Attempts == 0, MayHaveArrived: p.mayHaveArrived()}
	if m.CoordinatorKey != "" {
		w.Replaces = &p.Replaces
	}
	return w
}

// promptStateWire is m's InitialPromptState as the list shows it. The Console offers a project's
// first prompt again only when it is not "pending", so one that nobody will settle is not shown so.
func promptStateWire(m session.Meta) string {
	if m.ProjectID == "" {
		return m.InitialPromptState
	}
	return promptState(m)
}

type projectDeliverReq struct {
	Session string `json:"session"`
	// Prompt is the stored prompt's id. The request names it so that a late retry cannot send
	// another one.
	Prompt string `json:"prompt"`
	// Files are the paths the session's uploads were answered with. Read only at the first
	// delivery; a repeat sends what the first one did.
	Files []string `json:"files"`
	// Again is the member's word that a prompt already sent once is sent again.
	Again bool `json:"again"`
	// MayDuplicate is the member's word that a second copy is acceptable. Only a prompt that failed
	// is sent again without it: a screen can still show "failed" after a retry with no known end.
	MayDuplicate bool `json:"mayDuplicate"`
	// Replaces is the coordinator the member now agrees to replace, for a prompt whose launch named
	// one that has been replaced since. Absent: the one of the launch stands.
	Replaces *string `json:"replaces"`
}

type projectDeliverWire struct {
	Session string `json:"session"`
	State   string `json:"state"`
	// MayDuplicate: an earlier delivery's outcome was unknown, so this may be a second copy.
	MayDuplicate bool `json:"mayDuplicate,omitempty"`
	// Held: a Managed session has it behind a running turn.
	Held bool `json:"held,omitempty"`
}

// beforeProjectRaise runs between a delivery's look at the session and its raise. Tests settle an
// earlier attempt there; nothing else sets it.
var beforeProjectRaise func()

// HandleProjectDeliver is POST /projects/deliver: it sends a stored first prompt, once its
// attachments are uploaded, or again on the member's word.
func HandleProjectDeliver(w http.ResponseWriter, r *http.Request) {
	if _, ok := memberorigin.FromContext(r.Context()); !ok {
		httpx.WriteErr(w, http.StatusForbidden, memberorigin.CodeRequired, "this route accepts only a member's request relayed by the Control Plane")
		return
	}
	var q projectDeliverReq
	if !httpx.DecodeJSON(w, r, &q) {
		return
	}
	name := q.Session
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	if q.Replaces != nil && *q.Replaces != "" && !session.ValidName(*q.Replaces) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid name of the coordinator to replace")
		return
	}
	unlock, ok := moveOpLock(name)
	if !ok {
		httpx.WriteErr(w, http.StatusConflict, "project_prompt_busy", "this session is being moved, or its first prompt is being sent")
		return
	}
	defer unlock()
	m, found := session.ReadMeta(name)
	m.InitialPromptState = promptState(m)
	p, ok := readFirstPrompt(m)
	if !ok || !found || p.ID != q.Prompt {
		httpx.WriteErr(w, http.StatusNotFound, "project_prompt_not_found", "this session has no such first prompt")
		return
	}
	// Held to the end, as in a create (createRun.publish).
	admission, cancel := context.WithTimeout(r.Context(), pauseWrite)
	defer cancel()
	release, err := holdPauses(admission, projectsOver(m), false)
	if err != nil {
		writeProjectLaunchErr(w, err)
		return
	}
	defer release()
	if ref := pausedInputRefusal(m); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	if draftHolds(p.Draft) != nil {
		writeDraftLapsed(w)
		return
	}
	if p.Attempts == 0 {
		if err := p.attach(m, q.Files); err != nil {
			httpx.WriteErr(w, http.StatusBadRequest, "project_prompt_bad_file", err.Error())
			return
		}
		if p.Task == "" && len(p.Files) == 0 {
			// The block alone would start work nobody asked for.
			httpx.WriteErr(w, http.StatusBadRequest, "empty_prompt", "there is no task and no file to send")
			return
		}
		// The prompt keeps the text it was composed from, unless the project is gone.
		if _, err := projectx.Get(p.Project); errors.Is(err, projectx.ErrNotFound) {
			p.Block = ""
		} else if err != nil {
			writeProjectLaunchErr(w, err)
			return
		}
	}
	if _, busy := appointing.Load(name); busy {
		httpx.WriteErr(w, http.StatusConflict, "project_prompt_busy", "this session's first prompt is still on its way")
		return
	}
	if p.Attempts > 0 && p.unsent(m) {
		err := unappoint(name)
		if err == nil {
			m, err = saveUnsent(m, p)
		}
		if err != nil {
			writeAppointErr(w, err)
			return
		}
	}
	if beforeProjectRaise != nil {
		beforeProjectRaise()
	}
	if q.Replaces != nil {
		p.Replaces = *q.Replaces
	}
	if p.Attempts > 0 {
		doubt := p.mayHaveArrived() || m.InitialPromptState != session.InitialPromptFailed
		p.Doubt = &doubt
	}
	p.Attempts++
	prev, raised, err := raiseProjectPrompt(name, p, m.InitialPromptState, q.Again, q.MayDuplicate)
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "project_prompt_not_stored", err.Error())
		return
	}
	if raised == 0 {
		if prev == session.InitialPromptFailed && prev != m.InitialPromptState {
			httpx.WriteErr(w, http.StatusConflict, "project_prompt_busy", "the attempt before has just failed; send it again")
			return
		}
		switch prev {
		case metaGone:
			httpx.WriteErr(w, http.StatusNotFound, "project_prompt_not_found", "this session has no such first prompt")
		case session.InitialPromptPending, session.InitialPromptDelivered:
			// A repeated request: the one delivery stands.
			httpx.WriteJSON(w, http.StatusOK, projectDeliverWire{Session: name, State: prev})
		default:
			httpx.WriteErr(w, http.StatusConflict, "project_prompt_sent", "the first prompt was already sent once and is not known to have arrived; sending it again may duplicate the task")
		}
		return
	}
	managed := m.DriverKind() == session.DriverManaged
	err = appoint(r.Context(), name, p)
	if errors.Is(err, projectx.ErrNotFound) {
		if err = nil; p.Attempts == 1 { // deleted since the look above, and nothing was sent yet
			p.Block = ""
			err = projectPrompts.Write(name, p)
		}
	}
	if err != nil {
		settleInitialPrompt(name, raised, session.InitialPromptFailed)
		writeAppointErr(w, err)
		return
	}
	text := p.prompt(m.Kind, managed)
	noteProjectPrompt(name, p, text, managed)
	if !managed {
		if p.Draft != nil {
			// Typing waits for the runtime, which takes long enough for the record to change.
			deliverDraftPromptFn(name, text, raised, func() error { return draftHolds(p.Draft) })
		} else {
			deliverProjectPromptFn(name, text, raised)
		}
		httpx.WriteJSON(w, http.StatusAccepted, projectDeliverWire{Session: name, State: session.InitialPromptPending, MayDuplicate: p.mayHaveArrived()})
		return
	}
	lease, err := lifegate.Enter(r.Context(), name)
	if err != nil {
		settleInitialPrompt(name, raised, session.InitialPromptFailed)
		writeGateErr(w, err)
		return
	}
	defer lease.Release()
	// The id names this attempt, so the driver drops a repeat of it and not one the member asks for.
	awaitOutcome(m, p)
	held, refuse := sendProjectPrompt(m, agents.TurnInput{Prompt: text, Attachments: p.Files,
		ClientMessageID: p.messageID(), OwnTurn: true, Draft: p.Draft, Origin: turnOrigin(p.source(), p.Spawn)}, p.Draft)
	if refuse != nil {
		settleInitialPrompt(name, raised, session.InitialPromptFailed)
		refuse(w)
		return
	}
	if p.memberTask() != "" && p.Spawn == "" {
		mirrorUserInputAsync(name, p.Task)
	}
	// Accepted is not arrived: a stop can drop it from the queue, and the runtime can refuse the
	// turn. noteProjectPromptTaken settles it once the runtime has it.
	settleInitialPrompt(name, raised, session.InitialPromptUnknown)
	state := session.InitialPromptUnknown
	if m, ok := session.ReadMeta(name); ok && m.InitialPromptState != "" {
		state = m.InitialPromptState
	}
	httpx.WriteJSON(w, http.StatusOK, projectDeliverWire{Session: name, State: state, MayDuplicate: p.mayHaveArrived(), Held: held})
}

// sendProjectPrompt gives a Managed session its first prompt as a create does: a stop-after-turn
// armed at the launch is for this very turn, so it stays, which /input would take for new work.
// refuse writes the answer when nothing was sent.
func sendProjectPrompt(m session.Meta, in agents.TurnInput, draft *DraftRef) (held bool, refuse func(http.ResponseWriter)) {
	if st := promptBlocker(m.Name); st != "" {
		return false, func(w http.ResponseWriter) { writeBlockedErr(w, st, m.Kind) }
	}
	d, ok := driverOf(m)
	if !ok {
		return false, func(w http.ResponseWriter) {
			httpx.WriteErr(w, http.StatusNotImplemented, "driver_unavailable", msgDriverUnavailable)
		}
	}
	h, err := resumeManagedAs(d, m, true, true)
	// After the resume and with nothing else before the input: starting a runtime takes long enough
	// for the record a draft was made from to change.
	if err == nil && draftHolds(draft) != nil {
		return false, writeDraftLapsed
	}
	if err == nil {
		if qs, ok := h.(agents.QueueingSender); ok {
			held, err = qs.SendQueued(in)
		} else {
			err = h.Send(in)
		}
	}
	if errors.Is(err, agents.ErrQuestionPending) {
		return false, func(w http.ResponseWriter) {
			httpx.WriteErr(w, http.StatusConflict, "question_pending", "a question is awaiting an answer; answer it via the question card, not free text")
		}
	}
	if err != nil {
		return false, func(w http.ResponseWriter) { writeRuntimeErr(w, err) }
	}
	acceptedTurns.Add(m.Name, in.ClientMessageID)
	markSessionWorking(m.Name)
	return held, nil
}

// deliverProjectPromptFn types the prompt in the background, as a create does. A variable so
// that tests need no tmux.
var (
	deliverProjectPromptFn = deliverInitialPromptAsync
	deliverDraftPromptFn   = deliverGatedPromptAsync
)

// attach takes the uploads of the session, and nothing else: the paths go into the prompt.
func (p *projectPrompt) attach(m session.Meta, files []string) error {
	dir := pastedDir(session.UUID(m.Dir, m.Name))
	for _, f := range files {
		if filepath.Dir(f) != dir || filepath.Join(dir, filepath.Base(f)) != f {
			return fmt.Errorf("not an upload of this session: %q", f)
		}
		if fi, err := os.Lstat(f); err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("the uploaded file is gone: %q", filepath.Base(f))
		}
	}
	p.Files = files
	return nil
}

// metaGone is raiseProjectPrompt's answer for a session deleted meanwhile.
const metaGone = "gone"

// raiseProjectPrompt raises the session's initial prompt to pending and stores p, whose attempt
// this is. Both happen under the meta lock, which a delete takes to remove the meta: a prompt
// stored after that would outlive its session. Only for a repeat does the state found (prev)
// speak of this prompt: it is raised again only when again asks for it and it neither arrived nor
// is on its way, and with duplicate alone when it is not known to have failed. raised is 0 when nothing was raised.
//
// seen is the state the caller decided on. Once an attempt has failed since, its role has to be
// given back first (unappoint), which the caller did not do.
func raiseProjectPrompt(name string, p projectPrompt, seen string, again, duplicate bool) (prev string, raised initialRaise, err error) {
	prev = metaGone
	// Checked: an attempt sent over a state that still says "failed" would be sent again later
	// without a word about a duplicate.
	_, wrote, werr := updateSessionMetaChecked(name, func(m *session.Meta) bool {
		prev = promptStateLocked(*m)
		if prev == session.InitialPromptPending || p.Attempts > 1 && (prev != seen || prev == session.InitialPromptDelivered || !again || p.mayHaveArrived() && !duplicate) {
			return false
		}
		if err = projectPrompts.Write(name, p); err != nil {
			return false
		}
		m.InitialPromptState = session.InitialPromptPending
		m.InitialPromptReason, m.InitialPromptDetail = "", ""
		raised = raiseInitialPromptLocked(name)
		return true
	})
	if werr != nil {
		err = werr
		dropInitialRaise(name, raised)
	}
	if !wrote {
		raised = 0
	}
	return prev, raised, err
}

// storeProjectPrompt keeps the prompt of a session about to be published. Without it nothing
// could be sent or repeated, so the launch does not go on when it fails.
func (c *createRun) storeProjectPrompt(m session.Meta) bool {
	if c.req.projectPrompt == nil {
		return true
	}
	if err := projectPrompts.Write(m.Name, *c.req.projectPrompt); err != nil {
		log.Printf("launch %s: the first prompt was not stored: %v", m.Name, err)
		abandonLaunch(m)
		httpx.WriteErr(c.w, http.StatusInternalServerError, "project_prompt_not_stored", err.Error())
		return false
	}
	return true
}
