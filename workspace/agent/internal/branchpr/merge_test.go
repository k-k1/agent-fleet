package branchpr

import (
	"testing"
	"time"
)

// heldPR is a cache holding one full snapshot of o/r#7, read at t0, under its branch key and its
// number key, with every field a detail read lacks filled in.
func heldPR(bitbucket bool) (*Cache, time.Time) {
	t0 := time.Now().Add(-time.Minute)
	c := New(func() (string, error) { return "", nil })
	if bitbucket {
		c = NewBitbucket(func() (string, error) { return "", nil })
	}
	pr := &PR{
		Number: 7, State: "open", Title: "old", URL: "https://example.test/7", Checks: "pending", ChecksPending: true,
		Mergeable: "UNKNOWN", ReviewDecision: "APPROVED", Head: "abc1234def", Closes: []string{"o/r#2"},
		FailingChecks: []Check{{Name: "lint"}}, NodeID: "N7", ChecksDigest: "dg", ClosedAt: "c",
		ChecksCount: ChecksCount{Total: 3, Failed: 1, Pending: 1, Complete: true}, UnresolvedThreads: 2,
		ObservedAt: t0,
	}
	c.entries[Key{Repo: "o/r", Branch: "feat"}] = &entry{pr: pr, fetched: t0, direct: t0}
	c.entries[Key{Repo: "o/r", Number: 7}] = &entry{pr: pr, fetched: t0, direct: t0}
	return c, t0
}

func newest(c *Cache) *PR {
	p, _ := c.newestLocked("o/r", 7, time.Time{})
	return p
}

func TestMergeReadUpdatesOnlyWhatTheReadSays(t *testing.T) {
	c, t0 := heldPR(false)
	held := newest(c)
	at := t0.Add(30 * time.Second)
	ok := c.MergeRead("O/R", 7, Read{At: at, State: "open", Draft: true, Title: "new", Head: "ABC1234DEF",
		ChecksRead: true, Checks: "success", MergeableRead: true, Mergeable: "CONFLICTING"})
	if !ok {
		t.Fatal("a newer read changed nothing")
	}
	got := newest(c)
	if got == held {
		t.Fatal("the held snapshot was mutated in place; Lookup callers hold that pointer")
	}
	if held.Title != "old" || held.Checks != "pending" {
		t.Errorf("the old snapshot changed: %+v", held)
	}
	if got.State != "open" || !got.Draft || got.Title != "new" || got.Checks != "success" || got.ChecksPending ||
		got.Mergeable != "CONFLICTING" || !got.Conflict || !got.ObservedAt.Equal(at) {
		t.Errorf("merged fields wrong: %+v", got)
	}
	if got.ReviewDecision != "APPROVED" || got.Head != "abc1234def" || len(got.Closes) != 1 || len(got.FailingChecks) != 1 ||
		got.NodeID != "N7" || got.ChecksDigest != "dg" || got.ClosedAt != "c" || got.ChecksCount.Total != 3 ||
		got.UnresolvedThreads != 2 || got.URL != held.URL {
		t.Errorf("a field the read lacks was dropped: %+v", got)
	}
	for k, e := range c.entries {
		if e.pr != got || !e.fetched.Equal(at) {
			t.Errorf("%+v holds %+v at %v, want the merged snapshot at %v", k, e.pr, e.fetched, at)
		}
		if !e.direct.Equal(t0) {
			t.Errorf("%+v: direct moved to %v; the panel's read is not a read of the key", k, e.direct)
		}
	}
}

func TestMergeReadIgnoresAnOlderReadAndAMissingPR(t *testing.T) {
	c, t0 := heldPR(false)
	held := newest(c)
	for _, at := range []time.Time{t0.Add(-time.Second), t0} {
		if c.MergeRead("o/r", 7, Read{At: at, State: "closed", Title: "x"}) || newest(c) != held {
			t.Errorf("a read sent at %v (snapshot at %v) changed the cache", at, t0)
		}
	}
	if c.MergeRead("o/r", 8, Read{At: time.Now(), State: "open"}) || len(c.entries) != 2 {
		t.Error("a PR with no entry gained one")
	}
	if c.MergeRead("o/other", 7, Read{At: time.Now(), State: "open"}) {
		t.Error("another repository's PR number 7 was merged")
	}
}

func TestMergeReadHonoursWhatWasActuallyRead(t *testing.T) {
	c, t0 := heldPR(false)
	c.MergeRead("o/r", 7, Read{At: t0.Add(time.Second), State: "open", Title: "t"})
	if got := newest(c); got.Checks != "pending" || !got.ChecksPending || got.Mergeable != "UNKNOWN" {
		t.Errorf("an unread CI / mergeability was written: %+v", got)
	}
	c.MergeRead("o/r", 7, Read{At: t0.Add(2 * time.Second), State: "open", MergeableRead: true, Mergeable: "MERGEABLE"})
	if got := newest(c); got.Mergeable != "MERGEABLE" || got.Conflict || got.Checks != "pending" {
		t.Errorf("mergeability only: %+v", got)
	}
	// A real "no CI" answer is written: it is not the same as not having read.
	c.MergeRead("o/r", 7, Read{At: t0.Add(3 * time.Second), State: "open", ChecksRead: true})
	if got := newest(c); got.Checks != "" || got.ChecksPending {
		t.Errorf("a read with no checks: %+v", got)
	}
}

func TestMergeReadLeavesChecksOfAnotherHeadAndAClosedPR(t *testing.T) {
	c, t0 := heldPR(false)
	c.MergeRead("o/r", 7, Read{At: t0.Add(time.Second), State: "open", Head: "ffff", ChecksRead: true, Checks: "success",
		MergeableRead: true, Mergeable: "MERGEABLE"})
	if got := newest(c); got.Checks != "pending" || got.Mergeable != "UNKNOWN" {
		t.Errorf("another head's result sits under this head: %+v", got)
	}
	c.MergeRead("o/r", 7, Read{At: t0.Add(2 * time.Second), State: "merged", Draft: true, ChecksRead: true, Checks: "success"})
	got := newest(c)
	if got.State != "merged" || got.Draft || got.Checks != "pending" || got.ClosedAt != "c" {
		t.Errorf("a merged PR: %+v", got)
	}
}

// Bitbucket's completed-checks notice is versioned head+digest; a merge cannot recompute the
// digest, so a settled verdict stays with the next full read and only "running" is merged.
func TestMergeReadLeavesASettledBitbucketVerdictToTheRefresh(t *testing.T) {
	c, t0 := heldPR(true)
	c.MergeRead("o/r", 7, Read{At: t0.Add(time.Second), State: "open", ChecksRead: true, Checks: "success"})
	if got := newest(c); got.Checks != "pending" || !got.ChecksPending || got.ChecksDigest != "dg" {
		t.Errorf("a settled verdict was merged on Bitbucket: %+v", got)
	}
	c.MergeRead("o/r", 7, Read{At: t0.Add(2 * time.Second), State: "open", ChecksRead: true, Checks: "pending", ChecksPending: true})
	if got := newest(c); got.Checks != "pending" || !got.ChecksPending {
		t.Errorf("running not merged: %+v", got)
	}
}

func TestMergeReadSerialisesWithTheCache(t *testing.T) {
	c, t0 := heldPR(false)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 200; i++ {
			c.MergeRead("o/r", 7, Read{At: t0.Add(time.Duration(i+1) * time.Millisecond), State: "open", Title: "t"})
		}
		close(done)
	}()
	for i := 0; i < 200; i++ {
		c.Lookup([]Key{{Repo: "o/r", Branch: "feat"}}, time.Now())
	}
	<-done
}
