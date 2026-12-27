package sessionx

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// A forge PR's notices live under the subject a session's own watch of it gets, or the two could
// not be told to be one PR: any case, port, sub-path or address.
func TestAForgePRsSubjectIsTheOneASessionsWatchGets(t *testing.T) {
	for _, c := range []struct{ kind, host, base, repo string }{
		{"gitlab", "gl.example", "https://gl.example", "Grp/Sub/Proj"},
		{"gitlab", "gl.example", "https://GL.example:443/Forge/x", "g/p"},
		{"gitea", "gt.example:3000", "https://gt.example:3000/sub", "Own/demo"},
		{"gitea", "[::1]:3000", "https://[::1]:3000/a%7Eb", "own/demo"},
	} {
		page, mark := c.base+"/"+c.repo+"/pulls/7", "#"
		if c.kind == "gitlab" {
			page, mark = c.base+"/"+c.repo+"/-/merge_requests/7", "!"
		}
		pr := &branchpr.PR{Number: 7, State: "open", Provider: c.kind, Repo: c.repo, URL: page}
		src := watch.NewForge(c.kind, func(string) (string, string, error) { return c.kind, c.base, nil },
			func(context.Context, string, string, string, int) (*branchpr.PR, error) { return pr, nil })
		res, err := src.Resolve(context.Background(), page, "")
		if err != nil {
			t.Fatal(err)
		}
		provider, key, ok := prLinkKey(pr)
		if !ok || provider != c.kind || !strings.HasSuffix(key, mark+"7") {
			t.Fatalf("%s: link key %s %s %v", page, provider, key, ok)
		}
		for _, k := range []string{key, strings.Replace(key, c.repo, strings.ToUpper(c.repo), 1)} {
			if got := prSubject(provider, k, pr); got != res.Subject {
				t.Errorf("prSubject(%s) = %s, a watch gets %s", k, got, res.Subject)
			}
		}
	}
}

// forgeNoticeFixture is a forge PR's notices with the real outbox. row and watched read !7 / #7 for
// the holder: the list's branch lookup, and the PR feedback tick's read by number.
type forgeNoticeFixture struct {
	*prNoticeFixture
	t               *testing.T
	provider        string
	key, page       string
	store           *brokenWatchStore
	restart, reread func()
}

func newForgeNoticeFixture(t *testing.T, provider string) *forgeNoticeFixture {
	t.Helper()
	f := &forgeNoticeFixture{t: t, provider: provider, key: "f.example/own/demo#7", page: "https://f.example/sub/own/demo/pulls/7"}
	if provider == "gitlab" {
		f.key, f.page = "f.example/own/demo!7", "https://f.example/sub/own/demo/-/merge_requests/7"
	}
	f.prNoticeFixture, f.store, f.restart, f.reread = brokenWatchFixture(t)
	putPRNotice = notice.PutOnce // capturePRNotices restores it
	return f
}

func (f *forgeNoticeFixture) hold(name, state string) {
	session.WriteMeta(session.Meta{Name: name, Dir: "/wt/" + name, Kind: session.KindClaude,
		Links: []session.WorkItemLink{{Provider: f.provider, Key: f.key, Role: session.LinkWorking, State: state, URL: f.page}}})
}

func (f *forgeNoticeFixture) pr(state, closedAt string) *branchpr.PR {
	return &branchpr.PR{Number: 7, State: state, Provider: f.provider, Repo: "own/demo", URL: f.page, ClosedAt: closedAt,
		Checks: "pending", Mergeable: "MERGEABLE", Head: "h1", ObservedAt: time.Now()}
}

func (f *forgeNoticeFixture) row(name string, pr *branchpr.PR) { f.poll(prRowsOf(pr, name)) }

func (f *forgeNoticeFixture) watched(name string, pr *branchpr.PR) {
	recordWatchedLinkStates([]*prWatched{{provider: f.provider, linkKey: f.key, pr: pr,
		holders: []prHolder{{name: name, role: session.LinkWorking}}}}, time.Now())
}

func (f *forgeNoticeFixture) want(step string, want ...string) {
	f.t.Helper()
	var got []string
	for _, ev := range notice.List() {
		got = append(got, ev.Kind+":"+ev.SessionName)
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		f.t.Fatalf("%s: outbox %v, want %v", step, got, want)
	}
}

func bothForges(t *testing.T, run func(t *testing.T, f *forgeNoticeFixture)) {
	for _, provider := range []string{"gitlab", "gitea"} {
		t.Run(provider, func(t *testing.T) { run(t, newForgeNoticeFixture(t, provider)) })
	}
}

// GitLab writes a close before its time: a read in between has none (or the previous close's). The
// list poll and the PR feedback tick tell it as one close all the same, across an Agent restart.
func TestAForgeCloseReadBeforeItsTimeIsToldOnce(t *testing.T) {
	for _, state := range []string{"merged", "closed"} {
		t.Run(state, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				f.hold("a", "open")
				f.hold("b", "open")
				f.row("a", f.pr("open", ""))
				f.row("a", f.pr(state, ""))
				f.want("no time yet", "pr-"+state+":a")
				timed := f.pr(state, "2026-12-01T00:00:00Z")
				f.restart()
				f.watched("b", timed)
				f.row("a", timed)
				f.want("with its time", "pr-"+state+":a")
				if m, _ := session.ReadMeta("b"); m.Links[0].State != state || m.Links[0].Facts.ClosedAt != timed.ClosedAt {
					t.Fatalf("b's link = %+v, want %s at %s", m.Links[0], state, timed.ClosedAt)
				}
			})
		})
	}
}

// A forge's close time is the close itself, so a PR reopened and closed again between two reads is
// told again, by whichever reader comes first and once.
func TestAForgePRClosedAgainBetweenTwoReadsIsToldAgain(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	for _, reader := range []string{"list", "tick"} {
		t.Run(reader, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				f.hold("a", "open")
				f.row("a", f.pr("open", ""))
				late := f.pr("closed", first)
				f.row("a", late)
				f.row("a", f.pr("closed", first))
				f.want("first close", "pr-closed:a")
				if reader == "tick" {
					f.watched("a", f.pr("closed", second))
				}
				f.row("a", f.pr("closed", second))
				f.watched("a", f.pr("closed", second))
				f.want("second close", "pr-closed:a", "pr-closed:a")
				f.row("a", late) // a read from before the second close
				f.want("a late read", "pr-closed:a", "pr-closed:a")
			})
		})
	}
}

// The first read of a link that finds the PR merged is news when the merge came after the link,
// and history when it came before.
func TestAForgePRMergedBeforeItsLinksFirstRead(t *testing.T) {
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		now := time.Now().UTC()
		f.hold("a", "")
		for _, c := range []struct {
			linked time.Duration
			want   []string
		}{{-5 * time.Minute, nil}, {-20 * time.Minute, []string{"pr-merged:a"}}} {
			m, _ := session.ReadMeta("a")
			m.Links[0].State, m.Links[0].Facts, m.Links[0].At = "", nil, now.Add(c.linked).Format(time.RFC3339)
			session.WriteMeta(m)
			f.watched("a", f.pr("merged", now.Add(-10*time.Minute).Format(time.RFC3339)))
			f.want("linked "+c.linked.String(), c.want...)
		}
	})
}

// While the watch state cannot be read the poll tells a merge itself, once; but not to a link made
// on the server connected at that host before, whose key names another PR.
func TestAForgeMergeWhileTheWatchStateCannotBeRead(t *testing.T) {
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.hold("old", "open")
		old, _ := session.ReadMeta("old")
		old.Links[0].URL = strings.Replace(f.page, "/sub/", "/before/", 1)
		session.WriteMeta(old)
		f.row("a", f.pr("open", ""))
		f.store.broken = true
		f.restart()
		merged := f.pr("merged", "2026-12-01T00:00:00Z")
		f.row("old", merged)
		f.want("another server's link")
		f.row("a", merged)
		f.want("while unreadable", "pr-merged:a")
		f.store.broken = false
		f.reread()
		f.row("a", merged)
		f.row("a", merged)
		f.want("once readable", "pr-merged:a")
	})
}

// The same key on a server connected later at the host is another PR: its merge is news of its own.
func TestAForgePRsMergeIsToldPerServer(t *testing.T) {
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		for _, base := range []string{"/sub/", "/moved/"} {
			f.page = strings.Replace(f.page, "/sub/", base, 1)
			f.hold("a", "open")
			f.row("a", f.pr("open", ""))
			f.row("a", f.pr("merged", "2026-12-01T00:00:00Z"))
		}
		f.want("both servers", "pr-merged:a", "pr-merged:a")
	})
}

// A path too long for a watch's subject has no watch, and its notices are still told.
func TestAForgePRNoWatchCanNameIsStillTold(t *testing.T) {
	f := newForgeNoticeFixture(t, "gitlab")
	repo := strings.Repeat("long-group/", 18) + "proj"
	f.key, f.page = "f.example/"+repo+"!7", "https://f.example/"+repo+"/-/merge_requests/7"
	ready := f.pr("open", "")
	ready.Repo, ready.Checks = repo, "success"
	if _, ok := watch.ForgePRSubject("gitlab", "https://f.example", repo, 7); ok {
		t.Fatal("the path can be watched; the test needs a longer one")
	}
	f.hold("a", "open")
	f.row("a", ready)
	f.want("ready", "pr-ready:a")
	if got := notice.List()[0].Payload["number"]; fmt.Sprint(got) != "7" {
		t.Fatalf("number = %v, want 7", got)
	}
}

// A close first read without its time is told under no version. The time a later read gives is
// what a second close, its reopen between two reads, is compared with.
func TestAForgeCloseToldBeforeItsTimeIsStillToldWhenClosedAgain(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	for _, by := range []string{"list", "tick", "watch state unreadable"} {
		t.Run(by, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				read := func(closedAt string) {
					if by == "tick" {
						f.watched("a", f.pr("closed", closedAt))
					} else {
						f.row("a", f.pr("closed", closedAt))
					}
				}
				f.hold("a", "open")
				f.row("a", f.pr("open", ""))
				if by == "watch state unreadable" {
					f.store.broken = true
					f.restart()
				}
				read("")
				f.want("no time yet", "pr-closed:a")
				read(first)
				f.want("with its time", "pr-closed:a")
				f.restart()
				read(second)
				f.want("closed again", "pr-closed:a", "pr-closed:a")
				read(second)
				f.want("read once more", "pr-closed:a", "pr-closed:a")
			})
		})
	}
}

// The time of a close pinned without one comes from a read sent after the one that pinned it, and
// is written again when the record could not be.
func TestTheTimeOfAForgeCloseIsAddedToItsRecord(t *testing.T) {
	const subject, first = "gitlab:f.example/own/demo!7", "2026-12-01T00:00:00Z"
	at := time.Now().Add(-time.Hour)
	read := func(state, closedAt string, after time.Duration) *branchpr.PR {
		return &branchpr.PR{State: state, ClosedAt: closedAt, ObservedAt: at.Add(after)}
	}
	for _, c := range []string{"read sent before the pin", "record not writable"} {
		t.Run(c, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			resetPRCloses()
			notePRRead(subject, read("open", "", 0))
			if v, err := settlePRClose(subject, read("closed", "", 2*time.Minute)); v != "" || err != nil {
				t.Fatalf("settled %q, %v", v, err)
			}
			want := first
			if c == "read sent before the pin" {
				notePRRead(subject, read("closed", first, time.Minute))
				want = ""
			} else {
				if err := os.Chmod(prCloseIDs.Dir(), 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(prCloseIDs.Dir(), 0o700) })
				notePRRead(subject, read("closed", first, 3*time.Minute))
				if id, _, err := prCloseIDs.Load(prCloseIDKey(subject)); id.Seen != "" || err != nil {
					t.Fatalf("setup: the record was written: %+v, %v", id, err)
				}
				if err := os.Chmod(prCloseIDs.Dir(), 0o700); err != nil {
					t.Fatal(err)
				}
				notePRRead(subject, read("closed", "", 4*time.Minute))
			}
			id, _, err := prCloseIDs.Load(prCloseIDKey(subject))
			if err != nil || id.State != "closed" || id.Version != "" || id.Seen != want {
				t.Fatalf("record %+v, %v, want the time %q beside the empty version", id, err, want)
			}
		})
	}
}

// The list poll and the PR feedback tick feed different memories: the tick's reads reach the shared
// record and not the notices' cursor. A time, or a reopen, only the tick read must still let the
// poll tell the second close.
func TestAForgeSecondCloseIsToldWhenOnlyTheTickReadWhatCameBetween(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	for _, reopen := range []bool{false, true} {
		t.Run(fmt.Sprintf("reopen read %v", reopen), func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				f.hold("a", "open")
				f.row("a", f.pr("open", ""))
				f.row("a", f.pr("closed", ""))
				f.watched("a", f.pr("closed", first))
				if reopen {
					f.watched("a", f.pr("open", ""))
				}
				f.want("first close", "pr-closed:a")
				f.restart()
				f.row("a", f.pr("closed", second))
				f.row("a", f.pr("closed", second))
				f.want("second close", "pr-closed:a", "pr-closed:a")
			})
		})
	}
}

// A close read without its time and then with the previous close's is one close: that time is not
// taken for this one's, or its own time would read as a third.
func TestAForgeCloseIsNotTimedByThePreviousClose(t *testing.T) {
	const previous, own = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.row("a", f.pr("open", ""))
		f.row("a", f.pr("closed", previous))
		f.row("a", f.pr("open", ""))
		for _, closedAt := range []string{"", previous, own, own} {
			f.row("a", f.pr("closed", closedAt))
		}
		f.want("both closes", "pr-closed:a", "pr-closed:a")
	})
}

// unwritableRecords fails every write of a close record while read runs.
func unwritableRecords(t *testing.T, read func()) {
	t.Helper()
	if err := os.Chmod(prCloseIDs.Dir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(prCloseIDs.Dir(), 0o700) })
	read()
	if err := os.Chmod(prCloseIDs.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
}

// A second close whose record cannot be written is still told once: the notices' cursor gets what
// the record would have held, not the bare read.
func TestAForgeSecondCloseIsToldWhenItsRecordCannotBeWritten(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.row("a", f.pr("open", ""))
		f.row("a", f.pr("closed", ""))
		f.watched("a", f.pr("closed", first))
		unwritableRecords(t, func() {
			f.row("a", f.pr("closed", second))
			f.want("while unwritable", "pr-closed:a", "pr-closed:a")
		})
		f.row("a", f.pr("closed", second))
		f.row("a", f.pr("closed", second))
		f.want("both closes", "pr-closed:a", "pr-closed:a")
		resetPRCloses()
		var on []string
		entries, err := os.ReadDir(prCloseIDs.Dir())
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			id, _, err := prCloseIDs.Load(strings.TrimSuffix(e.Name(), ".json"))
			if err != nil {
				t.Fatal(err)
			}
			on = append(on, id.State+" "+id.Version)
		}
		if strings.Join(on, ",") != "closed "+second {
			t.Fatalf("records on disk %q, want the second close written once the directory is writable", on)
		}
	})
}

// A close pinned without a time stays that close when its record could not be written: the
// previous close's time, answered next, is not taken for its version.
func TestAForgeCloseWhoseRecordCouldNotBeWrittenIsToldOnce(t *testing.T) {
	const previous, own = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.row("a", f.pr("open", ""))
		f.row("a", f.pr("closed", previous))
		f.row("a", f.pr("open", ""))
		unwritableRecords(t, func() { f.row("a", f.pr("closed", "")) })
		for _, closedAt := range []string{previous, own, own} {
			f.row("a", f.pr("closed", closedAt))
		}
		f.want("both closes", "pr-closed:a", "pr-closed:a")
	})
}

// A PR no record follows (closed before anything read it open) keeps the version first pinned:
// its reads' times cannot be told apart from an earlier close's.
func TestAForgeCloseWithNoRecordKeepsItsFirstVersion(t *testing.T) {
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "closed")
		for _, closedAt := range []string{"", "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"} {
			f.row("a", f.pr("closed", closedAt))
		}
		f.want("history")
	})
}

// A second close answered with the first one's time is told then, under a version of its own, and
// not again when its time arrives, if it still reads closed by then. The first one may have been
// told under no version or under that very time. A third close is still told after it.
func TestAForgeCloseAnsweredWithThePreviousTimeIsToldOnce(t *testing.T) {
	const previous, own, third = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z", "2026-12-01T02:00:00Z"
	for _, firstRead := range []string{"", previous} {
		for _, then := range []string{"timed", "reopened"} {
			t.Run("first close read at "+firstRead+", then "+then, func(t *testing.T) {
				bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
					f.hold("a", "open")
					f.row("a", f.pr("open", ""))
					f.row("a", f.pr("closed", firstRead))
					f.watched("a", f.pr("closed", previous))
					f.watched("a", f.pr("open", ""))
					f.watched("a", f.pr("closed", previous))
					f.want("the previous close's time", "pr-closed:a", "pr-closed:a")
					if then == "reopened" {
						f.watched("a", f.pr("open", ""))
						f.row("a", f.pr("open", ""))
					} else {
						f.row("a", f.pr("closed", previous))
						f.row("a", f.pr("closed", own))
						f.watched("a", f.pr("closed", own))
					}
					f.want(then, "pr-closed:a", "pr-closed:a")
					if then == "timed" {
						f.row("a", f.pr("closed", third))
						f.want("closed a third time", "pr-closed:a", "pr-closed:a", "pr-closed:a")
					}
				})
			})
		}
	}
}

// A merge after a close and a reopen is told whatever its time: it is not the close's field.
func TestAForgeMergeNoLaterThanTheCloseBeforeItIsTold(t *testing.T) {
	const closed = "2026-12-01T00:00:00Z"
	for _, by := range []string{"list", "tick"} {
		t.Run(by, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				read := func(state, closedAt string) {
					if by == "tick" {
						f.watched("a", f.pr(state, closedAt))
					} else {
						f.row("a", f.pr(state, closedAt))
					}
				}
				f.hold("a", "open")
				read("open", "")
				read("closed", closed)
				read("open", "")
				read("merged", closed)
				read("merged", closed)
				// The outbox lists in no order that a test can rely on.
				var got []string
				for _, ev := range notice.List() {
					got = append(got, ev.Kind)
				}
				slices.Sort(got)
				if strings.Join(got, " ") != "pr-closed pr-merged" {
					t.Fatalf("outbox %v, want the close and the merge", got)
				}
				if m, _ := session.ReadMeta("a"); m.Links[0].State != "merged" {
					t.Fatalf("link state %q, want merged", m.Links[0].State)
				}
			})
		})
	}
}

// The tick's reads alone write a record again that could not be written, and it tells nothing
// under a version that is not on disk.
func TestAForgeCloseRecordIsWrittenAgainByTheTick(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.row("a", f.pr("open", ""))
		f.row("a", f.pr("closed", ""))
		f.watched("a", f.pr("closed", first))
		unwritableRecords(t, func() {
			f.watched("a", f.pr("closed", second))
			f.watched("a", f.pr("closed", second))
			f.want("while unwritable", "pr-closed:a")
		})
		f.watched("a", f.pr("closed", second))
		f.want("once writable", "pr-closed:a", "pr-closed:a")
	})
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.row("a", f.pr("open", ""))
		f.row("a", f.pr("closed", ""))
		f.watched("a", f.pr("closed", first))
		unwritableRecords(t, func() { f.row("a", f.pr("closed", second)) })
		f.watched("a", f.pr("closed", second))
		resetPRCloses()
		entries, err := os.ReadDir(prCloseIDs.Dir())
		if err != nil {
			t.Fatal(err)
		}
		var on []string
		for _, e := range entries {
			id, _, err := prCloseIDs.Load(strings.TrimSuffix(e.Name(), ".json"))
			if err != nil {
				t.Fatal(err)
			}
			on = append(on, id.State+" "+id.Version)
		}
		if strings.Join(on, ",") != "closed "+second {
			t.Fatalf("records on disk %q, want the second close", on)
		}
	})
}

// Closes timed before an earlier one, as after a forge's clock was set back, are still each told:
// the reopens between them were read.
func TestAForgeCloseTimedBeforeTheOneBeforeItIsStillItsOwn(t *testing.T) {
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		for _, closedAt := range []string{"2026-12-01T10:00:00Z", "2026-12-01T09:01:00Z", "2026-12-01T09:02:00Z"} {
			f.row("a", f.pr("open", ""))
			f.row("a", f.pr("closed", closedAt))
			f.row("a", f.pr("closed", closedAt))
		}
		f.want("three closes", "pr-closed:a", "pr-closed:a", "pr-closed:a")
	})
}

// A close timed by the previous one is told although its record cannot be written, so a reopen read
// next does not take the notice with it, and another read of it tells nothing more.
func TestAForgeCloseTimedByThePreviousOneIsNotLostWithItsRecordUnwritten(t *testing.T) {
	const previous, own = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	for _, then := range []string{"reopened", "read again"} {
		t.Run(then, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				f.hold("a", "open")
				f.row("a", f.pr("open", ""))
				f.row("a", f.pr("closed", ""))
				f.row("a", f.pr("closed", previous))
				f.row("a", f.pr("open", ""))
				unwritableRecords(t, func() {
					f.row("a", f.pr("closed", previous))
					f.want("while unwritable", "pr-closed:a", "pr-closed:a")
				})
				if then == "reopened" {
					f.row("a", f.pr("open", ""))
				} else {
					f.row("a", f.pr("closed", previous))
					f.row("a", f.pr("closed", own))
					f.watched("a", f.pr("closed", own))
				}
				f.want(then, "pr-closed:a", "pr-closed:a")
			})
		})
	}
}

// A second close told under a version the record made, whose write is lost with the process, is not
// told again under its own time: the engine's cursor still has the version. A reopen read after the
// restart ends that, or the close after it would pass for the lost one.
func TestAForgeCloseWhoseRecordWasLostWithTheProcessIsToldOnce(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	for name, answered := range map[string]string{"previous close's time": first, "no time": ""} {
		for _, then := range []string{"its own time", "the same again", "closed again"} {
			t.Run(name+", then "+then, func(t *testing.T) {
				bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
					f.hold("a", "open")
					f.row("a", f.pr("open", ""))
					f.row("a", f.pr("closed", first))
					f.row("a", f.pr("open", ""))
					unwritableRecords(t, func() { f.row("a", f.pr("closed", answered)) })
					f.want("while unwritable", "pr-closed:a", "pr-closed:a")
					f.restart()
					if then == "closed again" {
						f.row("a", f.pr("open", ""))
						f.row("a", f.pr("closed", answered))
						f.want("a third close", "pr-closed:a", "pr-closed:a", "pr-closed:a")
						return
					}
					if then == "the same again" {
						f.row("a", f.pr("closed", answered))
					}
					f.row("a", f.pr("closed", second))
					f.watched("a", f.pr("closed", second))
					f.row("a", f.pr("closed", second))
					f.want(then, "pr-closed:a", "pr-closed:a")
				})
			})
		}
	}
}

// The cursor's lost close is not taken over a read timed later than the cursor's: the PR was closed
// once more while nothing read it open, and that close is told.
func TestAForgeLostCloseIsNotTakenForALaterOne(t *testing.T) {
	const first, second, third = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z", "2026-12-01T02:00:00Z"
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.row("a", f.pr("open", ""))
		f.row("a", f.pr("closed", first))
		f.row("a", f.pr("open", ""))
		unwritableRecords(t, func() {
			f.row("a", f.pr("closed", first))
			f.row("a", f.pr("closed", second))
		})
		f.want("two closes", "pr-closed:a", "pr-closed:a")
		f.restart()
		f.row("a", f.pr("closed", third))
		f.want("three closes", "pr-closed:a", "pr-closed:a", "pr-closed:a")
	})
}

// The close time the record could not write, or never had (a record from before times were kept), is
// on the link: a second close read first is told against it.
func TestAForgeSecondCloseIsToldWhenOnlyALinkHasTheFirstOnesTime(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	for _, reader := range []string{"list", "tick"} {
		for _, lost := range []string{"write failed", "upgrade"} {
			t.Run(reader+", "+lost, func(t *testing.T) {
				bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
					read := func(state, closedAt string) {
						if reader == "tick" {
							f.watched("a", f.pr(state, closedAt))
						} else {
							f.row("a", f.pr(state, closedAt))
						}
					}
					f.hold("a", "open")
					read("open", "")
					read("closed", "")
					if lost == "write failed" {
						unwritableRecords(t, func() { read("closed", first) })
					} else {
						read("closed", first)
						subject := prSubject(f.provider, f.key, f.pr("closed", first))
						old := prCloseID{State: "closed"}
						if err := prCloseIDs.Write(prCloseIDKey(subject), old); err != nil {
							t.Fatal(err)
						}
						// The old record was last written before the link read the time.
						past := time.Now().Add(-time.Minute)
						if err := os.Chtimes(prCloseIDs.Path(prCloseIDKey(subject)), past, past); err != nil {
							t.Fatal(err)
						}
					}
					f.restart()
					read("closed", second)
					read("closed", second)
					f.want("both closes", "pr-closed:a", "pr-closed:a")
				})
			})
		}
	}
}

// A link that read its close time before the record last wrote the close may hold an earlier close's
// time, which must not make this close's own time read as a second one.
func TestAForgeCloseIsNotTimedByALinkReadBeforeIt(t *testing.T) {
	const previous, own = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.row("a", f.pr("open", ""))
		f.row("a", f.pr("closed", ""))
		UpdateSessionMeta("a", func(m *session.Meta) bool {
			m.Links[0].Facts = &session.PRFacts{ClosedAt: previous,
				ObservedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}
			return true
		})
		f.restart()
		f.row("a", f.pr("closed", own))
		f.row("a", f.pr("closed", own))
		f.want("one close", "pr-closed:a")
	})
}

// Two closes with a reopen between them, both read without a time, are two closes.
func TestAForgeSecondCloseWithoutATimeIsTold(t *testing.T) {
	for _, reader := range []string{"list", "tick"} {
		t.Run(reader, func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				read := func(state string) {
					if reader == "tick" {
						f.watched("a", f.pr(state, ""))
					} else {
						f.row("a", f.pr(state, ""))
					}
				}
				f.hold("a", "open")
				for _, state := range []string{"open", "closed", "closed", "open", "closed", "closed"} {
					read(state)
				}
				f.want("two closes", "pr-closed:a", "pr-closed:a")
				f.restart()
				read("closed")
				f.want("after a restart", "pr-closed:a", "pr-closed:a")
				read("open")
				read("closed")
				f.want("three closes", "pr-closed:a", "pr-closed:a", "pr-closed:a")
			})
		})
	}
}

// The reopen only the PR feedback tick read reaches the record and not the notices' cursor. A second
// close the list poll first reads with the first one's time is still told.
func TestAForgeCloseAfterAReopenOnlyTheTickReadIsToldFromThePreviousTime(t *testing.T) {
	const first = "2026-12-01T00:00:00Z"
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.row("a", f.pr("open", ""))
		f.row("a", f.pr("closed", first))
		f.watched("a", f.pr("open", ""))
		f.row("a", f.pr("closed", first))
		f.row("a", f.pr("closed", first))
		f.want("second close", "pr-closed:a", "pr-closed:a")
	})
}

// One poll can hold two reads of a PR with different close times. They are taken in the order they
// were sent, whatever the order of the rows.
func TestAForgePollTakesItsReadsInTheOrderTheyWereSent(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	for _, newerFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("newer row first %v", newerFirst), func(t *testing.T) {
			bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
				f.hold("a", "open")
				f.hold("b", "open")
				f.row("a", f.pr("open", ""))
				f.row("a", f.pr("closed", ""))
				older, newer := f.pr("closed", first), f.pr("closed", second)
				rows := append(prRowsOf(older, "a"), prRowsOf(newer, "b")...)
				if newerFirst {
					slices.Reverse(rows)
				}
				f.poll(rows)
				subject := prSubject(f.provider, f.key, newer)
				id, _, err := prCloseIDs.Load(prCloseIDKey(subject))
				if err != nil || id.Version != second || id.After != first {
					t.Fatalf("record %+v, %v, want the newer read's close after the older one's time", id, err)
				}
			})
		})
	}
}

// The subscription of a PR belongs to its strongest holder, and is fed the newest read of it on the
// poll, whichever row holds that.
func TestAForgePollFeedsTheNewestReadOfAPR(t *testing.T) {
	bothForges(t, func(t *testing.T, f *forgeNoticeFixture) {
		f.hold("a", "open")
		f.hold("b", "open")
		f.row("a", f.pr("open", ""))
		older := f.pr("open", "")
		newer := f.pr("closed", "2026-12-01T00:00:00Z")
		f.poll(append(prRowsOf(older, "a"), prRowsOf(newer, "b")...))
		f.want("told on this poll", "pr-closed:a")
	})
}

// The same through the whole feedback tick, whose reads reach the close record before the links are
// judged: the links' time has to get there first.
func TestAForgeTickRecallsALinksCloseTimeBeforeItsRead(t *testing.T) {
	const first, second = "2026-12-01T00:00:00Z", "2026-12-01T01:00:00Z"
	f, prs := forgeFeedback(t, map[string]string{"gt.example": "https://gt.example"})
	notices := capturePRNotices(t)
	resetPRCloses()
	link := session.WorkItemLink{Provider: "gitea", Key: "gt.example/o/r#3", Role: session.LinkWorking, State: "open",
		At: f.now.UTC().Format(time.RFC3339), URL: "https://gt.example/o/r/pulls/3"}
	f.session("s1", link)
	f.now = time.Now() // the clock the record's file time is judged against
	read := func(state, closedAt string) {
		t.Helper()
		prs["o/r"] = &branchpr.PR{Number: 3, State: state, Provider: "gitea", Repo: "o/r", URL: link.URL,
			ClosedAt: closedAt, Head: "h1"}
		f.now = f.now.Add(prClosedRecheck + time.Minute) // a closed link is rechecked that often
		prFeedbackTick(f.now)
	}
	read("open", "")
	read("closed", "")
	unwritableRecords(t, func() {
		for range 3 {
			read("closed", first)
		}
	})
	if m, _ := session.ReadMeta("s1"); m.Links[0].Facts == nil || m.Links[0].Facts.ClosedAt != first {
		t.Fatalf("setup: link %+v, want the first close's time on it", m.Links[0])
	}
	resetPRCloses()
	resetPRLinkReads()
	prNoticesSent.Clear()
	for range 3 {
		read("closed", second)
	}
	var got []string
	for _, n := range *notices {
		if n.ev.Kind == prClosedNotice {
			got = append(got, n.once)
		}
	}
	if len(got) != 2 || !strings.HasSuffix(got[1], "|"+second) {
		t.Fatalf("close notices %q, want both closes", got)
	}
}

// settlePRClose is the version a teller with no cursor to ask puts the close of pr under.
func settlePRClose(subject watch.SubjectID, pr *branchpr.PR) (string, error) {
	id, err := settlePRCloseID(subject, pr, heldClose{})
	return id.Version, err
}
