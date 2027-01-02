package main

import (
	"bytes"
	"context"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestNotificationStoreMembershipSeenAndDedup(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	tenant, _ := st.EnsureDefaultTenant(context.Background())
	id, _ := st.UpsertIdentity(context.Background(), "notice@example.com", "notice", "")
	m, _ := st.EnsureMembership(context.Background(), id.ID, tenant.ID, "member")
	n := store.Notification{EventID: "evt-1", MembershipID: m.ID, Kind: "answer-ready", TargetType: "session", TargetID: "s1", Payload: "{}", CreatedAt: store.NowTS()}
	if err := st.InsertNotification(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertNotification(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListNotifications(context.Background(), m.ID, "", 50)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	if count, _ := st.CountUnseenNotifications(context.Background(), m.ID, ""); count != 1 {
		t.Fatalf("unseen=%d", count)
	}
	if err := st.MarkNotificationsSeen(context.Background(), m.ID, []string{"evt-1"}, store.NowTS()); err != nil {
		t.Fatal(err)
	}
	if count, _ := st.CountUnseenNotifications(context.Background(), m.ID, ""); count != 0 {
		t.Fatalf("unseen after mark=%d", count)
	}
}

func TestUsageNotificationStateRoundTrip(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	tenant, _ := st.EnsureDefaultTenant(context.Background())
	id, _ := st.UpsertIdentity(context.Background(), "usage@example.com", "usage", "")
	m, _ := st.EnsureMembership(context.Background(), id.ID, tenant.ID, "member")
	want := store.UsageNotificationState{MembershipID: m.ID, Source: "claude", WindowKey: "5h", ResetsAt: "2026-07-13T12:00:00Z", Armed: 1}
	if err := st.PutUsageNotificationState(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.GetUsageNotificationState(context.Background(), m.ID, "claude", "5h")
	if err != nil || !ok || got != want {
		t.Fatalf("got=%+v ok=%v err=%v", got, ok, err)
	}
}

func TestUsageObservationCreatesOneResetNotification(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	tenant, _ := st.EnsureDefaultTenant(context.Background())
	id, _ := st.UpsertIdentity(context.Background(), "reset@example.com", "reset", "")
	m, _ := st.EnsureMembership(context.Background(), id.ID, tenant.ID, "member")
	a := notificationAPI{store: st}
	post := func(body string) {
		r := httptest.NewRequest("POST", "/api/notifications/usage-observations", bytes.NewBufferString(body))
		w := httptest.NewRecorder()
		a.observeUsage(w, r, store.Identity{}, store.MembershipView{MembershipID: m.ID})
		if w.Code != 204 {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
	post(`{"source":"claude","windows":[{"windowKey":"5h","percent":95,"resetsAt":"2026-07-13T12:00:00Z"}]}`)
	post(`{"source":"claude","windows":[{"windowKey":"5h","percent":2,"resetsAt":"2026-07-13T17:00:00Z"}]}`)
	post(`{"source":"claude","windows":[{"windowKey":"5h","percent":2,"resetsAt":"2026-07-13T17:00:00Z"}]}`)
	rows, err := st.ListNotifications(context.Background(), m.ID, "", 50)
	if err != nil || len(rows) != 1 || rows[0].Kind != "usage-reset" {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
}

func TestAgentNotificationRowNamespacesTheEventID(t *testing.T) {
	in := agentNotification{ID: "usage:M1:claude:5h:2026-01-01T00:00:00Z", Kind: "answer-ready", SessionName: "s1", SessionKind: "claude"}
	n := agentNotificationRow(in, "M2")
	if n.EventID != "agent:"+in.ID || n.MembershipID != "M2" || n.TargetID != "s1" {
		t.Fatalf("row = %+v", n)
	}
	// An id the Control Plane builds for another member can never equal a prefixed Agent id.
	for _, cp := range []string{"usage:M1:claude:5h:x", "sched-failed-S-x", "start-deadline:W:L", "agent-silent-stop:W:L"} {
		if agentNotificationRow(agentNotification{ID: cp}, "M2").EventID == cp {
			t.Errorf("agent id %q stored unprefixed", cp)
		}
	}
}

// A row's origin reaches the Console, and each group's unread count covers rows the list cuts off.
func TestListNotificationsByGroup(t *testing.T) {
	st, err := openMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, _ := st.EnsureDefaultTenant(ctx)
	id, _ := st.UpsertIdentity(ctx, "group@example.com", "group", "")
	m, _ := st.EnsureMembership(ctx, id.ID, tenant.ID, "member")
	add := func(id, root string, child bool, project string) {
		n := store.Notification{EventID: id, MembershipID: m.ID, Kind: "answer-ready", Payload: "{}", CreatedAt: store.NowTS(),
			OriginRoot: root, OriginChild: child, OriginProject: project}
		if err := st.InsertNotification(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	add("a", "assistant", false, "")
	add("p", "project", true, "Fleet")
	for i := range 60 {
		add("o"+strconv.Itoa(i), "", false, "")
	}
	counts, err := st.CountUnseenNotificationsByOrigin(ctx, m.ID, "")
	if err != nil || counts["project"] != 1 || counts["assistant"] != 1 || counts["own"] != 60 {
		t.Fatalf("%v %v", counts, err)
	}
	rows, err := st.ListNotifications(ctx, m.ID, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]notificationDTO{}
	for _, n := range rows {
		got[n.EventID] = notificationToDTO(n)
	}
	if p := got["p"]; p.OriginRoot != "project" || !p.OriginChild || p.OriginProject != "Fleet" {
		t.Errorf("%+v", p)
	}
	if o := got["o0"]; o.OriginRoot != "" || o.OriginChild {
		t.Errorf("%+v", o)
	}
	// A busy group does not push another's rows out of the list, an older Agent's Assistant message is
	// the Assistant's, and a group's list holds its newest rows and its unseen ones however old.
	n := store.Notification{EventID: "old", MembershipID: m.ID, Kind: "assistant-message", Payload: "{}", CreatedAt: store.NowTS()}
	if err := st.InsertNotification(ctx, n); err != nil {
		t.Fatal(err)
	}
	var newest []string
	for i := 10; i < 60; i++ {
		newest = append(newest, "o"+strconv.Itoa(i))
	}
	if err := st.MarkNotificationsSeen(ctx, m.ID, newest, store.NowTS()); err != nil {
		t.Fatal(err)
	}
	byGroup, err := st.ListNotificationsByGroup(ctx, m.ID, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for i, n := range byGroup {
		has[n.EventID] = true
		if i > 0 && byGroup[i-1].Seq < n.Seq {
			t.Fatal("not newest first")
		}
	}
	// a, p, old, the 50 newest ordinary rows (all seen) and the 10 older unseen ones.
	if len(byGroup) != 63 || !has["a"] || !has["p"] || !has["old"] || !has["o0"] || !has["o10"] || !has["o59"] {
		t.Fatalf("%d %v", len(byGroup), has)
	}
	// 50 old unread rows do not hide a newer one that was read on arrival.
	for i := range 50 {
		add("q"+strconv.Itoa(i), "project", false, "Fleet")
	}
	add("done", "project", true, "Fleet")
	if err := st.MarkNotificationsSeen(ctx, m.ID, []string{"done"}, store.NowTS()); err != nil {
		t.Fatal(err)
	}
	byGroup, err = st.ListNotificationsByGroup(ctx, m.ID, "", 50)
	if err != nil || byGroup[0].EventID != "done" {
		t.Fatalf("%v %v", byGroup[0].EventID, err)
	}
}
