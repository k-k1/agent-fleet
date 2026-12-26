package assistfacts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudlogin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// world is a fake workspace a test changes between collections.
type world struct {
	now        time.Time
	rows       []session.Session
	unreadable []string
	metasErr   error
	asks       map[string]sessionx.Ask
	ends       map[string]status.TurnEndRead
	answers    map[string]string
	answerRead int
	onAnswer   func()
	kinds      map[string]string
	copies     map[string]gitx.CopyFacts
	copyErr    map[string]error
	servers    []mcpreg.ServerDef
	serversErr error
	oauth      map[string]mcpreg.OAuthStatus
	aws        []cloudlogin.PendingLogin
	awsUnread  bool
	ledger     string
}

func newWorld(t *testing.T) (*world, *Collector) {
	w := &world{now: time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC), asks: map[string]sessionx.Ask{},
		ends: map[string]status.TurnEndRead{}, answers: map[string]string{}, kinds: map[string]string{},
		copies: map[string]gitx.CopyFacts{}, copyErr: map[string]error{}, oauth: map[string]mcpreg.OAuthStatus{},
		ledger: filepath.Join(t.TempDir(), "facts", "ledger.json")}
	return w, w.collector()
}

func (w *world) collector() *Collector {
	return New(Reads{
		Now: func() time.Time { return w.now },
		Metas: func() ([]session.Meta, []string, error) {
			var ms []session.Meta
			for _, s := range w.rows {
				ms = append(ms, session.Meta{Name: s.Name, Dir: s.Dir, Kind: s.Kind})
			}
			return ms, w.unreadable, w.metasErr
		},
		Rows:    func(context.Context) []session.Session { return w.rows },
		Ask:     func(m session.Meta) (sessionx.Ask, bool) { a, ok := w.asks[m.Name]; return a, ok },
		TurnEnd: func(m session.Meta) status.TurnEndRead { return w.ends[m.Name] },
		Answer: func(m session.Meta) (string, bool) {
			w.answerRead++
			if w.onAnswer != nil {
				w.onAnswer()
			}
			a, ok := w.answers[m.Name]
			return a, ok
		},
		CopyKind: func(dir string) string { return w.kinds[dir] },
		Copy:     func(dir string) (gitx.CopyFacts, error) { return w.copies[dir], w.copyErr[dir] },
		Servers:  func() ([]mcpreg.ServerDef, error) { return w.servers, w.serversErr },
		OAuth: func(id string) (mcpreg.OAuthStatus, error) {
			st, ok := w.oauth[id]
			if !ok {
				return st, errors.New("no such status")
			}
			return st, nil
		},
		AWS:     func(time.Time) ([]cloudlogin.PendingLogin, bool) { return w.aws, !w.awsUnread },
		GCP:     func(time.Time) ([]cloudlogin.PendingLogin, bool) { return nil, true },
		Problem: memoryx.ReviewTextProblem,
		Ledger:  &Ledger{Path: func() string { return w.ledger }},
	})
}

func collect(t *testing.T, c *Collector) Snapshot {
	t.Helper()
	s, err := c.Collect(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (s Snapshot) fact(key string) *Fact {
	for i := range s.Facts {
		if s.Facts[i].Key == key {
			return &s.Facts[i]
		}
	}
	return nil
}

func (s Snapshot) source(name string) Source {
	for _, x := range s.Sources {
		if x.Name == name {
			return x
		}
	}
	return Source{}
}

func (s Snapshot) extract(name string) *Extract {
	for i := range s.Extracts {
		if s.Extracts[i].Session == name {
			return &s.Extracts[i]
		}
	}
	return nil
}

func TestSessionsThatWait(t *testing.T) {
	failed := status.TurnEndRead{At: "2026-12-26T02:00:00Z", Reason: status.TurnEndReasonFailed}
	refused := failed
	refused.Limit = true
	for name, tc := range map[string]struct {
		row  session.Session
		end  status.TurnEndRead
		want string
	}{
		"question":                          {row: session.Session{Alive: true, State: "question"}, want: "question"},
		"plan":                              {row: session.Session{Alive: true, State: "plan"}, want: "plan"},
		"permission":                        {row: session.Session{Alive: true, State: "permission"}, want: "permission"},
		"blocked":                           {row: session.Session{Alive: true, State: "blocked"}, want: "blocked"},
		"spend limit":                       {row: session.Session{Alive: true, State: "spend_limit"}, want: "spend_limit"},
		"stopped on a question":             {row: session.Session{Carried: "question", Resumable: true}, want: "question"},
		"stopped, folder gone":              {row: session.Session{Carried: "question"}},
		"stopped at a spend limit":          {row: session.Session{StoppedLimit: "spend_limit", Resumable: true}, want: "spend_limit"},
		"usage limit resets by itself":      {row: session.Session{Alive: true, State: "limited"}},
		"working":                           {row: session.Session{Alive: true, State: "working"}, end: failed},
		"idle":                              {row: session.Session{Alive: true, State: "idle"}, end: status.TurnEndRead{At: failed.At}},
		"failed":                            {row: session.Session{Alive: true, State: "idle"}, end: failed, want: "turn_failed"},
		"stopped after a failure":           {row: session.Session{Resumable: true}, end: failed, want: "turn_failed"},
		"refused by a usage limit":          {row: session.Session{Alive: true, State: "idle"}, end: refused},
		"moved to another workspace":        {row: session.Session{Alive: true, State: "question", MovedTo: "x"}},
		"retired, its question is answered": {row: session.Session{Alive: true, State: "question", Retired: true}},
	} {
		t.Run(name, func(t *testing.T) {
			w, c := newWorld(t)
			tc.row.Name = "s1"
			w.rows, w.ends["s1"] = []session.Session{tc.row}, tc.end
			f := collect(t, c).fact("session:s1")
			got := ""
			if f != nil {
				got = join(f.Reasons)
			}
			if got != tc.want {
				t.Fatalf("reason %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAnEndedAgentSignInIsOneFact(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{
		{Name: "a", Kind: "claude", Alive: true, State: "auth"},
		{Name: "b", Kind: "claude", Alive: true, State: "auth"},
	}
	s := collect(t, c)
	f := s.fact("sign_in:agent:claude")
	if f == nil || len(f.Sessions) != 2 || len(s.Facts) != 1 {
		t.Fatalf("facts %+v", s.Facts)
	}
}

func TestWorkingCopies(t *testing.T) {
	clean := gitx.CopyFacts{Head: "c1", OnRemote: true, HasRemote: true}
	unpushed := gitx.CopyFacts{Head: "c1", HasRemote: true}
	for name, tc := range map[string]struct {
		copy gitx.CopyFacts
		row  session.Session
		want string
	}{
		"clean":       {copy: clean},
		"uncommitted": {copy: gitx.CopyFacts{Head: "c1", OnRemote: true, HasRemote: true, Dirty: true}, want: "uncommitted"},
		"unpushed":    {copy: unpushed, want: "unpushed"},
		"both":        {copy: gitx.CopyFacts{Head: "c1", HasRemote: true, Dirty: true}, want: "uncommitted,unpushed"},
		"no remote":   {copy: gitx.CopyFacts{Head: "c1"}, want: "no_remote"},
		"no commit":   {copy: gitx.CopyFacts{HasRemote: true}},
		"a squash-merged head whose branch is gone": {copy: unpushed,
			row: session.Session{PR: &branchpr.PR{State: "merged", Head: "c1"}}},
		"a commit after the merge": {copy: unpushed,
			row: session.Session{PR: &branchpr.PR{State: "merged", Head: "c0"}}, want: "unpushed"},
	} {
		t.Run(name, func(t *testing.T) {
			w, c := newWorld(t)
			tc.row.Name, tc.row.Dir, tc.row.Resumable = "s1", "/r/a", true
			w.rows, w.kinds["/r/a"], w.copies["/r/a"] = []session.Session{tc.row}, "git", tc.copy
			f := collect(t, c).fact("copy:/r/a")
			got := ""
			if f != nil {
				got = join(f.Reasons)
			}
			if got != tc.want {
				t.Fatalf("reasons %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWorkingCopySharedAndBusy(t *testing.T) {
	w, c := newWorld(t)
	w.kinds["/r/a"], w.copies["/r/a"] = "git", gitx.CopyFacts{Dirty: true}
	w.rows = []session.Session{{Name: "a", Dir: "/r/a", WorkingCopyID: "wc1"}, {Name: "b", Dir: "/r/a", WorkingCopyID: "wc1", Alive: true, State: "idle"}}
	if f := collect(t, c).fact("copy:wc1"); f == nil || len(f.Sessions) != 2 {
		t.Fatalf("want one fact for the shared copy, got %+v", f)
	}
	w.rows[1].State = "working"
	if f := collect(t, c).fact("copy:wc1"); f != nil {
		t.Fatalf("a copy somebody works in was reported: %+v", f)
	}
}

// What could not be read must never look like "nothing to do".
func TestUnreadIsNamed(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{{Name: "a", Dir: "/r/a"}, {Name: "b", Dir: "/r/svn"}, {Name: "c", Dir: "/home"},
		{Name: "p", Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#1", Role: session.LinkWorking, Kind: session.ItemKindPR}}}}
	w.kinds["/r/a"], w.kinds["/r/svn"] = "git", "svn"
	w.copyErr["/r/a"] = errors.New("git failed")
	w.unreadable = []string{"lost"}
	w.servers = []mcpreg.ServerDef{{ID: "m1", Name: "calendar", Transport: mcpreg.TransportHTTP, Enabled: true}}
	w.awsUnread = true
	s := collect(t, c)
	if len(s.Facts) != 0 {
		t.Fatalf("facts from what was not read: %+v", s.Facts)
	}
	for name, want := range map[string]Source{
		SourceSessions:      {Read: true, Gaps: []Gap{{Key: "session:lost", Reason: GapUnreadable, Subject: "lost"}}},
		SourceWorkingCopies: {Read: false, Gaps: []Gap{{Key: "copy:/r/a", Reason: GapUnreadable, Subject: "a"}, {Key: "copy:/r/svn", Reason: GapUnmeasured, Subject: "svn"}}},
		SourcePullRequests:  {Read: false, Gaps: []Gap{{Key: "pr:github:o/r#1", Reason: GapUnmeasured, Subject: "o/r#1"}}},
		SourceMCP:           {Read: true, Gaps: []Gap{{Key: "sign_in:mcp:m1", Reason: GapUnreadable, Subject: "calendar"}}},
		SourceCloud:         {Read: false, Gaps: []Gap{{Reason: GapUnreadable, Subject: "aws"}}},
	} {
		got := s.source(name)
		if got.Read != want.Read || !reflect.DeepEqual(got.Gaps, want.Gaps) || got.ObservedAt == "" {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	w.metasErr, w.serversErr = errors.New("io"), errors.New("io")
	s = collect(t, c)
	for _, n := range []string{SourceSessions, SourceWorkingCopies, SourcePullRequests, SourceMCP} {
		if s.source(n).Read {
			t.Errorf("%s reads as read although its list failed", n)
		}
	}
}

func prRow(name, role, state string, f *session.PRFacts) session.Session {
	return session.Session{Name: name, Links: []session.WorkItemLink{{Provider: "github", Key: "O/r#7", Role: role, URL: "https://github.com/O/r/pull/7", State: state, Facts: f}}}
}

func TestPullRequests(t *testing.T) {
	const fresh, old = "2026-12-26T02:55:00Z", "2026-12-26T01:00:00Z"
	for name, tc := range map[string]struct {
		rows       []session.Session
		want, seen string
	}{
		"failing":        {[]session.Session{prRow("a", session.LinkWorking, "open", &session.PRFacts{Checks: "failure", Conflict: true, ObservedAt: fresh})}, "checks_failed,conflict", SeenNow},
		"changes asked":  {[]session.Session{prRow("a", session.LinkCreated, "draft", &session.PRFacts{ChangesRequested: true, ObservedAt: old})}, "changes_requested", SeenLast},
		"ready":          {[]session.Session{prRow("a", session.LinkStarted, "open", &session.PRFacts{Checks: "success", Ready: true, ObservedAt: fresh})}, "ready", SeenNow},
		"running":        {[]session.Session{prRow("a", session.LinkWorking, "open", &session.PRFacts{Checks: "pending", ObservedAt: fresh})}, "", ""},
		"no checks":      {[]session.Session{prRow("a", session.LinkWorking, "open", &session.PRFacts{ObservedAt: fresh})}, "", ""},
		"merged":         {[]session.Session{prRow("a", session.LinkWorking, "merged", &session.PRFacts{Checks: "failure", ObservedAt: fresh})}, "", ""},
		"only reviewing": {[]session.Session{prRow("a", session.LinkReviewing, "open", &session.PRFacts{Checks: "failure", ObservedAt: fresh})}, "", ""},
		"the newest read wins": {[]session.Session{
			prRow("a", session.LinkWorking, "open", &session.PRFacts{Checks: "failure", ObservedAt: old}),
			prRow("b", session.LinkWorking, "open", &session.PRFacts{Checks: "success", ObservedAt: fresh})}, "", ""},
		"merged is final": {[]session.Session{
			prRow("a", session.LinkWorking, "merged", &session.PRFacts{ObservedAt: old}),
			prRow("b", session.LinkWorking, "open", &session.PRFacts{Checks: "failure", ObservedAt: fresh})}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			w, c := newWorld(t)
			w.rows = tc.rows
			f := collect(t, c).fact("pr:github:o/r#7")
			got, seen := "", ""
			if f != nil {
				got, seen = join(f.Reasons), f.Seen
			}
			if got != tc.want || seen != tc.seen {
				t.Fatalf("got %q %q, want %q %q", got, seen, tc.want, tc.seen)
			}
		})
	}
}

func TestSignIns(t *testing.T) {
	w, c := newWorld(t)
	def := func(id string, on bool) mcpreg.ServerDef {
		return mcpreg.ServerDef{ID: id, Name: id, Transport: mcpreg.TransportHTTP, Enabled: on}
	}
	w.servers = []mcpreg.ServerDef{def("ended", true), def("off", false), def("never", true), def("ok", true), def("more", true),
		def("g1", true), def("g2", true), {ID: "local", Transport: mcpreg.TransportStdio, Enabled: true}}
	w.oauth = map[string]mcpreg.OAuthStatus{
		"ended": {State: mcpreg.OAuthStateSignInAgain}, "off": {State: mcpreg.OAuthStateSignInAgain},
		"never": {State: mcpreg.OAuthStateNotSignedIn}, "ok": {State: mcpreg.OAuthStateConnected},
		"more": {State: mcpreg.OAuthStateNeedsMoreOAu, StepUpScope: "mail.read"},
		"g1":   {State: mcpreg.OAuthStateSignInAgain, GrantGroup: "g", GroupLabel: "Office"},
		"g2":   {State: mcpreg.OAuthStateSignInAgain, GrantGroup: "g", GroupLabel: "Office"},
	}
	w.aws = []cloudlogin.PendingLogin{{ID: "r1", Profile: "dev"}}
	s := collect(t, c)
	var got []string
	for _, f := range s.Facts {
		got = append(got, f.Key+" "+join(f.Reasons)+" "+f.Title)
	}
	want := []string{"sign_in:mcp:ended sign_in_again ended", "sign_in:mcp:more needs_permission more",
		"sign_in:mcp-group:g sign_in_again Office", "sign_in:aws:dev sign_in_again dev"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if gaps := s.source(SourceMCP).Gaps; len(gaps) != 0 {
		t.Fatalf("gaps %+v", gaps)
	}
}

func TestVersions(t *testing.T) {
	const key = "pr:github:o/r#7"
	failing := func() []session.Session {
		r := prRow("a", session.LinkWorking, "open", &session.PRFacts{Checks: "failure", ObservedAt: "2026-12-26T02:55:00Z"})
		r.PR = &branchpr.PR{URL: "https://github.com/O/r/pull/7", Head: "h1"}
		return []session.Session{r}
	}
	w, c := newWorld(t)
	w.rows = failing()
	first := collect(t, c).fact(key)
	w.now = w.now.Add(time.Minute)
	same := func(when string) {
		t.Helper()
		if f := collect(t, c).fact(key); f == nil || f.Version != first.Version || f.Since != first.Since {
			t.Fatalf("%s: %+v, want the occurrence of %+v", when, f, first)
		}
	}
	same("seen again")
	c = w.collector()
	same("after a restart")
	w.rows[0].PR = nil
	same("while the commit is not known")
	w.rows = failing()
	same("once it is known again")

	w.rows[0].PR.Head = "h2"
	pushed := collect(t, c).fact(key)
	if pushed.Version == first.Version {
		t.Fatal("a failure on another commit kept the version")
	}
	w.rows[0].Links[0].Facts.Checks = "pending"
	if collect(t, c).fact(key) != nil {
		t.Fatal("running checks are a fact")
	}
	w.rows[0].Links[0].Facts.Checks = "failure"
	if back := collect(t, c).fact(key); back.Version == pushed.Version {
		t.Fatal("a failure that returned kept the version")
	}
}

// A read that fails between two sightings must not turn one occurrence into two: what the member
// put aside would come back.
func TestVersionSurvivesAFailedRead(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{{Name: "a", Dir: "/r/a", Alive: true, State: "question"}}
	w.rows = append(w.rows, session.Session{Name: "b", Dir: "/r/b"})
	w.kinds["/r/b"], w.copies["/r/b"] = "git", gitx.CopyFacts{Dirty: true, Head: "c"}
	before := collect(t, c)

	w.copyErr["/r/b"] = errors.New("git failed")
	collect(t, c)
	w.copyErr = map[string]error{}
	if f := collect(t, c).fact("copy:/r/b"); f.Version != before.fact("copy:/r/b").Version {
		t.Fatal("a failed git read renewed the fact")
	}
	w.metasErr = errors.New("io")
	collect(t, c)
	w.metasErr = nil
	if f := collect(t, c).fact("session:a"); f.Version != before.fact("session:a").Version {
		t.Fatal("a failed session list renewed the fact")
	}
}

func TestTheSameQuestionPutAgainIsAnotherOccurrence(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{{Name: "a", Alive: true, State: "question"}}
	w.asks["a"] = sessionx.Ask{Kind: "question", ID: "ask1"}
	one := collect(t, c).fact("session:a")
	w.asks["a"] = sessionx.Ask{Kind: "question", ID: "ask2"}
	two := collect(t, c).fact("session:a")
	if one.AskID != "ask1" || two.AskID != "ask2" || one.Version == two.Version {
		t.Fatalf("%+v then %+v", one, two)
	}
}

func TestLedgerFailures(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{{Name: "a", Alive: true, State: "question"}}
	if err := os.MkdirAll(w.ledger, 0o700); err != nil { // a directory: exists and cannot be read as a file
		t.Fatal(err)
	}
	if _, err := c.Collect(context.Background(), false); err == nil {
		t.Fatal("an unreadable ledger went unnoticed")
	}
	if err := os.Remove(w.ledger); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.ledger, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f := collect(t, c).fact("session:a"); f == nil || f.Version == "" {
		t.Fatal("a damaged ledger stops the facts for good")
	}
}

func TestExtracts(t *testing.T) {
	const at = "2026-12-26T02:00:00Z"
	// Built at run time: a literal would be a credential-shaped string in the repository.
	secret := "gh" + "p_" + strings.Repeat("aB3dE5", 6)
	w, c := newWorld(t)
	w.rows = []session.Session{
		{Name: "done", Alive: true, State: "idle"}, {Name: "asks", Alive: true, State: "question"},
		{Name: "busy", Alive: true, State: "working"}, {Name: "leaks", Resumable: true},
		{Name: "unseen", Resumable: true, Dir: "/r/u"}, {Name: "stale", Resumable: true},
	}
	w.kinds["/r/u"], w.copies["/r/u"] = "git", gitx.CopyFacts{Dirty: true}
	w.asks["asks"] = sessionx.Ask{Kind: "question", Questions: []transcript.Question{{Question: "Which one?", Options: []transcript.Option{{Label: "A"}, {Label: "B"}}}}}
	for _, n := range []string{"done", "busy", "leaks"} {
		w.ends[n] = status.TurnEndRead{At: at}
	}
	w.ends["stale"] = status.TurnEndRead{At: "2026-12-20T02:00:00Z"}
	w.answers["done"] = "  " + strings.Repeat("あ", extractRunes+5)
	// The key straddles the cut: scanned after it, its first half would match no rule.
	w.answers["leaks"] = strings.Repeat("x ", (extractRunes-10)/2) + secret
	s := collect(t, c)

	if e := s.extract("done"); e == nil || e.Text != strings.Repeat("あ", extractRunes) || !e.Cut || e.At != at {
		t.Errorf("done: %+v", e)
	}
	if e := s.extract("asks"); e == nil || e.Kind != "question" || e.Text != "Which one?\n- A\n- B" {
		t.Errorf("asks: %+v", e)
	}
	if e := s.extract("leaks"); e == nil || e.Text != "" || e.Missing != MissingWithheld {
		t.Errorf("leaks: %+v", e)
	}
	if e := s.extract("unseen"); e == nil || e.Text != "" || e.Missing != MissingUnobserved {
		t.Errorf("unseen: %+v", e)
	}
	if s.extract("busy") != nil || s.extract("stale") != nil {
		t.Errorf("an extract of a turn under way or long past: %+v", s.Extracts)
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), secret[:20]) {
		t.Error("the secret is in the answer")
	}

	reads := w.answerRead
	collect(t, c)
	if w.answerRead != reads {
		t.Errorf("transcripts read again without a new turn: %d then %d", reads, w.answerRead)
	}
	// A turn that starts while the transcript is read: what was read is not a final answer.
	w.ends["done"] = status.TurnEndRead{At: "2026-12-26T02:30:00Z"}
	w.onAnswer = func() { w.ends["done"] = status.TurnEndRead{} }
	if e := collect(t, c).extract("done"); e == nil || e.Missing != MissingUnobserved || e.Text != "" {
		t.Errorf("answer of a turn that was overtaken: %+v", e)
	}

	plain, err := c.Collect(context.Background(), false)
	if err != nil || plain.Extracts != nil {
		t.Errorf("extracts without being asked: %v %+v", err, plain.Extracts)
	}
}

func TestExtractsAreLimited(t *testing.T) {
	w, c := newWorld(t)
	for i := range maxExtracts + 3 {
		n := "s" + string(rune('a'+i))
		w.rows = append(w.rows, session.Session{Name: n, Alive: true, State: "idle"})
		w.ends[n], w.answers[n] = status.TurnEndRead{At: "2026-12-26T02:00:00Z"}, "ok"
	}
	if s := collect(t, c); len(s.Extracts) != maxExtracts || s.ExtractsLeft != 3 {
		t.Fatalf("%d extracts, %d left", len(s.Extracts), s.ExtractsLeft)
	}
}

func TestFinalAnswer(t *testing.T) {
	user, a1, a2 := transcript.Turn{Role: "user", Text: "q"}, transcript.Turn{Role: "assistant", Text: "one"}, transcript.Turn{Role: "assistant", Text: "two"}
	side := transcript.Turn{Role: "assistant", Text: "helper", Sidechain: true}
	tool := transcript.Turn{Role: "assistant"}
	for name, tc := range map[string]struct {
		turns []transcript.Turn
		want  string
	}{
		"last text":           {[]transcript.Turn{user, a1, a2, tool, side}, "two"},
		"not an older answer": {[]transcript.Turn{user, a1, user, tool}, ""},
		"empty":               {nil, ""},
	} {
		if got := finalAnswer(tc.turns); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestHandle(t *testing.T) {
	rec := httptest.NewRecorder()
	Handle(rec, httptest.NewRequest(http.MethodGet, "/assistant/facts?extracts=1", nil))
	var s Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil || rec.Code != http.StatusOK || len(s.Sources) != 5 || s.Facts == nil {
		t.Fatalf("%d %s (%v)", rec.Code, rec.Body, err)
	}
	for _, src := range s.Sources {
		if !src.Read {
			t.Errorf("%s not read in an empty workspace", src.Name)
		}
	}
}
