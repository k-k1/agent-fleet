package store

import (
	"slices"
	"sync"
	"testing"
	"time"
)

func (e *teamsEnv) replies(watch string) TeamsReplyPermission {
	return TeamsReplyPermission{MembershipID: e.mid, Session: "s1", WatchID: watch, AccountID: "acct", ClientID: "app", DirectoryID: "dir",
		TeamID: "team", ChannelID: "chan", EndsAt: e.now.Add(7 * 24 * time.Hour).Unix()}
}

func (e *teamsEnv) reply(id, notice, root string, messages ...string) TeamsReplyClaim {
	return TeamsReplyClaim{ID: id, MembershipID: e.mid, WatchID: "w1", Session: "s1", AccountID: "acct", TeamID: "team", ChannelID: "chan",
		RootID: root, Notice: notice, Messages: messages}
}

func (e *teamsEnv) claimReply(c TeamsReplyClaim) string {
	e.t.Helper()
	a, err := e.st.ClaimTeamsReply(e.ctx, c, e.now)
	e.must(err)
	if a.Reason != "" {
		return a.State + ":" + a.Reason
	}
	return a.State
}

func (e *teamsEnv) kept(watches ...string) []string {
	e.t.Helper()
	kept, err := e.st.KeepTeamsReplies(e.ctx, e.mid, watches, e.now)
	e.must(err)
	return kept
}

func TestTeamsReplyOncePerNoticeAndThread(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.want(e.claimReply(e.reply("c0", "1", "r1", "m1")), "denied:no_permission")
		e.must(e.st.AllowTeamsReplies(e.ctx, e.replies("w1"), e.now))
		e.want(e.claimReply(e.reply("c1", "2", "r1", "m1", "m2")), "go")
		e.want(e.claimReply(e.reply("c1", "2", "r1", "m1", "m2")), "denied:answered") // the same id allows nothing more
		e.want(e.claimReply(e.reply("c2", "2", "r1", "m3")), "denied:answered")       // the thread had its reply
		e.want(e.claimReply(e.reply("c3", "2", "r2", "m4")), "go")                    // another thread
		e.want(e.claimReply(e.reply("c4", "4", "r1", "m1", "m2")), "denied:answered") // the messages were answered
		e.want(e.claimReply(e.reply("c5", "5", "r1", "m2", "m5")), "go")

		// What did not go out frees its messages, what may have gone out does not.
		for _, unsent := range []bool{false, true} {
			if found, err := e.st.ReportTeamsReply(e.ctx, e.mid, "c3", unsent); err != nil || !found {
				t.Fatalf("report: %v %v", found, err)
			}
			want := "denied:answered"
			if unsent {
				want = "go"
			}
			e.want(e.claimReply(e.reply("c6", "2", "r2", "m4")), want)
		}
		if found, err := e.st.ReportTeamsReply(e.ctx, "someone else", "c1", true); err != nil || found {
			t.Fatalf("another member's report: %v %v", found, err)
		}

		// Allowed again, the watch keeps what it answered.
		e.must(e.st.AllowTeamsReplies(e.ctx, e.replies("w1"), e.now))
		e.want(e.claimReply(e.reply("c7", "7", "r1", "m1")), "denied:answered")
	})
}

func TestTeamsReplyOutsideItsPermission(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.must(e.st.AllowTeamsReplies(e.ctx, e.replies("w1"), e.now))
		for want, change := range map[string]func(c *TeamsReplyClaim){
			"denied:destination":   func(c *TeamsReplyClaim) { c.ChannelID = "other" },
			"denied:no_permission": func(c *TeamsReplyClaim) { c.Session = "s2" },
		} {
			c := e.reply("c1", "1", "r1", "m1")
			change(&c)
			e.want(e.claimReply(c), want)
		}
		e.want(e.claimReply(e.reply("c1", "1", "r1", "m1")), "go")
		e.now = e.now.Add(7 * 24 * time.Hour)
		e.want(e.claimReply(e.reply("c2", "2", "r1", "m2")), "denied:expired")
		if kept := e.kept("w1"); len(kept) != 0 {
			t.Errorf("kept %v past its end", kept)
		}

		p := e.replies("w2")
		p.EndsAt = e.now.Add(32 * 24 * time.Hour).Unix()
		if e.st.AllowTeamsReplies(e.ctx, p, e.now) == nil {
			t.Error("a permission longer than any watch")
		}
	})
}

func TestTeamsRepliesEnd(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		allow := func() {
			t.Helper()
			e.app("app", "teams_post,teams_unattended")
			p := e.replies("w1")
			p.EndsAt = e.now.Add(7 * 24 * time.Hour).Unix()
			e.must(e.st.AllowTeamsReplies(e.ctx, p, e.now))
		}
		for name, end := range map[string]func(){
			"the watch ended":   func() { e.kept("w9") },
			"disconnected":      func() { e.must(e.st.DropTeamsPermissions(e.ctx, e.mid, "", TeamsRunDisconnected)) },
			"another account":   func() { e.must(e.st.DropTeamsPermissions(e.ctx, e.mid, "acct2", TeamsRunDisconnected)) },
			"switched off":      func() { e.app("app", "teams_post"); e.app("app", "teams_post,teams_unattended") },
			"another app":       func() { e.app("app2", "teams_post,teams_unattended"); e.app("app", "teams_post,teams_unattended") },
			"the app removed":   func() { e.must(e.st.DeleteTenantGitOAuth(e.ctx, e.tenant, "teams")) },
			"restored a backup": func() { _, err := e.st.SuspendAllTeamsPermissions(e.ctx, TeamsSuspendedRestored, e.now); e.must(err) },
			"another account claims": func() {
				c := e.reply("c1", "1", "r1", "m1")
				c.AccountID = "acct2"
				e.want(e.claimReply(c), "denied:account")
			},
		} {
			allow()
			if kept := e.kept("w1", "w2"); !slices.Equal(kept, []string{"w1"}) {
				t.Fatalf("%s: kept %v before it", name, kept)
			}
			end()
			if kept := e.kept("w1", "w2"); len(kept) != 0 {
				t.Errorf("%s: kept %v", name, kept)
			}
		}
		allow()
		e.must(e.st.DropTeamsPermissions(e.ctx, e.mid, "acct", TeamsRunDisconnected))
		e.app("app", "teams_post,teams_unattended")
		if kept := e.kept("w1"); len(kept) != 1 {
			t.Error("the same account and app ended it")
		}
		e.app("app", "teams_post")
		if err := e.st.AllowTeamsReplies(e.ctx, e.replies("w1"), e.now); err != ErrTeamsNotAllowed {
			t.Errorf("allowed while the tenant does not: %v", err)
		}
	})
}

func TestTeamsReplyConcurrent(t *testing.T) {
	eachTeamsDialect(t, func(e *teamsEnv) {
		e.must(e.st.AllowTeamsReplies(e.ctx, e.replies("w1"), e.now))
		var wg sync.WaitGroup
		got := make([]string, 6)
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a, err := e.st.ClaimTeamsReply(e.ctx, e.reply("c"+string(rune('0'+i)), "1", "r1", "m1"), e.now)
				if err != nil {
					got[i] = err.Error()
					return
				}
				got[i] = a.State
			}()
		}
		wg.Wait()
		n := 0
		for _, s := range got {
			if s == TeamsClaimGo {
				n++
			} else if s != TeamsClaimDenied {
				t.Errorf("claim: %s", s)
			}
		}
		if n != 1 {
			t.Errorf("%d replies allowed: %v", n, got)
		}
	})
}
