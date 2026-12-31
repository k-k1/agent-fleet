package sessionx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

const (
	cxTurnStart = `{"timestamp":"2026-09-30T02:25:41.600Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`
	cxAsk       = `{"timestamp":"2026-09-30T02:25:47.331Z","type":"response_item","payload":{"type":"function_call","name":"request_user_input_async","call_id":"call_q","arguments":"{\"questions\":[{\"title\":\"Which animal?\",\"options\":[\"Cat\"]}]}"}}`
	cxAskOut    = `{"timestamp":"2026-09-30T02:25:47.400Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_q","output":"{\"accepted\":true}"}}`
	cxTurnEnd   = `{"timestamp":"2026-09-30T02:25:50Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}`
	cxAnswer    = `{"timestamp":"2026-09-30T02:26:47Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Cat"}]}}`
)

// codexAsking is a Terminal codex session whose finished turn left a question open.
func codexAsking(t *testing.T, name string) (m session.Meta, sid string) {
	t.Helper()
	isolateAgentConfigDirs(t)
	m = writeModalMeta(t, name, session.KindCodex)
	sid = session.UUID(m.Dir, m.Name)
	const id = "01a0ee31-0000-7000-8000-000000000021"
	agents.NewSidStore("codex-sid").Write(sid, id)
	writeCodexRollout(t, id, cxTurnStart, cxAsk, cxAskOut, cxTurnEnd)
	return m, sid
}

func centerKinds() (kinds []string) {
	for _, e := range notice.List() {
		kinds = append(kinds, e.Kind)
	}
	return kinds
}

func bridgeQueue(t *testing.T) (msgs []bridge.Message) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(paths.AgentStateDir(), "bridge-queue", "*.json"))
	slices.Sort(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var m bridge.Message
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, m)
	}
	return msgs
}

func TestTurnEndOnAQuestionIsOneNotification(t *testing.T) {
	asked := time.Date(2026, 9, 30, 2, 25, 47, 0, time.UTC)
	end := func(sid, state string) {
		status.PersistTurnEndFor(sid, state, "", "")
		RecordSessionNotification(sid, "working", state, "Two ways to do it.")
	}

	t.Run("the turn's end tells the question", func(t *testing.T) {
		m, sid := codexAsking(t, "cxq_first")
		fakeModalTmux(t, asked.Add(-time.Minute), "")
		end(sid, "idle")
		end(sid, "idle") // a second idle hook of the same turn
		key, ev := CodexQuestionNotice(m, "call_q", nil)
		if err := notice.PutOnce(key, ev); err != nil { // the notification poll, afterwards
			t.Fatal(err)
		}
		if got := centerKinds(); !slices.Equal(got, []string{"question"}) {
			t.Errorf("center = %v, want the question alone", got)
		}
		q := bridgeQueue(t)
		if len(q) != 1 || q[0].Kind != "question" || !q[0].OnQuestion || q[0].Body != "Two ways to do it." {
			t.Errorf("bridge = %+v, want one question with the turn's text", q)
		}
	})

	t.Run("the question was told while the turn ran", func(t *testing.T) {
		m, sid := codexAsking(t, "cxq_later")
		fakeModalTmux(t, asked.Add(-time.Minute), "")
		key, ev := CodexQuestionNotice(m, "call_q", nil)
		if err := notice.PutOnce(key, ev); err != nil {
			t.Fatal(err)
		}
		end(sid, "idle")
		end(sid, "idle")
		if got := centerKinds(); !slices.Equal(got, []string{"question"}) {
			t.Errorf("center = %v, want the question alone", got)
		}
		q := bridgeQueue(t)
		if len(q) != 2 || q[0].Kind != "question" || q[0].OnQuestion ||
			q[1].Kind != "answer-ready" || !q[1].OnQuestion || q[1].Body != "Two ways to do it." {
			t.Errorf("bridge = %+v, want the question and then the turn's text", q)
		}
	})

	t.Run("the end cannot be stored for the bridge", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root writes everywhere")
		}
		m, sid := codexAsking(t, "cxq_full")
		fakeModalTmux(t, asked.Add(-time.Minute), "")
		key, ev := CodexQuestionNotice(m, "call_q", nil)
		if err := notice.PutOnce(key, ev); err != nil {
			t.Fatal(err)
		}
		mode := func(perm os.FileMode) {
			for _, d := range []string{"bridge-queue", "notification-outbox"} { // a full disk fails both
				if err := os.Chmod(filepath.Join(paths.AgentStateDir(), d), perm); err != nil {
					t.Fatal(err)
				}
			}
		}
		mode(0o500)
		t.Cleanup(func() { mode(0o700) })
		end(sid, "idle")
		mode(0o700)
		if got := centerKinds(); !slices.Equal(got, []string{"question"}) {
			t.Errorf("center = %v, want the question alone", got)
		}
		end(sid, "idle") // not marked as told, so the next hook tells it
		if got := centerKinds(); !slices.Equal(got, []string{"question"}) {
			t.Errorf("center = %v, want the question alone", got)
		}
		q := bridgeQueue(t)
		if len(q) != 2 || q[1].Kind != "answer-ready" || !q[1].OnQuestion {
			t.Errorf("bridge = %+v, want the question and then the turn's end", q)
		}
	})

	for name, c := range map[string]struct {
		state   string
		created time.Time
	}{
		"the question belongs to a process that is gone": {"idle", asked.Add(time.Minute)},
		"the turn failed": {agents.StateFailed, asked.Add(-time.Minute)},
	} {
		t.Run(name, func(t *testing.T) {
			_, sid := codexAsking(t, "cxq_none")
			fakeModalTmux(t, c.created, "")
			end(sid, c.state)
			if got := centerKinds(); len(got) != 1 || got[0] == "question" {
				t.Errorf("center = %v, want the turn's end alone", got)
			}
			if q := bridgeQueue(t); len(q) != 1 || q[0].OnQuestion {
				t.Errorf("bridge = %+v, want the turn's end as usual", q)
			}
		})
	}
}

// askingPane is a Terminal codex session behind a fake tmux. ask puts the question into its rollout;
// with askOnLoad it is put while tmux loads the text to paste. keys is what went to the pane.
func askingPane(t *testing.T, name string, askOnLoad bool) (ask func(), keys func() string) {
	t.Helper()
	logPath := fakeTmux(t)
	bin := filepath.Dir(logPath)
	const id = "01a0ee31-0000-7000-8000-000000000022"
	m := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex}
	session.WriteMeta(m)
	agents.NewSidStore("codex-sid").Write(session.UUID(m.Dir, m.Name), id)
	writeCodexRollout(t, id, cxTurnStart)
	rollout, _ := filepath.Glob(filepath.Join(paths.HomeDir(), ".codex", "sessions", "*", "*", "*", "*.jsonl"))
	question := cxAsk + "\n" + cxAskOut + "\n"
	writeFile(t, filepath.Join(bin, "question"), question)
	onLoad := ""
	if askOnLoad {
		onLoad = `/bin/cat "` + filepath.Join(bin, "question") + `" >> "` + rollout[0] + `"`
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$*" in
  *session_created*) printf '1790735000\n' ;;
  list-panes*) printf '1 %%7\n' ;;
  load-buffer*) /bin/cat > /dev/null
    ` + onLoad + ` ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(WaitInputMirrors)
	ask = func() {
		f, err := os.OpenFile(rollout[0], os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(question); err != nil {
			t.Fatal(err)
		}
	}
	keys = func() string {
		b, _ := os.ReadFile(logPath)
		var out []string
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "paste-buffer") {
				out = append(out, "paste")
			} else if strings.HasPrefix(l, "send-keys") {
				out = append(out, "keys")
			}
		}
		return strings.Join(out, " ")
	}
	return ask, keys
}

func postInputTo(name string, route http.HandlerFunc, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/sessions/"+name, strings.NewReader(body))
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	route(rec, req)
	return rec
}

const scheduledInput = `{"prompt":"nightly","schedule_id":"sch_1","schedule_slot":"2026-10-03T09:00:00Z"}`

// Text typed into the pane is taken as the member's answer, so only the member's goes in.
func TestAutomaticInputIsRefusedWhileACodexQuestionWaits(t *testing.T) {
	const name = "cxq_input"
	ask, keys := askingPane(t, name, false)
	ask()
	for label, c := range map[string]struct {
		route http.HandlerFunc
		body  string
	}{
		"schedule": {HandleSessionInput, scheduledInput},
		"mcp":      {HandleSessionMCPInput, `{"prompt":"go on","via":"pat","connection":"ci"}`},
		"operator": {HandleSessionInput, `{"prompt":"go on","report_to":"conv1"}`},
	} {
		rec := postInputTo(name, c.route, c.body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"question_pending"`) {
			t.Errorf("%s: %d %s, want 409 question_pending", label, rec.Code, rec.Body)
		}
	}
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != errInjectQuestionPending {
		t.Errorf("notice = %v, want errInjectQuestionPending", err)
	}
	if got := keys(); got != "" {
		t.Fatalf("an automatic text reached the pane: %s", got)
	}
	if rec := postInputTo(name, HandleSessionInput, `{"prompt":"Cat"}`); rec.Code != http.StatusOK || keys() != "paste keys" {
		t.Errorf("the member's answer: %d %s, pane got %q", rec.Code, rec.Body, keys())
	}
}

// The question can open on any of a send's waits.
func TestAutomaticInputIsHeldWhenTheQuestionOpensDuringTheSend(t *testing.T) {
	notice := func(name string) string {
		if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
			return err.Error()
		}
		return ""
	}
	schedule := func(name string) string { return postInputTo(name, HandleSessionInput, scheduledInput).Body.String() }
	member := func(name string) string {
		return postInputTo(name, HandleSessionInput, `{"prompt":"go on"}`).Body.String()
	}
	for _, c := range []struct {
		label, name string
		onLoad      bool
		send        func(name string) string
		answer, got string
	}{
		{"schedule, before the paste", "cxq_w1", true, schedule, "question_pending", ""},
		{"notice, before the paste", "cxq_w2", true, notice, errInjectQuestionPending.Error(), ""},
		{"schedule, before the Enter", "cxq_w3", false, schedule, "prompt_left_in_box", "paste"},
		{"notice, before the Enter", "cxq_w4", false, notice, "", "paste"}, // counted as sent, never typed twice
		{"the member, before the Enter", "cxq_w5", false, member, `"sent"`, "paste keys"},
	} {
		t.Run(c.label, func(t *testing.T) {
			ask, keys := askingPane(t, c.name, c.onLoad)
			prev := submitPause
			t.Cleanup(func() { submitPause = prev })
			submitPause = func(time.Duration) {
				if !c.onLoad {
					ask()
				}
			}
			if answer := c.send(c.name); !strings.Contains(answer, c.answer) || c.answer == "" && answer != "" {
				t.Errorf("answer = %q, want %q", answer, c.answer)
			}
			if got := keys(); got != c.got {
				t.Errorf("the pane got %q, want %q", got, c.got)
			}
		})
	}
}

// The marker of the question can be missing after the event was written.
func TestTheQuestionNoticeHasOneID(t *testing.T) {
	withTempHome(t)
	m := session.Meta{Name: "cxq_id", Kind: session.KindCodex}
	_, a := CodexQuestionNotice(m, "call_q", nil)
	_, b := CodexQuestionNotice(m, "call_q", nil)
	_, c := CodexQuestionNotice(m, "call_r", nil)
	if a.ID != b.ID || a.ID == c.ID {
		t.Errorf("ids %q %q and, for another question, %q", a.ID, b.ID, c.ID)
	}
}

// "No question" and "could not tell" differ: only the first lets an automatic text go.
func TestAutomaticInputIsRefusedWhenTheQuestionCannotBeRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	const name = "cxq_unread"
	_, keys := askingPane(t, name, false)
	rollout, _ := filepath.Glob(filepath.Join(paths.HomeDir(), ".codex", "sessions", "*", "*", "*", "*.jsonl"))
	if err := os.Chmod(rollout[0], 0); err != nil {
		t.Fatal(err)
	}
	if rec := postInputTo(name, HandleSessionInput, scheduledInput); rec.Code != http.StatusConflict || keys() != "" {
		t.Errorf("unreadable: %d %s, pane got %q", rec.Code, rec.Body, keys())
	}
	m, _ := session.ReadMeta(name)
	if DriveState(m, true, true) == "question" {
		t.Error("the session reads as asking")
	}
	if got := peerQueueBlocker(m); got != "question" {
		t.Errorf("a peer message waits on %q, want question", got)
	}
	if err := os.Chmod(rollout[0], 0o600); err != nil {
		t.Fatal(err)
	}
	if got := peerQueueBlocker(m); got != "" {
		t.Errorf("readable again: a peer message waits on %q", got)
	}
	if rec := postInputTo(name, HandleSessionInput, scheduledInput); rec.Code != http.StatusOK || keys() != "paste keys" {
		t.Errorf("readable again: %d %s, pane got %q", rec.Code, rec.Body, keys())
	}
}

// The last look before the Enter reads the meta again; one that fails is no "no question" either.
func TestAutomaticInputIsHeldWhenTheMetaCannotBeRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	for name, byMember := range map[string]bool{"cxq_meta1": false, "cxq_meta2": true} {
		ask, keys := askingPane(t, name, false)
		prev := submitPause
		t.Cleanup(func() { submitPause = prev })
		submitPause = func(time.Duration) {
			ask()
			if err := os.Chmod(session.MetaPath(name), 0); err != nil {
				t.Fatal(err)
			}
		}
		body, want := scheduledInput, "paste"
		if byMember {
			body, want = `{"prompt":"go on"}`, "paste keys"
		}
		rec := postInputTo(name, HandleSessionInput, body)
		if got := keys(); got != want {
			t.Errorf("by the member %v: %d %s, the pane got %q, want %q", byMember, rec.Code, rec.Body, got, want)
		}
	}
}

// The looks before the paste read the meta by name too, not the copy the send began with.
func TestAutomaticInputIsRefusedWhenTheMetaIsLostBeforeThePaste(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	for name, at := range map[string]string{"cxq_meta3": "list-panes*)", "cxq_meta4": "load-buffer*)"} {
		ask, keys := askingPane(t, name, false)
		ask()
		tmux, err := exec.LookPath("tmux")
		if err != nil {
			t.Fatal(err)
		}
		script, err := os.ReadFile(tmux)
		if err != nil {
			t.Fatal(err)
		}
		if at == "load-buffer*)" { // the question opens there as well, so that the first look passes
			rollout, _ := filepath.Glob(filepath.Join(paths.HomeDir(), ".codex", "sessions", "*", "*", "*", "*.jsonl"))
			b, _ := os.ReadFile(rollout[0])
			writeFile(t, rollout[0], strings.SplitAfter(string(b), "\n")[0])
		}
		lost := strings.Replace(string(script), at, at+` /bin/chmod 0 "`+session.MetaPath(name)+`";`, 1)
		if err := os.WriteFile(tmux, []byte(lost), 0o755); err != nil {
			t.Fatal(err)
		}
		rec := postInputTo(name, HandleSessionInput, scheduledInput)
		if fi, err := os.Stat(session.MetaPath(name)); err != nil || fi.Mode().Perm() != 0 {
			t.Fatalf("%s: the meta was never lost: %v %v", at, fi, err)
		}
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "question_pending") || keys() != "" {
			t.Errorf("%s: %d %s, the pane got %q", at, rec.Code, rec.Body, keys())
		}
	}
}

// The end is told later than it happened; the member can have archived the session by then.
func TestAnArchivedSessionsEndIsNoQuestion(t *testing.T) {
	withTempHome(t)
	left := agents.TurnEnd{Question: &agents.Interaction{ID: "call_q"}}
	m := session.Meta{Name: "cxq_arch", Kind: session.KindCodex, Driver: session.DriverManaged}
	ended := notice.New("answer-ready", m.Name, m.Kind, m.Name)
	m.Archived = true
	if notifyTurnEndOnQuestion(m, left, "end", ended) || len(notice.List()) != 0 {
		t.Error("an archived session asks")
	}
	m.Archived = false
	if !notifyTurnEndOnQuestion(m, left, "end", ended) || len(notice.List()) != 1 {
		t.Error("the question was not told")
	}
}

// A reply from Discord or Slack is the member's.
func TestAChatReplyAnswersTheCodexQuestion(t *testing.T) {
	m, _ := codexAsking(t, "cxq_chat")
	fakeModalTmux(t, time.Date(2026, 9, 30, 2, 24, 0, 0, time.UTC), "")
	for source, want := range map[string]error{TurnSourceDiscord: nil, TurnSourceSlack: nil, TurnSourceAutoResume: errInjectQuestionPending} {
		if got := injectRefusal(m.Name, turnOrigin(source, ""), arrivalOf(turnOrigin(source, ""))); got != want {
			t.Errorf("%s: %v, want %v", source, got, want)
		}
	}
}

// A thread the assistant started ends with the turn that takes the answer, not with the one that asked.
func TestAThreadGoesOnThroughACodexQuestion(t *testing.T) {
	m, sid := codexAsking(t, "cxq_thread")
	fakeModalTmux(t, time.Date(2026, 9, 30, 2, 24, 47, 0, time.UTC), "")
	m.CreatedAt = "c1"
	session.WriteMeta(m)
	hook := func(state, turn string) {
		t.Helper()
		feedCodexStatusHook(t, state, sid, `{"session_id":"01a0ee31-0000-7000-8000-000000000021","turn_id":"`+turn+`"}`)
	}
	see := func(when string, ended bool) {
		t.Helper()
		if s := ThreadOf(m.Name, "c1"); !s.Read || s.Gone || s.Ended != ended || ended && (s.Outcome != status.TurnOutcomeClean || s.EndedAt == "") {
			t.Errorf("%s: %+v", when, s)
		}
	}
	status.ArmFirstTurn(sid, false)
	status.MarkFirstTurnDelivering(sid, "")
	hook("working", "t1")
	hook("idle", "t1")
	see("the turn left a question", false)
	hook("idle", "t1")
	see("its end was told twice", false)
	hook("working", "t2")
	see("the answer is being worked on", false)
	writeCodexRollout(t, "01a0ee31-0000-7000-8000-000000000021", cxTurnStart, cxAsk, cxAskOut, cxTurnEnd,
		strings.ReplaceAll(cxTurnStart, "t1", "t2"),
		cxAnswer,
		strings.ReplaceAll(cxTurnEnd, "t1", "t2"))
	feedCodexStatusHook(t, "idle", sid, `{"session_id":"01a0ee31-0000-7000-8000-000000000021","turn_id":"t3","agent_id":"a"}`)
	see("a subagent ended", false)
	if st, _ := status.Read(sid); st.State != "working" {
		t.Errorf("a subagent's end is not the session's: %q", st.State)
	}
	hook("idle", "t2")
	see("the answer's turn ended", true)
}

func TestADiscardedQuestionEndsItsThread(t *testing.T) {
	m, sid := codexAsking(t, "cxq_discard")
	m.CreatedAt = "c1"
	session.WriteMeta(m)
	status.ArmFirstTurn(sid, false)
	status.MarkFirstTurnDelivering(sid, "k")
	status.PersistTurnStart(sid, "k")
	status.PersistEndedTurn(sid, "idle", status.EndedTurn{Question: "call:call_q"})
	status.WritePendingQuestionCall(sid, json.RawMessage(`[{"question":"Which animal?"}]`), "call_q")
	if !status.PromoteCarried(sid, "stopped") {
		t.Fatal("the question was not carried")
	}
	if s := ThreadOf(m.Name, "c1"); s.Ended {
		t.Errorf("the carried question can still be answered: %+v", s)
	}
	if w := callHandler(HandleSessionCarriedAnswer, http.MethodPost, m.Name, `{"decision":"discard"}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if s := ThreadOf(m.Name, "c1"); !s.Ended || s.Outcome != status.TurnOutcomeClean {
		t.Errorf("discarded: %+v", s)
	}
}

func TestAQuestionIsLostWithItsPane(t *testing.T) {
	m, _ := codexAsking(t, "cxq_exit")
	fakeModalTmux(t, time.Date(2026, 9, 30, 2, 24, 47, 0, time.UTC), "")
	m.Name, m.CreatedAt = "cxq_gone", "c1" // the fake tmux has no pane of this name
	sid := session.UUID(m.Dir, m.Name)
	session.WriteMeta(m)
	status.ArmFirstTurn(sid, false)
	status.MarkFirstTurnDelivering(sid, "k")
	status.PersistTurnStart(sid, "k")
	status.PersistEndedTurn(sid, "idle", status.EndedTurn{Question: "call_q"})
	if s := ThreadOf(m.Name, "c1"); s.Ended {
		t.Fatalf("asking: %+v", s)
	}
	list := func() {
		HandleListSessions(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/sessions", nil))
	}
	path := os.Getenv("PATH")
	broken := t.TempDir()
	writeFile(t, filepath.Join(broken, "tmux"), "#!/bin/sh\necho 'lost server' >&2\nexit 1\n")
	if err := os.Chmod(filepath.Join(broken, "tmux"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", broken)
	list()
	if s := ThreadOf(m.Name, "c1"); s.Ended {
		t.Errorf("tmux could not say: %+v", s)
	}
	t.Setenv("PATH", path)
	list()
	if s := ThreadOf(m.Name, "c1"); !s.Ended || s.Outcome != ThreadUnseen {
		t.Errorf("the member left the CLI: %+v", s)
	}
}

func TestAQuestionThatCouldNotBeReadIsReadLater(t *testing.T) {
	for name, asking := range map[string]bool{"cxq_unread_open": true, "cxq_unread_none": false} {
		t.Run(name, func(t *testing.T) {
			m, sid := codexAsking(t, name)
			fakeModalTmux(t, time.Date(2026, 9, 30, 2, 24, 47, 0, time.UTC), "")
			m.CreatedAt = "c1"
			session.WriteMeta(m)
			rollout, _ := filepath.Glob(filepath.Join(paths.HomeDir(), ".codex", "sessions", "*", "*", "*", "*.jsonl"))
			readable := func(mode os.FileMode) {
				t.Helper()
				if err := os.Chmod(rollout[0], mode); err != nil {
					t.Fatal(err)
				}
			}
			if !asking {
				writeFile(t, rollout[0], strings.TrimRight(readFile(t, rollout[0]), "\n")+"\n"+cxAnswer+"\n")
			}
			status.ArmFirstTurn(sid, false)
			status.MarkFirstTurnDelivering(sid, "")
			hook := func(state string) {
				feedCodexStatusHook(t, state, sid, `{"session_id":"01a0ee31-0000-7000-8000-000000000021","turn_id":"t1"}`)
			}
			hook("working")
			readable(0)
			hook("idle")
			if s := ThreadOf(m.Name, "c1"); s.Ended {
				t.Errorf("not known yet: %+v", s)
			}
			readable(0o600)
			if s := ThreadOf(m.Name, "c1"); s.Ended == asking {
				t.Errorf("a question is open: %v, %+v", asking, s)
			}
		})
	}
}
