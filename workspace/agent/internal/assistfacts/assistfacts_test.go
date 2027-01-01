package assistfacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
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
	forks      map[string]bool
	convs      map[string]string
	answers    map[string]answered
	// onAnswer runs while a session's log is read.
	onAnswer   func(name string)
	away       map[string]bool
	fromMCP    map[string]bool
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
	reads      map[string]sessionx.PRLinkRead // by session
}

// answered is what the log of a session's agent gives.
type answered struct {
	agents.FinalAnswer
	unread, none bool
}

func newWorld(t *testing.T) (*world, *Collector) {
	w := &world{now: time.Date(2026, 12, 26, 3, 0, 0, 0, time.UTC), asks: map[string]sessionx.Ask{},
		ends: map[string]status.TurnEndRead{}, starts: map[string]string{}, forks: map[string]bool{}, convs: map[string]string{}, answers: map[string]answered{},
		away: map[string]bool{}, fromMCP: map[string]bool{}, authEnded: map[string]bool{}, kinds: map[string]string{}, kindErr: map[string]error{},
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
				m := session.Meta{Name: s.Name, Dir: s.Dir, Kind: s.Kind, Driver: s.Driver, CreatedAt: s.CreatedAt, FromMCP: w.fromMCP[s.Name]}
				if w.forks[s.Name] {
					m.ForkFrom = "source"
				}
				l.Metas[s.Name] = m
			}
			return l, nil
		},
		Ask:       func(m session.Meta, _ bool) (sessionx.Ask, bool) { a, ok := w.asks[m.Name]; return a, ok },
		TurnEnd:   func(m session.Meta) status.TurnEndRead { return w.ends[m.Name] },
		TurnStart: func(m session.Meta) string { return w.starts[m.Name] },
		Answer: func(m session.Meta) (agents.FinalAnswer, bool, bool) {
			if w.onAnswer != nil {
				w.onAnswer(m.Name)
			}
			a := w.answers[m.Name]
			return a.FinalAnswer, !a.unread && !a.none, !a.none
		},
		Conversation: func(m session.Meta) string { return w.convs[m.Name] },
		LinkReads: func(s session.Session, _ session.WorkItemLink, _ time.Time) sessionx.PRLinkRead {
			return w.reads[s.Name]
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
	failed := status.TurnEndRead{At: "2026-12-26T02:00:00.123456789Z", Reason: status.TurnEndReasonFailed}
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
			if got == "turn_failed" && f.EndedAt != "2026-12-26T02:00:00Z" { // as the end of a thread has it
				t.Errorf("ended at %q", f.EndedAt)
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
	// Merged according to a read that names no commit.
	w.rows[0].PRUnread, w.rows[0].PR = false, &branchpr.PR{State: "merged"}
	if s := collect(t, c); s.fact("copy:/r/a") != nil || len(s.source(SourceWorkingCopies).Gaps) != 1 {
		t.Fatalf("merged with an unknown commit: %+v", s)
	}
	w.rows[0].PR = nil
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

// Work starts in the one copy with the branch checked out, and not beside a session that is busy.
func TestWhereWorkOnAPullRequestStarts(t *testing.T) {
	const fresh = "2026-12-26T02:55:00Z"
	row := func(name, dir, url string) session.Session {
		s := prRow(name, session.LinkWorking, "open", &session.PRFacts{Checks: "failure", ObservedAt: fresh})
		s.Dir, s.Branch, s.PR = dir, "fix", &branchpr.PR{URL: url}
		return s
	}
	const url = "https://github.com/O/r/pull/7"
	beside := func(dir, state string) session.Session {
		return session.Session{Name: "x", Dir: dir, Alive: true, State: state}
	}
	for name, tc := range map[string]struct {
		rows []session.Session
		want string
	}{
		"one copy":             {[]session.Session{row("a", "/r/web", url)}, "a web fix 0"},
		"an idle one beside":   {[]session.Session{row("a", "/r/web", url), beside("/r/web", "idle")}, "a web fix 1"},
		"a busy one beside":    {[]session.Session{row("a", "/r/web", url), beside("/r/web", "working")}, ""},
		"busy in another copy": {[]session.Session{row("a", "/r/web", url), beside("/r/b", "working")}, "a web fix 0"},
		"switched since": {[]session.Session{func() session.Session {
			s := row("a", "/r/web", url)
			s.Branch, s.CurrentBranch = "main", "fix"
			return s
		}()}, "a web fix 0"},
		"two copies":            {[]session.Session{row("a", "/r/web", url), row("b", "/r/b", url)}, ""},
		"another branch by now": {[]session.Session{row("a", "/r/web", "https://github.com/O/r/pull/8")}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w, c := newWorld(t)
			w.rows = tc.rows
			got := ""
			if f := collect(t, c).fact("pr:github:o/r#7"); f == nil {
				t.Fatal("no fact")
			} else if f.Work != nil {
				got = fmt.Sprint(f.Work.Session, " ", f.Work.Folder, " ", f.Work.Branch, " ", f.Work.Beside)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNoWorkFromAPartialList(t *testing.T) {
	w, c := newWorld(t)
	s := prRow("a", session.LinkWorking, "open", &session.PRFacts{Checks: "failure", ObservedAt: "2026-12-26T02:55:00Z"})
	s.Dir, s.Branch, s.PR = "/r/web", "fix", &branchpr.PR{URL: "https://github.com/O/r/pull/7"}
	w.rows, w.unreadable = []session.Session{s}, []string{"b"}
	if f := collect(t, c).fact("pr:github:o/r#7"); f == nil || f.Work != nil {
		t.Errorf("fact = %+v", f)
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
			if s.fact("sign_in:mcp-group:g") != nil || len(s.source(SourceMCP).Gaps) != 4 {
				t.Errorf("%s at %s: %+v", name, id, s.source(SourceMCP))
			}
		}
	}
}

// A sign-in under way can leave nothing to tell at all, and that is not "read, and nothing there".
func TestSignInsUnderWayAreGaps(t *testing.T) {
	const alone, group = "sign_in:mcp:a", "sign_in:mcp-group:g"
	w, c := newWorld(t)
	w.servers = []mcpreg.ServerDef{{ID: "a", Name: "a", Enabled: true, Transport: mcpreg.TransportHTTP},
		{ID: "g1", Name: "g1", Enabled: true, Transport: mcpreg.TransportHTTP}, {ID: "g2", Name: "g2", Enabled: true, Transport: mcpreg.TransportHTTP}}
	set := func(state, second string, exchanging bool) {
		w.oauth["a"] = mcpreg.OAuthStatus{State: state, Exchanging: exchanging}
		w.oauth["g1"] = mcpreg.OAuthStatus{State: state, GrantGroup: "g", GrantGeneration: "1"}
		w.oauth["g2"] = mcpreg.OAuthStatus{State: state, GrantGroup: "g", GrantGeneration: second}
	}
	set(mcpreg.OAuthStateSignInAgain, "1", false)
	first := collect(t, c)
	set(mcpreg.OAuthStateConnected, "2", true)
	s := collect(t, c)
	gaps := map[string]bool{}
	for _, g := range s.source(SourceMCP).Gaps {
		gaps[g.Key] = g.Reason == GapBusy
	}
	if len(s.Facts) != 0 || !gaps[alone] || !gaps[group] {
		t.Fatalf("%+v", s)
	}
	set(mcpreg.OAuthStateSignInAgain, "1", false)
	back := collect(t, c)
	for _, k := range []string{alone, group} {
		if back.fact(k).Version != first.fact(k).Version {
			t.Errorf("%s: a read in between made another occurrence", k)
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

// Reads that miss a part, one after the other: what they judged counts, and only that.
func TestPartialReadsInARow(t *testing.T) {
	const key = "pr:github:o/r#7"
	type read struct {
		head, unread              string
		failed, conflict, changes bool
	}
	for name, tc := range map[string]struct {
		reads []read
		// same: the last read is the occurrence of the one before it that was told.
		same bool
	}{
		"held through a new reason": {[]read{{failed: true, conflict: true}, {failed: true, changes: true, unread: session.PRUnreadConflict},
			{failed: true, changes: true, conflict: true}}, true},
		"ended while another was held": {[]read{{failed: true, conflict: true}, {unread: session.PRUnreadConflict}, {failed: true, conflict: true}}, false},
		"held with nothing to tell":    {[]read{{conflict: true}, {unread: session.PRUnreadConflict}, {conflict: true}}, true},
		"held, then known to be gone":  {[]read{{failed: true, conflict: true}, {failed: true, unread: session.PRUnreadConflict}, {failed: true}}, false},
		"held, then back":              {[]read{{failed: true, conflict: true}, {failed: true, unread: session.PRUnreadConflict}, {failed: true, conflict: true}}, true},
		"another commit":               {[]read{{conflict: true}, {head: "h2", unread: session.PRUnreadConflict}, {conflict: true}}, false},
	} {
		w, c := newWorld(t)
		last, version := "", ""
		for _, r := range tc.reads {
			f := &session.PRFacts{Head: "h1", Unread: r.unread, Checks: "success", Conflict: r.conflict, ChangesRequested: r.changes, ObservedAt: "2026-12-26T02:55:00Z"}
			if r.head != "" {
				f.Head = r.head
			}
			if r.failed {
				f.Checks = "failure"
			}
			w.rows = []session.Session{prRow("a", session.LinkWorking, "open", f)}
			got := collect(t, c).fact(key)
			if told := r.failed || r.conflict || r.changes; told != (got != nil) {
				t.Fatalf("%s: %+v gave %+v", name, r, got)
			}
			if got != nil {
				last, version = version, got.Version
			}
		}
		if (last == version) != tc.same {
			t.Errorf("%s: %s then %s, want the same: %v", name, last, version, tc.same)
		}
	}
}

// The session with the newest read can go away, and another one still holds an older read.
func TestAnOlderReadDoesNotTurnTheLedgerBack(t *testing.T) {
	const key, early, late = "pr:github:o/r#7", "2026-12-26T02:50:00Z", "2026-12-26T02:55:00Z"
	h1 := prRow("a", session.LinkWorking, "open", &session.PRFacts{Head: "h1", Checks: "failure", ObservedAt: early})
	more := prRow("a", session.LinkWorking, "open", &session.PRFacts{Head: "h2", Checks: "failure", Conflict: true, ObservedAt: early})
	for name, tc := range map[string]struct {
		older, newer session.Session
		told         bool
	}{
		"another commit":         {h1, prRow("b", session.LinkWorking, "open", &session.PRFacts{Head: "h2", Checks: "failure", ObservedAt: late}), true},
		"a reason that is over":  {more, prRow("b", session.LinkWorking, "open", &session.PRFacts{Head: "h2", Checks: "failure", ObservedAt: late}), true},
		"nothing left to tell":   {h1, prRow("b", session.LinkWorking, "open", &session.PRFacts{Head: "h2", Checks: "pending", ObservedAt: late}), false},
		"merged in the meantime": {h1, prRow("b", session.LinkWorking, "merged", &session.PRFacts{Head: "h2", ObservedAt: late}), false},
	} {
		w, c := newWorld(t)
		w.rows = []session.Session{tc.older, tc.newer}
		first := collect(t, c).fact(key)
		if (first != nil) != tc.told {
			t.Fatalf("%s: %+v", name, first)
		}
		w.rows = w.rows[:1]
		s := collect(t, c)
		if gaps := s.source(SourcePullRequests).Gaps; s.fact(key) != nil || len(gaps) != 1 || gaps[0].Key != key || gaps[0].Reason != GapStale {
			t.Errorf("%s: an outdated read was told: %+v", name, s)
		}
		w.rows = []session.Session{tc.older, tc.newer}
		if back := collect(t, c).fact(key); tc.told && back.Version != first.Version {
			t.Errorf("%s: the same state came back as another occurrence", name)
		}
		// Both archived and brought back: what was over is another occurrence, though of the same read.
		w.rows = nil
		collect(t, c)
		w.rows = []session.Session{tc.older, tc.newer}
		if back := collect(t, c).fact(key); tc.told && back.Version == first.Version {
			t.Errorf("%s: a state that went away kept its version", name)
		}
		// Then only the older one.
		w.rows = nil
		collect(t, c)
		collect(t, c)
		w.rows = []session.Session{tc.older}
		if s := collect(t, c); s.fact(key) != nil || len(s.source(SourcePullRequests).Gaps) != 1 {
			t.Errorf("%s: an outdated read came back from the archive: %+v", name, s)
		}
		// It counts from the time they were gone, however old the read is by then.
		w.now = w.now.Add(2 * readKept)
		collect(t, c)
		w.rows = nil
		collect(t, c)
		w.now = w.now.Add(readKept - time.Minute)
		collect(t, c)
		w.rows = []session.Session{tc.older}
		if s := collect(t, c); s.fact(key) != nil {
			t.Errorf("%s: an old read that was archived just now came back: %+v", name, s)
		}
		w.rows = nil
		collect(t, c)
		w.now = w.now.Add(readKept)
		collect(t, c)
		if b, _ := os.ReadFile(w.ledger); strings.TrimSpace(string(b)) != "{}" {
			t.Errorf("%s: kept for good: %s", name, b)
		}
	}
}

// A permission has no id, and the next dialog must not pass for the one before it.
func TestPermissionWithoutAnID(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{{Name: "a", Alive: true, State: "permission"}}
	w.asks["a"] = sessionx.Ask{Kind: "permission", Put: "1"}
	one := collect(t, c).fact("session:a")
	same := collect(t, c).fact("session:a")
	w.asks["a"] = sessionx.Ask{Kind: "permission", Put: "2"}
	two := collect(t, c).fact("session:a")
	if one.AskID != "" || same.Version != one.Version || two.Version == one.Version {
		t.Fatalf("%+v, %+v, %+v", one, same, two)
	}
}

// A value the link kept from an earlier read is not what this read found.
func TestAKeptValueIsNotANewReason(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{prRow("a", session.LinkWorking, "open", &session.PRFacts{Head: "h2", ChangesRequested: true, Unread: session.PRUnreadReviews, ObservedAt: "2026-12-26T02:55:00Z"})}
	if s := collect(t, c); len(s.Facts) != 0 || len(s.source(SourcePullRequests).Gaps) != 1 {
		t.Fatalf("%+v", s)
	}
}

// "ready" denied by one part has ended, whatever the others say.
func TestReadyThatIsDeniedHasEnded(t *testing.T) {
	const key = "pr:github:o/r#7"
	w, c := newWorld(t)
	f := &session.PRFacts{Checks: "success", Ready: true, ObservedAt: "2026-12-26T02:55:00Z"}
	w.rows = []session.Session{prRow("a", session.LinkWorking, "open", f)}
	first := collect(t, c).fact(key)
	f.Ready, f.Checks, f.Unread = false, "pending", session.PRUnreadConflict
	collect(t, c)
	f.Ready, f.Checks, f.Unread = true, "success", ""
	if back := collect(t, c).fact(key); back.Version == first.Version {
		t.Fatal("running checks in between kept the version")
	}
}

// An answer held while the reads after it fail was not seen now.
func TestAFailingPullRequestIsLastSeen(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{prRow("a", session.LinkWorking, "open", &session.PRFacts{Checks: "failure", ObservedAt: "2026-12-26T02:55:00Z"})}
	w.rows = append(w.rows, w.rows[0])
	w.rows[1].Name = "b"
	for _, tc := range []struct {
		a, b sessionx.PRLinkRead
		seen string
	}{{sessionx.PRLinkFailing, sessionx.PRLinkFailing, SeenLast}, {sessionx.PRLinkFailing, sessionx.PRLinkCurrent, SeenNow},
		{sessionx.PRLinkCurrent, sessionx.PRLinkFailing, SeenNow}, {sessionx.PRLinkFailing, sessionx.PRLinkUnmeasured, SeenLast},
		{sessionx.PRLinkUnmeasured, sessionx.PRLinkFailing, SeenLast}, {sessionx.PRLinkUnmeasured, sessionx.PRLinkUnmeasured, SeenNow}} {
		w.reads = map[string]sessionx.PRLinkRead{"a": tc.a, "b": tc.b}
		s := collect(t, c)
		if f := s.fact("pr:github:o/r#7"); f == nil || f.Seen != tc.seen || (len(s.source(SourcePullRequests).Gaps) == 1) != (tc.seen == SeenLast) {
			t.Fatalf("%v: %+v", w.reads, s)
		}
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

// Whether a question can be answered here is told of the same read as its fact.
func TestAQuestionCarriesItsAnswers(t *testing.T) {
	w, c := newWorld(t)
	w.rows = []session.Session{{Name: "a", Alive: true, State: "question", CreatedAt: "c1", Kind: session.KindCodex, Driver: session.DriverManaged}}
	ask := sessionx.Ask{Kind: "question", ID: "ask1", Questions: []transcript.Question{{Question: "Which one?", Options: []transcript.Option{{Label: "A"}}}}}
	w.asks["a"] = ask
	if o := collect(t, c).fact("session:a").Answer; o == nil || o.Session != "a" || o.AskID != "ask1" || o.Choices[0].Label != "A" {
		t.Errorf("answer = %+v", o)
	}
	w.rows[0].State = "permission" // the row and the asking are not of the same moment
	if o := collect(t, c).fact("session:a").Answer; o != nil {
		t.Errorf("answer = %+v", o)
	}
	w.rows[0].Alive, w.rows[0].State, w.rows[0].Resumable, w.rows[0].Carried = false, "", true, "question"
	if o := collect(t, c).fact("session:a").Answer; o != nil {
		t.Errorf("of a stopped session: %+v", o)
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
	// The turn is free, but the caller had gone before: the list, which has effects, is not read.
	<-c.turn
	c.reads.Sessions = func(context.Context) (sessionx.Listing, error) {
		t.Error("listed the sessions for nobody")
		return sessionx.Listing{}, nil
	}
	if _, err := c.collect(ctx, false); !errors.Is(err, context.Canceled) {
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

func TestExtracts(t *testing.T) {
	// Built at run time: a literal would be a credential-shaped string in the repository.
	secret := "gh" + "p_" + strings.Repeat("aB3dE5", 6)
	w, c := newWorld(t)
	w.rows = []session.Session{
		{Name: "asks", Alive: true, State: "question"}, {Name: "plans", Alive: true, State: "plan"},
		{Name: "leaks", Alive: true, State: "plan"}, {Name: "unread", Alive: true, State: "question"},
		{Name: "permits", Alive: true, State: "permission"}, {Name: "done", Alive: true, State: "idle"},
	}
	w.asks["asks"] = sessionx.Ask{Kind: "question", Questions: []transcript.Question{{Question: "Which one?", Options: []transcript.Option{{Label: "A"}, {Label: "B"}}}}}
	w.asks["plans"] = sessionx.Ask{Kind: "plan", Plan: "  " + strings.Repeat("あ", extractRunes+5)}
	// The key straddles the cut: scanned after it, its first half would match no rule.
	w.asks["leaks"] = sessionx.Ask{Kind: "plan", Plan: strings.Repeat("x ", (extractRunes-10)/2) + secret}
	s := collect(t, c)

	want := []Extract{{Session: "asks", Kind: "question", Text: "Which one?\n- A\n- B"},
		{Session: "plans", Kind: "plan", Text: strings.Repeat("あ", extractRunes), Cut: true},
		{Session: "leaks", Kind: "plan", Missing: MissingWithheld}, {Session: "unread", Kind: "question", Missing: MissingUnreadable}}
	if !reflect.DeepEqual(s.Extracts, want) {
		t.Errorf("got  %+v\nwant %+v", s.Extracts, want)
	}
	if b, _ := json.Marshal(s); strings.Contains(string(b), secret[:20]) {
		t.Error("the secret is in the answer")
	}
	// Moved to another workspace after the rows were built.
	w.away["plans"] = true
	if e := collect(t, c).extract("plans"); e != nil {
		t.Errorf("quoted a session that is gone: %+v", e)
	}
	plain, err := c.Collect(context.Background(), false)
	if err != nil || plain.Extracts != nil {
		t.Errorf("extracts without being asked: %v %+v", err, plain.Extracts)
	}
}

func TestFinalAnswerExtracts(t *testing.T) {
	secret := "gh" + "p_" + strings.Repeat("aB3dE5", 6)
	w, c := newWorld(t)
	ago := func(d time.Duration) string { return w.now.Add(-d).Format(time.RFC3339) }
	add := func(s session.Session, end status.TurnEndRead, a answered) {
		w.rows = append(w.rows, s)
		w.ends[s.Name], w.answers[s.Name] = end, a
	}
	idle := func(name string) session.Session {
		return session.Session{Name: name, Kind: "claude", Alive: true, State: "idle", CreatedAt: ago(48 * time.Hour)}
	}
	says := func(text string, d time.Duration) answered {
		return answered{FinalAnswer: agents.FinalAnswer{Text: text, At: w.now.Add(-d)}}
	}
	at := func(d time.Duration) status.TurnEndRead { return status.TurnEndRead{Rev: "r", At: ago(d)} }
	stopped := func(name string, d time.Duration) session.Session {
		s := idle(name)
		s.Alive, s.State, s.StoppedAt = false, "", ago(d)
		return s
	}

	add(idle("older"), at(2*time.Hour), says("Older.", 2*time.Hour))
	add(idle("done"), at(time.Hour), says("  Done. ", time.Hour))
	add(stopped("stopped", 3*time.Hour), status.TurnEndRead{}, says("Stopped.", 4*time.Hour))
	add(idle("leaks"), at(5*time.Hour), says(strings.Repeat("x ", extractRunes)+secret, 5*time.Hour))
	add(idle("no-log"), at(6*time.Hour), answered{none: true})
	add(idle("unread"), at(7*time.Hour), answered{unread: true})
	add(idle("empty"), at(8*time.Hour), answered{})
	failed := at(9 * time.Hour)
	failed.Reason = status.TurnEndReasonFailed
	add(idle("failed"), failed, says("Of the turn before.", 10*time.Hour))
	// The record knows of a turn that the log does not show yet.
	add(idle("behind"), at(10*time.Hour), says("Of the turn before.", 11*time.Hour))
	w.starts["behind"] = ago(10*time.Hour + time.Minute)
	fork := idle("forked")
	fork.CreatedAt = ago(11 * time.Hour)
	add(fork, at(11*time.Hour), says("Of the session it was forked from.", 12*time.Hour))
	// Its own start is what tells a fork's answer from the source's.
	bare := idle("fork-bare")
	bare.CreatedAt = ago(12*time.Hour + time.Minute)
	add(bare, at(12*time.Hour), says("Ended while the fork was made.", 12*time.Hour))
	w.forks["fork-bare"] = true
	add(idle("ahead"), at(12*time.Hour+30*time.Minute), says("From before the clock was set back.", -time.Hour))
	own := idle("fork-own")
	own.CreatedAt = ago(14 * time.Hour)
	add(own, at(13*time.Hour), says("Its own.", 13*time.Hour))
	w.forks["fork-own"], w.starts["fork-own"] = true, ago(13*time.Hour+time.Minute)
	// Stopped and resumed since: the record has no end, the start is what is left.
	add(idle("resumed"), status.TurnEndRead{}, says("Before the resume.", 90*time.Minute))
	w.starts["resumed"] = ago(2 * time.Hour)
	add(stopped("stopped-unread", 150*time.Minute), status.TurnEndRead{}, answered{unread: true})
	w.starts["stopped-unread"] = ago(3 * time.Hour)
	add(idle("goes-on"), at(12*time.Hour), says("Overtaken.", 12*time.Hour))
	add(idle("leaves"), at(13*time.Hour), says("Moved away.", 13*time.Hour))
	w.onAnswer = func(name string) {
		switch name {
		case "goes-on":
			w.ends[name] = status.TurnEndRead{Rev: "r2"}
		case "leaves":
			w.away[name] = true
		case "works", "background", "asks", "carried", "shell", "old", "long-stopped", "no-end":
			t.Errorf("read the log of %s", name)
		}
	}
	// Nothing to quote, and nothing to say about it.
	works := idle("works")
	works.State = "working"
	add(works, at(time.Hour), says("On the way.", time.Hour))
	background := idle("background")
	background.BackgroundBusy = true
	add(background, at(time.Hour), says("I will wait.", time.Hour))
	asks := idle("asks")
	asks.State = "question"
	add(asks, at(time.Hour), says("On the way.", time.Hour))
	carried := stopped("carried", time.Hour)
	carried.Resumable, carried.Carried = true, "question"
	add(carried, at(time.Hour), says("On the way.", time.Hour))
	shell := idle("shell")
	shell.Kind = session.KindShell
	add(shell, at(time.Hour), answered{none: true})
	add(idle("old"), at(recentTurn), says("Yesterday.", recentTurn))
	noEnd := idle("no-end")
	noEnd.StoppedAt = ago(time.Hour) // of the run before this one
	add(noEnd, status.TurnEndRead{}, says("When?", time.Hour))
	add(stopped("long-stopped", recentTurn), status.TurnEndRead{}, says("Long ago.", recentTurn))
	add(stopped("stopped-later", time.Hour), status.TurnEndRead{}, says("Long ago.", recentTurn))
	add(stopped("stopped-empty", time.Hour), status.TurnEndRead{}, answered{unread: true})

	s := collect(t, c)
	var got []Extract
	for _, e := range s.Extracts {
		if e.Kind == "answer" {
			got = append(got, e)
		}
	}
	when := func(d time.Duration) string { return stamp(w.now.Add(-d)) }
	unproven := func(name string) Extract { return Extract{Session: name, Kind: "answer", Missing: MissingUnproven} }
	want := []Extract{
		{Session: "done", Kind: "answer", At: when(time.Hour), Text: "Done."},
		{Session: "resumed", Kind: "answer", At: when(90 * time.Minute), Text: "Before the resume."},
		{Session: "older", Kind: "answer", At: when(2 * time.Hour), Text: "Older."},
		{Session: "stopped-unread", Kind: "answer", Missing: MissingUnreadable},
		{Session: "stopped", Kind: "answer", At: when(4 * time.Hour), Text: "Stopped."},
		{Session: "leaks", Kind: "answer", At: when(5 * time.Hour), Missing: MissingWithheld},
		unproven("no-log"),
		{Session: "unread", Kind: "answer", Missing: MissingUnreadable},
		unproven("empty"), unproven("failed"), unproven("behind"), unproven("forked"), unproven("fork-bare"), unproven("goes-on"), unproven("ahead"),
		{Session: "fork-own", Kind: "answer", At: when(13 * time.Hour), Text: "Its own."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if s.Extracts[0].Session != "asks" {
		t.Errorf("a question does not come first: %+v", s.Extracts[0])
	}
}

// A switch between managed and terminal changes neither the turn nor the conversation.
func TestASessionThatChangedItsDriverIsNotCurrent(t *testing.T) {
	m := session.Meta{Name: "sdriver", Dir: "/w", Kind: "opencode", Driver: session.DriverManaged, CreatedAt: "2026-12-29T03:00:00Z"}
	session.WriteMeta(m)
	t.Cleanup(func() { _ = os.Remove(session.MetaPath(m.Name)) })
	if !current(m) {
		t.Fatal("the session as it is is not current")
	}
	now := m
	now.Driver = ""
	session.WriteMeta(now)
	if current(m) {
		t.Error("current after the switch to a terminal")
	}
}

// The kinds docs/build/04-agent.md names, through the lookup the Agent uses.
func TestKindsWithAFinalAnswer(t *testing.T) {
	var got []string
	for _, kind := range agentreg.Kinds() {
		if _, _, has := finalAnswer(session.Meta{Name: "none", Dir: t.TempDir(), Kind: kind}); has {
			got = append(got, kind)
		}
	}
	slices.Sort(got)
	if want := []string{"claude", "codex", "muse", "opencode"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// What the reads of later logs give time for takes back an answer that was read before them.
func TestAnswersAreJudgedAfterTheLastRead(t *testing.T) {
	w, c := newWorld(t)
	at := func(d time.Duration) string { return w.now.Add(-d).Format(time.RFC3339) }
	for i, name := range []string{"stays", "starts", "ends", "leaves", "replaced", "last"} {
		d := time.Duration(i+1) * time.Hour
		w.rows = append(w.rows, session.Session{Name: name, Kind: "claude", Alive: true, State: "idle", CreatedAt: at(48 * time.Hour)})
		w.ends[name] = status.TurnEndRead{Rev: "r", At: at(d)}
		w.answers[name] = answered{FinalAnswer: agents.FinalAnswer{Text: name, At: w.now.Add(-d)}}
	}
	w.onAnswer = func(name string) {
		if name == "last" {
			w.starts["starts"] = at(3 * time.Hour) // before the answer, as after a clock set back
			w.ends["ends"] = status.TurnEndRead{Rev: "r2"}
			w.away["leaves"] = true
			w.convs["replaced"] = "new"
		}
	}
	got := map[string]string{}
	for _, e := range collect(t, c).Extracts {
		got[e.Session] = e.Text + e.Missing
	}
	want := map[string]string{"stays": "stays", "starts": MissingUnproven, "ends": MissingUnproven, "replaced": MissingUnproven, "last": "last"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The order and the limit follow the time of the answer, not that of the stop.
func TestAnswerExtractsAreLimitedByTheirAge(t *testing.T) {
	w, c := newWorld(t)
	ago := func(d time.Duration) string { return w.now.Add(-d).Format(time.RFC3339) }
	add := func(name, state string, said time.Duration) {
		w.rows = append(w.rows, session.Session{Name: name, Kind: "claude", Alive: state != "", State: state, CreatedAt: ago(48 * time.Hour), StoppedAt: ago(time.Minute)})
		w.answers[name] = answered{FinalAnswer: agents.FinalAnswer{Text: name, At: w.now.Add(-said)}}
	}
	for i := range maxExtracts - 2 {
		add(fmt.Sprintf("asks%d", i), "question", 0)
	}
	add("oldest", "", 9*time.Hour)
	add("middle", "", 5*time.Hour)
	add("newest", "", time.Hour)
	names := func(s Snapshot) (out []string) {
		for _, e := range s.Extracts {
			if e.Kind == "answer" {
				out = append(out, e.Session)
			}
		}
		return out
	}
	s := collect(t, c)
	if got := names(s); !slices.Equal(got, []string{"newest", "middle"}) || len(s.Extracts) != maxExtracts || s.ExtractsLeft != 1 {
		t.Errorf("got %v of %d, %d left", got, len(s.Extracts), s.ExtractsLeft)
	}

	// One that is refused for its time does not take the place its time would give it.
	add("future", "", -time.Hour)
	w.starts["future"], w.rows[len(w.rows)-1].StoppedAt = ago(20*time.Hour), ago(10*time.Hour)
	if got := names(collect(t, c)); !slices.Equal(got, []string{"newest", "middle"}) {
		t.Errorf("with an answer from the future: %v", got)
	}
	w.rows = w.rows[:len(w.rows)-1]

	// Nor does one whose conversation is replaced while the later logs are read.
	add("replaced", "", time.Minute)
	w.starts["replaced"], w.rows[len(w.rows)-1].StoppedAt = ago(20*time.Hour), ago(0)
	w.ends["replaced"] = status.TurnEndRead{Rev: "r", At: ago(10 * time.Hour)}
	w.onAnswer = func(name string) {
		if name != "replaced" {
			w.convs["replaced"] = "new"
		}
	}
	if got := names(collect(t, c)); !slices.Equal(got, []string{"newest", "middle"}) {
		t.Errorf("with a conversation replaced meanwhile: %v", got)
	}
	w.rows, w.onAnswer = w.rows[:len(w.rows)-1], nil

	add("asks-a", "question", 0)
	add("asks-b", "question", 0)
	reads := 0
	w.onAnswer = func(string) { reads++ }
	if s = collect(t, c); len(names(s)) != 0 || reads != 0 || s.ExtractsLeft != 3 {
		t.Errorf("no room: %v, %d logs read, %d left", names(s), reads, s.ExtractsLeft)
	}

	w.rows = nil
	for i := range maxAnswerReads + 3 {
		add(fmt.Sprintf("silent%d", i), "", 48*time.Hour)
	}
	// Its turn is older than all the stops, and still it is read first.
	add("spoke", "idle", 2*time.Hour)
	w.ends["spoke"] = status.TurnEndRead{Rev: "r", At: ago(2 * time.Hour)}
	if s = collect(t, c); !slices.Equal(names(s), []string{"spoke"}) || reads != maxAnswerReads || s.ExtractsLeft != 4 {
		t.Errorf("%v, %d logs read, %d left", names(s), reads, s.ExtractsLeft)
	}
}

func TestExtractsAreLimited(t *testing.T) {
	w, c := newWorld(t)
	for i := range maxExtracts + 3 {
		n := "s" + string(rune('a'+i))
		w.rows = append(w.rows, session.Session{Name: n, Alive: true, State: "question"})
	}
	w.away[w.rows[len(w.rows)-1].Name] = true // has nothing left to quote
	if s := collect(t, c); len(s.Extracts) != maxExtracts || s.ExtractsLeft != 2 {
		t.Fatalf("%d extracts, %d left", len(s.Extracts), s.ExtractsLeft)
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

// Two Agents share the ledger while a deployment rolls.
func TestTwoAgentsGiveOneVersion(t *testing.T) {
	w, one := newWorld(t)
	s := prRow("a", session.LinkWorking, "open", &session.PRFacts{Checks: "failure", ObservedAt: "2026-12-26T02:55:00Z"})
	w.rows = []session.Session{s}
	collectors := []*Collector{one, w.collector(), w.collector(), w.collector()}
	got := make([]string, len(collectors))
	var wg sync.WaitGroup
	for i, c := range collectors {
		wg.Go(func() {
			if snap, err := c.Collect(context.Background(), false); err == nil && len(snap.Facts) == 1 {
				got[i] = snap.Facts[0].Version
			}
		})
	}
	wg.Wait()
	for _, v := range got {
		if v == "" || v != got[0] {
			t.Fatalf("versions = %q", got)
		}
	}
}

func TestACollectionWaitsForAnotherAgent(t *testing.T) {
	w, c := newWorld(t)
	unlock, err := (&Ledger{Path: func() string { return w.ledger }}).lock()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.Collect(ctx, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	unlock()
	collect(t, c)
}

// An Agent from before the lock keeps writing its own file while a deployment rolls.
func TestAnEarlierAgentsLedgerIsOnlyTheStart(t *testing.T) {
	w, before := newWorld(t)
	w.rows = []session.Session{prRow("a", session.LinkWorking, "open", &session.PRFacts{Checks: "failure", ObservedAt: "2026-12-26T02:55:00Z"})}
	old := collect(t, before).Facts[0]
	seed := w.ledger
	l := &Ledger{Path: func() string { return filepath.Join(filepath.Dir(seed), "versions.json") }, Seed: func() string { return seed }}
	r := before.reads
	r.Ledger = l
	now := New(r)
	if got := collect(t, now).Facts[0]; got.Version != old.Version {
		t.Errorf("version = %q, want the earlier %q", got.Version, old.Version)
	}
	kept := old.Version
	if err := os.WriteFile(seed, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := collect(t, now).Facts[0].Version; got != kept {
		t.Errorf("version = %q after a write of the earlier Agent, want %q", got, kept)
	}
	if l.Over(old.Key, kept) || !l.Over(old.Key, "another") || !l.Over("none", kept) {
		t.Error("an occurrence that stands is over, or one that does not is not")
	}
	w.rows = nil
	collect(t, now)
	if !l.Over(old.Key, kept) {
		t.Error("the occurrence is over")
	}
}

// A session told what an MCP server answered is quoted to no model, asking or done.
func TestNoExtractOfASessionFromAnMCPResult(t *testing.T) {
	w, c := newWorld(t)
	at := w.now.Add(-time.Hour).Format(time.RFC3339)
	for _, name := range []string{"asks-marked", "done-marked", "done-plain"} {
		row := session.Session{Name: name, Kind: "claude", Alive: true, State: "idle", CreatedAt: w.now.Add(-48 * time.Hour).Format(time.RFC3339)}
		if name == "asks-marked" {
			row.State = "question"
			w.asks[name] = sessionx.Ask{Kind: "question", Put: "1"}
		}
		w.rows = append(w.rows, row)
		w.ends[name] = status.TurnEndRead{Rev: "r", At: at}
		w.answers[name] = answered{FinalAnswer: agents.FinalAnswer{Text: "Done.", At: w.now.Add(-time.Hour)}}
	}
	w.fromMCP["asks-marked"], w.fromMCP["done-marked"] = true, true
	var got []string
	for _, e := range collect(t, c).Extracts {
		got = append(got, e.Session)
	}
	if !slices.Equal(got, []string{"done-plain"}) {
		t.Errorf("quoted %v", got)
	}
}
