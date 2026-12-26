package memosrv

import (
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestMemoRunLimitGatesStartsAfterDecrease(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		_, other := e.autoQueue("app", "other", nil, 2)
		now := time.Now()
		e.autoTick(now)
		e.autoTick(now)
		runs := e.liveDeliveries(other)
		if len(runs) != 2 {
			t.Fatalf("started %d runs, want 2", len(runs))
		}
		q := e.queueWith("app", "next", map[string]any{"enabled": true})
		m := e.pending("app", "next", "next")
		limit := 1
		if _, err := e.st.PutUserLimitWithMemoRunLimit(t.Context(), e.members["a"], store.UserQuota{}, &limit); err != nil {
			t.Fatal(err)
		}
		list := decode[QueuesWire](t, e.do("a", "GET", "/api/memo-queues", nil))
		if list.OpenRuns != 2 || list.RunLimit != 1 {
			t.Fatalf("lowered capacity = %d / %d, want 2 / 1", list.OpenRuns, list.RunLimit)
		}
		found := false
		for _, queue := range list.Queues {
			if queue.CategoryID != q {
				continue
			}
			found = true
			for _, w := range []*Waiting{queue.Waiting, queue.FireBlock} {
				if w == nil || w.Reason != waitNoPlace || w.Detail == nil || w.Detail.By != "member" || w.Detail.RunLimit != 1 {
					t.Fatalf("waiting or fire block: %+v", w)
				}
			}
		}
		if !found {
			t.Fatalf("queue %s missing from the list", q)
		}
		for i, d := range runs {
			for _, suffix := range []string{"/fire", "/fire/" + m.ID} {
				rec := e.do("a", "POST", "/api/memo-queues/"+q+suffix, nil)
				got := decode[struct {
					errResp
					RunLimit int `json:"runLimit"`
				}](t, rec)
				if rec.Code != http.StatusConflict || got.Error.Code != errCodeMemoQueueMemberLimit || got.RunLimit != 1 {
					t.Fatalf("capacity refusal (%s): %d %s", suffix, rec.Code, rec.Body.String())
				}
			}
			e.autoTick(now)
			if len(e.liveDeliveries(other)) != 2-i || len(e.liveDeliveries(q)) != 0 {
				t.Fatal("lower limit retired an existing run or allowed a new one too soon")
			}
			rec := e.do("a", "POST", "/api/memo-queues/"+other+"/deliveries/"+d.ID+"/end", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("end delivery: %d %s", rec.Code, rec.Body.String())
			}
		}
		e.autoTick(now)
		if got := e.liveDeliveries(q); len(got) != 1 || !got[0].Auto || !sameIDs(got[0].MessageIDs, m.ID) {
			t.Fatalf("after capacity returned, want one automatic run of %s, got %+v", m.ID, got)
		}
	})
}

func TestMemoRunLimitGatesPrerequisiteWake(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		now := time.Now()
		agent, _, _, _ := e.prChain("clean", now.Add(-time.Minute))
		other := e.queueWith("app", "other", nil)
		e.pending("app", "other", "occupies a slot")
		d := e.fired(other)
		e.runner().Send(t.Context(), e.delivery(d.ID))
		if got := e.delivery(d.ID); got.State != store.DeliveryOpen {
			t.Fatalf("blocking delivery is %s, want open", got.State)
		}
		e.setRuntime(agent, "stopped")
		limit := 1
		if _, err := e.st.PutUserLimitWithMemoRunLimit(t.Context(), e.members["a"], store.UserQuota{}, &limit); err != nil {
			t.Fatal(err)
		}
		e.autoTick(now)
		if n := e.prWakes(now.Add(-time.Hour)); n != 0 {
			t.Fatalf("recorded %d prerequisite wakes while there was no free slot", n)
		}
		limit = 2
		if _, err := e.st.PutUserLimitWithMemoRunLimit(t.Context(), e.members["a"], store.UserQuota{}, &limit); err != nil {
			t.Fatal(err)
		}
		e.autoTick(now)
		if n := e.prWakes(now.Add(-time.Hour)); n != 1 {
			t.Fatalf("recorded %d prerequisite wakes after a slot was available, want 1", n)
		}
	})
}
