package codex

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Questions a model puts with request_user_input_async. Newer models have that tool instead of
// request_user_input, and it sends no server request: the question is an agentMessage item with
// delivery "async", the tool returns at once, and the model then sleeps, works on or ends its
// turn. Nothing in the thread's status says that a person is awaited, and the answer is ordinary
// user input in the envelope below: turn/steer while the turn runs (it ends the model's sleep),
// turn/start once it ended (measured, codex-cli 0.180.0).

// asyncAsk is one such question, waiting on a person. It outlives the turn that asked it.
type asyncAsk struct {
	inter  *agents.Interaction
	turnID string     // the turn that asked it
	cl     *appClient // the connection it arrived on; nil when it was read back from the thread
}

// askMarks holds, per slot sid, the ids of the async questions that were withdrawn, one per line.
// The thread keeps the question and not that, so without the mark one that was cancelled, or
// carried over by a stop, would come back when the thread is resumed. An answered one needs no
// mark: its reply is in the thread.
var askMarks = agents.NewSidStore("codex-async-asked")

// wireItem is the part of a thread item that says a question was put or answered.
type wireItem struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Delivery  string `json:"delivery"`
	Questions []struct {
		Title   string   `json:"title"`
		Options []string `json:"options"`
	} `json:"questions"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// UnmarshalJSON reads the two item types used here and only the type of every other. Fields of the
// same name differ between types (reasoning's content is a list of strings), and one item that does
// not decode must not fail the whole thread response.
func (it *wireItem) UnmarshalJSON(b []byte) error {
	var head struct {
		Type string `json:"type"`
	}
	*it = wireItem{}
	if json.Unmarshal(b, &head) != nil {
		return nil
	}
	if head.Type == "agentMessage" || head.Type == "userMessage" {
		type plain wireItem
		if json.Unmarshal(b, (*plain)(it)) != nil {
			*it = wireItem{}
		}
	}
	it.Type = head.Type
	return nil
}

func (it wireItem) question() (*agents.Interaction, bool) {
	if it.Type != "agentMessage" || it.Delivery != "async" || it.ID == "" || len(it.Questions) == 0 {
		return nil, false
	}
	inter := &agents.Interaction{ID: it.ID, Kind: agents.InteractionQuestion}
	for _, q := range it.Questions {
		tq := transcript.Question{ID: it.ID, Question: q.Title}
		for _, o := range q.Options {
			tq.Options = append(tq.Options, transcript.Option{Label: o})
		}
		inter.Questions = append(inter.Questions, tq)
	}
	return inter, true
}

func (it wireItem) userText() string {
	var sb strings.Builder
	for _, c := range it.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	return sb.String()
}

// wireTurn is one turn of a thread/resume or thread/fork response.
type wireTurn struct {
	ID     string     `json:"id"`
	Status string     `json:"status"`
	Items  []wireItem `json:"items"`
}

// openAsks reads the questions still waiting out of a thread's turns. A reply closes the ones it
// names and any other message from the user closes all, and so does the end of the turn that
// asked, unless it completed.
func openAsks(turns []wireTurn) []*asyncAsk {
	var open []*asyncAsk
	for _, t := range turns {
		for _, it := range t.Items {
			if inter, ok := it.question(); ok {
				open = append(open, &asyncAsk{inter: inter, turnID: t.ID})
				continue
			}
			if it.Type != "userMessage" {
				continue
			}
			if ids := repliedAsks(it.userText()); len(ids) > 0 {
				open = withoutAsks(open, ids)
			} else {
				open = nil
			}
		}
		if t.Status != "completed" && t.Status != "inProgress" {
			open = slices.DeleteFunc(open, func(a *asyncAsk) bool { return a.turnID == t.ID })
		}
	}
	return open
}

func withoutAsks(asks []*asyncAsk, ids []string) []*asyncAsk {
	return slices.DeleteFunc(asks, func(a *asyncAsk) bool { return slices.Contains(ids, a.inter.ID) })
}

// pending is the question the session waits on: the server request, which blocks the turn, before
// the oldest async one. Caller holds h.mu.
func (h *threadHandle) pending() *agents.Interaction {
	if h.inter != nil {
		return h.inter
	}
	if len(h.asks) > 0 {
		return h.asks[0].inter
	}
	return nil
}

// asyncQuestionID is the async question the session shows, "" for none.
func (h *threadHandle) asyncQuestionID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.inter == nil && len(h.asks) > 0 {
		return h.asks[0].inter.ID
	}
	return ""
}

// leftOpen is the question a turn that ends as st leaves open, nil for none. Caller holds h.mu.
func (h *threadHandle) leftOpen(st agents.TurnState) *agents.Interaction {
	if st == agents.TurnCompleted && h.inter == nil && len(h.asks) > 0 {
		return h.asks[0].inter
	}
	return nil
}

// waitingAsk is the id of a question that is not settled, one whose answer is on its way included,
// "" for none. except is a turn whose own questions end with it. Caller holds h.mu.
func (h *threadHandle) waitingAsk(except string) string {
	for _, a := range h.asks {
		if except == "" || a.turnID != except {
			return a.inter.ID
		}
	}
	for _, a := range h.answering {
		return a.inter.ID
	}
	return h.instead
}

// replaceAsks withdraws the waiting questions for in, which the member wrote instead of an answer.
// Caller holds h.mu.
func (h *threadHandle) replaceAsks(in agents.TurnInput) {
	if len(h.asks) > 0 {
		h.instead = in.ClientMessageID
	}
	h.withdrawAsks("")
}

// insteadQueued reports whether the input of replaceAsks waits in the queue. Caller holds h.mu.
func (h *threadHandle) insteadQueued() bool {
	return slices.ContainsFunc(h.tq().Items(), func(i agents.QueueItem) bool { return i.ID == h.instead })
}

// insteadOver forgets the input msgID of replaceAsks: a turn has it, or it will reach none. Caller
// holds h.mu.
func (h *threadHandle) insteadOver(msgID string) {
	if h.instead == msgID {
		h.instead = ""
	}
}

// noteIdleAsk tells the session's first work which question waits while nothing runs. With a turn
// running or input queued the turn's end tells it. Caller holds h.mu.
func (h *threadHandle) noteIdleAsk() {
	if !h.alive || h.running || h.turnID != "" || h.tq().Len() > 0 {
		return
	}
	id := h.waitingAsk("")
	if c, ok := status.ReadCarried(h.slotSid); ok && id == "" && c.Kind == "question" {
		id = cmp.Or(c.AskID, "carried") // answered or discarded on its own route
	}
	status.NoteIdleQuestion(h.slotSid, id)
}

// noteItem takes a started or completed item of the thread. The same question arrives with both.
func (h *threadHandle) noteItem(cl *appClient, turnID string, it wireItem) {
	if it.Type == "userMessage" {
		// A reply whose delivery could not be confirmed left its question up: here it arrived.
		if ids := repliedAsks(it.userText()); len(ids) > 0 {
			h.mu.Lock()
			for _, id := range ids {
				h.settleAsk(id)
				maps.DeleteFunc(h.answering, func(_ string, a *asyncAsk) bool { return a.inter.ID == id })
			}
			h.noteIdleAsk()
			h.mu.Unlock()
		}
		return
	}
	inter, ok := it.question()
	if !ok {
		return
	}
	h.mu.Lock()
	known := h.dropped || h.askDone[inter.ID] || slices.ContainsFunc(h.asks, func(a *asyncAsk) bool { return a.inter.ID == inter.ID })
	for _, a := range h.answering {
		known = known || a.inter.ID == inter.ID
	}
	if !known {
		h.asks = append(h.asks, &asyncAsk{inter: inter, turnID: turnID, cl: cl})
	}
	h.mu.Unlock()
	if !known {
		h.emit(agents.Event{Kind: "interaction", TurnState: agents.TurnWaitingInteraction, Interaction: inter})
	}
}

// settleAsk records that the question id no longer waits in this process. Caller holds h.mu.
func (h *threadHandle) settleAsk(id string) {
	h.asks = withoutAsks(h.asks, []string{id})
	if h.askDone == nil {
		h.askDone = map[string]bool{}
	}
	h.askDone[id] = true
}

// withdrawAsk settles a question without an answer, for good. Caller holds h.mu.
func (h *threadHandle) withdrawAsk(id string) {
	h.settleAsk(id)
	if ids := strings.Fields(askMarks.Read(h.slotSid)); !slices.Contains(ids, id) {
		askMarks.Write(h.slotSid, strings.Join(append(ids, id), "\n"))
	}
}

// withdrawAsks withdraws the waiting async questions that turnID asked, or all for "". Caller holds
// h.mu.
func (h *threadHandle) withdrawAsks(turnID string) {
	for _, a := range slices.Clone(h.asks) {
		if turnID == "" || a.turnID == turnID {
			h.withdrawAsk(a.inter.ID)
		}
	}
}

// withdrawDiscarded withdraws the questions whose answers a stop threw out of the queue. Caller
// holds h.mu.
func (h *threadHandle) withdrawDiscarded(d *agents.Discard) {
	if d == nil {
		return
	}
	for _, item := range d.Items {
		if a := h.answering[item.ID]; a != nil {
			delete(h.answering, item.ID)
			h.withdrawAsk(a.inter.ID)
		}
	}
}

// restoreAsks installs the questions a thread response still shows open. Caller holds h.mu.
func (h *threadHandle) restoreAsks(cl *appClient, open []*asyncAsk) {
	if marks := strings.Fields(askMarks.Read(h.slotSid)); len(marks) > 0 {
		// A mark is of no use once the thread itself closes its question.
		kept := slices.DeleteFunc(slices.Clone(marks), func(id string) bool {
			return !slices.ContainsFunc(open, func(a *asyncAsk) bool { return a.inter.ID == id })
		})
		if len(kept) < len(marks) {
			askMarks.Write(h.slotSid, strings.Join(kept, "\n"))
		}
		open = withoutAsks(open, marks)
	}
	// A shutdown carries the question over without telling this handle. The carried card is
	// answered on its own route, so the question must not wait here as well.
	if c, ok := status.ReadCarried(h.slotSid); ok {
		open = withoutAsks(open, []string{c.AskID})
	}
	// An answer still queued goes out on the new connection. One that was on its way on the old one
	// arrived if the thread shows it and is lost if not, whatever its call reports later: forgotten
	// here, that report finds nothing to put back or to queue.
	queued := map[string]bool{}
	for _, item := range h.tq().Items() {
		queued[item.ID] = item.State == agents.EntryQueued
	}
	for msgID, a := range h.answering {
		if queued[msgID] {
			open = withoutAsks(open, []string{a.inter.ID})
		} else {
			delete(h.answering, msgID)
		}
	}
	open = slices.DeleteFunc(open, func(a *asyncAsk) bool { return h.askDone[a.inter.ID] })
	// The new connection can have delivered a question after the response was made. One from an
	// older connection that the response does not show was closed meanwhile.
	for _, a := range h.asks {
		if a.cl == cl && !slices.ContainsFunc(open, func(o *asyncAsk) bool { return o.inter.ID == a.inter.ID }) {
			open = append(open, a)
		}
	}
	h.asks = open
	h.noteIdleAsk()
}

// memberSteersPastAsk reports that in should join the running turn instead of queueing behind it.
// The turn may be asleep waiting for the answer that the member is not going to give, and the
// queue would hold their message until the sleep ends. Caller holds h.mu.
func (h *threadHandle) memberSteersPastAsk(in agents.TurnInput) bool {
	return !in.OwnTurn && h.inter == nil && len(h.asks) > 0 && in.Origin.IsMember() && h.running && h.turnID != ""
}

// refusesInput reports that in has to wait for an answer first. Only the member may write past an
// async question, which withdraws it. A server request takes nothing but its answer, because the
// free text could be read as one. Caller holds h.mu.
func (h *threadHandle) refusesInput(in agents.TurnInput) bool {
	return h.inter != nil || (len(h.asks) > 0 && !in.Origin.IsMember())
}

// respondAsync answers or withdraws the waiting async question reply names. handled is false when
// it names none.
func (h *threadHandle) respondAsync(reply agents.InteractionReply) (handled bool, err error) {
	h.mu.Lock()
	if h.inter != nil || len(h.asks) == 0 || h.asks[0].inter.ID != reply.ID {
		h.mu.Unlock()
		return false, nil
	}
	ask := h.asks[0]
	notPending := fmt.Errorf("interaction %s is not pending: %w", reply.ID, agents.ErrInteractionNotPending)
	if h.dropped {
		h.mu.Unlock()
		return true, notPending
	}
	switch reply.Decision {
	case agents.DecisionCancel, agents.DecisionDeny:
		// The turn that asked may be asleep until the answer comes, so it is stopped, as for the
		// server request. A turn that has nothing to do with the question goes on.
		asking := h.turnID != "" && h.turnID == ask.turnID
		if !asking {
			h.withdrawAsk(ask.inter.ID)
			h.noteIdleAsk()
		}
		st := h.shownState()
		h.mu.Unlock()
		if asking {
			_, err := h.Interrupt(agents.InterruptOpts{})
			return true, err
		}
		h.emit(agents.Event{Kind: "turn_state", TurnState: st})
		return true, nil
	case agents.DecisionAnswer, agents.DecisionAllow:
	default:
		h.mu.Unlock()
		return true, fmt.Errorf("unsupported decision: %s", reply.Decision)
	}
	labels, err := replyLabels(ask.inter, reply)
	if err != nil {
		h.mu.Unlock()
		return true, err
	}
	if !h.alive {
		h.mu.Unlock()
		return true, agents.ReplyNotTaken(errors.New("runtime が停止しています（再開してください）"))
	}
	in := agents.TurnInput{
		Prompt:          asyncReply(ask.inter, labels),
		ClientMessageID: agents.NormalizeMsgID(""),
		Origin:          agents.Origin{Kind: agents.OriginMember},
	}
	// Taken off the list before the delivery, so a second reply finds nothing to answer, and put
	// back by reopenAsk when the runtime did not get this one.
	h.asks = h.asks[1:]
	if h.answering == nil {
		h.answering = map[string]*asyncAsk{}
	}
	h.answering[in.ClientMessageID] = ask
	cl, tid, turnID := h.client, h.tid, h.turnID
	steer := h.running && turnID != ""
	if steer {
		h.tq().AcceptOutside(in)
	} else {
		h.tq().Accept(in)
	}
	h.mu.Unlock()
	if !steer {
		h.resumePump()
		return true, nil
	}
	err = h.afterProject(cl, func(admit func() bool) error { return steerTurn(cl, tid, turnID, in, admit) })
	var rejection *rpcError
	switch {
	case err == nil:
		h.mu.Lock()
		h.answerDelivered(in)
		h.noteIdleAsk() // the turn that took it can have ended before the reply came
		st := h.shownState()
		h.mu.Unlock()
		h.emit(agents.Event{Kind: "turn_state", TurnState: st})
		return true, nil
	case errors.As(err, &rejection):
		// The turn ended just now: the answer starts the next one, unless a stop took the handle
		// or a reconnect read the question back while the call was out.
		h.mu.Lock()
		if h.dropped || h.answering[in.ClientMessageID] == nil {
			delete(h.answering, in.ClientMessageID)
			h.mu.Unlock()
			return true, agents.ReplyNotTaken(err)
		}
		h.tq().AcceptRecorded(in)
		h.mu.Unlock()
		h.resumePump()
		return true, nil
	}
	h.mu.Lock()
	h.reopenAsk(in.ClientMessageID)
	h.noteIdleAsk()
	h.mu.Unlock()
	if errors.Is(err, errWriterClosed) {
		return true, agents.ReplyNotTaken(err)
	}
	return true, fmt.Errorf("%w: %w", agents.ErrDeliveryUnconfirmed, err)
}

// answerDelivered settles the question that in answers, if any: the runtime took it. Caller holds
// h.mu.
func (h *threadHandle) answerDelivered(in agents.TurnInput) {
	h.insteadOver(in.ClientMessageID)
	if a := h.answering[in.ClientMessageID]; a != nil {
		delete(h.answering, in.ClientMessageID)
		h.settleAsk(a.inter.ID)
	}
	// A reconnect while the call was out forgot the entry and may show the question again.
	for _, id := range repliedAsks(in.Prompt) {
		h.settleAsk(id)
	}
}

// shownState is the turn state a member sees: an async question can wait while the turn runs and
// after it ended. Caller holds h.mu.
func (h *threadHandle) shownState() agents.TurnState {
	if h.pending() != nil {
		return agents.TurnWaitingInteraction
	}
	return h.state
}

// reopenAsk puts the question back whose answer msgID did not reach the runtime. Caller holds
// h.mu.
func (h *threadHandle) reopenAsk(msgID string) {
	a := h.answering[msgID]
	delete(h.answering, msgID)
	if a != nil && !h.dropped && !h.askDone[a.inter.ID] {
		h.asks = append([]*asyncAsk{a}, h.asks...)
	}
}

// replyLabels turns a reply into one answer text per question of inter.
func replyLabels(inter *agents.Interaction, reply agents.InteractionReply) ([][]string, error) {
	if len(reply.Answers) != len(inter.Questions) {
		return nil, fmt.Errorf("回答数が質問数と一致しません (%d != %d)", len(reply.Answers), len(inter.Questions))
	}
	out := make([][]string, len(reply.Answers))
	for i, a := range reply.Answers {
		for _, oi := range a.Options {
			if oi < 0 || oi >= len(inter.Questions[i].Options) {
				return nil, fmt.Errorf("質問 %d の選択肢 %d は範囲外です", i+1, oi)
			}
			out[i] = append(out[i], inter.Questions[i].Options[oi].Label)
		}
		if t := strings.TrimSpace(a.Text); len(out[i]) == 0 && t != "" {
			out[i] = []string{t}
		}
		if len(out[i]) == 0 {
			return nil, fmt.Errorf("質問 %d に回答がありません", i+1)
		}
	}
	return out, nil
}

// The reply envelope is codex's own (AnsweredQuestion in codex-rs/context-fragments), which its
// TUI and desktop app write and which the model is told to expect.
const (
	replyOpen  = "<send_user_message_question_reply>"
	replyClose = "</send_user_message_question_reply>"
	askTool    = "request_user_input_async"
	// replyFieldMax bounds the question and its id in the envelope, as codex does.
	replyFieldMax = 512
)

type askReply struct {
	Answer         string `json:"answer"`
	Question       string `json:"question"`
	QuestionItemID string `json:"questionItemId"`
}

// asyncReply is the user input that answers inter, one entry per question.
func asyncReply(inter *agents.Interaction, labels [][]string) string {
	var entries, plain []string
	bounded := true
	for i, q := range inter.Questions {
		answer := strings.Join(labels[i], ", ")
		title := q.Question
		if len(title) > replyFieldMax {
			end := replyFieldMax
			for end > 0 && !utf8.RuneStart(title[end]) {
				end--
			}
			title = title[:end]
		}
		title = strings.NewReplacer("\n", " ", "\r", " ").Replace(title)
		id := string(rawJSON([]any{askTool, inter.ID, i}))
		bounded = bounded && len(id) <= replyFieldMax
		entries = append(entries, fmt.Sprintf(`{"answer":%s,"question":%s,"questionItemId":%s}`,
			rawJSON(answer), inertJSON(title), inertJSON(id)))
		plain = append(plain, quotedReply(title, answer))
	}
	if !bounded {
		return strings.Join(plain, "\n\n")
	}
	return replyOpen + "\n[" + strings.Join(entries, ",") + "]\n" + replyClose
}

func rawJSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSpace(b.Bytes())
}

// inertJSON encodes text the model wrote. codex scans the raw message for $skill and @mention, and
// only the person's own answer may name one.
func inertJSON(s string) string {
	return strings.NewReplacer("$", `\u0024`, "@", `\u0040`).Replace(string(rawJSON(s)))
}

func quotedReply(question, answer string) string { return "> " + question + "\n\n" + answer }

func parseReply(text string) []askReply {
	body, ok := strings.CutPrefix(strings.TrimSpace(text), replyOpen)
	if !ok {
		return nil
	}
	if body, ok = strings.CutSuffix(body, replyClose); !ok {
		return nil
	}
	var many []askReply
	if json.Unmarshal([]byte(body), &many) == nil {
		return many
	}
	var one askReply
	if json.Unmarshal([]byte(body), &one) != nil || one.QuestionItemID == "" {
		return nil
	}
	return []askReply{one}
}

// askRef names one question of a request_user_input_async call.
type askRef struct {
	id    string
	index int
}

// askAnswer is the answer to one of them.
type askAnswer struct {
	askRef
	text string
}

// askAnswers is the answers text gives to async questions, nil when it is no reply.
func askAnswers(text string) []askAnswer {
	var answers []askAnswer
	for _, r := range parseReply(text) {
		var key []any
		if json.Unmarshal([]byte(r.QuestionItemID), &key) != nil || len(key) != 3 || key[0] != askTool {
			continue
		}
		id, _ := key[1].(string)
		index, ok := key[2].(float64)
		if ok && id != "" {
			answers = append(answers, askAnswer{askRef{id, int(index)}, r.Answer})
		}
	}
	return answers
}

// repliedAsks is the item ids of the async questions text answers, nil when it is no reply.
func repliedAsks(text string) []string {
	var ids []string
	for _, r := range askAnswers(text) {
		if !slices.Contains(ids, r.id) {
			ids = append(ids, r.id)
		}
	}
	return ids
}

// readableReply is text as a member should read it: a reply envelope as the question quoted over
// its answer, anything else unchanged.
func readableReply(text string) string {
	replies := parseReply(text)
	if len(replies) == 0 {
		return text
	}
	parts := make([]string, len(replies))
	for i, r := range replies {
		parts[i] = quotedReply(r.Question, r.Answer)
	}
	return strings.Join(parts, "\n\n")
}

// readableDiscard is d with its texts through readableReply. The queue keeps its own items.
func readableDiscard(d agents.Discard) agents.Discard {
	d.Items = slices.Clone(d.Items)
	for i := range d.Items {
		d.Items[i].Text = readableReply(d.Items[i].Text)
	}
	return d
}
