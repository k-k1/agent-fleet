package assistfacts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// fakeRuntime answers what HandleMain may ask. Anything else, Start above all, is a nil call.
type fakeRuntime struct {
	runtime.Runtime
	state, endpoint string
}

func (f fakeRuntime) State(context.Context) string { return f.state }
func (f fakeRuntime) Endpoint() string             { return f.endpoint }
func (f fakeRuntime) Token() string                { return "tok" }

func found(rt runtime.Runtime) func(context.Context) (runtime.Runtime, error) {
	return func(context.Context) (runtime.Runtime, error) { return rt, nil }
}

// nobody is an audience of nobody else.
func nobody(context.Context, Place) ([]string, error) { return []string{}, nil }

// unreadable is a workspace whose state could not be read: State would say "none".
type unreadable struct{ fakeRuntime }

func (unreadable) StateWithError(context.Context) (string, error) {
	return "none", errors.New("inner detail")
}

func TestAStateThatCouldNotBeReadIsNotStopped(t *testing.T) {
	f := setup(t)
	rec := httptest.NewRecorder()
	f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv, found(unreadable{fakeRuntime{state: "none"}}), nobody, unsigned, http.DefaultClient)
	if body := rec.Body.String(); rec.Code != 200 || !strings.Contains(body, `"workspace":"failed"`) || strings.Contains(body, "inner") {
		t.Errorf("%d %s", rec.Code, body)
	}
}

// Every field handed down is compared, also those the Console does not draw.
func TestAnAnswerThatDroppedAFieldIsRefused(t *testing.T) {
	const full = `{"key":"k","version":"1","kind":"work_item","reasons":["open"],"item":"i","itemKind":"issue","repo":"acme/web","started":[{"session":"s1","at":"t"}],"detail":"d","messages":2,"since":"t","observedAt":"t","seen":"now"}`
	var sources []string
	for _, name := range agentSources {
		sources = append(sources, `{"name":"`+name+`","read":true}`)
	}
	for _, drop := range []string{"", `"itemKind":"issue",`, `"repo":"acme/web",`, `"started":[{"session":"s1","at":"t"}],`, `"detail":"d",`, `"messages":2,`} {
		out := mainAnswer{Messages: json.RawMessage(`[{"id":"m","kind":"summary","at":"t"}]`), Sources: json.RawMessage("[" + strings.Join(sources, ",") + "]"),
			Facts: json.RawMessage("[" + strings.Replace(full, drop, "", 1) + "]")}
		if err := checkAnswer(out, []byte(`{"facts":[`+full+`],"sources":[]}`)); (err == nil) != (drop == "") {
			t.Errorf("without %s: %v", drop, err)
		}
	}
}

func unsigned([]byte) (string, string) { return "X-Mark", "" }

// Without a workspace, or with one that cannot be resolved, the Control Plane's facts are told.
func TestHandleMainWithoutAWorkspace(t *testing.T) {
	for want, err := range map[string]error{WorkspaceStopped: nil, WorkspaceFailed: errors.New("inner detail")} {
		f := setup(t)
		f.schedule(func(s *store.Schedule) { s.ApprovalPending = true })
		rec := httptest.NewRecorder()
		f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv,
			func(context.Context) (runtime.Runtime, error) { return nil, err }, nobody, unsigned, http.DefaultClient)
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, `"workspace":"`+want+`"`) || !strings.Contains(body, `"schedule:s1"`) || strings.Contains(body, "inner") {
			t.Errorf("%s: %d %s", want, rec.Code, body)
		}
	}
}

func TestHandleMain(t *testing.T) {
	// OWNFACT and OWNSOURCES stand for what the Control Plane handed down, echoed as the Agent does.
	const (
		joined   = `{"key":"joined","version":"1","kind":"session","reasons":["question"],"since":"t","observedAt":"t","seen":"now"}`
		messages = `[{"id":"m1","kind":"summary","at":"t","facts":[` + joined + `],"unsure":[{"source":"sessions","reasons":["stale"]}]}]`
		sessions = `{"name":"sessions","read":true,"gaps":[{"reason":"stale"}]}`
		sources  = `[` + sessions + `,{"name":"working_copies","read":true},{"name":"pull_requests","read":true},{"name":"agent_sign_ins","read":true},{"name":"mcp_sign_ins","read":false},{"name":"cloud_sign_ins","read":true},OWNSOURCES]`
		own      = "OWNFACT"
	)
	answer := func(messages, facts, sources string) string {
		return `{"collectedAt":"2026-12-27T00:00:00Z","readTo":"m0","messages":` + messages + `,"facts":` + facts + `,"sources":` + sources + `}`
	}
	good := answer(messages, "["+joined+","+own+"]", sources)
	with := func(old, new string) string {
		if !strings.Contains(good, old) {
			t.Fatalf("the answer has no %s", old)
		}
		return strings.Replace(good, old, new, 1)
	}
	for _, c := range []struct {
		name, state string
		status      int
		answer      string
		workspace   string
		asked       bool
	}{
		{"running", "running", 200, good, WorkspaceRead, true},
		{"stopped", "stopped", 200, good, WorkspaceStopped, false},
		{"starting", "starting", 200, good, WorkspaceStopped, false},
		{"older agent", "running", 404, "404 page not found", WorkspaceFailed, true},
		{"failed read", "running", 500, good, WorkspaceFailed, true},
		{"not JSON", "running", 200, "<html>", WorkspaceFailed, true},
		{"without messages", "running", 200, `{"facts":[` + own + `],"sources":` + sources + `}`, WorkspaceFailed, true},
		{"no message", "running", 200, answer("[]", "["+own+"]", sources), WorkspaceFailed, true},
		{"null sources", "running", 200, answer(messages, "["+own+"]", "null"), WorkspaceFailed, true},
		{"sources of another type", "running", 200, answer(messages, "["+own+"]", "{}"), WorkspaceFailed, true},
		{"a fact lost", "running", 200, answer(messages, "["+joined+"]", sources), WorkspaceFailed, true},
		{"another version of a fact", "running", 200, with(own, strings.Replace(joined, "joined", "schedule:s1", 1)), WorkspaceFailed, true},
		{"a fact twice", "running", 200, with(joined+","+own, joined+","+joined+","+own), WorkspaceFailed, true},
		{"a source twice, the handed one last", "running", 200, with("OWNSOURCES", `{"name":"work_items","read":true},OWNSOURCES`), WorkspaceFailed, true},
		{"a message twice", "running", 200, with(messages, strings.Replace(messages, "]}]}]", `]}]},{"id":"m1","kind":"summary","at":"t"}]`, 1)), WorkspaceFailed, true},
		{"a source of its own lost", "running", 200, with(`{"name":"pull_requests","read":true},`, ""), WorkspaceFailed, true},
		{"the handed sources lost", "running", 200, with(",OWNSOURCES", ""), WorkspaceFailed, true},
		{"a handed source changed", "running", 200, with("OWNSOURCES", `OWNSOURCES,{"name":"queues","read":true,"observedAt":"other"}`), WorkspaceFailed, true},
		{"a fact without its fields", "running", 200, with(joined+","+own, `{"key":"joined"},`+own), WorkspaceFailed, true},
		{"a fact without its times", "running", 200, with(joined+","+own, strings.Replace(joined, `"since":"t",`, "", 1)+","+own), WorkspaceFailed, true},
		{"sessions of another type", "running", 200, with(joined+","+own, strings.Replace(joined, `"seen"`, `"sessions":{},"seen"`, 1)+","+own), WorkspaceFailed, true},
		{"a source that does not say", "running", 200, with(`"working_copies","read":true`, `"working_copies"`), WorkspaceFailed, true},
		{"gaps of another type", "running", 200, with(`"gaps":[{"reason":"stale"}]`, `"gaps":{}`), WorkspaceFailed, true},
		{"a gap without a reason", "running", 200, with(`"gaps":[{"reason":"stale"}]`, `"gaps":[{}]`), WorkspaceFailed, true},
		{"a message without its fields", "running", 200, answer(`[{"id":"m1"}]`, "["+own+"]", sources), WorkspaceFailed, true},
		{"a line about a thread", "running", 200, with(`]}]}]`, `]}]},{"id":"m2","kind":"thread","at":"t","thread":{"id":"t1","event":"started","session":"s1"}}]`), WorkspaceRead, true},
		{"a line without its thread", "running", 200, with(`]}]}]`, `]}]},{"id":"m2","kind":"thread","at":"t"}]`), WorkspaceFailed, true},
		{"a line of another type", "running", 200, with(`]}]}]`, `]}]},{"id":"m2","kind":"thread","at":"t","thread":[]}]`), WorkspaceFailed, true},
		{"a thread without its fields", "running", 200, with(`"readTo"`, `"threads":[{"id":"t1"}],"readTo"`), WorkspaceFailed, true},
		{"threads of another type", "running", 200, with(`"readTo"`, `"threads":{},"readTo"`), WorkspaceFailed, true},
		{"offers of another type", "running", 200, with(`"readTo"`, `"offers":{},"readTo"`), WorkspaceFailed, true},
		{"an offer without its launch", "running", 200, with(`"readTo"`, `"offers":[{"key":"k","version":"1"}],"readTo"`), WorkspaceFailed, true},
		{"what a model wrote", "running", 200, with(`"unsure":[`, `"said":{"state":"done","opening":"o","proposals":[{"key":"joined","opinion":"p"}]},"unsure":[`), WorkspaceRead, true},
		{"said without a state", "running", 200, with(`"unsure":[`, `"said":{},"unsure":[`), WorkspaceFailed, true},
		{"proposals of another type", "running", 200, with(`"unsure":[`, `"said":{"state":"done","proposals":{}},"unsure":[`), WorkspaceFailed, true},
		{"a voice", "running", 200, with(`"readTo"`, `"voice":{"to":{"kind":"claude","route":"bedrock"},"seen":true,"off":false,"extracts":true},"readTo"`), WorkspaceRead, true},
		{"what is hidden", "running", 200, with(`"readTo"`, `"hidden":[{"key":"k","version":"1"}],"readTo"`), WorkspaceRead, true},
		{"hidden of another type", "running", 200, with(`"readTo"`, `"hidden":{},"readTo"`), WorkspaceFailed, true},
		{"hidden without its fields", "running", 200, with(`"readTo"`, `"hidden":[null],"readTo"`), WorkspaceFailed, true},
		{"the sources of a voice", "running", 200, with(`"readTo"`, `"voice":{"sources":[{"name":"queues","off":false}]},"readTo"`), WorkspaceRead, true},
		{"a source of a voice without its fields", "running", 200, with(`"readTo"`, `"voice":{"sources":[null]},"readTo"`), WorkspaceFailed, true},
		{"a source of a voice that does not say", "running", 200, with(`"readTo"`, `"voice":{"sources":[{"name":"queues"}]},"readTo"`), WorkspaceFailed, true},
		{"made from null", "running", 200, with(`"unsure":[`, `"said":{"state":"done","from":[null]},"unsure":[`), WorkspaceFailed, true},
		{"made from a source", "running", 200, with(`"unsure":[`, `"said":{"state":"done","from":["queues"]},"unsure":[`), WorkspaceRead, true},
		{"made from another type", "running", 200, with(`"unsure":[`, `"said":{"state":"done","from":"queues"},"unsure":[`), WorkspaceFailed, true},
		{"a voice of another type", "running", 200, with(`"readTo"`, `"voice":[],"readTo"`), WorkspaceFailed, true},
		{"a destination without its route", "running", 200, with(`"readTo"`, `"voice":{"to":{"kind":"claude"}},"readTo"`), WorkspaceFailed, true},
		{"unsure of another type", "running", 200, with(`"unsure":[{"source":"sessions","reasons":["stale"]}]`, `"unsure":{}`), WorkspaceFailed, true},
		{"unsure without reasons", "running", 200, with(`"reasons":["stale"]}]}`, `"reasons":[]}]}`), WorkspaceFailed, true},
		{"a null problem", "running", 200, with(`"unsure":[`, `"found":{"state":"done","problems":[null]},"unsure":[`), WorkspaceFailed, true},
		{"what the sources gave", "running", 200, with(`"unsure":[`, `"found":{"state":"done","proposals":[{"key":"a","version":"1","title":"t","top":true}],"others":[{"key":"b","version":"1"}]},"unsure":[`), WorkspaceRead, true},
		{"a part of the sources without a state", "running", 200, with(`"unsure":[`, `"found":{},"unsure":[`), WorkspaceFailed, true},
		{"a suggestion without a title", "running", 200, with(`"unsure":[`, `"found":{"state":"done","proposals":[{"key":"a","version":"1"}]},"unsure":[`), WorkspaceFailed, true},
		{"a record without its key", "running", 200, with(`"unsure":[`, `"found":{"state":"done","listed":[{"version":"1"}]},"unsure":[`), WorkspaceFailed, true},
		{"records of another type", "running", 200, with(`"unsure":[`, `"found":{"state":"done","others":{}},"unsure":[`), WorkspaceFailed, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := setup(t)
			f.schedule(func(s *store.Schedule) { s.ApprovalPending = true })
			var got string
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization") + " " + string(b)
				w.WriteHeader(c.status)
				var in struct{ Facts, Sources []json.RawMessage }
				if err := json.Unmarshal(b, &in); err != nil {
					t.Error(err)
				}
				list := func(raws []json.RawMessage) string { return string(bytes.Join(asBytes(raws), []byte(","))) }
				_, _ = io.WriteString(w, strings.NewReplacer("OWNFACT", list(in.Facts), "OWNSOURCES", list(in.Sources)).Replace(c.answer))
			}))
			defer agent.Close()
			rec := httptest.NewRecorder()
			f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv, found(fakeRuntime{state: c.state, endpoint: agent.URL}), nobody, unsigned, agent.Client())
			var out struct {
				Workspace, ReadTo string
				Messages, Facts   []map[string]any
				Sources           []Source
				Drafts            bool
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || out.Workspace != c.workspace {
				t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
			}
			// Told only with an answer of the Agent's: the Console shows nothing of the sources without it.
			if out.Drafts != (c.workspace == WorkspaceRead) {
				t.Errorf("drafts = %v", out.Drafts)
			}
			if (got != "") != c.asked {
				t.Errorf("asked %q", got)
			}
			if c.asked && (!strings.HasPrefix(got, "POST /assistant/main Bearer tok {") || !strings.Contains(got, `"schedule:s1"`) || !strings.Contains(got, `"sources":[`)) {
				t.Errorf("handed down %s", got)
			}
			if c.workspace == WorkspaceRead {
				if len(out.Messages) == 0 || out.ReadTo != "m0" || out.Facts[0]["key"] != "joined" {
					t.Errorf("the Agent's answer was not passed on: %s", rec.Body)
				}
				return
			}
			if len(out.Messages) != 0 || len(out.Facts) != 1 || out.Facts[0]["key"] != "schedule:s1" || len(out.Sources) != 3 {
				t.Errorf("answer = %s", rec.Body)
			}
		})
	}
}

// The mark covers the very bytes that go out.
func TestTheHandedBodyIsMarked(t *testing.T) {
	f := setup(t)
	var signed, got, mark string
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, mark = string(b), r.Header.Get("X-Mark")
	}))
	defer agent.Close()
	sign := func(body []byte) (string, string) { signed = string(body); return "X-Mark", "m" }
	f.c.HandleMain(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv, found(fakeRuntime{state: "running", endpoint: agent.URL}), nobody, sign, agent.Client())
	if mark != "m" || got == "" || got != signed {
		t.Errorf("mark %q, sent %q, signed %q", mark, got, signed)
	}
}

// The press goes down as it came, and nothing else of the request does.
func TestAPressOnNewSummaryIsHandedDown(t *testing.T) {
	f := setup(t)
	var got struct {
		Refresh string
		Facts   []Fact
	}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
	}))
	defer agent.Close()
	post := func(body string) int {
		rec := httptest.NewRecorder()
		f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", strings.NewReader(body)), f.mv, found(fakeRuntime{state: "running", endpoint: agent.URL}), nobody, unsigned, agent.Client())
		return rec.Code
	}
	if code := post(`{"refresh":"p1","facts":[{"key":"forged"}]}`); code != 200 || got.Refresh != "p1" || len(got.Facts) != 0 {
		t.Errorf("%d, handed down %+v", code, got)
	}
	got.Refresh = ""
	for body, want := range map[string]int{"": 200, "{}": 200, "{": 400, `{"refresh":1}`: 400, `{"refresh":"` + strings.Repeat("x", maxAsked) + `"}`: 400} {
		if code := post(body); code != want || got.Refresh != "" {
			t.Errorf("%.20q: %d, handed down %q", body, code, got.Refresh)
		}
	}
}

// The Agent's half is still told when the Control Plane's cannot be read, and the gap is named.
func TestHandleMainWithoutItsOwnFacts(t *testing.T) {
	f := setup(t)
	f.c = f.collector(&brokenStore{Store: f.st, ledger: errors.New("down")})
	rec := httptest.NewRecorder()
	f.c.HandleMain(rec, httptest.NewRequest("POST", "/api/assistant/main", nil), f.mv, found(fakeRuntime{state: "stopped"}), nobody, unsigned, http.DefaultClient)
	var out Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || len(out.Sources) != 3 {
		t.Fatalf("%d %s %v", rec.Code, rec.Body, err)
	}
	for _, s := range out.Sources {
		if s.Read {
			t.Errorf("%s reads as read", s.Name)
		}
	}
}

func asBytes(raws []json.RawMessage) (out [][]byte) {
	for _, r := range raws {
		out = append(out, r)
	}
	return out
}

// null decodes into an empty list, which would read as "nothing waits".
func TestAnAnswerWithNullFactsIsRefused(t *testing.T) {
	out := mainAnswer{Messages: json.RawMessage(`[{"id":"m","kind":"summary","at":"t"}]`), Sources: json.RawMessage(`[]`)}
	for _, name := range agentSources {
		out.Sources = append(out.Sources[:len(out.Sources)-1], `,{"name":"`+name+`","read":true}]`...)
	}
	out.Sources = json.RawMessage(strings.Replace(string(out.Sources), "[,", "[", 1))
	for facts, ok := range map[string]bool{"[]": true, "null": false} {
		out.Facts = json.RawMessage(facts)
		if err := checkAnswer(out, []byte(`{"facts":[],"sources":[]}`)); (err == nil) != ok {
			t.Errorf("%s: %v", facts, err)
		}
	}
}

// The Agent's sources are listed on both sides of the wire.
func TestAgentSourcesAreTheAgents(t *testing.T) {
	src, err := os.ReadFile("../../../workspace/agent/internal/assistfacts/assistfacts.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range regexp.MustCompile(`\bSource\w+\s*= "(\w+)"`).FindAllStringSubmatch(string(src), -1) {
		names = append(names, m[1])
	}
	if !slices.Equal(names, agentSources) {
		t.Errorf("the Agent names %q, the check knows %q", names, agentSources)
	}
}
