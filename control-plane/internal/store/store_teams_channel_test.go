package store

import (
	"context"
	"errors"
	"testing"
)

func TestTeamsChannelStore(t *testing.T) { limitBoardStores(t, teamsChannelStoreCase) }

func teamsChannelStoreCase(t *testing.T, st *SQL) {
	ctx := context.Background()
	tn, ms := limitMembers(t, st, "ann", "bob")
	ann, bob := ms[0].ID, ms[1].ID
	refs := []TeamsChannelRef{{"t1", "c1"}}
	watch := func(who string, now int64) TeamsChannel {
		t.Helper()
		got, err := st.WatchTeamsChannels(ctx, who, tn.ID, "app", refs, now, now+100, now+50, 5)
		if err != nil || len(got) != 1 {
			t.Fatalf("watch: %v %v", got, err)
		}
		return got[0]
	}
	if _, err := st.WatchTeamsChannels(ctx, ann, tn.ID, "app", refs, 1000, 1100, 1050, 0); !errors.Is(err, ErrWatchLimit) {
		t.Fatalf("over the limit: %v", err)
	}
	c := watch(ann, 1000)
	if c.MakerID != ann || c.LeaseUntil != 1050 {
		t.Fatalf("the first watcher is not the maker: %+v", c)
	}
	if b := watch(bob, 1010); b.ID != c.ID || b.MakerID != ann {
		t.Fatalf("the second watcher does not share the first one's channel: %+v", b)
	}
	if ok, err := st.HoldTeamsChannel(ctx, c.ID, bob, "s-bob", 1010, 2000); ok || err != nil {
		t.Fatalf("a member who is not the maker recorded a subscription: %v %v", ok, err)
	}
	if ok, err := st.HoldTeamsChannel(ctx, c.ID, ann, "s1", 1010, 2000); !ok || err != nil {
		t.Fatalf("the maker could not record: %v %v", ok, err)
	}
	// Before it renews, the maker takes the time it needs. Neither that nor a late answer shortens it.
	for _, h := range []struct {
		sub  string
		till int64
	}{{"", 2000}, {"s1", 1500}} {
		if ok, err := st.HoldTeamsChannel(ctx, c.ID, ann, h.sub, 1020, h.till); !ok || err != nil {
			t.Fatalf("hold %v: %v %v", h, ok, err)
		}
		if g, _, _ := st.GetTeamsChannel(ctx, c.ID); g.SubscriptionID != "s1" || g.LeaseUntil != 2000 {
			t.Fatalf("hold %v left %+v", h, g)
		}
	}
	if b := watch(bob, 1990); b.MakerID != ann || b.SubscriptionID != "s1" {
		t.Fatalf("a live lease was taken over: %+v", b)
	}
	// The lease ran out: whoever asks next takes over, and what the last maker had is forgotten.
	if b := watch(bob, 2000); b.MakerID != bob || b.SubscriptionID != "" || b.LeaseUntil != 2050 || b.Generation == c.Generation {
		t.Fatalf("nobody took over a lapsed lease: %+v", b)
	}
	if ok, _ := st.HoldTeamsChannel(ctx, c.ID, ann, "s1", 2001, 3000); ok {
		t.Fatal("the former maker renewed after another took over")
	}
	// A maker who gives up is passed over for a while, and another is not.
	if ok, err := st.LeaveTeamsChannel(ctx, c.ID, bob, 2500); !ok || err != nil {
		t.Fatalf("leave: %v %v", ok, err)
	}
	if b := watch(bob, 2010); b.LeaseUntil != 0 {
		t.Fatalf("a maker who gave up was asked again at once: %+v", b)
	}
	if a := watch(ann, 2011); a.MakerID != ann || a.LeaseUntil != 2061 {
		t.Fatalf("another member did not take over: %+v", a)
	}
	// Only the subscription that was removed ends the lease.
	if ok, _ := st.HoldTeamsChannel(ctx, c.ID, ann, "s2", 2012, 3000); !ok {
		t.Fatal("hold")
	}
	for sub, want := range map[string]int64{"s1": 3000, "": 3000} {
		if err := st.LapseTeamsChannel(ctx, c.ID, sub); err != nil {
			t.Fatal(err)
		}
		if g, _, _ := st.GetTeamsChannel(ctx, c.ID); g.LeaseUntil != want {
			t.Fatalf("%q ended the lease of s2", sub)
		}
	}
	if err := st.LapseTeamsChannel(ctx, c.ID, "s2"); err != nil {
		t.Fatal(err)
	}
	if g, _, _ := st.GetTeamsChannel(ctx, c.ID); g.LeaseUntil != 0 {
		t.Fatal("a removed subscription kept its lease")
	} else if g.Seq != 2 {
		t.Fatalf("two subscriptions were made and the count is %d", g.Seq)
	}
	live, _, _ := st.GetTeamsChannel(ctx, c.ID)
	for i, want := range []int64{5, 8} {
		if got, ok, err := st.RaiseTeamsChannel(ctx, c.ID, live.Generation, 3); err != nil || !ok || got != want {
			t.Fatalf("raise %d = %d %v %v", i, got, ok, err)
		}
	}
	if _, ok, err := st.RaiseTeamsChannel(ctx, c.ID, live.Generation-1, 3); ok || err != nil {
		t.Fatalf("an ended generation raised the count: %v %v", ok, err)
	}
	// Running workspaces of the tenant with a registration that has not run out.
	for i, state := range []string{"running", "stopped"} {
		if err := st.CreateWorkspace(ctx, Workspace{ID: NewID(), TenantID: tn.ID, MembershipID: ms[i].ID, ContainerName: "c" + state,
			Network: "n", DataDir: "d" + state, AgentPort: "1", AgentToken: "t", State: state, CreatedAt: NowTS()}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := st.TeamsChannelTargets(ctx, c.ID, 2050, 10); err != nil || len(got) != 1 || got[0].MembershipID != ann {
		t.Fatalf("targets = %v %v, want the running workspace only", got, err)
	}
	if got, _ := st.TeamsChannelTargets(ctx, c.ID, 2111, 10); len(got) != 0 {
		t.Fatalf("a registration that ran out is a target: %v", got)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE membership SET status='inactive' WHERE id=?`, ann); err != nil {
		t.Fatal(err)
	}
	if got, err := st.TeamsChannelTargets(ctx, c.ID, 2050, 10); err != nil || len(got) != 0 {
		t.Fatalf("a deactivated member is a target: %v %v", got, err)
	}
	// Another app of the tenant has a subscription of its own.
	if o, err := st.WatchTeamsChannels(ctx, bob, tn.ID, "app2", refs, 2060, 2160, 2110, 5); err != nil || o[0].ID == c.ID {
		t.Fatalf("two apps share a channel row: %v %v", o, err)
	}
	// The last watcher gone, the row goes, but not while a subscription may still report.
	if _, err := st.HoldTeamsChannel(ctx, c.ID, ann, "s3", 0, 0); err != nil {
		t.Fatal(err)
	}
	a := watch(ann, 2600)
	none := func(now int64) bool {
		if _, err := st.WatchTeamsChannels(ctx, ann, tn.ID, "", nil, now, now, now, 5); err != nil {
			t.Fatal(err)
		}
		_, ok, err := st.GetTeamsChannel(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		return !ok
	}
	if none(2601) {
		t.Fatal("the row went while its lease was live")
	}
	if !none(2650) {
		t.Fatal("the row of a channel nobody watches stayed")
	}
}
