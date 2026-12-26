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
	starts     map[string]string
	turns      map[string][]transcript.Turn
	turnsRead  int
	onTurns    func()
	away       map[string]bool
	authEnded  map[string]bool
	kinds      map[string]string
	kindErr    map[string]error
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
		ends: map[string]status.TurnEndRead{}, starts: map[string]string{}, turns: map[string][]transcript.Turn{},
		away: map[string]bool{}, authEnded: map[string]bool{}, kinds: map[string]string{}, kindErr: map[string]error{},
		copies: map[string]gitx.CopyFacts{}, copyErr: map[string]error{}, oauth: map[string]mcpreg.OAuthStatus{},
		ledger: filepath.Join(t.TempDir(), "facts", "ledger.json")}
	return w, w.collector()
}

func (w *world) collector() *Collector {
	return New(Reads{
		Now: func() time.Time { return w.now },
		Sessions: func(context.Context) (sessionx.Listing, error) {
			if w.metasErr != nil {
				return sessionx.Listing{}, w.metasErr
			}
			l := sessionx.Listing{Rows: w.rows, Metas: map[string]session.Meta{}, Unreadable: w.unreadable}
			for _, s := range w.rows {
				l.Metas[s.Name] = session.Meta{Name: s.Name, Dir: s.Dir, Kind: s.Kind}
			}
			return l, nil
		},
		Ask:       func(m session.Meta, _ bool) (sessionx.Ask, bool) { a, ok := w.asks[m.Name]; return a, ok },
		TurnEnd:   func(m session.Meta) status.TurnEndRead { return w.ends[m.Name] },
		TurnStart: func(m session.Meta) string { return w.starts[m.Name] },
		Turns: func(m session.Meta) ([]transcript.Turn, bool) {
			w.turnsRead++
			if w.onTurns != nil {
				w.onTurns()
			}
			a, ok := w.turns[m.Name]
			return a, ok
		},
		Current:     func(m session.Meta) bool { return !w.away[m.Name] },
		SignInEnded: func(m session.Meta, _ bool) bool { return w.authEnded[m.Name] },
		CopyKind:    func(dir string) (string, error) { return w.kinds[dir], w.kindErr[dir] },
		Copy:        func(_ context.Context, dir string) (gitx.CopyFacts, error) { return w.copies[dir], w.copyErr[dir] },
		Servers:     func() ([]mcpreg.ServerDef, error) { return w.servers, w.serversErr },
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
	// Stopping the sessions repairs nothing; signing in again does.
	for i := range w.rows {
		w.rows[i].Alive, w.rows[i].State, w.rows[i].Resumable = false, "", true
	}
	w.authEnded = map[string]bool{"a": true, "b": true}
	if g := collect(t, c).fact("sign_in:agent:claude"); g == nil || g.Version != f.Version {
		t.Fatalf("after a stop: %+v, want the occurrence of %+v", g, f)
	}
	w.authEnded = nil
	if g := collect(t, c).fact("sign_in:agent:claude"); g != nil {
		t.Fatalf("still told after the sign-in: %+v", g)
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
		"a squash-merged head only a link knows": {copy: unpushed,
			row: session.Session{PRUnread: true, Links: []session.WorkItemLink{{State: "merged", Facts: &session.PRFacts{Head: "c1"}}}}},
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
	w.rows = []session.Session{{Name: "a", Dir: "/r/a"}, {Name: "b", Dir: "/r/a", Alive: true, State: "idle"}}
	idle := collect(t, c).fact("copy:/r/a")
	if idle == nil || len(idle.Sessions) != 2 {
		t.Fatalf("want one fact for the shared copy, got %+v", idle)
	}
	// "" is a state its agent could not tell, which is not idle.
	for _, state := range []string{"working", ""} {
		w.rows[1].State = state
		s := collect(t, c)
		if s.fact("copy:/r/a") != nil || len(s.source(SourceWorkingCopies).Gaps) != 1 {
			t.Fatalf("state %q: %+v", state, s)
		}
	}
	w.rows[1].State = "idle"
	if f := collect(t, c).fact("copy:/r/a"); f == nil || f.Version != idle.Version {
		t.Fatalf("a turn that left the changes alone made another occurrence: %+v", f)
	}
	// The id of the copy becomes known, is unreadable for a while, and is another after a new clone.
	for i, id := range []string{"wc1", "", "wc1", "wc2"} {
		w.rows[0].WorkingCopyID = id
		if f := collect(t, c).fact("copy:/r/a"); f == nil || (f.Version == idle.Version) != (i < 3) {
			t.Fatalf("copy id %q (%d): %+v, first %+v", id, i, f, idle)
		}
	}
}

func TestMergedHeadNotReadYet(t *testing.T) {
	w, c := newWorld(t)
	w.kinds["/r/a"], w.copies["/r/a"] = "git", gitx.CopyFacts{Head: "c1", HasRemote: true}
	w.rows = []session.Session{{Name: "a", Dir: "/r/a", PRUnread: true, Links: []session.WorkItemLink{{State: "merged"}}}}
	s := collect(t, c)
	if s.fact("copy:/r/a") != nil || len(s.source(SourceWorkingCopies).Gaps) != 1 {
		t.Fatalf("a commit that may be the merged one: %+v", s)
	}
	w.rows[0].PRUnread = false
	if collect(t, c).fact("copy:/r/a") == nil {
		t.Fatal("unpushed work is hidden once the branch was read")
	}
}

// What could not be read must never look like "nothing to do".
func TestUnreadIsNamed(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{{Name: "a", Dir: "/r/a"}, {Name: "b", Dir: "/r/svn"}, {Name: "c", Dir: "/home"},
		{Name: "d", Dir: "/r/denied"}, {Name: "n", Display: "new", PRUnread: true},
		{Name: "p", Links: []session.WorkItemLink{{Provider: "github", Key: "o/r#1", Role: session.LinkWorking, Kind: session.ItemKindPR}}}}
	w.kinds["/r/a"], w.kinds["/r/svn"] = "git", "svn"
	w.copyErr["/r/a"], w.kindErr["/r/denied"] = errors.New("git failed"), errors.New("permission denied")
	w.unreadable = []string{"lost"}
	w.servers = []mcpreg.ServerDef{{ID: "m1", Name: "calendar", Transport: mcpreg.TransportHTTP, Enabled: true}}
	w.awsUnread = true
	s := collect(t, c)
	if len(s.Facts) != 0 {
		t.Fatalf("facts from what was not read: %+v", s.Facts)
	}
	for name, want := range map[string]Source{
		SourceSessions:      {Read: true, Gaps: []Gap{{Key: "session:lost", Reason: GapUnreadable, Subject: "lost"}}},
		SourceWorkingCopies: {Read: false, Gaps: []Gap{{Key: "copy:/r/a", Reason: GapUnreadable, Subject: "a"}, {Key: "copy:/r/svn", Reason: GapUnmeasured, Subject: "svn"}, {Key: "copy:/r/denied", Reason: GapUnreadable, Subject: "denied"}}},
		SourcePullRequests:  {Read: false, Gaps: []Gap{{Key: "branch:n", Reason: GapUnmeasured, Subject: "new"}, {Key: "pr:github:o/r#1", Reason: GapUnmeasured, Subject: "o/r#1"}}},
		SourceMCP:           {Read: false, Gaps: []Gap{{Key: "sign_in:mcp:m1", Reason: GapUnreadable, Subject: "calendar"}}},
		SourceAgents:        {Read: false},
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
	w.oauth["busy"] = mcpreg.OAuthStatus{State: mcpreg.OAuthStateSignInAgain, Exchanging: true}
	w.servers = append(w.servers, def("busy", true))
	w.aws = []cloudlogin.PendingLogin{{ID: "r1", Key: "corp", Profile: "dev"}}
	s := collect(t, c)
	var got []string
	for _, f := range s.Facts {
		got = append(got, f.Key+" "+join(f.Reasons)+" "+f.Title)
	}
	want := []string{"sign_in:mcp:ended sign_in_again ended", "sign_in:mcp:more needs_permission more",
		"sign_in:mcp-group:g sign_in_again Office", "sign_in:aws:corp sign_in_again dev"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if gaps := s.source(SourceMCP).Gaps; len(gaps) != 1 || gaps[0].Key != "sign_in:mcp:busy" {
		t.Fatalf("gaps %+v", gaps)
	}
	// Signing in at any member is signing in for the group, whichever is read first; and members
	// that saw two states of the grant do not add up to one.
	g1, g2 := w.oauth["g1"], w.oauth["g2"]
	for name, change := range map[string]func(*mcpreg.OAuthStatus){
		"exchanging": func(s *mcpreg.OAuthStatus) { s.Exchanging = true },
		"connected":  func(s *mcpreg.OAuthStatus) { s.State = mcpreg.OAuthStateConnected },
		"generation": func(s *mcpreg.OAuthStatus) { s.GrantGeneration = "next" },
	} {
		for _, id := range []string{"g1", "g2"} {
			w.oauth["g1"], w.oauth["g2"] = g1, g2
			st := w.oauth[id]
			change(&st)
			w.oauth[id] = st
			s := collect(t, c)
			if s.fact("sign_in:mcp-group:g") != nil || len(s.source(SourceMCP).Gaps) != 2 {
				t.Errorf("%s at %s: %+v", name, id, s.source(SourceMCP))
			}
		}
	}
}

func TestVersions(t *testing.T) {
	const key = "pr:github:o/r#7"
	failing := func() []session.Session {
		// No row holds the pull request as its branch's: the link alone has to tell the commit.
		return []session.Session{prRow("a", session.LinkWorking, "open", &session.PRFacts{Checks: "failure", Head: "h1", ObservedAt: "2026-12-26T02:55:00Z"})}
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
	w.rows[0].Links[0].Facts.Head = ""
	same("while the commit is not known")
	w.rows = failing()
	same("once it is known again")

	w.rows[0].Links[0].Facts.Head = "h2"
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

// "ready" that cannot be judged for a while has not ended.
func TestReadyThatCannotBeJudged(t *testing.T) {
	const key = "pr:github:o/r#7"
	w, c := newWorld(t)
	f := &session.PRFacts{Checks: "success", Ready: true, ObservedAt: "2026-12-26T02:55:00Z"}
	w.rows = []session.Session{prRow("a", session.LinkWorking, "open", f)}
	first := collect(t, c).fact(key)
	for _, part := range []string{session.PRUnreadChecks, session.PRUnreadConflict, session.PRUnreadReviews} {
		f.Ready, f.Unread = false, part
		if s := collect(t, c); s.fact(key) != nil || len(s.source(SourcePullRequests).Gaps) != 1 {
			t.Fatalf("%s unread: %+v", part, s)
		}
	}
	f.Ready, f.Unread = true, ""
	if back := collect(t, c).fact(key); back == nil || back.Version != first.Version {
		t.Fatalf("an unknown answer in between made another occurrence: %+v", back)
	}
	// A second reason that comes and goes with what could be read is no news either.
	f.Ready, f.Checks, f.Conflict = false, "failure", true
	both := collect(t, c).fact(key)
	f.Conflict, f.Unread = false, session.PRUnreadConflict
	s := collect(t, c)
	if g := s.fact(key); g == nil || g.Version != both.Version || len(s.source(SourcePullRequests).Gaps) != 1 {
		t.Fatalf("a conflict that could not be judged: %+v", s)
	}
	// What was read is news all the same.
	f.ChangesRequested = true
	if g := collect(t, c).fact(key); g == nil || g.Version == both.Version {
		t.Fatalf("a new reason was hidden by one that could not be judged: %+v", g)
	}
	f.ChangesRequested, f.Conflict, f.Unread = false, true, ""
	both = collect(t, c).fact(key)
	f.Conflict = false
	if g := collect(t, c).fact(key); g == nil || g.Version == both.Version {
		t.Fatalf("a conflict known to be gone kept the version: %+v", g)
	}
	f.Checks = "success"
	// An old observation without a reason is not "nothing to do".
	f.Ready, f.ObservedAt = false, "2026-12-25T02:55:00Z"
	if gaps := collect(t, c).source(SourcePullRequests).Gaps; len(gaps) != 1 || gaps[0].Reason != GapStale {
		t.Fatalf("gaps %+v", gaps)
	}
}

func TestPullRequestsOfTwoServersAreTwo(t *testing.T) {
	w, c := newWorld(t)
	link := func(base, state, checks string) session.Session {
		return session.Session{Name: base, Links: []session.WorkItemLink{{Provider: session.LinkGitea, Key: "git.example.com/o/r#7", Role: session.LinkWorking,
			URL: "https://git.example.com/" + base + "/o/r/pulls/7", State: state, Facts: &session.PRFacts{Checks: checks, ObservedAt: "2026-12-26T02:55:00Z"}}}}
	}
	w.rows = []session.Session{link("old", "merged", "success"), link("new", "open", "failure")}
	s := collect(t, c)
	if len(s.Facts) != 1 || !strings.Contains(s.Facts[0].URL, "/new/") {
		t.Fatalf("the other server's merge hid it: %+v", s.Facts)
	}
	for i := range w.rows {
		w.rows[i].Links[0].URL, w.rows[i].Links[0].Kind = "", session.ItemKindPR
	}
	if s := collect(t, c); len(s.Facts) != 0 || len(s.source(SourcePullRequests).Gaps) != 2 {
		t.Fatalf("links that do not say their server: %+v", s)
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

// The fact and its extract are of one asking, read once.
func TestFactAndExtractAreOfOneAsking(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{{Name: "a", Alive: true, State: "question"}}
	n := 0
	c.reads.Ask = func(session.Meta, bool) (sessionx.Ask, bool) {
		n++
		id := string(rune('0' + n))
		return sessionx.Ask{Kind: "question", ID: id, Questions: []transcript.Question{{Question: "Q" + id}}}, true
	}
	s := collect(t, c)
	if f, e := s.fact("session:a"), s.extract("a"); f.AskID != "1" || e.Text != "Q1" {
		t.Fatalf("id %s with the text %q", f.AskID, e.Text)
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
	for _, damaged := range []string{"{broken", `{"session:a":{"mark":{"state":"question"}}}`} {
		if err := os.WriteFile(w.ledger, []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if f := collect(t, c).fact("session:a"); f == nil || f.Version == "" || f.Since == "" {
			t.Fatalf("%s: %+v", damaged, f)
		}
	}
	// A write that fails hands out no version that the next collection would not know.
	held := collect(t, c).fact("session:a").Version
	dir := filepath.Dir(w.ledger)
	w.rows = append(w.rows, session.Session{Name: "b", Alive: true, State: "question"})
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Collect(context.Background(), false); err == nil {
		t.Error("a failed write of the ledger went unnoticed")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if f := collect(t, c).fact("session:a"); f.Version != held {
		t.Error("the failed write renewed a fact")
	}
}

func TestACallerThatGaveUpDoesNotWait(t *testing.T) {
	_, c := newWorld(t)
	c.turn <- struct{}{} // a collection that hangs
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Collect(ctx, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

// A read that ignores its context must not hold the caller past it, nor reach the ledger later.
func TestAHangingReadReleasesTheCaller(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{{Name: "a", Alive: true, State: "question"}}
	started, release := make(chan struct{}), make(chan struct{})
	c.reads.TurnEnd = func(session.Meta) status.TurnEndRead { close(started); <-release; return status.TurnEndRead{} }
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	if _, err := c.Collect(ctx, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	close(release)
	c.turn <- struct{}{} // free once the read has returned
	if _, err := os.Stat(w.ledger); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a collection nobody waited for wrote the ledger: %v", err)
	}
}

const (
	turnStart = "2026-12-26T01:50:00Z"
	turnEnd   = "2026-12-26T02:00:00Z"
)

func said(text string) []transcript.Turn {
	return []transcript.Turn{{Role: "user", Text: "do it", TS: turnStart}, {Role: "assistant", Text: text, TS: "2026-12-26T01:59:58.5Z"}}
}

func (w *world) finished(name, text string) {
	w.ends[name] = status.TurnEndRead{Rev: "r1", At: turnEnd, Exact: true, Completed: true}
	w.starts[name], w.turns[name] = turnStart, said(text)
}

func TestExtracts(t *testing.T) {
	// Built at run time: a literal would be a credential-shaped string in the repository.
	secret := "gh" + "p_" + strings.Repeat("aB3dE5", 6)
	w, c := newWorld(t)
	w.rows = []session.Session{
		{Name: "done", Alive: true, State: "idle"}, {Name: "asks", Alive: true, State: "question"},
		{Name: "busy", Alive: true, State: "working"}, {Name: "leaks", Resumable: true},
		{Name: "unseen", Resumable: true, Dir: "/r/u"}, {Name: "stale", Resumable: true},
		{Name: "failed", Resumable: true}, {Name: "guessed", Resumable: true}, {Name: "interrupted", Resumable: true},
	}
	w.kinds["/r/u"], w.copies["/r/u"] = "git", gitx.CopyFacts{Dirty: true}
	w.asks["asks"] = sessionx.Ask{Kind: "question", Questions: []transcript.Question{{Question: "Which one?", Options: []transcript.Option{{Label: "A"}, {Label: "B"}}}}}
	w.finished("done", "  "+strings.Repeat("あ", extractRunes+5))
	// The key straddles the cut: scanned after it, its first half would match no rule.
	w.finished("leaks", strings.Repeat("x ", (extractRunes-10)/2)+secret)
	w.finished("busy", "half an answer")
	w.finished("failed", "half an answer")
	w.finished("guessed", "an answer")
	w.finished("interrupted", "first I look at X")
	w.ends["interrupted"] = status.TurnEndRead{At: turnEnd, Exact: true}
	w.ends["failed"] = status.TurnEndRead{At: turnEnd, Exact: true, Reason: status.TurnEndReasonFailed}
	w.ends["guessed"] = status.TurnEndRead{At: turnEnd}
	w.ends["stale"] = status.TurnEndRead{At: "2026-12-20T02:00:00Z", Exact: true}
	s := collect(t, c)

	if e := s.extract("done"); e == nil || e.Text != strings.Repeat("あ", extractRunes) || !e.Cut || e.At != turnEnd {
		t.Errorf("done: %+v", e)
	}
	if e := s.extract("asks"); e == nil || e.Kind != "question" || e.Text != "Which one?\n- A\n- B" {
		t.Errorf("asks: %+v", e)
	}
	for name, want := range map[string]string{"leaks": MissingWithheld, "unseen": MissingUnobserved, "failed": MissingUnfinished, "guessed": MissingUnobserved, "interrupted": MissingUnobserved} {
		if e := s.extract(name); e == nil || e.Text != "" || e.Missing != want {
			t.Errorf("%s: %+v, want missing %s", name, e, want)
		}
	}
	if s.extract("busy") != nil || s.extract("stale") != nil {
		t.Errorf("an extract of a turn under way or long past: %+v", s.Extracts)
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), secret[:20]) {
		t.Error("the secret is in the answer")
	}

	reads := w.turnsRead
	if e := collect(t, c).extract("done"); w.turnsRead != reads || e.Text == "" {
		t.Errorf("transcripts read again without a new turn: %d then %d", reads, w.turnsRead)
	}
	// The next turn begins while the other sources are read: the cached answer is no longer the last.
	held := w.ends["done"]
	c.reads.Servers = func() ([]mcpreg.ServerDef, error) {
		w.ends["done"] = status.TurnEndRead{Rev: "r1b"}
		return nil, nil
	}
	if e := collect(t, c).extract("done"); w.turnsRead != reads || e == nil || e.Text != "" || e.Missing != MissingUnobserved {
		t.Errorf("cached answer of a turn that was overtaken: %+v", e)
	}
	c.reads.Servers = func() ([]mcpreg.ServerDef, error) { return nil, nil }
	w.ends["done"] = held

	// Moved to another workspace after the rows were built: neither read nor served from the cache.
	w.away["done"] = true
	if e := collect(t, c).extract("done"); e != nil {
		t.Errorf("quoted a session that is gone: %+v", e)
	}
	w.away["done"] = false

	// A turn that starts while the transcript is read: what was read is not a final answer.
	w.ends["done"] = status.TurnEndRead{Rev: "r2", At: turnEnd, Exact: true, Completed: true}
	w.onTurns = func() { w.ends["done"] = status.TurnEndRead{Rev: "r3"} }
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
	for i := range maxExtracts + 4 {
		n := "s" + string(rune('a'+i))
		w.rows = append(w.rows, session.Session{Name: n, Alive: true, State: "idle"})
		w.finished(n, "ok")
	}
	w.rows[len(w.rows)-1].State = "working" // has nothing to quote, so it is not one left out
	if s := collect(t, c); len(s.Extracts) != maxExtracts || s.ExtractsLeft != 3 {
		t.Fatalf("%d extracts, %d left", len(s.Extracts), s.ExtractsLeft)
	}
}

func TestFinalAnswer(t *testing.T) {
	turn := func(role, text, ts string) transcript.Turn { return transcript.Turn{Role: role, Text: text, TS: ts} }
	parts := func(kv ...string) transcript.Turn {
		x := turn("assistant", "all of it", turnEnd)
		for i := 0; i < len(kv); i += 2 {
			x.Parts = append(x.Parts, transcript.Part{Kind: kv[i], Text: kv[i+1]})
		}
		return x
	}
	before := []transcript.Turn{turn("user", "p", "2026-12-26T01:49:58Z"), turn("assistant", "previous", "2026-12-26T01:49:59.9Z")}
	side := turn("assistant", "helper", turnEnd)
	side.Sidechain = true
	open := turn("assistant", "so far", turnEnd)
	open.Open = true
	for name, tc := range map[string]struct {
		turns []transcript.Turn
		want  string
	}{
		"this turn's last text":        {append(append(before, said("one")...), turn("assistant", "two", turnEnd), turn("assistant", "", turnEnd), side), "two"},
		"no text in this turn":         {append(before, turn("user", "do it", turnStart)), ""},
		"the log lags a quick turn":    {before, ""},
		"the next turn a second later": {append(said("one"), turn("user", "next", "2026-12-26T02:00:01Z"), turn("assistant", "later", "2026-12-26T02:00:02Z")), ""},
		"the next prompt is there":     {append(said("one"), turn("user", "next", "2026-12-26T02:00:01Z")), ""},
		"still open":                   {append(said("one"), open), ""},
		"ends on a tool call":          {append(said("one"), parts("text", "I look at X", "tool", "")), ""},
		"what was said on the way":     {append(said("one"), parts("text", "I look at X", "tool", "", "text", "It is", "text", "done")), "It is\n\ndone"},
		"a log without times":          {[]transcript.Turn{turn("user", "do it", ""), turn("assistant", "one", "")}, ""},
		"empty":                        {nil, ""},
	} {
		now := time.Date(2026, 12, 26, 2, 1, 0, 0, time.UTC)
		if got, ok := finalAnswer(tc.turns, turnStart, turnEnd, now); got != tc.want && ok || ok != (tc.want != "") {
			t.Errorf("%s: %q %v, want %q", name, got, ok, tc.want)
		}
	}
	end := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	if _, ok := finalAnswer(said("one"), "", turnEnd, end.Add(time.Minute)); ok {
		t.Error("answered without knowing when the turn began")
	}
	if _, ok := finalAnswer(said("one"), turnStart, turnEnd, end.Add(time.Second)); ok {
		t.Error("answered while the log may still be behind")
	}
}

func TestHandle(t *testing.T) {
	rec := httptest.NewRecorder()
	Handle(rec, httptest.NewRequest(http.MethodGet, "/assistant/facts?extracts=1", nil))
	var s Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil || rec.Code != http.StatusOK || len(s.Sources) != 6 || s.Facts == nil {
		t.Fatalf("%d %s (%v)", rec.Code, rec.Body, err)
	}
	for _, src := range s.Sources {
		if !src.Read {
			t.Errorf("%s not read in an empty workspace", src.Name)
		}
	}
}
