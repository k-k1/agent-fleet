// session_wire_test.go — drop regression for the agentsession.Session relay.
//
// agentsession.Session decodes the Agent's /sessions response and re-emits it, so a field that the
// Agent wire (workspace/agent/internal/session.Session) has and this struct does not is
// dropped silently — an accident that has already cost title, driver and the
// color/context/exit fields. Round-trips a whole Agent-shaped JSON body and pins that the
// fields the Console consumes survive it.
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// stubRuntime is a minimal Runtime that answers for real only on Endpoint/Token.
type stubRuntime struct {
	endpoint string
	token    string
	state    string // "" = running; existing callers rely on that default
}

func (s stubRuntime) Start(context.Context) error { return nil }
func (s stubRuntime) Stop(context.Context) error  { return nil }
func (s stubRuntime) State(context.Context) string {
	if s.state != "" {
		return s.state
	}
	return "running"
}
func (s stubRuntime) Endpoint() string { return s.endpoint }
func (s stubRuntime) Token() string    { return s.token }
func (s stubRuntime) Name() string     { return "stub" }

// One /sessions row in the shape the Agent really emits (the same keys as workspace/agent's
// wireSession). The exit fields are real values from docs/log/26: a stopped session the OOM
// killer took.
const agentSessionsPayload = `{"sessions":[{
	"name":"s1","tmux":"claude_s1","dir":"/home/dev/repos/x","workingCopyId":"wc_123","kind":"claude",
	"driver":"managed","repo":"x","title":"t","titleSetBy":"user","display":"[AF] t","color":"#332211",
	"label":"[AF] t","started":"07/15 12:00","createdAt":"2026-07-15T12:00:00+09:00",
	"remoteUrl":"","state":"","alive":false,"resumable":true,"locked":true,
	"backgroundBusy":true,"backgroundBusyReason":"subagent","progressAt":"2026-07-15T11:30:00+09:00","progressAgeSec":1800,"stateSince":"2026-07-15T10:00:00+09:00","authOkAt":"2026-08-14T09:00:00+09:00","forkAtTerminal":true,
	"context":{"read":1000,"create":200,"fresh":30,"model":"claude-fable-5"},
	"branch":"main","currentBranch":"dev","branchDrift":true,"worktree":true,
	"exitReason":"oom","exitCode":137,"exitSignal":9,"handoffPending":true,
	"originSession":"sparent","origin":"session","lastSay":"実装を終えて試験を回しています","lastAnswerAt":"2026-11-30T10:00:00Z","lastAnswerModel":"muse-spark-1.3","selectedModel":"muse-spark-1.3-contributor","tokenSpends":[1200,800,4300],
	"pr":{"number":1062,"state":"open","draft":true,"url":"https://github.com/o/r/pull/1062","checks":"failure"},"ports":[5173,8080],
	"generatedImages":3,"generatedImagesPath":".cache/agent-fleet/generated/2f1c0a7e-0000-5000-8000-000000000001",
	"studio":"0b9d1f2e-7c4a-4e1b-9a3d-5f6e7a8b9c0d","initialPromptState":"pending",
	"moving":"s2","movedTo":"s3","retired":true,"queueDelivery":"d-77","inputNotDelivered":true,
	"place":{"kind":"worktree","id":"x@wip","parent":"x"},
	"ssm":{"target":"i-0abc123","region":"ap-northeast-1","accountId":"111122223333","profile":"ops","document":"AF-Shell"}
},{
	"name":"terminal","kind":"shell","alive":true,"title":"Member title","termTitle":"Build | smoke",
	"currentCommand":"sleep","currentPath":"/work","lastUsedAt":"2026-11-30T10:00:00Z","lastOutputAt":"2026-11-30T10:00:02Z"
}]}`

// TestAgentSessionsRelayKeepsFields pins that the CP's decode→re-emit round trip drops none
// of the fields the Console consumes — above all exitReason/exitCode/exitSignal behind the
// exit chip (docs/log/26), color for the SSM background, and context for the ContextBar.
func TestAgentSessionsRelayKeepsFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sessions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q, want Bearer tok", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(agentSessionsPayload))
	}))
	defer srv.Close()

	list, err := (&manager{}).agentSessions(context.Background(), stubRuntime{endpoint: srv.URL, token: "tok"})
	if err != nil {
		t.Fatalf("agentSessions: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("len = %d, want 2", len(list))
	}

	outTerminal, err := json.Marshal(list[1])
	if err != nil {
		t.Fatal(err)
	}
	var terminal map[string]any
	if err := json.Unmarshal(outTerminal, &terminal); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"title": "Member title", "termTitle": "Build | smoke", "currentCommand": "sleep",
		"currentPath": "/work", "lastUsedAt": "2026-11-30T10:00:00Z", "lastOutputAt": "2026-11-30T10:00:02Z",
	} {
		if terminal[key] != want {
			t.Errorf("terminal %s = %v, want %q", key, terminal[key], want)
		}
	}

	// Turn the re-emitted form (what sessionsList writes as JSON) back into JSON and check
	// it field by field.
	out, err := json.Marshal(list[0])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	want := map[string]any{
		// docs/log/26 exit chip (OOM / crash display) — the ones the relay was dropping.
		"exitReason": "oom",
		"exitCode":   float64(137),
		"exitSignal": float64(9),
		// The display field dropped along with them.
		"color": "#332211",
		// driver, pinned against the same regression.
		"driver": "managed",
		"title":  "t",
		// Who last set the title (ADR 0073 decision 4). Dropped here, the Console can never
		// tell a name its user typed from one a child's parent wrote, and the refusal that
		// protects the user's rename has no visible counterpart at all.
		"titleSetBy":    "user",
		"workingCopyId": "wc_123",
		// branch/worktree fields, pinned against the same kind of accident.
		"branch":        "main",
		"currentBranch": "dev",
		"branchDrift":   true,
		"worktree":      true,
		// Deletion lock (docs/log/45): dropped here, the lock badge and its unlock menu go.
		"locked": true,
		// Background busy and its reason. Drop the flag and the badge falls back to
		// "waiting for input"; drop only the reason and it is stuck with generic wording
		// that cannot say what is running.
		"backgroundBusy":       true,
		"backgroundBusyReason": "subagent",
		// The Agent's last sign of progress for a busy row. Dropped here, the reaper never
		// sees it and a frozen "working" row holds the Workspace awake forever (#1818).
		"progressAt":     "2026-07-15T11:30:00+09:00",
		"progressAgeSec": float64(1800),
		// When the busy state began: dropped here, the admin forecast cannot show how long a
		// session has been holding the Workspace (#1819).
		"stateSince": "2026-07-15T10:00:00+09:00",
		// When the login in force was written (docs/log/47 §4-11). Dropped here, the mirror
		// cannot tell an auth failure the user has already fixed from a live one, and goes on
		// asking them to re-authenticate for the rest of the conversation's life.
		"authOkAt": "2026-08-14T09:00:00+09:00",
		// An opencode 2 Terminal session that can fork from a past message. Dropped here, the
		// Console keeps hiding "fork from here" on it even though the Agent would accept it.
		"forkAtTerminal": true,
		// An unlaunched handoff proposal. Dropped here the row falls back to the plain
		// waiting-for-input chip, and the handoff stays invisible to anyone not reading the
		// mirror — the only place it appears.
		"handoffPending": true,
		// Spawn lineage (ADR 0073). The left rail builds its whole worktree hierarchy and
		// its family colours out of this one key (docs/log/94), and there is no other link
		// to fall back on — folder and branch carry a random slug. Dropped here, every
		// family collapses to size 1 and neither the nesting nor the spines appear at all,
		// while the Console's optional declaration keeps the type check quiet.
		"originSession": "sparent",
		// Whether a person or a session raised it. Dropped here, the Console cannot tell a
		// spawned child from a fork, and "don't notify when a child is waiting" does nothing.
		"origin": "session",
		// The agent's newest utterance, the one line every card in the sessions overview
		// carries (ADR 0078 decision 12). Dropped here, that line is blank on every card and
		// nothing else in the stack says so: the Console declares it optional, and its own
		// tests build Session objects by hand, on the far side of this relay.
		"lastSay": "実装を終えて試験を回しています",
		// The age and model of that answer, and the model the session is set to run (the card's
		// labelled fallback). Dropped here, the card shows no "last answer … ago" and no model
		// for a session whose gauge has none, with the Console's optional fields keeping its
		// type check and hand-built tests silent.
		"lastAnswerAt":    "2026-11-30T10:00:00Z",
		"lastAnswerModel": "muse-spark-1.3",
		"selectedModel":   "muse-spark-1.3-contributor",
		// The image studio binding and the initial prompt's state (ADR 0100 decision 2).
		// Dropped here, a studio session opens in the mirror beside its studio pane and the two
		// overwrite each other's draft, and the pane cannot tell whether to offer a resend.
		"studio":             "0b9d1f2e-7c4a-4e1b-9a3d-5f6e7a8b9c0d",
		"initialPromptState": "pending",
		// A move's two states (ADR 0115 decision 11.7). Dropped here, a moved source's row
		// cannot say where its conversation went, and a pending move offers no retry or cancel.
		"moving":  "s2",
		"movedTo": "s3",
		// The retire mark (ADR 0137 §6). Dropped here, the Schedules rail cannot warn that a
		// schedule aimed at the session will not resume it.
		"retired": true,
		// The queue delivery that created the session (ADR 0137). Dropped here, reconciliation
		// cannot find the session of a create whose answer was lost, and closes the delivery as
		// unknown while its session runs.
		"queueDelivery": "d-77",
		// An idle that is not a turn end: the input never reached the CLI. Dropped here, the
		// Console shows an ordinary idle with an unsent prompt and no hint that it was lost.
		"inputNotDelivered": true,
		// The session's generated images: how many, and the folder the gallery opens
		// (ADR 0080 decision 8). Dropped here, the "Generated images (N)" entry never appears
		// on any session — not a degraded display but a missing feature, and silent, since the
		// Console declares both optional and builds its Session objects on the far side of
		// this relay. The count rides as a JSON number, hence float64 after the round trip.
		"generatedImages":     float64(3),
		"generatedImagesPath": ".cache/agent-fleet/generated/2f1c0a7e-0000-5000-8000-000000000001",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("relayed %s = %v, want %v", k, got[k], v)
		}
	}
	// The SSM target the Terminal view groups by machine (ADR 0142 decision 10). Dropped here,
	// every SSM session falls into one "unknown machine" group, and the Console's optional
	// declaration keeps the type check quiet.
	ssmObj, ok := got["ssm"].(map[string]any)
	if !ok {
		t.Fatalf("relayed ssm = %v, want object", got["ssm"])
	}
	for k, v := range map[string]any{"target": "i-0abc123", "region": "ap-northeast-1", "accountId": "111122223333", "profile": "ops", "document": "AF-Shell"} {
		if ssmObj[k] != v {
			t.Errorf("relayed ssm.%s = %v, want %v", k, ssmObj[k], v)
		}
	}
	// Where the session runs, stored once by the Agent (#5219). Dropped here, the Console falls
	// back to guessing from the folder name and files a space under a same-named repository.
	placeObj, ok := got["place"].(map[string]any)
	if !ok {
		t.Fatalf("relayed place = %v, want object", got["place"])
	}
	for k, v := range map[string]any{"kind": "worktree", "id": "x@wip", "parent": "x"} {
		if placeObj[k] != v {
			t.Errorf("relayed place.%s = %v, want %v", k, placeObj[k], v)
		}
	}
	// context passes straight through without the CP interpreting its shape (RawMessage);
	// the contents have to survive as well.
	ctxObj, ok := got["context"].(map[string]any)
	if !ok {
		t.Fatalf("relayed context = %v, want object", got["context"])
	}
	if ctxObj["read"] != float64(1000) || ctxObj["model"] != "claude-fable-5" {
		t.Errorf("relayed context = %v, want read=1000 model=claude-fable-5", ctxObj)
	}
	// The token-spend trend the overview card draws beside the gauge (ADR 0078 decision 13).
	// Checked apart from the table above because a slice is not comparable with != — putting
	// it in there would panic rather than fail. Dropped in the relay, every card's sparkline
	// goes missing while the gauge next to it still works.
	spends, ok := got["tokenSpends"].([]any)
	if !ok || len(spends) != 3 {
		t.Fatalf("relayed tokenSpends = %v, want a series of 3", got["tokenSpends"])
	}
	if spends[0] != float64(1200) || spends[2] != float64(4300) {
		t.Errorf("relayed tokenSpends = %v, want [1200 800 4300] in order", spends)
	}
	// The row links (#1062): the branch's PR passes through uninterpreted (RawMessage), and the
	// listening ports keep their order. Dropped in the relay, no row shows either.
	pr, ok := got["pr"].(map[string]any)
	if !ok || pr["number"] != float64(1062) || pr["state"] != "open" || pr["checks"] != "failure" || pr["draft"] != true {
		t.Errorf("relayed pr = %v, want #1062 open draft failure", got["pr"])
	}
	ports, ok := got["ports"].([]any)
	if !ok || len(ports) != 2 || ports[0] != float64(5173) || ports[1] != float64(8080) {
		t.Errorf("relayed ports = %v, want [5173 8080]", got["ports"])
	}
	// tmux is deliberately not relayed: the Console does not use it and it is derivable as
	// "claude_"+name. If it ever shows up here, review it along with the struct's comments.
	if _, exists := got["tmux"]; exists {
		t.Errorf("tmux should not be relayed, got %v", got["tmux"])
	}
}
