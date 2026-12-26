package branchpr

import (
	"testing"
	"time"
)

// heldPR is a cache holding one full snapshot of o/r#7, read at t0, under its branch key and its
// number key, with every field a detail read lacks filled in.
func heldPR() (*Cache, time.Time) {
	t0 := time.Now().Add(-time.Minute)
	c := New(func() (string, error) { return "", nil })
	pr := &PR{
		Number: 7, State: "open", Title: "old", URL: "https://example.test/7", Checks: "pending", ChecksPending: true,
		Mergeable: "CONFLICTING", Conflict: true, ReviewDecision: "APPROVED", Head: "abc1234def", Closes: []string{"o/r#2"},
		FailingChecks: []Check{{Name: "lint"}}, NodeID: "N7", ChecksDigest: "dg", ClosedAt: "c",
		ChecksCount: ChecksCount{Total: 3, Failed: 1, Pending: 1, Complete: true}, UnresolvedThreads: 2,
		ObservedAt: t0,
	}
	c.entries[Key{Repo: "o/r", Branch: "feat"}] = &entry{pr: pr, fetched: t0, direct: t0}
	c.entries[Key{Repo: "o/r", Number: 7}] = &entry{pr: pr, fetched: t0, direct: t0}
	return c, t0
}

var chipKey = Key{Repo: "o/r", Branch: "feat"}

func shown(c *Cache) *PR {
	return c.Display(map[Key]*PR{chipKey: c.entries[chipKey].pr})[chipKey]
}

func TestNoteReadShowsTheReadOverTheSnapshotAndTouchesNoEntry(t *testing.T) {
	c, t0 := heldPR()
	held := c.entries[chipKey].pr
	at := t0.Add(30 * time.Second)
	if !c.NoteRead("O/R", 7, Read{At: at, State: "open", Draft: true, Title: "new", Head: "ABC1234DEF",
		ChecksRead: true, Checks: "success", MergeableRead: true, Mergeable: "MERGEABLE"}) {
		t.Fatal("a newer read was not kept")
	}
	got := shown(c)
	if got == held || !got.Draft || got.Title != "new" || got.Checks != "success" || got.ChecksPending || got.Conflict {
		t.Errorf("displayed %+v", got)
	}
	// What a notice is made from is the snapshot, exactly as the full read left it.
	if cur := c.entries[chipKey].pr; cur != held || held.Title != "old" || held.Checks != "pending" || !held.Conflict || held.State != "open" {
		t.Errorf("an entry changed: %+v", cur)
	}
	for k, e := range c.entries {
		if e.pr != held || !e.fetched.Equal(t0) || !e.direct.Equal(t0) {
			t.Errorf("%+v: pr %p fetched %v direct %v; a panel read must not move an entry", k, e.pr, e.fetched, e.direct)
		}
	}
	if got.ReviewDecision != "APPROVED" || len(got.FailingChecks) != 1 || got.ChecksDigest != "dg" || got.ClosedAt != "c" || got.Mergeable != "CONFLICTING" {
		t.Errorf("a field the read lacks changed: %+v", got)
	}
	if !got.ObservedAt.Equal(t0) {
		t.Errorf("ObservedAt = %v, want the full read's %v", got.ObservedAt, t0)
	}
}

func TestNoteReadIgnoresAnOlderReadAndAMissingPR(t *testing.T) {
	c, t0 := heldPR()
	if !c.NoteRead("o/r", 7, Read{At: t0.Add(10 * time.Second), State: "open", Title: "second"}) {
		t.Fatal("not kept")
	}
	for _, at := range []time.Time{t0.Add(5 * time.Second), t0.Add(10 * time.Second)} {
		if c.NoteRead("o/r", 7, Read{At: at, State: "closed", Title: "x"}) {
			t.Errorf("a read sent at %v replaced a read sent at +10s", at)
		}
	}
	if got := shown(c); got.Title != "second" || got.State != "open" {
		t.Errorf("displayed %+v", got)
	}
	if c.NoteRead("o/r", 8, Read{At: time.Now(), State: "open"}) || c.NoteRead("o/other", 7, Read{At: time.Now(), State: "open"}) {
		t.Error("a PR with no entry was kept")
	}
}

// A panel read sent before the snapshot says less than it: the snapshot wins at display too.
func TestDisplayPrefersASnapshotReadAfterThePanel(t *testing.T) {
	c, t0 := heldPR()
	c.NoteRead("o/r", 7, Read{At: t0.Add(-time.Second), State: "closed", Title: "panel"})
	if got := shown(c); got.State != "open" || got.Title != "old" {
		t.Errorf("an older panel read was shown: %+v", got)
	}
	c.NoteRead("o/r", 7, Read{At: t0.Add(time.Second), State: "closed", Title: "panel"})
	if got := shown(c); got.State != "closed" {
		t.Errorf("a newer panel read was not shown: %+v", got)
	}
	c.entries[chipKey].pr = &PR{Number: 7, State: "open", Title: "full", ObservedAt: t0.Add(time.Minute)}
	if got := shown(c); got.State != "open" || got.Title != "full" {
		t.Errorf("a full read after the panel was covered by it: %+v", got)
	}
}

func TestDisplayHonoursWhatWasActuallyRead(t *testing.T) {
	c, t0 := heldPR()
	c.NoteRead("o/r", 7, Read{At: t0.Add(time.Second), State: "open", Head: "abc1234def", Title: "t"})
	if got := shown(c); got.Checks != "pending" || !got.ChecksPending || !got.Conflict {
		t.Errorf("an unread CI / mergeability was shown: %+v", got)
	}
	c.NoteRead("o/r", 7, Read{At: t0.Add(2 * time.Second), State: "open", Head: "abc1234def", MergeableRead: true, Mergeable: "MERGEABLE"})
	if got := shown(c); got.Conflict || got.Checks != "pending" {
		t.Errorf("mergeability only: %+v", got)
	}
	// A real "no CI" answer is shown: it is not the same as not having read.
	c.NoteRead("o/r", 7, Read{At: t0.Add(3 * time.Second), State: "open", Head: "abc1234def", ChecksRead: true})
	if got := shown(c); got.Checks != "" || got.ChecksPending {
		t.Errorf("a read with no checks: %+v", got)
	}
}

// A panel read that found every pending check held for approval makes the chip say so; the next
// read replaces it, and a result that is not pending never carries it.
func TestDisplayShowsChecksHeldForApprovalOnlyWhilePending(t *testing.T) {
	c, t0 := heldPR()
	read := func(i int, r Read) *PR {
		r.At, r.State, r.Head, r.ChecksRead = t0.Add(time.Duration(i)*time.Second), "open", "abc1234def", true
		c.NoteRead("o/r", 7, r)
		return shown(c)
	}
	if got := read(1, Read{Checks: "pending", ChecksPending: true, ChecksHeld: true}); got.Checks != "pending" || !got.AwaitingApproval {
		t.Errorf("held read: %+v", got)
	}
	if got := read(2, Read{Checks: "pending", ChecksPending: true}); got.AwaitingApproval {
		t.Errorf("a later read with a run going kept the wait: %+v", got)
	}
	if got := read(3, Read{Checks: "success", ChecksHeld: true}); got.AwaitingApproval {
		t.Errorf("a result that is not pending showed a wait: %+v", got)
	}
	// A newer panel read that did not read CI replaces the held one: the chip falls back to the
	// list's answer, which cannot tell a held workflow from a running one.
	read(4, Read{Checks: "pending", ChecksPending: true, ChecksHeld: true})
	c.NoteRead("o/r", 7, Read{At: t0.Add(5 * time.Second), State: "open", Head: "abc1234def", Title: "t"})
	if got := shown(c); got.AwaitingApproval || got.Checks != "pending" {
		t.Errorf("an unread CI kept the wait: %+v", got)
	}
}

// CI and conflict belong to a commit: they are shown only when both sides name the same one.
func TestDisplayWithholdsChecksOfAnotherOrUnknownHeadAndOfAClosedPR(t *testing.T) {
	c, t0 := heldPR()
	for _, head := range []string{"ffff", ""} {
		c.NoteRead("o/r", 7, Read{At: t0.Add(time.Second), State: "open", Head: head, ChecksRead: true, Checks: "success",
			MergeableRead: true, Mergeable: "MERGEABLE"})
		if got := shown(c); got.Checks != "pending" || !got.Conflict {
			t.Errorf("head %q: another commit's result was shown: %+v", head, got)
		}
		t0 = t0.Add(time.Second)
	}
	c.entries[chipKey].pr.Head = ""
	c.NoteRead("o/r", 7, Read{At: t0.Add(time.Minute), State: "open", Head: "abc", ChecksRead: true, Checks: "success"})
	if got := shown(c); got.Checks != "pending" {
		t.Errorf("a snapshot with no head took a result: %+v", got)
	}
	c.entries[chipKey].pr.Head = "abc1234def"
	c.NoteRead("o/r", 7, Read{At: t0.Add(2 * time.Minute), State: "merged", Draft: true, Head: "abc1234def", ChecksRead: true, Checks: "success"})
	if got := shown(c); got.State != "merged" || got.Draft || got.Checks != "pending" {
		t.Errorf("a merged PR: %+v", got)
	}
}

func TestNoteReadSerialisesWithTheCache(t *testing.T) {
	c, t0 := heldPR()
	done := make(chan struct{})
	go func() {
		for i := 0; i < 200; i++ {
			c.NoteRead("o/r", 7, Read{At: t0.Add(time.Duration(i+1) * time.Millisecond), State: "open", Title: "t"})
		}
		close(done)
	}()
	for i := 0; i < 200; i++ {
		shown(c)
		c.Lookup([]Key{chipKey}, time.Now())
	}
	<-done
}

// A full read sent before the panel's but answered after it still lands: the panel read is not
// an entry, so it cannot make the full read look older than what the cache holds.
func TestAFullReadSentBeforeAPanelReadStillLands(t *testing.T) {
	c, t0 := heldPR()
	t1, t2 := t0.Add(time.Second), t0.Add(2*time.Second)
	c.NoteRead("o/r", 7, Read{At: t2, State: "open", Title: "panel"})
	full := &PR{Number: 7, State: "open", Title: "full", Head: "new5678", Checks: "success", ReviewDecision: "APPROVED"}
	c.mu.Lock()
	c.storeLocked(Key{Repo: "o/r", Number: 7}, c.entries[Key{Repo: "o/r", Number: 7}], full, t1)
	c.mu.Unlock()
	if got := c.entries[chipKey].pr; got != full || got.Head != "new5678" {
		t.Fatalf("the full read sent at t1 was dropped: %+v", got)
	}
	if got := shown(c); got.Title != "panel" || got.Head != "new5678" {
		t.Errorf("displayed %+v", got)
	}
}

// What a link records of a panel read is only whether every pending check is held, and only while
// the read is newer than the snapshot and both name one head. A snapshot that calls the checks
// none or green (a held workflow makes no check run) does not stop it, as it does not stop the chip.
func TestHeldReadAnswersOnlyForANewerHeldReadOfTheSameHead(t *testing.T) {
	c, t0 := heldPR()
	snap := c.entries[chipKey].pr
	held := Read{At: t0.Add(time.Second), State: "open", Head: "ABC1234DEF", ChecksRead: true, Checks: "pending", ChecksPending: true, ChecksHeld: true}
	if _, ok := c.HeldRead("o/r", snap); ok {
		t.Fatal("answered with no panel read")
	}
	c.NoteRead("o/r", 7, held)
	if at, ok := c.HeldRead("O/R", snap); !ok || !at.Equal(held.At) {
		t.Fatalf("HeldRead = %v, %v, want the read's time", at, ok)
	}
	for _, checks := range []string{"", "success"} {
		cc, _ := heldPR()
		p := *cc.entries[chipKey].pr
		p.Checks, p.ChecksPending = checks, false
		cc.NoteRead("o/r", 7, held)
		if _, ok := cc.HeldRead("o/r", &p); !ok {
			t.Errorf("a snapshot with checks %q hid the held read", checks)
		}
	}
	for name, mod := range map[string]func(*Read, *PR){
		"running, not held":    func(r *Read, _ *PR) { r.ChecksHeld = false },
		"another head":         func(r *Read, _ *PR) { r.Head = "fff0000" },
		"checks not read":      func(r *Read, _ *PR) { r.ChecksRead = false },
		"read settled":         func(r *Read, _ *PR) { r.Checks = "success" },
		"snapshot is newer":    func(r *Read, p *PR) { p.ObservedAt = r.At.Add(time.Second) },
		"snapshot is not open": func(_ *Read, p *PR) { p.State = "merged" },
	} {
		cc, _ := heldPR()
		p, r := *cc.entries[chipKey].pr, held
		mod(&r, &p)
		cc.NoteRead("o/r", 7, r)
		if _, ok := cc.HeldRead("o/r", &p); ok {
			t.Errorf("%s: answered held", name)
		}
	}
}

// The panel's state comes without a commit, and the snapshot's commit can be one from before a force
// push: put together they would call unmerged work merged.
func TestDisplayMergedNamesNoCommit(t *testing.T) {
	c, t0 := heldPR()
	c.NoteRead("o/r", 7, Read{At: t0.Add(time.Second), State: "merged", Title: "new"})
	if got := shown(c); got.State != "merged" || got.Head != "" {
		t.Fatalf("%s at %q", got.State, got.Head)
	}
}

func TestAnswered(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		e    entry
		hold time.Time
		want bool
	}{
		"never read":              {entry{}, time.Time{}, false},
		"none, just read":         {entry{fetched: now.Add(-time.Minute), tried: now.Add(-time.Minute)}, time.Time{}, true},
		"none, due again":         {entry{fetched: now.Add(-11 * time.Minute), tried: now.Add(-11 * time.Minute)}, time.Time{}, true},
		"none, failed since":      {entry{fetched: now.Add(-11 * time.Minute), tried: now.Add(-time.Minute)}, time.Time{}, false},
		"none, held off since":    {entry{fetched: now.Add(-11 * time.Minute)}, now.Add(time.Minute), false},
		"fresh, others held off":  {entry{fetched: now.Add(-time.Minute)}, now.Add(time.Minute), true},
		"open, failed since":      {entry{pr: &PR{State: "open"}, fetched: now.Add(-5 * time.Minute), tried: now.Add(-time.Minute)}, time.Time{}, false},
		"nobody asked for a time": {entry{fetched: now.Add(-21 * time.Minute)}, time.Time{}, false},
	} {
		c := New(func() (string, error) { return "", nil })
		c.entries[chipKey], c.holdUntil = &tc.e, tc.hold
		if got := c.Answered(chipKey, now); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A number's entry starts with the answer another key holds, whose own reads may be failing.
func TestATakenOverAnswerIsNotFresh(t *testing.T) {
	c, _ := heldPR()
	number, now := Key{Repo: "o/r", Number: 7}, time.Now()
	if !c.Fresh(number, now) {
		t.Fatal("a read of its own")
	}
	delete(c.entries, number)
	c.holdUntil = now.Add(time.Minute) // no read starts
	if c.Lookup([]Key{number}, now)[number] == nil {
		t.Fatal("nothing was taken over")
	}
	if c.Fresh(number, now) {
		t.Fatal("counts as a read of its own")
	}
	if c.Fresh(chipKey, now.Add(openTTL)) {
		t.Fatal("fresh although a read is due")
	}
}
