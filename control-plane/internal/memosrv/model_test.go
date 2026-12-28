package memosrv

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/memomodel"
	"github.com/k-k1/agent-fleet/control-plane/internal/memorecipe"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The model a queue message or a queue's settings name, checked against the agent when it is
// saved (#6335).

// fakeModelCheck is the Agent's model check: it refuses every model of codex that does not start
// with "gpt-", and nothing of the other kinds.
type fakeModelCheck struct {
	mu    sync.Mutex
	asked []string // "kind model route"
	// hang makes it answer only once the caller has given up. Set it with setHang: a request
	// whose caller gave up may still be reading it.
	hang bool
	// onAsk runs before each answer, outside the lock.
	onAsk func()
}

func (a *fakeQueueAgent) serveModelCheck(w http.ResponseWriter, r *http.Request) {
	c := a.models
	if c == nil {
		http.NotFound(w, r)
		return
	}
	kind := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/agents/"), "/models/check")
	model := r.URL.Query().Get("model")
	c.mu.Lock()
	c.asked = append(c.asked, strings.TrimSpace(kind+" "+model+" "+r.URL.Query().Get("route")))
	hang, onAsk := c.hang, c.onAsk
	c.mu.Unlock()
	if hang {
		<-r.Context().Done()
		return
	}
	if onAsk != nil {
		onAsk()
	}
	out := map[string]any{"refused": false}
	if kind == "codex" && !strings.HasPrefix(model, "gpt-") {
		out = map[string]any{"refused": true, "code": "bad_model", "message": "no model " + model}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (c *fakeModelCheck) setHang(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hang = on
}

// takeAsked returns what was asked since the last call.
func (c *fakeModelCheck) takeAsked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.asked
	c.asked = nil
	return out
}

func (e *deliveryEnv) useModelCheck(state string) *fakeModelCheck {
	e.t.Helper()
	a := e.useQueueAgent(state)
	a.models = &fakeModelCheck{}
	return a.models
}

func (e *deliveryEnv) wantModelRefused(what string, rec *httptest.ResponseRecorder) {
	e.t.Helper()
	if rec.Code != http.StatusBadRequest || deliveryErrCode(e.t, rec) != errCodeMemoModelUnavailable {
		e.t.Errorf("%s: %d %s", what, rec.Code, rec.Body.String())
		return
	}
	if !strings.Contains(rec.Body.String(), "no model opus") {
		e.t.Errorf("%s: the agent's reason is missing: %s", what, rec.Body.String())
	}
}

func TestMemoModelRefusedOnCreate(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		c := e.useModelCheck("")
		e.queueWith("app", "codexq", map[string]any{"agentKind": "codex"})
		e.queueWith("app", "claudeq", nil)
		c.takeAsked()
		// The case of #6335: the message names a model and inherits the category's agent.
		e.wantModelRefused("codex + opus", e.recipeMemo("app", "codexq", "x", map[string]any{"model": "opus"}))
		e.wantModelRefused("its own agent", e.recipeMemo("app", "claudeq", "x", map[string]any{"agentKind": "codex", "model": "opus"}))
		body := textMemo("app", "codexq", "x")
		body["model"] = "opus"
		e.wantModelRefused("from a session", e.memoTokenDo("a", "POST", "/internal/memos", body))
		model := "opus"
		_, err := MCPFace{e.cp}.MemoCreate(context.Background(), store.MembershipView{MembershipID: e.members["a"]}, "conn-1",
			"app", "codexq", "text", "x", "", nil, nil, "", mcpsrv.MemoRecipe{Model: &model}, false)
		if err == nil || !strings.Contains(err.Error(), "no model opus") {
			t.Errorf("/mcp: %v", err)
		}
		if got := c.takeAsked(); !slices.Equal(got, []string{"codex opus", "codex opus", "codex opus", "codex opus"}) {
			t.Errorf("asked %q", got)
		}
		if rows, _ := e.st.ListMemos(context.Background(), e.members["a"], ""); len(rows) != 0 {
			t.Fatalf("a refused create stored %d rows", len(rows))
		}
		for _, tc := range []struct {
			name, category string
			extra          map[string]any
			asked          []string
		}{
			{"a model of the agent", "codexq", map[string]any{"model": "gpt-9"}, []string{"codex gpt-9"}},
			{"its own agent fits the model", "codexq", map[string]any{"agentKind": "claude", "model": "opus"}, []string{"claude opus"}},
			{"no model of its own", "codexq", map[string]any{"effort": "low"}, nil},
			{"no recipe", "codexq", nil, nil},
		} {
			if rec := e.recipeMemo("app", tc.category, tc.name, tc.extra); rec.Code != http.StatusCreated {
				t.Errorf("%s: %d %s", tc.name, rec.Code, rec.Body.String())
			}
			if got := c.takeAsked(); !slices.Equal(got, tc.asked) {
				t.Errorf("%s: asked %q, want %q", tc.name, got, tc.asked)
			}
		}
		rows, _ := e.st.ListMemos(context.Background(), e.members["a"], "")
		seen := map[int]bool{}
		for _, m := range rows {
			if seen[m.Position] {
				t.Errorf("two messages at position %d", m.Position)
			}
			seen[m.Position] = true
		}
		if len(rows) != 4 {
			t.Errorf("%d rows, want one for each create", len(rows))
		}
	})
}

func TestMemoModelRefusedOnEdit(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		c := e.useModelCheck("")
		e.queueWith("app", "codexq", map[string]any{"agentKind": "codex"})
		e.queueWith("app", "claudeq", nil)
		m := e.pending("app", "codexq", "one")
		patch := func(body map[string]any) *httptest.ResponseRecorder {
			return e.do("a", "PATCH", "/api/memos/"+m.ID, body)
		}
		c.takeAsked()
		e.wantModelRefused("model", patch(map[string]any{"body": "two", "model": "opus"}))
		if row := e.memoRow(m.ID); row.Recipe != "" || row.Body != "one" || row.State != store.MemoStatePending {
			t.Fatalf("a refused edit changed the message: %+v", row)
		}
		if rec := patch(map[string]any{"agentKind": "claude", "model": "opus"}); rec.Code != http.StatusOK {
			t.Fatalf("claude + opus: %d %s", rec.Code, rec.Body.String())
		}
		e.wantModelRefused("the agent alone", patch(map[string]any{"agentKind": ""}))
		c.takeAsked()
		// Neither an edit of the text nor one of the effort asks about a model that did not change.
		for _, body := range []map[string]any{{"body": "three"}, {"effort": "low"}} {
			if rec := patch(body); rec.Code != http.StatusOK {
				t.Errorf("%v: %d %s", body, rec.Code, rec.Body.String())
			}
		}
		if got := c.takeAsked(); got != nil {
			t.Errorf("asked %q", got)
		}
		// A move with the recipe is judged under the category it goes to.
		if rec := patch(map[string]any{"category": "claudeq", "agentKind": "", "model": "opus"}); rec.Code != http.StatusOK {
			t.Fatalf("move to claude: %d %s", rec.Code, rec.Body.String())
		}
		e.wantModelRefused("move back", patch(map[string]any{"category": "codexq", "model": "opus"}))
		if row := e.memoRow(m.ID); row.Category != "claudeq" {
			t.Errorf("a refused move moved the message to %q", row.Category)
		}
	})
}

// A create that stores no new message asks nothing: the one already waiting is the answer, and a
// refusal made here needs no Agent.
func TestMemoModelNotAskedWithoutANewMessage(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		a := e.useQueueAgent("")
		e.queueWith("app", "codexq", map[string]any{"agentKind": "codex"})
		ref := map[string]any{"model": "opus", "reference": map[string]any{"provider": "github", "key": "acme/app#7", "url": "https://example.test/acme/app#7"}}
		session := textMemo("app", "codexq", "from a session")
		session["model"] = "opus"
		// Both are stored while the Agent has no check, as if the model had been retired since.
		first := decode[DTO](t, e.recipeMemo("app", "codexq", "x", ref))
		if rec := e.memoTokenDo("a", "POST", "/internal/memos", session); rec.Code != http.StatusCreated {
			t.Fatalf("session: %d %s", rec.Code, rec.Body.String())
		}
		a.models = &fakeModelCheck{}
		if rec := e.recipeMemo("app", "codexq", "another text", ref); rec.Code != http.StatusOK || decode[DTO](t, rec).ID != first.ID {
			t.Errorf("the same reference: %d %s", rec.Code, rec.Body.String())
		}
		if rec := e.memoTokenDo("a", "POST", "/internal/memos", session); rec.Code != http.StatusOK {
			t.Errorf("sent again by a session: %d %s", rec.Code, rec.Body.String())
		}
		session["body"] = memoEnvelopePrefix + " x"
		if rec := e.memoTokenDo("a", "POST", "/internal/memos", session); deliveryErrCode(t, rec) != errCodeMemoEnvelope {
			t.Errorf("a reserved prefix: %d %s", rec.Code, rec.Body.String())
		}
		if got := a.models.takeAsked(); got != nil {
			t.Errorf("asked %q", got)
		}
		e.wantModelRefused("control", e.recipeMemo("app", "codexq", "new", map[string]any{"model": "opus"}))
	})
}

// What an edit changes is the run before it against the run after it, each under the settings of
// the category the message was in and is in.
func TestMemoModelOnAnEditThatMoves(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		a := e.useQueueAgent("")
		e.queueWith("app", "codexq", map[string]any{"agentKind": "codex"})
		e.queueWith("app", "codexq2", map[string]any{"agentKind": "codex"})
		e.queueWith("app", "opusq", map[string]any{"agentKind": "codex", "model": "opus"})
		e.queueWith("app", "claudeq", nil)
		own := decode[DTO](t, e.recipeMemo("app", "codexq", "own", map[string]any{"model": "opus"}))
		under := decode[DTO](t, e.recipeMemo("app", "claudeq", "under claude", map[string]any{"model": "opus"}))
		inherits := e.pending("app", "opusq", "inherits")
		a.models = &fakeModelCheck{}
		patch := func(id string, body map[string]any) *httptest.ResponseRecorder {
			return e.do("a", "PATCH", "/api/memos/"+id, body)
		}
		if rec := patch(own.ID, map[string]any{"category": "codexq2", "effort": "low"}); rec.Code != http.StatusOK || e.memoRow(own.ID).Category != "codexq2" {
			t.Errorf("a move to the same agent with an effort: %d %s", rec.Code, rec.Body.String())
		}
		if got := a.models.takeAsked(); got != nil {
			t.Errorf("asked %q about a run that did not change", got)
		}
		e.wantModelRefused("a move to another agent", patch(under.ID, map[string]any{"category": "codexq", "effort": "low"}))
		e.wantModelRefused("the category's model, named by the message", patch(inherits.ID, map[string]any{"model": "opus"}))
		if row := e.memoRow(inherits.ID); row.Recipe != "" {
			t.Errorf("a refused edit stored %q", row.Recipe)
		}
	})
}

func TestMemoModelRefusedOnMCPUpdate(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		e.useModelCheck("")
		e.queueWith("app", "codexq", map[string]any{"agentKind": "codex"})
		id := e.pending("app", "codexq", "one").ID
		before := e.memoRow(id)
		update := func(model string) error {
			body := "two"
			_, err := MCPFace{e.cp}.MemoUpdate(context.Background(), e.members["a"], id, nil, nil, &body, nil, nil, nil, nil, nil, mcpsrv.MemoRecipe{Model: &model})
			return err
		}
		if err := update("opus"); err == nil || !strings.Contains(err.Error(), "no model opus") {
			t.Errorf("codex + opus: %v", err)
		}
		if row := e.memoRow(id); row.Body != before.Body || row.Recipe != before.Recipe || row.State != before.State {
			t.Errorf("a refused edit changed the message: %+v", row)
		}
		if err := update("gpt-9"); err != nil {
			t.Errorf("codex + gpt-9: %v", err)
		}
	})
}

func TestMemoModelRefusedInQueueSettings(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		c := e.useModelCheck("")
		id := e.category("app", "impl")
		put := func(body map[string]any) *httptest.ResponseRecorder {
			body["instruction"] = "do it"
			return e.do("a", "PUT", "/api/memo-queues/"+id, body)
		}
		e.wantModelRefused("new settings", put(map[string]any{"agentKind": "codex", "model": "opus"}))
		if _, ok := e.queueOf(id); ok {
			t.Fatal("refused settings made the category a queue")
		}
		if rec := put(map[string]any{"agentKind": "codex", "model": "gpt-9"}); rec.Code != http.StatusOK {
			t.Fatalf("codex + gpt-9: %d %s", rec.Code, rec.Body.String())
		}
		e.wantModelRefused("edited model", put(map[string]any{"agentKind": "codex", "model": "opus"}))
		if rec := put(map[string]any{"model": "opus"}); rec.Code != http.StatusOK {
			t.Fatalf("claude + opus: %d %s", rec.Code, rec.Body.String())
		}
		e.wantModelRefused("edited agent", put(map[string]any{"agentKind": "codex", "model": "opus"}))
		if q := e.queueRow(id); q.AgentKind != "claude" || q.Model != "opus" {
			t.Fatalf("refused settings were saved: %+v", q)
		}
		// What is wrong without asking is answered first.
		c.takeAsked()
		if rec := put(map[string]any{"agentKind": "codex", "model": "opus", "tidyDestinations": []string{"gone"}}); rec.Code != http.StatusBadRequest || deliveryErrCode(t, rec) == errCodeMemoModelUnavailable {
			t.Errorf("a tidy destination that is gone: %d %s", rec.Code, rec.Body.String())
		}
		if got := c.takeAsked(); got != nil {
			t.Errorf("asked %q for settings that are refused anyway", got)
		}
		// Settings whose model the Agent stopped accepting can still be changed, or turned off.
		if _, err := e.st.DB().Exec(`UPDATE memo_queue SET agent_kind='codex'`); err != nil {
			t.Fatal(err)
		}
		c.takeAsked()
		if rec := put(map[string]any{"agentKind": "codex", "model": "opus", "enabled": false, "batch": 2}); rec.Code != http.StatusOK {
			t.Errorf("settings with the model unchanged: %d %s", rec.Code, rec.Body.String())
		}
		if got := c.takeAsked(); got != nil {
			t.Errorf("asked %q about a model that did not change", got)
		}
	})
}

// Where nobody can say, the write goes through and the run's own create decides.
func TestMemoModelCheckIsSilentWithoutAnAnswer(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		create := func(name string) {
			t.Helper()
			if rec := e.recipeMemo("app", "codexq", name, map[string]any{"model": "opus"}); rec.Code != http.StatusCreated {
				t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
			}
		}
		e.queueWith("app", "codexq", map[string]any{"agentKind": "codex"})
		create("no workspace")
		a := e.useQueueAgent("")
		create("an agent without the check")
		a.models = &fakeModelCheck{}
		e.setRuntime(a, "stopped")
		create("a stopped workspace")
		if got := a.models.takeAsked(); got != nil {
			t.Errorf("a stopped workspace was asked %q", got)
		}
		e.setRuntime(a, "")
		if e.virtual { // in real time this would wait memoModelAskWait out
			a.models.setHang(true)
			start := time.Now()
			create("no answer in time")
			if took := time.Since(start); took != memoModelAskWait {
				t.Errorf("waited %v, want %v", took, memoModelAskWait)
			}
			a.models.setHang(false)
		}
		e.wantModelRefused("control", e.recipeMemo("app", "codexq", "x", map[string]any{"model": "opus"}))
	})
}

// The question is asked with no transaction open, and the write then judges the settings it reads
// itself: here the category changes its agent while the first question is out.
func TestMemoModelJudgedUnderTheSettingsOfTheWrite(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		c := e.useModelCheck("")
		id := e.queueWith("app", "impl", nil)
		var once sync.Once
		c.onAsk = func() {
			once.Do(func() {
				if _, err := e.st.DB().Exec(`UPDATE memo_queue SET agent_kind='codex' WHERE category_id='` + id + `'`); err != nil {
					t.Error(err)
				}
			})
		}
		e.wantModelRefused("changed meanwhile", e.recipeMemo("app", "impl", "x", map[string]any{"model": "opus"}))
		if got := c.takeAsked(); !slices.Equal(got, []string{"claude opus", "codex opus"}) {
			t.Errorf("asked %q", got)
		}
	})
}

// A recipe already stored is never judged by the check: the claim sends it and the create decides.
func TestMemoModelStoredRecipeStillFires(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		a := e.useQueueAgent("")
		id := e.queueWith("app", "impl", map[string]any{"agentKind": "codex"})
		if rec := e.recipeMemo("app", "impl", "x", map[string]any{"model": "opus"}); rec.Code != http.StatusCreated {
			t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
		}
		a.models = &fakeModelCheck{}
		d := e.fired(id)
		row := e.memoRow(d.MessageIDs[0])
		if memorecipe.Of(row).Model != "opus" || row.State != store.MemoStateClaimed || a.models.takeAsked() != nil {
			t.Fatalf("the fire asked about the model or held the message: %+v", row)
		}
	})
}

// A refusal whose body did not arrive to its end is no answer, although what arrived of it parses. Real time: the in-memory Agent hands over whole answers only.
func TestMemoModelAnswerCutOffIsSilent(t *testing.T) {
	eachDeliveryDialectRealTime(t, func(t *testing.T, e *deliveryEnv) {
		a := e.useQueueAgent("")
		var mode atomic.Value
		mode.Store("hangs")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			const refusal = `{"refused":true,"code":"bad_model","message":"no model opus"}`
			if mode.Load() == "cut" { // announces more than it sends, and the connection ends
				w.Header().Set("Content-Length", strconv.Itoa(len(refusal)+10))
			}
			_, _ = w.Write([]byte(refusal))
			switch mode.Load() {
			case "under the limit":
				_, _ = w.Write(bytes.Repeat([]byte(" "), memoTestTextMax-len(refusal)-1))
			case "over the limit": // what is read of it parses, the whole does not
				_, _ = w.Write(append(bytes.Repeat([]byte(" "), memoTestTextMax-len(refusal)), 'x'))
			}
			if mode.Load() == "hangs" {
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}
		}))
		defer srv.Close()
		ws, _, _ := e.st.GetWorkspaceByMembership(context.Background(), e.members["a"])
		e.cp.mu.Lock()
		e.cp.rts[e.members["a"]] = fakeMemoRT{rt: stubRuntime{endpoint: srv.URL, token: "tok", state: ""}, ws: ws}
		e.cp.mu.Unlock()
		defer e.setRuntime(a, "")
		run := memomodel.Run{Kind: "codex", Model: "opus"}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if why := memoModelAsk(ctx, e.cp, e.members["a"])(run); why != "" {
			t.Errorf("an answer still open at the deadline refused the model: %q", why)
		}
		mode.Store("cut")
		if why := memoModelAsk(context.Background(), e.cp, e.members["a"])(run); why != "" {
			t.Errorf("a cut off answer refused the model: %q", why)
		}
		mode.Store("over the limit")
		if why := memoModelAsk(context.Background(), e.cp, e.members["a"])(run); why != "" {
			t.Errorf("an answer longer than what is read refused the model: %q", why)
		}
		mode.Store("under the limit")
		if why := memoModelAsk(context.Background(), e.cp, e.members["a"])(run); why != "no model opus" {
			t.Errorf("control: %q", why)
		}
	})
}
