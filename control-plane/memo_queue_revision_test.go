package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// A settings PUT names the settings its form was opened on (#4920).
func TestMemoQueuePutRevision(t *testing.T) {
	eachMemoDialect(t, func(t *testing.T, e *memoEnv) {
		cat := e.category("repo-a", "issues")
		put := func(revision string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			body["revision"] = revision
			return e.do("a", "PUT", "/api/memo-queues/"+cat, body)
		}
		refused := func(what string, r *httptest.ResponseRecorder, status int, code string) {
			t.Helper()
			if r.Code != status || decode[errResp](t, r).Error.Code != code {
				t.Fatalf("%s: %d %s, want %d %s", what, r.Code, r.Body.String(), status, code)
			}
		}
		stored := func() store.MemoQueue {
			t.Helper()
			q, _ := e.queueOf(cat)
			return q
		}
		// RawMessage: the test client adds no revision to it.
		refused("no revision", e.do("a", "PUT", "/api/memo-queues/"+cat, json.RawMessage(`{"instruction":"x"}`)),
			http.StatusBadRequest, errCodeMemoQueueRevisionRequired)
		refused("a revision of settings that do not exist", put("0123", map[string]any{"instruction": "x"}),
			http.StatusConflict, errCodeMemoQueueSettingsStale)
		if n := e.count("memo_queue"); n != 0 {
			t.Fatalf("a refused PUT wrote %d row(s)", n)
		}

		r := put("", map[string]any{"instruction": "first"})
		first := decode[memoQueueDTO](t, r)
		if r.Code != http.StatusOK || first.Revision == "" || first.Revision != e.queueRevision("a", cat) {
			t.Fatalf("create: %d %+v, list says %q", r.Code, first, e.queueRevision("a", cat))
		}
		// A form opened while the category had no settings does not replace the ones made since.
		refused("a form of a new queue", put("", map[string]any{"instruction": "other"}), http.StatusConflict, errCodeMemoQueueSettingsStale)

		// The state the Control Plane writes by itself is no settings change.
		if err := e.st.MemoTx(context.Background(), stored().MembershipID, func(tx store.MemoTxOps) error {
			_, err := tx.PauseQueue(cat, store.DeliveryTS(time.Now()), "failures")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !stored().Paused || e.queueRevision("a", cat) != first.Revision {
			t.Fatalf("a pause moved the revision: %+v", stored())
		}

		second := decode[memoQueueDTO](t, put(first.Revision, map[string]any{"instruction": "second", "batch": 3}))
		if second.Instruction != "second" || second.Revision == first.Revision || second.Revision != e.queueRevision("a", cat) {
			t.Fatalf("save: %+v", second)
		}
		refused("a form of the first settings", put(first.Revision, map[string]any{"instruction": "late"}), http.StatusConflict, errCodeMemoQueueSettingsStale)
		if q := stored(); q.Instruction != "second" || q.Batch != 3 {
			t.Fatalf("a refused save wrote %+v", q)
		}

		// Nor does an open form bring back settings that were removed.
		if r := e.do("a", "DELETE", "/api/memo-queues/"+cat, nil); r.Code != http.StatusNoContent {
			t.Fatalf("delete: %d", r.Code)
		}
		refused("a form of removed settings", put(second.Revision, map[string]any{"instruction": "late"}), http.StatusConflict, errCodeMemoQueueSettingsStale)
		if n := e.count("memo_queue"); n != 0 {
			t.Fatalf("a refused PUT brought %d row(s) back", n)
		}
	})
}

// A proxy gives up on an approval, the Console reads the settings again, and that read is served
// before the approval commits: the form opened from it must not put the old values back.
func TestMemoQueuePutAfterARefreshThatOvertookTheApproval(t *testing.T) {
	e, _, id := approveEnv(t)
	_, out := e.repoSettings(id)
	overtaken := e.queueDTO(id)
	if rec := e.approve(id, approveBody(out)); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body.String())
	}
	form := func(revision string) map[string]any {
		return map[string]any{"instruction": "edited", "spendCapUsd": 60, "maxActive": 2, "model": "claude-opus-5-5",
			"enabled": true, "acceptOwnSessions": true, "revision": revision}
	}
	rec := e.do("a", "PUT", "/api/memo-queues/"+id, form(overtaken.Revision))
	if rec.Code != http.StatusConflict || decode[errResp](t, rec).Error.Code != errCodeMemoQueueSettingsStale {
		t.Fatalf("save of the stale form: %d %s", rec.Code, rec.Body.String())
	}
	if q, _ := e.queueOf(id); q.SpendCapUSD != 30 || q.MaxActive != 3 || q.Batch != 2 || q.Instruction != "implement it" || q.RepoCommit != testCommit {
		t.Fatalf("the approval did not survive: %+v", q)
	}
	if rec := e.do("a", "PUT", "/api/memo-queues/"+id, form(e.queueDTO(id).Revision)); rec.Code != http.StatusOK {
		t.Fatalf("save from the settings read again: %d %s", rec.Code, rec.Body.String())
	}
}

// The other order: the save reaches the settings first, and the approval that is still running
// was taken from a difference that no longer holds.
func TestMemoQueuePutBeforeTheApprovalCommits(t *testing.T) {
	e, _, id := approveEnv(t)
	_, out := e.repoSettings(id)
	if rec := e.do("a", "PUT", "/api/memo-queues/"+id, map[string]any{"instruction": "edited", "spendCapUsd": 50,
		"revision": e.queueDTO(id).Revision}); rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.approve(id, approveBody(out)); rec.Code != http.StatusConflict || decode[errResp](t, rec).Error.Code != errCodeMemoQueueRepoStale {
		t.Fatalf("approve after the save: %d %s", rec.Code, rec.Body.String())
	}
	if q, _ := e.queueOf(id); q.SpendCapUSD != 50 || q.Instruction != "edited" {
		t.Fatalf("saved %+v", q)
	}
}

// The list leaves out a tidy destination whose settings are gone, and the row still names it: the
// form opened from that list is not an old one.
func TestMemoQueuePutRevisionWithARemovedTidyDestination(t *testing.T) {
	eachMemoDialect(t, func(t *testing.T, e *memoEnv) {
		dest, cat := e.category("repo-a", "later"), e.category("repo-a", "issues")
		e.queue(dest)
		if r := e.do("a", "PUT", "/api/memo-queues/"+cat, map[string]any{"instruction": "x", "spendCapUsd": 0.1, "tidy": true,
			"tidyDestinations": []string{dest}}); r.Code != http.StatusOK {
			t.Fatalf("put: %d %s", r.Code, r.Body.String())
		}
		if r := e.do("a", "DELETE", "/api/memo-queues/"+dest, nil); r.Code != http.StatusNoContent {
			t.Fatalf("delete: %d", r.Code)
		}
		list := decode[memoQueuesWire](t, e.do("a", "GET", "/api/memo-queues", nil)).Queues
		if q, _ := e.queueOf(cat); len(list) != 1 || len(list[0].TidyDestinations) != 0 || len(q.TidyDestinations) != 1 {
			t.Fatalf("list %+v, row %+v", list, q)
		}
		if r := e.do("a", "PUT", "/api/memo-queues/"+cat, map[string]any{"instruction": "y", "spendCapUsd": 0.1, "tidy": true,
			"tidyDestinations": list[0].TidyDestinations, "revision": list[0].Revision}); r.Code != http.StatusOK {
			t.Fatalf("save from the list: %d %s", r.Code, r.Body.String())
		}
	})
}

// Asking the Agent about the model leaves the transaction, and the settings may change meanwhile:
// the transaction that runs after the answer compares the revision again.
func TestMemoQueuePutRevisionMovesDuringTheModelCheck(t *testing.T) {
	eachDeliveryDialect(t, func(t *testing.T, e *deliveryEnv) {
		c := e.useModelCheck("")
		id := e.queueWith("app", "impl", nil)
		old := e.queueRevision("a", id)
		other := 0
		c.mu.Lock()
		c.onAsk = func() {
			other = e.do("a", "PUT", "/api/memo-queues/"+id, map[string]any{"instruction": "from another tab", "revision": old}).Code
		}
		c.mu.Unlock()
		rec := e.do("a", "PUT", "/api/memo-queues/"+id, map[string]any{"instruction": "late", "agentKind": "codex", "model": "gpt-9", "revision": old})
		if other != http.StatusOK {
			t.Fatalf("the other tab's save: %d", other)
		}
		if rec.Code != http.StatusConflict || deliveryErrCode(t, rec) != errCodeMemoQueueSettingsStale {
			t.Fatalf("save after the model check: %d %s", rec.Code, rec.Body.String())
		}
		if q := e.queueRow(id); q.Instruction != "from another tab" || q.AgentKind != "claude" {
			t.Fatalf("saved %+v", q)
		}
	})
}
