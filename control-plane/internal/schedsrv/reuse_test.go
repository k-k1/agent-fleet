package schedsrv

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- pure rotation helpers ------------------------------------------------------

func TestParseRotateDuration(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want time.Duration
		ok   bool
	}{
		{"", 0, false},
		{"7d", 7 * 24 * time.Hour, true},
		{"12h", 12 * time.Hour, true},
		{"30m", 30 * time.Minute, true},
		{"0d", 0, false},   // non-positive day count rejected
		{"abc", 0, false},  // unparseable
		{"1d2h", 0, false}, // the "d" suffix path only accepts a pure day count
	}
	for _, c := range cases {
		got, ok := parseRotateDuration(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("parseRotateDuration(%q) = (%v,%v), want (%v,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestCalendarCrossed(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 7, 22, 10, 0, 0, 0, time.UTC) // Wed 2026-07-22, ISO week 30
	cases := []struct {
		name     string
		slot     time.Time
		calendar string
		want     bool
	}{
		{"daily same day", base.Add(2 * time.Hour), "daily", false},
		{"daily next day", base.Add(20 * time.Hour), "daily", true},
		{"weekly same week (Fri)", time.Date(2026, 7, 24, 10, 0, 0, 0, time.UTC), "weekly", false},
		{"weekly next week (Mon)", time.Date(2026, 7, 27, 9, 0, 0, 0, time.UTC), "weekly", true},
		{"monthly same month", time.Date(2026, 7, 31, 10, 0, 0, 0, time.UTC), "monthly", false},
		{"monthly next month", time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), "monthly", true},
		{"unknown granularity", base.Add(100 * time.Hour), "yearly", false},
	}
	for _, c := range cases {
		if got := calendarCrossed(base, c.slot, c.calendar); got != c.want {
			t.Errorf("%s: calendarCrossed = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRotationDue(t *testing.T) {
	t.Parallel()
	loc := time.UTC
	started := "2026-07-20T09:00:00Z"
	slot := time.Date(2026, 7, 27, 9, 0, 0, 0, time.UTC) // 7 days later, a Monday
	cases := []struct {
		name     string
		rotation string
		runCount int
		want     bool
	}{
		{"empty never rotates", "", 100, false},
		{"every_runs not reached", `{"every_runs":5}`, 3, false},
		{"every_runs reached", `{"every_runs":5}`, 5, true},
		{"after not elapsed", `{"after":"30d"}`, 0, false},
		{"after elapsed", `{"after":"7d"}`, 0, true},
		{"calendar weekly crossed", `{"calendar":"weekly"}`, 0, true},
		{"calendar monthly not crossed", `{"calendar":"monthly"}`, 0, false},
		{"OR: only every_runs hits", `{"every_runs":1,"after":"30d","calendar":"monthly"}`, 1, true},
		{"OR: none hits", `{"every_runs":50,"after":"30d","calendar":"monthly"}`, 2, false},
	}
	for _, c := range cases {
		sch := store.Schedule{Rotation: c.rotation, ReuseStartedAt: started, ReuseRunCount: c.runCount}
		if got := rotationDue(sch, slot, loc); got != c.want {
			t.Errorf("%s: rotationDue = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRotationDueNoBaseline(t *testing.T) {
	t.Parallel()
	// A period/calendar trigger cannot fire without a reuse_started_at baseline; only
	// every_runs (which needs no time baseline) can.
	slot := time.Date(2026, 7, 27, 9, 0, 0, 0, time.UTC)
	if rotationDue(store.Schedule{Rotation: `{"after":"1h"}`, ReuseStartedAt: ""}, slot, time.UTC) {
		t.Error("after should not trigger without a baseline")
	}
	if !rotationDue(store.Schedule{Rotation: `{"every_runs":2}`, ReuseStartedAt: "", ReuseRunCount: 2}, slot, time.UTC) {
		t.Error("every_runs should trigger regardless of baseline")
	}
}

func TestValidateRotation(t *testing.T) {
	t.Parallel()
	good := []string{"", `{"every_runs":10}`, `{"after":"7d"}`, `{"calendar":"weekly"}`,
		`{"every_runs":5,"after":"12h","calendar":"daily"}`, `{"context_pct":80}`}
	for _, s := range good {
		if err := validateRotation(s); err != nil {
			t.Errorf("validateRotation(%q) unexpected err: %v", s, err)
		}
	}
	bad := []string{`{`, `{"every_runs":-1}`, `{"after":"soon"}`, `{"calendar":"hourly"}`}
	for _, s := range bad {
		if err := validateRotation(s); err == nil {
			t.Errorf("validateRotation(%q) expected err, got nil", s)
		}
	}
}

func TestReusePolicyDefaults(t *testing.T) {
	t.Parallel()
	if reuseOverlap(store.Schedule{}) != "skip" {
		t.Error("overlap default should be skip")
	}
	if reuseOverlap(store.Schedule{OverlapPolicy: "queue"}) != "queue" {
		t.Error("overlap should honor explicit value")
	}
	if reuseMissingPolicy(store.Schedule{}) != "recreate" {
		t.Error("missing default should be recreate")
	}
	if reuseMissingPolicy(store.Schedule{MissingTargetPolicy: "fail"}) != "fail" {
		t.Error("missing should honor explicit value")
	}
	if !sessionBusy("working") || !sessionBusy("question") || sessionBusy("idle") {
		t.Error("sessionBusy mismatch")
	}
	sessions := []agentsession.Session{{Name: "a"}, {Name: "b"}}
	if findSessionByName(sessions, "b") == nil || findSessionByName(sessions, "x") != nil || findSessionByName(sessions, "") != nil {
		t.Error("findSessionByName mismatch")
	}
}

// reuseSendBody must request delivery confirmation (docs/log/38, delivery verification):
// without confirm the Agent answers 200 on mere keystroke delivery, so a swallowed prompt
// records a bogus "fired".
func TestReuseSendBodyRequestsConfirm(t *testing.T) {
	t.Parallel()
	var body struct {
		Prompt   string `json:"prompt"`
		ReportTo string `json:"report_to"`
		Confirm  bool   `json:"confirm"`
		Source   string `json:"source"`
	}
	raw := reuseSendBody(store.Schedule{Prompt: "/scout", OwnerConv: "conv-1", Report: true}, time.Date(2026, 7, 24, 11, 0, 0, 0, time.UTC))
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Prompt != "/scout" || body.ReportTo != "conv-1" {
		t.Fatalf("body mismatch: %+v", body)
	}
	// report=false (the default) must NOT carry a report_to — the fire runs silently.
	raw = reuseSendBody(store.Schedule{Prompt: "/scout", OwnerConv: "conv-1"}, time.Date(2026, 7, 24, 11, 0, 0, 0, time.UTC))
	_ = json.Unmarshal(raw, &body)
	if body.ReportTo != "" {
		t.Fatalf("report_to = %q, want empty when report is off (default)", body.ReportTo)
	}
	if !body.Confirm {
		t.Fatal("reuse send must set confirm:true — keystroke-200 is not delivery")
	}
	if body.Source != "schedule" {
		t.Fatalf("source = %q, want schedule (mirror badge, docs/log/38)", body.Source)
	}
	raw = reuseSendBody(store.Schedule{Prompt: "/scout", OwnerConv: "conv-1", ManualFirePending: true}, time.Date(2026, 7, 24, 11, 0, 0, 0, time.UTC))
	_ = json.Unmarshal(raw, &body)
	if body.Source != "schedule-manual" {
		t.Fatalf("manual-fire source = %q, want schedule-manual", body.Source)
	}
}

// --- fireReuse integration (fake Agent) -----------------------------------------

// fakeAgent records the create/input/archive/start calls a reuse fire makes and serves a
// configurable session list, so fireReuse can be driven end-to-end without a real Agent.
type fakeAgent struct {
	mu        sync.Mutex
	sessions  []agentsession.Session
	newName   string // name returned by POST /sessions
	inputs    []string
	archived  []string
	created   int
	startedAt []string
	// calls is the ORDER of the write calls the fire made ("input", "stop-after-turn", …).
	// The stop-after-run arm is only correct after the send, so the sequence is the
	// assertion, not the presence (docs/log/85).
	calls []string
	// createBody is the last POST /sessions body, so a test can read the create-time flags.
	createBody []byte
	// arms records the stop-after-turn calls as "<session>:<body>" (docs/log/85).
	arms []string
	// unready names report alive-but-not-input-ready on /status (a booting/zombie pane),
	// so awaitSessionReady never clears for them — models the sbk7oej silent-drop.
	unready map[string]bool
	// startQueries is the raw query of each POST /start, and startRefuse names the sessions the
	// Agent refuses to start (the body it answers 409 with).
	startQueries []string
	startRefuse  map[string]string
	// startStatus is the status of such a refusal; 0 is 409.
	startStatus int
	// inputRefuse names the sessions whose /input is refused at the session limit.
	inputRefuse map[string]bool
	// shelf names the archived sessions GET /sessions/archived lists; shelfDown makes it answer 500.
	shelf     []string
	shelfDown bool
	// shelfHang makes the shelf answer only once the request is cancelled; shelfBody, when set, is
	// written verbatim instead of the encoded shelf; shelfGets counts the shelf requests.
	shelfHang bool
	shelfBody string
	// shelfCut announces a longer body than it sends, so the client sees a read error after complete JSON.
	shelfCut  bool
	shelfGets int
}

func (a *fakeAgent) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		p := r.URL.Path
		switch {
		case r.Method == http.MethodGet && p == "/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": a.sessions})
		case r.Method == http.MethodGet && p == "/sessions/archived":
			a.shelfGets++
			if a.shelfDown {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if a.shelfHang {
				a.mu.Unlock() // let other requests through while this one stalls
				<-r.Context().Done()
				a.mu.Lock()
				return
			}
			if a.shelfBody != "" {
				if a.shelfCut {
					w.Header().Set("Content-Length", strconv.Itoa(len(a.shelfBody)+64))
				}
				_, _ = io.WriteString(w, a.shelfBody)
				return
			}
			rows := []map[string]any{}
			for _, n := range a.shelf {
				rows = append(rows, map[string]any{"name": n, "archived": true})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": rows})
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/status"):
			name := sessionSeg(p)
			alive := false
			for _, s := range a.sessions {
				if s.Name == name && s.Alive {
					alive = true
				}
			}
			for _, s := range a.startedAt {
				if s == name { // a resumed session reports alive on the next status read
					alive = true
				}
			}
			ready := alive && !a.unready[name]
			_ = json.NewEncoder(w).Encode(map[string]any{"alive": alive, "ready": ready})
		case r.Method == http.MethodPost && p == "/sessions":
			a.created++
			a.createBody, _ = io.ReadAll(r.Body)
			a.calls = append(a.calls, "create")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"name": a.newName})
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/input"):
			if a.inputRefuse[sessionSeg(p)] {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"code":"quota_sessions","message":"limit"}}`)
				return
			}
			a.inputs = append(a.inputs, sessionSeg(p))
			a.calls = append(a.calls, "input")
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/stop-after-turn"):
			a.calls = append(a.calls, "stop-after-turn")
			body, _ := io.ReadAll(r.Body)
			a.arms = append(a.arms, sessionSeg(p)+":"+strings.TrimSpace(string(body)))
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/archive"):
			a.archived = append(a.archived, sessionSeg(p))
		case r.Method == http.MethodPost && strings.HasSuffix(p, "/start"):
			a.startQueries = append(a.startQueries, r.URL.RawQuery)
			if body, refused := a.startRefuse[sessionSeg(p)]; refused {
				status := a.startStatus
				if status == 0 {
					status = http.StatusConflict
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
				return
			}
			a.startedAt = append(a.startedAt, sessionSeg(p))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// sessionSeg extracts the {name} from /sessions/{name}/verb.
func sessionSeg(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) >= 2 {
		return parts[1]
	}
	return ""
}

func newReuseFixture(t *testing.T, a *fakeAgent, sch store.Schedule) (*WakeFirer, *Workspace, *store.SQL, context.Context) {
	t.Helper()
	st, ctx := newSchedTestStore(t)
	sch.MembershipID, sch.TenantID = "m1", "default"
	sch.CreatedAt, sch.UpdatedAt = store.NowTS(), store.NowTS()
	if err := st.CreateSchedule(ctx, sch); err != nil {
		t.Fatalf("seed schedule: %v", err)
	}
	srv := httptest.NewServer(a.handler())
	t.Cleanup(srv.Close)
	f := &WakeFirer{cp: scheduleCPOn(st)}
	res := &Workspace{RT: stubRuntime{endpoint: srv.URL}}
	return f, res, st, ctx
}

func TestFireReusePinnedSendsToExisting(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: []agentsession.Session{{Name: "my-sess", Alive: true, State: "idle"}}}
	sch := store.Schedule{ID: "sch_p", SessionMode: "reuse", ReuseTarget: "my-sess", OwnerConv: "conv1", Prompt: "go"}
	f, res, st, ctx := newReuseFixture(t, a, sch)

	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "fired" {
		t.Fatalf("status=%q err=%v, want fired/nil", status, err)
	}
	if len(a.inputs) != 1 || a.inputs[0] != "my-sess" {
		t.Fatalf("inputs=%v, want [my-sess]", a.inputs)
	}
	if a.created != 0 {
		t.Errorf("should not create when target exists (created=%d)", a.created)
	}
	got, _, _ := st.GetSchedule(ctx, "sch_p")
	if got.ReuseSession != "my-sess" || got.ReuseRunCount != 1 {
		t.Errorf("ledger = %q/%d, want my-sess/1", got.ReuseSession, got.ReuseRunCount)
	}
}

func TestFireReusePinnedMissingRecreate(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: nil, newName: "fresh-1"}
	sch := store.Schedule{ID: "sch_r", SessionMode: "reuse", ReuseTarget: "gone", MissingTargetPolicy: "recreate", Prompt: "go"}
	f, res, st, ctx := newReuseFixture(t, a, sch)

	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "fired" {
		t.Fatalf("status=%q err=%v, want fired/nil", status, err)
	}
	if a.created != 1 {
		t.Fatalf("created=%d, want 1", a.created)
	}
	got, _, _ := st.GetSchedule(ctx, "sch_r")
	if got.ReuseSession != "fresh-1" || got.ReuseRunCount != 1 {
		t.Errorf("ledger = %q/%d, want fresh-1/1", got.ReuseSession, got.ReuseRunCount)
	}
}

func TestFireReusePinnedMissingFail(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: nil}
	sch := store.Schedule{ID: "sch_f", SessionMode: "reuse", ReuseTarget: "gone", MissingTargetPolicy: "fail", Prompt: "go"}
	f, res, _, ctx := newReuseFixture(t, a, sch)

	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "skipped_target_missing" {
		t.Fatalf("status=%q err=%v, want skipped_target_missing/nil", status, err)
	}
	if a.created != 0 || len(a.inputs) != 0 {
		t.Errorf("fail policy must not create/send (created=%d inputs=%v)", a.created, a.inputs)
	}
}

// An archived pinned target and a deleted one are told apart on the fail policy: GET /sessions
// omits the shelf, so only the shelf lookup can say which it is.
func TestFireReusePinnedArchivedFailRecordsArchived(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: nil, shelf: []string{"other", "gone"}}
	sch := store.Schedule{ID: "sch_a", SessionMode: "reuse", ReuseTarget: "gone", MissingTargetPolicy: "fail", Prompt: "go"}
	f, res, _, ctx := newReuseFixture(t, a, sch)

	status, link, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "skipped_target_archived" || link != "" {
		t.Fatalf("status=%q link=%q err=%v, want skipped_target_archived", status, link, err)
	}
	if a.created != 0 || len(a.inputs) != 0 {
		t.Errorf("fail policy must not create/send (created=%d inputs=%v)", a.created, a.inputs)
	}
	if !NotifyStatus(status) {
		t.Error("an archived-target skip must notify like a missing one")
	}
	if a.shelfGets != 1 {
		t.Errorf("shelf requests = %d, want exactly 1", a.shelfGets)
	}
}

func TestFireReusePinnedFailKeepsMissingWhenNotOnShelfOrShelfUnreadable(t *testing.T) {
	t.Parallel()
	for name, a := range map[string]*fakeAgent{
		"not on the shelf":        {shelf: []string{"another"}},
		"shelf errors":            {shelf: []string{"gone"}, shelfDown: true},
		"shelf stalls":            {shelf: []string{"gone"}, shelfHang: true},
		"truncated body":          {shelfBody: `{"sessions":[{"name":"gone"},{"name":"x`},
		"trailing garbage":        {shelfBody: `{"sessions":[{"name":"gone"}]}garbage`},
		"cut after complete JSON": {shelfBody: `{"sessions":[{"name":"gone"}]}`, shelfCut: true},
		"one byte past the cap":   {shelfBody: shelfJSONPaddedTo(shelfBodyCap + 1)},
	} {
		sch := store.Schedule{ID: "sch_m", SessionMode: "reuse", ReuseTarget: "gone", MissingTargetPolicy: "fail", Prompt: "go"}
		f, res, _, ctx := newReuseFixture(t, a, sch)
		f.shelfTimeout = 300 * time.Millisecond
		began := time.Now()
		status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
		if err != nil || status != "skipped_target_missing" {
			t.Errorf("%s: status=%q err=%v, want skipped_target_missing", name, status, err)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("%s: the lookup held the fire for %v", name, took)
		}
	}
}

// shelfJSONPaddedTo is a valid shelf answer naming "gone", padded with trailing whitespace to n bytes,
// so only an explicit size check (not a JSON error) can refuse it.
func shelfJSONPaddedTo(n int) string {
	const body = `{"sessions":[{"name":"gone"}]}`
	return body + strings.Repeat(" ", n-len(body))
}

// A shelf answer of exactly the cap is read whole and believed.
func TestFireReusePinnedArchivedAtTheBodyCap(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{shelfBody: shelfJSONPaddedTo(shelfBodyCap)}
	sch := store.Schedule{ID: "sch_cap", SessionMode: "reuse", ReuseTarget: "gone", MissingTargetPolicy: "fail", Prompt: "go"}
	f, res, _, ctx := newReuseFixture(t, a, sch)
	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "skipped_target_archived" {
		t.Fatalf("status=%q err=%v, want skipped_target_archived", status, err)
	}
}

// A recreate policy never consults the shelf: an archived pinned target is replaced as before.
func TestFireReusePinnedArchivedRecreateStillRecreates(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: nil, shelf: []string{"gone"}, newName: "fresh-2"}
	sch := store.Schedule{ID: "sch_rc", SessionMode: "reuse", ReuseTarget: "gone", MissingTargetPolicy: "recreate", Prompt: "go"}
	f, res, _, ctx := newReuseFixture(t, a, sch)
	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "fired" || a.created != 1 {
		t.Fatalf("status=%q err=%v created=%d, want fired with one create", status, err, a.created)
	}
	if a.shelfGets != 0 {
		t.Errorf("a recreate must not read the shelf (requests = %d)", a.shelfGets)
	}
}

// A schedule with no route accepts a successor of any agent kind: the route check compares routes
// only, so retargeting a pinned schedule to the session its target was handed over to cannot fail it.
func TestReuseRouteMismatchIgnoresAgentKind(t *testing.T) {
	t.Parallel()
	cur := &agentsession.Session{Name: "successor", Kind: "codex", Route: &agentroutes.Selection{Route: "anthropic-subscription"}}
	if err := reuseRouteMismatch(store.Schedule{AgentKind: "claude"}, cur); err != nil {
		t.Fatalf("no route named, different kind: %v", err)
	}
	if err := reuseRouteMismatch(store.Schedule{Route: "bedrock"}, cur); err == nil {
		t.Fatal("a named route the successor is not on must still refuse")
	}
}

func TestFireReuseManagedFirstFireCreates(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: nil, newName: "managed-1"}
	sch := store.Schedule{ID: "sch_m", SessionMode: "reuse", Prompt: "go"} // reuse_target empty => managed
	f, res, st, ctx := newReuseFixture(t, a, sch)

	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "fired" {
		t.Fatalf("status=%q err=%v", status, err)
	}
	if a.created != 1 {
		t.Fatalf("created=%d, want 1", a.created)
	}
	got, _, _ := st.GetSchedule(ctx, "sch_m")
	if got.ReuseSession != "managed-1" || got.ReuseRunCount != 1 {
		t.Errorf("ledger = %q/%d", got.ReuseSession, got.ReuseRunCount)
	}
}

func TestFireReuseManagedRotates(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{
		sessions: []agentsession.Session{{Name: "old-sess", Alive: true, State: "idle"}},
		newName:  "new-sess",
	}
	// every_runs=1 with run_count already at 1 => the next fire rotates.
	sch := store.Schedule{
		ID: "sch_rot", SessionMode: "reuse", Prompt: "go",
		ReuseSession: "old-sess", ReuseRunCount: 1, ReuseStartedAt: "2026-07-20T00:00:00Z",
		Rotation: `{"every_runs":1}`,
	}
	f, res, st, ctx := newReuseFixture(t, a, sch)

	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "fired_rotated" {
		t.Fatalf("status=%q err=%v, want fired_rotated/nil", status, err)
	}
	if len(a.archived) != 1 || a.archived[0] != "old-sess" {
		t.Errorf("archived=%v, want [old-sess]", a.archived)
	}
	if a.created != 1 {
		t.Errorf("created=%d, want 1 (new session)", a.created)
	}
	got, _, _ := st.GetSchedule(ctx, "sch_rot")
	if got.ReuseSession != "new-sess" || got.ReuseRunCount != 1 {
		t.Errorf("ledger = %q/%d, want new-sess/1", got.ReuseSession, got.ReuseRunCount)
	}
}

func TestFireReuseOverlapSkip(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: []agentsession.Session{{Name: "busy", Alive: true, State: "working"}}}
	sch := store.Schedule{ID: "sch_o", SessionMode: "reuse", ReuseTarget: "busy", OverlapPolicy: "skip", Prompt: "go"}
	f, res, st, ctx := newReuseFixture(t, a, sch)

	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "skipped_overlap" {
		t.Fatalf("status=%q err=%v, want skipped_overlap/nil", status, err)
	}
	if len(a.inputs) != 0 {
		t.Errorf("skip overlap must not send (inputs=%v)", a.inputs)
	}
	// Ledger untouched on a skip.
	got, _, _ := st.GetSchedule(ctx, "sch_o")
	if got.ReuseRunCount != 0 {
		t.Errorf("run count advanced on skip: %d", got.ReuseRunCount)
	}
}

func TestFireReuseOverlapQueueSends(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: []agentsession.Session{{Name: "busy", Alive: true, State: "working"}}}
	sch := store.Schedule{ID: "sch_q", SessionMode: "reuse", ReuseTarget: "busy", OverlapPolicy: "queue", Prompt: "go"}
	f, res, _, ctx := newReuseFixture(t, a, sch)

	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "fired" {
		t.Fatalf("status=%q err=%v, want fired/nil", status, err)
	}
	if len(a.inputs) != 1 {
		t.Errorf("queue overlap should send to the busy session (inputs=%v)", a.inputs)
	}
}

// A stopped reuse target (WS running, session stopped — the sbk7oej shape) is resumed and
// only THEN sent, gated on input-readiness rather than mere aliveness: the fire must
// /start the session, wait for /status ready, and deliver exactly one /input.
func TestFireReuseResumesStoppedTargetThenSends(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: []agentsession.Session{{Name: "pinned", Alive: false, State: "stopped"}}}
	sch := store.Schedule{ID: "sch_stop", SessionMode: "reuse", ReuseTarget: "pinned", OwnerConv: "conv1", Prompt: "go"}
	f, res, st, ctx := newReuseFixture(t, a, sch)
	f.readyInterval = time.Millisecond // no need to slow the poll

	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err != nil || status != "fired" {
		t.Fatalf("status=%q err=%v, want fired/nil", status, err)
	}
	if len(a.startedAt) != 1 || a.startedAt[0] != "pinned" {
		t.Fatalf("startedAt=%v, want [pinned] (stopped target must be resumed)", a.startedAt)
	}
	if len(a.inputs) != 1 || a.inputs[0] != "pinned" {
		t.Fatalf("inputs=%v, want [pinned] (send after resume)", a.inputs)
	}
	got, _, _ := st.GetSchedule(ctx, "sch_stop")
	if got.ReuseRunCount != 1 {
		t.Errorf("run count = %d, want 1 (advanced only after a real delivery)", got.ReuseRunCount)
	}
}

// Regression for the sbk7oej silent-drop: a reuse target that is alive but never becomes
// input-ready (a booting or zombie pane whose CLI can't accept the prompt) must NOT be
// recorded as a successful "fired" send. Before the readiness gate, /input returned 200 for
// keystrokes typed into that pane and reuse_run_count advanced even though nothing ran.
// Now the fire errors (surfaced to the operator) and the ledger does not advance.
func TestFireReuseUnreadyTargetErrorsNotSilentFire(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{
		sessions: []agentsession.Session{{Name: "zombie", Alive: true, State: "idle"}},
		unready:  map[string]bool{"zombie": true},
	}
	sch := store.Schedule{ID: "sch_zomb", SessionMode: "reuse", ReuseTarget: "zombie", OwnerConv: "conv1", Prompt: "go"}
	f, res, st, ctx := newReuseFixture(t, a, sch)
	f.sessionReadyTimeout = 150 * time.Millisecond // bound the not-ready wait (ReadyTimeout is the boot wait, not this one)
	f.readyInterval = 5 * time.Millisecond

	status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC())
	if err == nil {
		t.Fatalf("want an error for an unready target, got status=%q nil err", status)
	}
	if len(a.inputs) != 0 {
		t.Errorf("must not POST /input to an unready pane (inputs=%v)", a.inputs)
	}
	got, _, _ := st.GetSchedule(ctx, "sch_zomb")
	if got.ReuseRunCount != 0 {
		t.Errorf("run count advanced on a swallowed send: %d, want 0", got.ReuseRunCount)
	}
}

// TestFireReuseArmsStopAfterTheSend pins the ORDER, which is the whole correctness of the
// option on the reuse path: a prompt delivered to an armed session releases the arm, so
// arming before the send would cancel the very stop the schedule asked for.
func TestFireReuseArmsStopAfterTheSend(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: []agentsession.Session{{Name: "nightly", Alive: true, State: "idle"}}}
	sch := store.Schedule{
		ID: "sch_stop", SessionMode: "reuse", ReuseTarget: "nightly",
		Prompt: "run the nightly checks", StopAfterRun: true,
	}
	f, res, _, ctx := newReuseFixture(t, a, sch)

	if status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC()); err != nil || status != "fired" {
		t.Fatalf("status=%q err=%v, want fired/nil", status, err)
	}
	if want := []string{"input", "stop-after-turn"}; !reflect.DeepEqual(a.calls, want) {
		t.Fatalf("call order = %v, want %v (arming before the send would cancel itself)", a.calls, want)
	}
	if len(a.arms) != 1 || a.arms[0] != `nightly:{"on":true}` {
		t.Fatalf("arm = %v, want [nightly:{\"on\":true}]", a.arms)
	}
}

// A schedule without the option must not touch the arm at all — the default is the
// behaviour every schedule written before it was created against.
func TestFireReuseWithoutStopAfterRunDoesNotArm(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: []agentsession.Session{{Name: "nightly", Alive: true, State: "idle"}}}
	sch := store.Schedule{ID: "sch_plain", SessionMode: "reuse", ReuseTarget: "nightly", Prompt: "go"}
	f, res, _, ctx := newReuseFixture(t, a, sch)

	if _, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC()); err != nil {
		t.Fatalf("fire: %v", err)
	}
	if len(a.arms) != 0 {
		t.Fatalf("armed without stop_after_run: %v", a.arms)
	}
}

// The create path carries the arm in the create body instead: it has to be on disk before
// the Agent delivers initial_prompt, and a POST that follows the create would race it.
func TestFireReuseCreateCarriesStopAfterRun(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: nil, newName: "fresh-9"}
	sch := store.Schedule{
		ID: "sch_stop_create", SessionMode: "reuse", ReuseTarget: "gone",
		MissingTargetPolicy: "recreate", Prompt: "go", StopAfterRun: true,
	}
	f, res, _, ctx := newReuseFixture(t, a, sch)

	if _, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC()); err != nil {
		t.Fatalf("fire: %v", err)
	}
	var body struct {
		StopAfterTurn bool `json:"stop_after_turn"`
	}
	if err := json.Unmarshal(a.createBody, &body); err != nil {
		t.Fatalf("create body %s: %v", a.createBody, err)
	}
	if !body.StopAfterTurn {
		t.Fatalf("create body did not carry the arm: %s", a.createBody)
	}
	if len(a.arms) != 0 {
		t.Fatalf("create path must not ALSO post the arm (it would race the delivery): %v", a.arms)
	}
}

// The scheduler fires by itself, so the start it makes to wake a stopped target says so (the
// Agent records no act for it and refuses it on a retired session). Without the parameter the
// Agent reads the start as the member's own (#4249).
func TestFireReuseStartIsMarkedAutomatic(t *testing.T) {
	t.Parallel()
	a := &fakeAgent{sessions: []agentsession.Session{{Name: "pinned", Alive: false, State: "stopped"}}}
	sch := store.Schedule{ID: "sch_auto", SessionMode: "reuse", ReuseTarget: "pinned", OwnerConv: "conv1", Prompt: "go"}
	f, res, _, ctx := newReuseFixture(t, a, sch)
	f.readyInterval = time.Millisecond

	if status, _, err := f.fireReuse(ctx, res, sch, time.Now().UTC()); err != nil || status != "fired" {
		t.Fatalf("status=%q err=%v, want fired/nil", status, err)
	}
	if len(a.startQueries) != 1 || a.startQueries[0] != "origin=automatic" {
		t.Fatalf("start queries = %q, want [origin=automatic]", a.startQueries)
	}
}

// reuseFirer drives fireReuse from the real scheduler, so the run's recorded outcome is read from
// the ledger the member sees.
type reuseFirer struct {
	f   *WakeFirer
	res *Workspace
}

func (r reuseFirer) Fire(ctx context.Context, sch store.Schedule, slot time.Time) (string, string, error) {
	return r.f.fireReuse(ctx, r.res, sch, slot)
}

// A start, or an input that would start the session, refused at the member's session limit is not
// the run's outcome while a place can still free up: the same slot is tried again, and delivers once
// it can.
func TestScheduleRunRetriesARefusalAtTheSessionLimit(t *testing.T) {
	for name, c := range map[string]struct {
		alive bool
		agent *fakeAgent
	}{
		"start": {agent: &fakeAgent{
			startRefuse: map[string]string{"pinned": `{"error":{"code":"quota_sessions","message":"limit"}}`},
			startStatus: http.StatusTooManyRequests,
		}},
		"input after the start":                 {agent: &fakeAgent{inputRefuse: map[string]bool{"pinned": true}}},
		"input to a session that stopped since": {alive: true, agent: &fakeAgent{inputRefuse: map[string]bool{"pinned": true}}},
	} {
		t.Run(name, func(t *testing.T) {
			a := c.agent
			state := "stopped"
			if c.alive {
				state = "idle"
			}
			a.sessions = []agentsession.Session{{Name: "pinned", Alive: c.alive, State: state}}
			st, ctx := newSchedTestStore(t)
			mid := realMembership(t, st, ctx)
			slot := time.Date(2026, 8, 31, 0, 1, 0, 0, time.UTC)
			sch := store.Schedule{
				ID: "sch_quota", MembershipID: mid, TenantID: "default", SessionMode: "reuse", ReuseTarget: "pinned",
				OwnerConv: "conv1", Prompt: "go", SpecKind: "cron", Spec: "0 9 * * *", TZ: "Asia/Tokyo", Enabled: true,
				SpecLabel: "daily", NextRun: slot.Format(time.RFC3339), CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
			}
			if err := st.CreateSchedule(ctx, sch); err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(a.handler())
			t.Cleanup(srv.Close)
			f := &WakeFirer{cp: scheduleCPOn(st), readyInterval: time.Millisecond}
			sched := New(st, reuseFirer{f: f, res: &Workspace{RT: stubRuntime{endpoint: srv.URL}}}, time.Minute)

			sched.TickAt(ctx, slot.Add(30*time.Second))

			got, _, _ := st.GetSchedule(ctx, "sch_quota")
			if got.NextRun != sch.NextRun || got.LastStatus != "" {
				t.Fatalf("the slot was settled: next=%q status=%q", got.NextRun, got.LastStatus)
			}
			a.startRefuse, a.inputRefuse = nil, nil
			sched.TickAt(ctx, slot.Add(90*time.Second))
			if len(a.inputs) != 1 {
				t.Fatalf("inputs = %v, want the prompt delivered once a place is free", a.inputs)
			}
		})
	}
}

// A retired session the Agent refuses to start is the schedule's failure, and the reason is in the
// run's recorded outcome: nothing is sent, the run counter does not advance, and the member is told.
func TestScheduleRunRecordsTheRetiredRefusal(t *testing.T) {
	a := &fakeAgent{
		sessions: []agentsession.Session{{Name: "pinned", Alive: false, State: "stopped"}},
		// What the Agent answers (httpx.WriteErr) for an automatic start of a retired session.
		startRefuse: map[string]string{"pinned": `{"error":{"code":"session_retired","message":"session_retired: this session was retired; resume it from the Console first"}}`},
	}
	st, ctx := newSchedTestStore(t)
	mid := realMembership(t, st, ctx)
	slot := time.Date(2026, 8, 31, 0, 1, 0, 0, time.UTC)
	sch := store.Schedule{
		ID: "sch_ret", MembershipID: mid, TenantID: "default", SessionMode: "reuse", ReuseTarget: "pinned",
		OwnerConv: "conv1", Prompt: "go", SpecKind: "cron", Spec: "0 9 * * *", TZ: "Asia/Tokyo", Enabled: true,
		SpecLabel: "daily", NextRun: slot.Format(time.RFC3339), CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
	}
	if err := st.CreateSchedule(ctx, sch); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.handler())
	t.Cleanup(srv.Close)
	f := &WakeFirer{cp: scheduleCPOn(st), readyInterval: time.Millisecond}
	sched := New(st, reuseFirer{f: f, res: &Workspace{RT: stubRuntime{endpoint: srv.URL}}}, time.Minute)

	sched.TickAt(ctx, slot.Add(30*time.Second))

	got, _, _ := st.GetSchedule(ctx, "sch_ret")
	if !strings.HasPrefix(got.LastStatus, "error:") || !strings.Contains(got.LastStatus, "session_retired") {
		t.Fatalf("last_status = %q, want an error that names session_retired", got.LastStatus)
	}
	runs, _ := st.ListScheduleRuns(ctx, "sch_ret", mid, 10)
	if len(runs) != 1 || !strings.Contains(runs[0].Status, "session_retired") {
		t.Fatalf("run history = %+v, want one run whose outcome names session_retired", runs)
	}
	if len(a.inputs) != 0 || got.ReuseRunCount != 0 {
		t.Fatalf("a refused start still sent (inputs=%v) or counted (%d)", a.inputs, got.ReuseRunCount)
	}
	if n, _ := st.ListNotifications(ctx, mid, "2000-01-01T00:00:00Z", 50); len(n) != 1 {
		t.Fatalf("notifications = %d, want 1 (the failed run is told)", len(n))
	}
}
