package opencode

// Session state on opencode 2, read through the serve API.
//
// opencode 2 keeps its data in session_v2 / session_message / session_part / session_inbox /
// session_pending.
// Reading those (and session_part) ties us to a private schema upstream says not to touch, so every read here goes
// through /api/* while a daemon can answer; only a session whose server af cannot reach is read
// from opencode.db (v2store.go).
//
// Measured on 2.0.28 against a stub OpenAI-compatible provider (testdata/v2/):
//   - GET /api/session/{id}/message returns typed messages: user, assistant (a list of
//     text / reasoning / tool content, cost and tokens per STEP), idle (one per execution,
//     with outcome succeeded|failed|interrupted and the error on a failure), compaction
//     (status running|completed|failed, with its own cost), plus framing (model-switched,
//     shell, synthetic). Pages hold 200 at most; follow cursor.next until a page comes back
//     empty or short.
//   - One user turn is several assistant messages (one per model step), where v1 stored one
//     message per turn. v1 filled `cost` by summing the steps and `tokens` from the last one;
//     v2Turns merges a run of assistant messages back into that shape so parseMessage and
//     the usage fold keep reading what they always read.
//   - A provider failure is explicit: session.step.failed, then session.execution.failed
//     carrying {type, message, status, response.body}; the assistant message carries the same
//     error and the idle message has outcome "failed". A 4xx fails at once; a 5xx is retried
//     (session.retry.scheduled) for about ninety seconds before it fails. An interrupt ends
//     with session.execution.interrupted and an idle message with outcome "interrupted", no
//     error — the stop is never mistaken for a failure.
//   - Compaction is session.compaction.started then .ended or .failed. A failed one still
//     ends its execution as succeeded, so the failure is only visible on the compaction
//     message. Its cost is on the compaction message, not on any assistant message.
//   - Input typed while a turn runs waits in GET /api/session/{id}/inbox ({payload.text});
//     an interrupt leaves it there.
//   - There is no todo route, event or table in the v2 API (measured on 2.1.4: none in /openapi.json).
//     The `todowrite` tool exists there only behind the experimental.todo config flag, which
//     defaults to false; with it off a call fails ("No tool named todowrite is currently
//     available"). With it on the list is the newest completed todowrite call's input (v2Tasks),
//     which is also how the opencode 2 TUI derives it. So Tasks is empty on a default config.
//   - The question tool is a form there (v2form.go): pending questions come from the form list.
//   - Fork copies keep time.created but get new ids, so a message older than its session is
//     a copy whose cost the source session already reported (same rule as v1).
//   - The event stream is global and every event names its session; a subagent's execution
//     events carry the child's id and must not touch the parent's handle.
//
// Where the daemon is and how to log in is apiTarget's business (v2TargetFor), so the Terminal
// route can be plugged in later without touching the readers.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// apiTarget is a v2 daemon the state readers talk to: its address and a client that already
// carries its credentials.
type apiTarget struct {
	Addr   string
	Client *http.Client
	// offline reads the conversation from opencode.db instead (v2store.go): the daemon is gone,
	// so no request can be made. Addr and Client are empty then.
	offline bool
}

// v2TargetFor says where slot m's state is read from. A managed session is served by af's own
// supervised daemon (serveapi.go's client already adds the Basic auth), and so is a Terminal one
// whose TUI is attached to it (sharedTUI). A --standalone Terminal session runs on a private
// server af cannot reach, so it is read from opencode.db (offline): its history is there, while
// its running state and forms are not, and the readers answer "unknown" for those.
var v2TargetFor = func(m session.Meta) apiTarget {
	if m.DriverKind() == session.DriverManaged && m.Route != nil {
		// Its own route server (route_serve.go); while that is down, the store.
		if addr, ok := routeServeAddr(m.Name); ok {
			return apiTarget{Addr: addr, Client: serveClient}
		}
		return apiTarget{offline: true}
	}
	if m.DriverKind() == session.DriverManaged || sharedSlot(m) {
		return apiTarget{Addr: serveAddr(), Client: serveClient}
	}
	return apiTarget{offline: true}
}

// statusError is a non-200 answer.
type statusError int

func (e statusError) Error() string { return fmt.Sprintf("opencode api: HTTP %d", int(e)) }

// v2StateTimeout bounds one state read, and v2DownFor how long a daemon that failed one is not
// asked again. The session list reads state synchronously, one slot after another, so without a
// shared verdict a hung daemon costs every slot (and every concurrent poll) a full client timeout.
var (
	v2StateTimeout = 3 * time.Second
	v2DownFor      = 2 * time.Second
)

var v2Down = struct {
	mu    sync.Mutex
	until map[string]time.Time
}{until: map[string]time.Time{}}

var errV2Down = errors.New("opencode api: daemon recently unreachable")

// get is a state read: short, and refused at once while the daemon is known to be down. A
// transport failure (not an HTTP status) marks it down for v2DownFor.
func (t apiTarget) get(path string, out any) error {
	var body bytes.Buffer
	if err := t.getBody(path, &body); err != nil {
		return err
	}
	return json.Unmarshal(body.Bytes(), out)
}

// getBody is get before the parse. An answer that does not parse is not a daemon that is down,
// so only this half can give that verdict.
func (t apiTarget) getBody(path string, body *bytes.Buffer) error {
	if t.offline {
		return errV2Offline
	}
	v2Down.mu.Lock()
	down := time.Now().Before(v2Down.until[t.Addr])
	v2Down.mu.Unlock()
	if down {
		return errV2Down
	}
	ctx, cancel := context.WithTimeout(context.Background(), v2StateTimeout)
	defer cancel()
	err := t.readCtx(ctx, path, body)
	if daemonGone(err) {
		v2Down.mu.Lock()
		v2Down.until[t.Addr] = time.Now().Add(v2DownFor)
		v2Down.mu.Unlock()
	}
	return err
}

// getTurn is the read a waiting turn makes: the client's own timeout, and no down verdict, since
// the turn counts its own consecutive failures.
func (t apiTarget) getTurn(path string, out any) error {
	if t.offline {
		return errV2Offline
	}
	return t.getCtx(context.Background(), path, out)
}

func (t apiTarget) getCtx(ctx context.Context, path string, out any) error {
	var body bytes.Buffer
	if err := t.readCtx(ctx, path, &body); err != nil {
		return err
	}
	return json.Unmarshal(body.Bytes(), out)
}

// readCtx reads the body of one GET into body. It is read whole before anybody parses it: a read that fails is a
// connection cut (bodyReadError), while a body that arrives complete and does not parse is the
// daemon's answer.
func (t apiTarget) readCtx(ctx context.Context, path string, body *bytes.Buffer) error {
	req, err := http.NewRequestWithContext(ctx, "GET", t.Addr+path, nil)
	if err != nil {
		return err
	}
	res, err := t.Client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return statusError(res.StatusCode)
	}
	if _, err := body.ReadFrom(res.Body); err != nil {
		return bodyReadError{err}
	}
	return nil
}

// bodyReadError is an answer whose body could not be read to its end.
type bodyReadError struct{ error }

func (e bodyReadError) Unwrap() error { return e.error }

// --- wire shapes ----------------------------------------------------------------

// v2Err is Session.StructuredError.
type v2Err struct {
	Type     string `json:"type"`
	Message  string `json:"message"`
	Status   int    `json:"status"`
	Response struct {
		Body string `json:"body"`
	} `json:"response"`
}

// messageError maps the error onto the shape the rest of the package renders and classifies.
// Name is v2's own type ("provider.auth", "provider.internal"), so the label says what failed.
// Retryable follows the status: a 5xx and a 429 are the provider's to recover from, and v2 has
// already retried them before it reports a failure.
func (e v2Err) messageError() messageError {
	var me messageError
	me.Name = strings.TrimSpace(e.Type)
	switch me.Name {
	case "":
		me.Name = "error"
	case "aborted":
		// An interrupted step ends with this error (measured), the same stop v1 records as
		// MessageAbortedError: not a failure, and not shown as one.
		me.Name = abortedErrorName
	}
	me.Data.Message = e.Message
	me.Data.StatusCode = e.Status
	me.Data.IsRetryable = e.Status == 429 || e.Status >= 500
	me.Data.ResponseBody = e.Response.Body
	return me
}

type v2Tokens struct {
	Input     int `json:"input"`
	Output    int `json:"output"`
	Reasoning int `json:"reasoning"`
	Cache     struct {
		Read  int `json:"read"`
		Write int `json:"write"`
	} `json:"cache"`
}

type v2ModelRef struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Variant    string `json:"variant"`
}

type v2ToolBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type v2Content struct {
	Type  string `json:"type"` // text | reasoning | tool
	Text  string `json:"text"`
	ID    string `json:"id"` // tool: the call id
	Name  string `json:"name"`
	State struct {
		Status   string          `json:"status"` // streaming | running | completed | error
		Input    json.RawMessage `json:"input"`
		Content  []v2ToolBlock   `json:"content"`
		Error    *v2Err          `json:"error"`
		Metadata struct {
			SessionID string `json:"sessionID"`
		} `json:"metadata"`
	} `json:"state"`
}

// outputText is a tool call's output as one text.
func (c v2Content) outputText() string {
	var out []string
	for _, b := range c.State.Content {
		if b.Type == "text" && b.Text != "" {
			out = append(out, b.Text)
		}
	}
	return strings.Join(out, "\n")
}

type v2Msg struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Time struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
	Text    string      `json:"text"` // user
	Agent   string      `json:"agent"`
	Model   v2ModelRef  `json:"model"`
	Content []v2Content `json:"content"`
	Cost    float64     `json:"cost"`
	Tokens  v2Tokens    `json:"tokens"`
	Error   *v2Err      `json:"error"`
	Finish  string      `json:"finish"`  // assistant: why the model stopped
	Outcome string      `json:"outcome"` // idle
	Status  string      `json:"status"`  // compaction
}

type v2SessionInfo struct {
	ID       string     `json:"id"`
	ParentID string     `json:"parentID"`
	Agent    string     `json:"agent"`
	Model    v2ModelRef `json:"model"`
	Time     struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
	} `json:"time"`
	Location struct {
		Directory string `json:"directory"`
	} `json:"location"`
}

// --- reads ----------------------------------------------------------------------

func sessionPath(ses string) string { return "/api/session/" + url.PathEscape(ses) }

// v2Session resolves the slot's opencode conversation: the id recorded for the slot (the driver
// writes it on create), else the newest root conversation in its directory that this slot itself
// can have opened (created after it). nil when there is none yet.
func (t apiTarget) v2Session(m session.Meta) (*v2SessionInfo, error) {
	if t.offline {
		return storeSession(m)
	}
	if id := sids.Read(session.UUID(m.Dir, m.Name)); id != "" {
		switch info, err := t.sessionInfo(id); {
		case err == nil:
			return info, nil
		case !errors.Is(err, statusError(http.StatusNotFound)):
			return nil, err
		}
	}
	var w struct {
		Data []v2SessionInfo `json:"data"`
	}
	if err := t.get("/api/session?limit=100&order=desc&directory="+url.QueryEscape(m.CWD()), &w); err != nil {
		return nil, err
	}
	since := metaCreatedMs(m)
	var best *v2SessionInfo
	for i := range w.Data {
		s := &w.Data[i]
		if s.ParentID != "" || s.Time.Created < since {
			continue
		}
		if best == nil || s.Time.Updated > best.Time.Updated {
			best = s
		}
	}
	return best, nil
}

// sessionInfo is the record of conversation id.
func (t apiTarget) sessionInfo(id string) (*v2SessionInfo, error) {
	if t.offline {
		return storeSessionByID(id)
	}
	var w struct {
		Data v2SessionInfo `json:"data"`
	}
	if err := t.get(sessionPath(id), &w); err != nil {
		return nil, err
	}
	return &w.Data, nil
}

// conversationEmpty reports that conversation ses certainly holds no message. A read that fails,
// or leaves a row out, proves nothing and answers false.
func (t apiTarget) conversationEmpty(ses string) bool {
	if t.offline {
		msgs, _, skipped, err := storeRead(ses)
		return err == nil && !skipped && len(msgs) == 0
	}
	p, err := t.page(sessionPath(ses) + "/message?order=asc&limit=1")
	return err == nil && len(p.msgs) == 0
}

const v2PageSize = 200

// messages reads a whole conversation, oldest first.
func (t apiTarget) messages(ses string) ([]v2Msg, error) {
	msgs, _, _, err := t.messagesRead(ses)
	return msgs, err
}

// messagesRead is messages with the stamp of what was read (0: not to be reused, turnsFor) and
// whether the store left a row out (v2Conv.Skipped); the daemon answers whole or with an error.
// The messages are shared with later reads: do not write into them.
func (t apiTarget) messagesRead(ses string) ([]v2Msg, uint64, bool, error) {
	if t.offline {
		return storeRead(ses)
	}
	var all []v2Msg
	var sums []uint64
	path := sessionPath(ses) + "/message?order=asc&limit=" + fmt.Sprint(v2PageSize)
	for page := 0; page < 1000; page++ {
		p, err := t.page(path)
		if err != nil {
			return all, 0, false, err
		}
		all = append(all, p.msgs...)
		sums = append(sums, p.sum)
		if len(p.msgs) < v2PageSize || p.next == "" {
			break
		}
		path = sessionPath(ses) + "/message?limit=" + fmt.Sprint(v2PageSize) + "&cursor=" + url.QueryEscape(p.next)
	}
	return all, stampOf(sums), false, nil
}

// v2ActiveTTL keeps the session list's several readers (one per opencode session, every poll)
// to one request. A var so a test can turn it off.
var v2ActiveTTL = 500 * time.Millisecond

var v2ActiveCache struct {
	mu   sync.Mutex
	addr string
	at   time.Time
	m    map[string]bool
	err  error
}

// active is the set of sessions the daemon is running; an idle session is not listed (measured).
// The answer, a failure included, is shared for v2ActiveTTL; the lock is not held over the request.
func (t apiTarget) active() (map[string]bool, error) {
	c := &v2ActiveCache
	c.mu.Lock()
	if c.addr == t.Addr && time.Since(c.at) < v2ActiveTTL && (c.m != nil || c.err != nil) {
		m, err := c.m, c.err
		c.mu.Unlock()
		return m, err
	}
	c.mu.Unlock()
	return t.activeNow()
}

// activeNow asks for the running set now, for a reader whose answer must not predate what it has
// already read, and shares the answer with active's callers.
func (t apiTarget) activeNow() (map[string]bool, error) {
	c := &v2ActiveCache
	var w struct {
		Data map[string]struct {
			Type string `json:"type"`
		} `json:"data"`
	}
	err := t.get("/api/session/active", &w)
	var m map[string]bool
	if err == nil {
		m = make(map[string]bool, len(w.Data))
		for id, s := range w.Data {
			m[id] = s.Type != "" && s.Type != "idle"
		}
	}
	c.mu.Lock()
	c.addr, c.at, c.m, c.err = t.Addr, time.Now(), m, err
	c.mu.Unlock()
	return m, err
}

// liveStateV2 is LiveState: working while the daemon lists the session as running,
// idle otherwise. "" (unknown, fall back to the status plugin) when the daemon cannot be asked —
// the same refusal to claim idle from no information that LiveState documents. The store
// (offline) says nothing about a running turn, not even that there is no conversation yet: a
// standalone pane's conversation can be missing from it while its turn runs, so it is all "".
func liveStateV2(t apiTarget, m session.Meta) string {
	if t.offline {
		return ""
	}
	info, err := t.v2Session(m)
	if err != nil {
		return ""
	}
	if info == nil {
		return "idle" // no conversation yet — sitting at the composer
	}
	act, err := t.active()
	if err != nil {
		return ""
	}
	if act[info.ID] {
		// A turn waiting on a form is active as far as /active is concerned (measured), so the
		// form list is what tells a question from work. Asked only for a running session.
		if len(pendingFormsV2(t, m, info.ID)) > 0 {
			return "question"
		}
		return "working"
	}
	return "idle"
}

// compactingV2: a compaction is being written for the slot's conversation. Under Managed the
// driver's event-fed flag (session.compaction.started/ended/failed) is the answer, and every turn
// end clears it; with no handle the newest compaction message's status says it.
func compactingV2(t apiTarget, m session.Meta) bool {
	if h := handleFor(m.Name); h != nil {
		return h.isCompacting()
	}
	info, err := t.v2Session(m)
	if err != nil || info == nil {
		return false
	}
	act, err := t.active()
	if err != nil || !act[info.ID] {
		return false
	}
	var w struct {
		Data []v2Msg `json:"data"`
	}
	if t.get(sessionPath(info.ID)+"/message?type=compaction&order=desc&limit=1", &w) != nil || len(w.Data) == 0 {
		return false
	}
	return w.Data[0].Status == "running"
}

// queuedV2 lists the input waiting in the session's inbox, in arrival order. Only user input is
// shown; a queued compaction or move is not something the member typed.
func queuedV2(t apiTarget, ses string) []string {
	var w struct {
		Data []struct {
			Type    string `json:"type"`
			Payload struct {
				Text string `json:"text"`
			} `json:"payload"`
		} `json:"data"`
	}
	if t.get(sessionPath(ses)+"/inbox", &w) != nil {
		return nil
	}
	var out []string
	for _, it := range w.Data {
		if s := strings.TrimSpace(it.Payload.Text); it.Type == "user" && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func readTranscriptV2(t apiTarget, m session.Meta) agents.TranscriptData {
	c, err := t.conversation(m)
	t, info, msgs := c.T, c.Info, c.Msgs
	if err != nil || info == nil {
		td := agents.TranscriptData{Path: t.Addr}
		managedEnrich(m, &td)
		return td
	}
	markStoreRunning(&c, m)
	turns := turnsFor(c)
	td := agents.TranscriptData{
		Turns:      turns,
		Path:       t.Addr + sessionPath(info.ID),
		Mode:       v2Mode(info, msgs),
		Queued:     queuedV2(t, info.ID),
		Compacting: compactingV2(t, m),
		Tasks:      v2Tasks(msgs),
	}
	td.Pending = questionsV2(pendingFormsV2(t, m, info.ID))
	managedEnrich(m, &td)
	return td
}

// v2Tasks is the ToDo list: the todos of the newest completed `todowrite` call (the tool resends
// the whole list every time, so the latest wins). nil when the conversation has none, which is
// every conversation on a default config (the tool is behind experimental.todo, v2state.go header).
func v2Tasks(msgs []v2Msg) []transcript.Task {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Type != "assistant" {
			continue
		}
		for j := len(msgs[i].Content) - 1; j >= 0; j-- {
			c := msgs[i].Content[j]
			if c.Type != "tool" || c.Name != "todowrite" || c.State.Status != "completed" {
				continue
			}
			var in struct {
				Todos []struct {
					Content string `json:"content"`
					Status  string `json:"status"`
				} `json:"todos"`
			}
			if json.Unmarshal(c.State.Input, &in) != nil {
				continue
			}
			var out []transcript.Task
			for n, td := range in.Todos {
				if td.Content == "" {
					continue
				}
				st := td.Status
				if st == "" {
					st = "pending"
				}
				out = append(out, transcript.Task{ID: strconv.Itoa(n + 1), Subject: td.Content, Status: st})
			}
			return out
		}
	}
	return nil
}

// v2Mode is the conversation's current agent normalized to "plan" | "normal", from the newest
// assistant message (v1 read the newest message's agent) and else the session's own.
func v2Mode(info *v2SessionInfo, msgs []v2Msg) string {
	agent := info.Agent
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Type == "assistant" && msgs[i].Agent != "" {
			agent = msgs[i].Agent
			break
		}
	}
	switch agent {
	case "":
		return ""
	case "plan":
		return "plan"
	}
	return "normal"
}

func usageTurnsV2(t apiTarget, m session.Meta) []transcript.Turn {
	turns, _ := readUsageV2(t, m)
	return turns
}

// readUsageV2 is usageTurnsV2 with whether the fold may record the reading: the conversation was
// read whole, and the daemon said what runs. Without that list no turn is marked Open, and a row
// recorded while it can still grow loses the rest for good; the next pass reads again.
func readUsageV2(t apiTarget, m session.Meta) ([]transcript.Turn, bool) {
	id := SlotSessionID(m) // before the read: /new can move the record while it runs
	c, err := t.conversation(m)
	markStoreRunning(&c, m) // the fold records a row once; a settle takes everything and needs none
	turns, ok := usageOfConv(c, err, m)
	for i := range turns {
		turns[i].ConvRecorded = id != "" && turns[i].Conv == id
	}
	return turns, ok && !c.ActiveUnknown
}

// conversationUsageV2 is conversation id for the ledger, whatever conversation the slot is on
// now (agents.UsageConversations). A failed read is never taken as "gone": the store this process
// opens need not be the one the slot's server writes.
func conversationUsageV2(t apiTarget, m session.Meta, id string) agents.ConversationUsage {
	c, err := t.conversationByID(id)
	if err != nil {
		return agents.ConversationUsage{}
	}
	markStoreRunning(&c, m)
	var last int64
	seen := func(msgs []v2Msg) {
		for _, msg := range msgs {
			last = max(last, msg.Time.Created, msg.Time.Completed)
		}
	}
	seen(c.Msgs)
	for _, k := range c.Kids {
		seen(k.Msgs)
	}
	r := agents.ConversationUsage{
		// The id was recorded from this slot's own reading, so its calls ran on this slot's server.
		Turns:  v2TurnsBound(c, true, ledgerBinder(m)),
		Live:   c.Running || slices.ContainsFunc(c.Kids, func(k v2Kid) bool { return k.Running }),
		Unsure: c.ActiveUnknown,
		OK:     !c.Partial && !c.Unread && !c.KidUnread,
	}
	if last > 0 {
		r.LastActive = time.UnixMilli(last)
	}
	return r
}

// settleUsageV2 is readUsageV2 for a settle (agents.UsageSettler), which no later pass follows.
// When the daemon answers but serves none of the conversation — its record or its first messages
// fail — it is read from the store, under the slot's recorded id only: a conversation the daemon
// found by directory can be another session's.
//
// A store that left out a row it could not decode is not taken either: it lacks that row's spend,
// and its turns are numbered without it.
//
// Nothing else is taken from the store, so that the two are never compared or mixed. Where the
// daemon served a part (later pages, or all but a subagent), that part stands: the store can hold
// less of it, and turns recorded so far can have been numbered without that subagent, which the
// fold, going by position, would answer by appending the ones it moves a second time. For the same
// reason the daemon is not asked twice.
func settleUsageV2(t apiTarget, m session.Meta) ([]transcript.Turn, bool) {
	c, err := t.conversation(m)
	turns, ok := usageOfConv(c, err, m)
	id := sids.Read(session.UUID(m.Dir, m.Name))
	// A record that is not found sends the daemon to the newest conversation in the directory, which
	// may be another slot's, just opened: nothing of this one was served then either. An offline
	// reading is the store's own, whole or failed.
	other := id != "" && c.Info != nil && c.Info.ID != id
	none := !c.T.offline && (err != nil || c.Info == nil || c.Unread || other) && len(c.Msgs) == 0
	var serr error
	if none && id != "" {
		var st v2Conv
		st, serr = storeConversation(id)
		if serr == nil && st.Skipped {
			serr = errStoreSkipped
		}
		if serr == nil && !st.Partial {
			if stored, _ := usageOfConv(st, nil, m); len(stored) > 0 {
				return stored, true
			}
		}
	}
	// A daemon that just has no conversation for a slot with no recorded id is not a failure.
	if !ok || c.Unread || c.KidUnread || (none && id != "") {
		log.Printf("usage: settle %s: the opencode conversation could not be read whole; spend not recorded yet may be lost (daemon: %v, store: %v)",
			m.Name, err, serr)
	}
	return turns, ok
}

// usageOfConv is the ledger's reading of what conversation returned.
func usageOfConv(c v2Conv, err error, m session.Meta) ([]transcript.Turn, bool) {
	if err != nil || c.Info == nil {
		return nil, err == nil
	}
	// Only a conversation this slot's recorded id names is known to have run on this slot's server:
	// without the id the conversation was found by directory and may be another server's.
	var bind bindFn
	if id := sids.Read(session.UUID(m.Dir, m.Name)); id != "" && id == c.Info.ID {
		bind = ledgerBinder(m)
	}
	return v2TurnsBound(c, true, bind), !c.Partial
}

func recallSettingsV2(t apiTarget, m session.Meta) agents.RecalledSettings {
	info, err := t.v2Session(m)
	if err != nil || info == nil {
		return agents.RecalledSettings{}
	}
	var r agents.RecalledSettings
	if info.Model.ProviderID != "" && info.Model.ID != "" {
		r.Model = info.Model.ProviderID + "/" + info.Model.ID
	}
	if info.Agent == "plan" {
		r.Mode = "plan"
	} else if info.Agent != "" {
		r.Mode = "normal"
	}
	return r
}

// resolveForkAtV2 validates a mirror anchor against the slot's own conversation: the anchor must
// be a message of THIS conversation, and "include" moves it to
// just before the next user message. source is the conversation it was resolved against, so the caller
// can fork exactly that one (agents.ForkAtPinner).
func resolveForkAtV2(t apiTarget, m session.Meta, at agents.ForkPoint) (point, source string, err error) {
	info, err := t.v2Session(m)
	if err != nil {
		return "", "", errors.New("opencode の会話ストアを読めません / cannot read the opencode conversation store")
	}
	if info == nil {
		return "", "", agents.ErrNoConversationToFork
	}
	msgs, err := t.messages(info.ID)
	if err != nil {
		return "", "", errors.New("opencode の会話ストアを読めません / cannot read the opencode conversation store")
	}
	idx := -1
	for i, mm := range msgs {
		if mm.ID == at.Anchor {
			idx = i
			break
		}
	}
	// A subagent turn lives in a child session, which this list does not contain, so it is
	// refused here as "not found" along with a stray id.
	if idx < 0 {
		return "", "", agents.ErrForkPointNotFound
	}
	if !at.Include {
		return at.Anchor, info.ID, nil
	}
	for _, mm := range msgs[idx+1:] {
		if mm.Type == "user" {
			return mm.ID, info.ID, nil
		}
	}
	return "", info.ID, nil
}

// --- messages → turns -----------------------------------------------------------

// v2Stamped is a turn with the creation time it sorts by when the parent's and its subagents'
// messages are interleaved.
type v2Stamped struct {
	created int64
	turn    transcript.Turn
}

// v2Turns turns a conversation (and its subagents') into the transcript the Console renders, by
// rewriting each message in v1's stored shape and handing it to parseMessage: one reader decides
// what a turn looks like on both majors. With usage set it also returns a CostOnly turn for every
// billed message that shows nothing (an empty failed step, a compaction).
func v2Turns(c v2Conv, usage bool) []transcript.Turn { return v2TurnsBound(c, usage, nil) }

// v2TurnsBound is v2Turns with bind, which names the connection binding of a call on a route made
// at a time (unix ms), "" for none; nil binds nothing.
func v2TurnsBound(c v2Conv, usage bool, bind bindFn) []transcript.Turn {
	win := modelWindowLookup()
	cwd := c.Info.Location.Directory
	all := v2SessionTurnsBound(c.Msgs, cwd, c.Info.Time.Created, false, usage, win, bind)
	for _, k := range c.Kids {
		kid := v2SessionTurnsBound(k.Msgs, cwd, k.Born, true, usage, win, bind)
		// Everything a running child can still add, growth of this turn included, sorts at or
		// after its newest turn, whatever that turn's role is.
		if k.Running && len(kid) > 0 {
			kid[len(kid)-1].turn.Open = true
		}
		all = append(all, kid...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].created < all[j].created })
	out := make([]transcript.Turn, len(all))
	for i, s := range all {
		s.turn.Idx = i
		s.turn.Conv = c.Info.ID
		out[i] = s.turn
	}
	// The conversation's own newest answer can still grow while a subagent's turn created after it
	// is already there. Without the mark the fold would close that answer's row at what it shows
	// now and never record the steps it adds. It holds for the whole execution, between two steps
	// too: the next step joins this same turn. The conversation has to be running as well: one whose
	// server was killed never gets its idle message, and would hold every later row back for good.
	_, growing := unendedSince(c.Msgs)
	if usage {
		// A running compaction's cost joins the newest answer's row too. It adds nothing /output
		// sends, so only the ledger's reading waits for it.
		_, growing = busySince(c.Msgs)
	}
	switch p := lastMainTurn(out); {
	case !c.Running || !growing || p == len(out)-1:
	case p >= 0 && out[p].Role == "assistant":
		out[p].Open = true
	case usage:
		// Nothing of the answer to the newest prompt shows yet. The daemon lists a step only once it
		// says something, dated when the model was asked (measured 2.6.7), so it will sort among the
		// subagent turns behind the prompt and move their numbers. /output must not get this mark:
		// it would re-send those turns on every poll while a question waits for its answer.
		out[p+1].Open = true
	}
	return out
}

// v2Child is a subagent session the conversation started, and the creation time (unix ms) of the
// message whose tool call started it.
type v2Child struct {
	ID string
	At int64
}

// lastMainTurn is the position of the newest turn that is not a subagent's, -1 when there is none.
func lastMainTurn(turns []transcript.Turn) int {
	i := len(turns) - 1
	for i >= 0 && turns[i].Sidechain {
		i--
	}
	return i
}

// v2Children lists the subagent sessions the conversation's subagent tool calls started.
func v2Children(msgs []v2Msg) []v2Child {
	seen := map[string]bool{}
	var out []v2Child
	for _, m := range msgs {
		for _, c := range m.Content {
			if id := c.State.Metadata.SessionID; c.Type == "tool" && c.Name == "subagent" && id != "" && !seen[id] {
				seen[id] = true
				out = append(out, v2Child{ID: id, At: m.Time.Created})
			}
		}
	}
	return out
}

func v2SessionTurns(msgs []v2Msg, cwd string, born int64, sidechain, usage bool, win windowFn) []v2Stamped {
	return v2SessionTurnsBound(msgs, cwd, born, sidechain, usage, win, nil)
}

// bindFn names the connection binding of one call, from its route, whether it reported a cost, and
// the instants (unix ms) it ran; "" is none (bind_intervals.go).
type bindFn func(route string, paid bool, times ...int64) string

func v2SessionTurnsBound(msgs []v2Msg, cwd string, born int64, sidechain, usage bool, win windowFn, bind bindFn) []v2Stamped {
	var out []v2Stamped
	add := func(created int64, t transcript.Turn) {
		t.Sidechain = sidechain
		out = append(out, v2Stamped{created, t})
	}
	// span is the binding of the calls of one message or run: every step's start and end count, so
	// a restart between two steps leaves none.
	span := func(route string, cost float64, msgs ...v2Msg) string {
		if bind == nil || route == "" {
			return ""
		}
		var times []int64
		for _, m := range msgs {
			if m.Time.Completed < m.Time.Created || m.Time.Created <= 0 {
				return "" // no end instant (the daemon went away mid-step), or one before the start
			}
			times = append(times, m.Time.Created, m.Time.Completed)
		}
		return bind(route, cost > 0, times...)
	}
	costOnly := func(created int64, id, model, route, billing, conn string, cost float64) {
		if usage && cost > 0 {
			add(created, transcript.Turn{Role: "assistant", CostOnly: true, CostUSD: cost,
				TS: msTS(created), ExactTS: msExactTS(created), Model: model, Route: route, Billing: billing, Connection: conn, AnchorID: id})
		}
	}
	shownErr := "" // the failure the last assistant run already rendered, so its idle message does not repeat it
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		switch m.Type {
		case "user":
			shownErr = ""
			data := v1Data(map[string]any{"role": "user", "time": map[string]any{"created": m.Time.Created}, "path": map[string]any{"cwd": cwd}})
			if t, ok := parseMessage(m.ID, data, [][]byte{v1Part(map[string]any{"type": "text", "text": m.Text})}, 0, win); ok {
				add(m.Time.Created, t)
			}
		case "assistant":
			j := i
			for j+1 < len(msgs) && msgs[j+1].Type == "assistant" {
				j++
			}
			run := msgs[i : j+1]
			i = j
			data, parts := v2AssistantRun(run, cwd)
			created := run[0].Time.Created
			copied := created > 0 && created < born
			last := run[len(run)-1]
			if last.Error != nil {
				shownErr = last.Error.Type + "\x00" + last.Error.Message
			}
			t, ok := parseMessage(run[0].ID, data, parts, 0, win)
			if !ok {
				if !copied {
					costOnly(created, run[0].ID, last.Model.ID, v2RunRoute(run), v2RunBilling(run), span(v2RunRoute(run), v2RunCost(run), run...), v2RunCost(run))
				}
				continue
			}
			if copied {
				t.CostUSD, t.Copied = 0, true
			}
			t.Route = v2RunRoute(run)
			t.Billing = v2RunBilling(run)
			if !copied { // a forked copy ran on whatever served the original
				t.Connection = span(t.Route, v2RunCost(run), run...)
			}
			add(created, t)
		case "idle":
			// A failure with no assistant message to carry it (the model was never reached) would
			// otherwise leave no trace in the mirror; one the assistant run already shows is not
			// repeated.
			if m.Outcome == "failed" && m.Error != nil && shownErr != m.Error.Type+"\x00"+m.Error.Message {
				add(m.Time.Created, v2ErrorTurn(m.ID, m.Time.Created, cwd, m.Error, win))
			}
			shownErr = ""
		case "compaction":
			shownErr = ""
			copied := m.Time.Created > 0 && m.Time.Created < born
			if m.Status == "failed" && m.Error != nil {
				add(m.Time.Created, v2ErrorTurn(m.ID, m.Time.Created, cwd, m.Error, win))
			}
			if !copied {
				route := usagex.RouteOfOpencodeProvider(m.Model.ProviderID)
				costOnly(m.Time.Created, m.ID, m.Model.ID, route, usagex.BillingOfOpencodeCall(route, m.Cost), span(route, m.Cost, m), m.Cost)
			}
		}
	}
	return out
}

// v2ErrorTurn is a turn that holds nothing but its failure.
func v2ErrorTurn(id string, created int64, cwd string, e *v2Err, win windowFn) transcript.Turn {
	data := v1Data(map[string]any{"role": "assistant", "time": map[string]any{"created": created}, "path": map[string]any{"cwd": cwd},
		"error": e.messageError()})
	t, _ := parseMessage(id, data, nil, 0, win)
	return t
}

// v2RunRoute is the route of a run of assistant messages folded into one turn: the route all of
// its messages share, "" when any of them differs or has none. The run is read as one message
// (last model, summed cost), so taking the last message's provider alone would file the cost of
// an earlier step under a route that did not serve it.
func v2RunRoute(run []v2Msg) string {
	route := usagex.RouteOfOpencodeProvider(run[0].Model.ProviderID)
	for _, m := range run[1:] {
		if usagex.RouteOfOpencodeProvider(m.Model.ProviderID) != route {
			return ""
		}
	}
	return route
}

// v2RunBilling is the billing every message of the run proves, "" when any of them proves none or
// they differ: the run's cost is summed, so one unpriced step would hide inside a metered total.
func v2RunBilling(run []v2Msg) string {
	route := v2RunRoute(run)
	billing := ""
	for i, m := range run {
		b := usagex.BillingOfOpencodeCall(route, m.Cost)
		if i > 0 && b != billing {
			return ""
		}
		billing = b
	}
	return billing
}

func v2RunCost(run []v2Msg) float64 {
	var c float64
	for _, m := range run {
		c += m.Cost
	}
	return c
}

// v2AssistantRun is one turn's assistant messages as v1's single message row plus its part rows:
// cost summed over the steps, tokens from the last one, completed only once the last step is.
func v2AssistantRun(run []v2Msg, cwd string) ([]byte, [][]byte) {
	first, last := run[0], run[len(run)-1]
	d := map[string]any{
		"role": "assistant", "modelID": last.Model.ID, "providerID": last.Model.ProviderID,
		"variant": last.Model.Variant, "agent": last.Agent, "cost": v2RunCost(run),
		"tokens": map[string]any{"input": last.Tokens.Input, "output": last.Tokens.Output,
			"cache": map[string]any{"read": last.Tokens.Cache.Read, "write": last.Tokens.Cache.Write}},
		"time": map[string]any{"created": first.Time.Created, "completed": last.Time.Completed},
		"path": map[string]any{"cwd": cwd},
	}
	var parts [][]byte
	for _, m := range run {
		if m.Error != nil {
			d["error"] = m.Error.messageError()
		}
		parts = append(parts, v2PartRows(m.Content)...)
	}
	return v1Data(d), parts
}

var subagentWrapper = regexp.MustCompile(`(?s)^\s*<subagent[^>]*>\n?(.*?)\n?</subagent>\s*$`)

// v2PartRows rewrites message content as v1 part rows. Tool names follow v1's where the
// display depends on them: v2's subagent tool is v1's task, and v2's edit/write take `path`
// where v1's took `filePath`.
func v2PartRows(content []v2Content) [][]byte {
	var rows [][]byte
	for _, c := range content {
		switch c.Type {
		case "text", "reasoning":
			rows = append(rows, v1Part(map[string]any{"type": c.Type, "text": c.Text}))
		case "tool":
			name := c.Name
			var in map[string]any
			_ = json.Unmarshal(c.State.Input, &in)
			if in == nil {
				in = map[string]any{}
			}
			switch name {
			case "subagent":
				name = "task"
				if a, ok := in["agent"]; ok {
					in["subagent_type"] = a
				}
			case "edit", "write":
				if p, ok := in["path"]; ok && in["filePath"] == nil {
					in["filePath"] = p
				}
			}
			output := c.outputText()
			if c.State.Error != nil {
				output = c.State.Error.Message
			}
			if c.Name == "subagent" {
				if g := subagentWrapper.FindStringSubmatch(output); g != nil {
					output = g[1]
				}
			}
			rows = append(rows, v1Part(map[string]any{"type": "tool", "tool": name,
				"state": map[string]any{"status": c.State.Status, "input": in, "output": output}}))
		}
	}
	return rows
}

func v1Data(v map[string]any) []byte { b, _ := json.Marshal(v); return b }
func v1Part(v map[string]any) []byte { return v1Data(v) }

func msTS(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

// msExactTS is msTS with its fraction (transcript.Turn.ExactTS).
func msExactTS(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
}

// --- execution events -----------------------------------------------------------

var v2Watches = struct {
	mu sync.Mutex
	m  map[string][]chan struct{}
}{m: map[string][]chan struct{}{}}

// watchExec wakes a waiting turn on any session.execution.* event of its session. An event is
// only a hint to look at the daemon now instead of at the next tick: the outcome itself is read
// from the API (v2LatestOutcome), which cannot be confused by an event that belongs to an earlier
// execution. Armed before the prompt is sent, so the start cannot slip between the two. stop must
// be called.
func watchExec(ses string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	v2Watches.mu.Lock()
	v2Watches.m[ses] = append(v2Watches.m[ses], ch)
	v2Watches.mu.Unlock()
	return ch, func() {
		v2Watches.mu.Lock()
		defer v2Watches.mu.Unlock()
		l := v2Watches.m[ses]
		for i, c := range l {
			if c == ch {
				v2Watches.m[ses] = append(l[:i:i], l[i+1:]...)
				break
			}
		}
		if len(v2Watches.m[ses]) == 0 {
			delete(v2Watches.m, ses)
		}
	}
}

// wakeExec never blocks the event reader.
func wakeExec(ses string) {
	v2Watches.mu.Lock()
	defer v2Watches.mu.Unlock()
	for _, ch := range v2Watches.m[ses] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// v2OutcomeBody renders an execution outcome as the body v1's blocking /message answers with,
// which is what runTurn classifies: an error envelope for a failure, an abort for an interrupt
// (runTurn then tells a stop we asked for from one we did not), and nothing for a success.
func v2OutcomeBody(kind string, e *v2Err) string {
	var env struct {
		Info struct {
			Error *messageError `json:"error,omitempty"`
		} `json:"info"`
	}
	switch kind {
	case "failed":
		if e == nil {
			e = &v2Err{Type: "execution.failed", Message: "the turn failed"}
		}
		me := e.messageError()
		env.Info.Error = &me
	case "interrupted":
		env.Info.Error = &messageError{Name: abortedErrorName}
	}
	b, _ := json.Marshal(env)
	return string(b)
}

// v2OutcomeFor finds how the execution that took the input with id after ended: the OLDEST idle
// message newer than it, so a queued input's execution that follows is never taken for this one.
// It pages back from the newest message until it passes the input. found=false with a nil error
// means no execution of this input has ended yet; an error means the record could not be read,
// which says nothing about the outcome.
func v2OutcomeFor(addr, ses, after string) (kind string, e *v2Err, found bool, err error) {
	if after == "" {
		return "", nil, false, nil
	}
	t := apiTarget{Addr: addr, Client: serveClient}
	path := sessionPath(ses) + "/message?order=desc&limit=" + fmt.Sprint(v2PageSize)
	var oldest *v2Msg
	for page := 0; page < 50; page++ {
		var w struct {
			Data   []v2Msg `json:"data"`
			Cursor struct {
				Next string `json:"next"`
			} `json:"cursor"`
		}
		if err := t.getTurn(path, &w); err != nil {
			return "", nil, false, err
		}
		passed := false
		for i := range w.Data { // newest first
			m := &w.Data[i]
			if m.ID <= after {
				passed = true
				continue
			}
			if m.Type == "idle" {
				oldest = m
			}
		}
		if passed || len(w.Data) < v2PageSize || w.Cursor.Next == "" {
			break
		}
		path = sessionPath(ses) + "/message?limit=" + fmt.Sprint(v2PageSize) + "&cursor=" + url.QueryEscape(w.Cursor.Next)
	}
	if oldest == nil {
		return "", nil, false, nil
	}
	return oldest.Outcome, oldest.Error, true, nil
}
