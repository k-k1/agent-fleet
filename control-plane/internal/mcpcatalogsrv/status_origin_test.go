package mcpcatalogsrv

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
)

// changingCatalog is a fakeCatalog that also reads changes.json: next is the publication it
// answers, nextErr what it fails with.
type changingCatalog struct {
	*fakeCatalog
	calls   atomic.Int32
	next    mcpcatalog.OriginChanges
	nextErr error
}

func (c *changingCatalog) Changes(context.Context) (mcpcatalog.OriginChanges, error) {
	c.calls.Add(1)
	return c.next, c.nextErr
}

// pub is the n-th publication, an hour apart and all before the fake mcporigin's own
// (verdictAt), as a lookup made after a list is not older than it.
func pub(n int) time.Time {
	return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Hour)
}

// list is publication n compared with n-1, naming names.
func list(n int, names ...string) mcpcatalog.OriginChanges {
	ch := mcpcatalog.OriginChanges{GeneratedAt: pub(n), Compared: true, PreviousGeneratedAt: pub(n - 1),
		Names: map[string]struct{}{}}
	for _, s := range names {
		ch.Names[s] = struct{}{}
	}
	return ch
}

// memoRig is a status rig whose catalog reads changes.json, with the one definition added and
// checked once on publication 0 (the first list: nothing to follow, so the memo starts there).
func memoRig(t *testing.T) (*statusRig, *changingCatalog) {
	t.Helper()
	fake := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, official(), notionURL))
	cc := &changingCatalog{fakeCatalog: fake, next: mcpcatalog.OriginChanges{GeneratedAt: pub(0), Names: map[string]struct{}{}}}
	rg := newStatusRig(t, fake)
	rg.chk.cat = cc
	rg.add()
	rg.check()
	if fake.lookupCalls.Load() != 1 || cc.calls.Load() != 1 {
		t.Fatalf("first check: lookups %d, changes reads %d", fake.lookupCalls.Load(), cc.calls.Load())
	}
	return rg, cc
}

// nextDay moves the clock a day and checks, with cc answering publication list.
func (rg *statusRig) nextDay(cc *changingCatalog, list mcpcatalog.OriginChanges, err error) {
	rg.t.Helper()
	rg.clock = rg.clock.Add(statusCheckEvery)
	cc.next, cc.nextErr = list, err
	rg.check()
}

// A name changes.json does not list keeps its lookup: the day's check reads the Registry and
// not mcporigin, and shows what it showed. A name it lists is read again.
func TestStatusMemoSkipsAnUnchangedName(t *testing.T) {
	rg, cc := memoRig(t)
	before := rg.ask()[0]

	rg.nextDay(cc, list(1), nil)
	if got := cc.lookupCalls.Load(); got != 1 {
		t.Fatalf("lookups after an unchanged day = %d, want the first one only", got)
	}
	if got := cc.versionCalls.Load(); got != 2 {
		t.Fatalf("the Registry's version was read %d times, want a read each day", got)
	}
	after := rg.ask()[0]
	if after.State != refChecked || after.CheckedAt == nil || !after.CheckedAt.Equal(rg.clock) {
		t.Fatalf("the second check is not recorded: %+v", after)
	}
	before.CheckedAt, after.CheckedAt, before.StatusAt, after.StatusAt = nil, nil, nil, nil
	if before.Badge == nil || after.Badge == nil || !reflect.DeepEqual(before.Badge, after.Badge) || before.Issuer != after.Issuer ||
		before.Remote == nil || after.Remote == nil || !reflect.DeepEqual(before.Remote, after.Remote) {
		t.Errorf("a reused lookup shows another answer:\nbefore %+v\nafter  %+v", before, after)
	}

	rg.nextDay(cc, list(2, notionName), nil)
	if got := cc.lookupCalls.Load(); got != 2 {
		t.Fatalf("lookups after the name was listed = %d, want 2", got)
	}
	rg.nextDay(cc, list(3, "some.other/name"), nil)
	if got := cc.lookupCalls.Load(); got != 2 {
		t.Fatalf("lookups after another name was listed = %d, want 2", got)
	}
}

// Any list that cannot be shown to follow the last, or to be whole, drops what is held: every
// name is read, as before the memo.
func TestStatusMemoFallsBackOnAGap(t *testing.T) {
	skipped := list(2) // previous is publication 1, which this process never handled
	notCompared := list(1)
	notCompared.Compared = false
	omitted := list(1)
	omitted.RowsOmitted = true
	noPrevious := list(1)
	noPrevious.PreviousGeneratedAt = time.Time{}
	older := list(1)
	older.GeneratedAt, older.PreviousGeneratedAt = pub(0).Add(-time.Hour), pub(0).Add(-2*time.Hour)
	for name, c := range map[string]struct {
		ch  mcpcatalog.OriginChanges
		err error
	}{
		"previous is not the last handled": {ch: func() mcpcatalog.OriginChanges {
			x := list(1)
			x.PreviousGeneratedAt = pub(0).Add(-time.Minute)
			return x
		}()},
		"a publication missed":  {ch: skipped},
		"not compared":          {ch: notCompared},
		"rows omitted":          {ch: omitted},
		"no previous":           {ch: noPrevious},
		"an older publication":  {ch: older},
		"changes.json is gone":  {err: mcpcatalog.ErrNotFound},
		"changes.json unusable": {err: mcpcatalog.ErrMalformed},
		"changes.json too big":  {err: mcpcatalog.ErrTooLarge},
		"transport failure":     {err: errors.New("connection reset")},
	} {
		rg, cc := memoRig(t)
		rg.nextDay(cc, c.ch, c.err)
		if got := cc.lookupCalls.Load(); got != 2 {
			t.Errorf("%s: lookups = %d, want a full read (2)", name, got)
		}
		if r := rg.ask()[0]; r.State != refChecked || r.Badge == nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// After a gap the memo starts again from that publication, and the next list that follows it
// is trusted: one bad day costs one day of full reads.
func TestStatusMemoStartsAgainAfterAGap(t *testing.T) {
	rg, cc := memoRig(t)
	rg.nextDay(cc, list(5), nil) // publications 1 to 4 were never seen: a gap, memo restarts at 5
	if got := cc.lookupCalls.Load(); got != 2 {
		t.Fatalf("lookups after the gap = %d, want 2", got)
	}
	rg.nextDay(cc, list(6), nil)
	if got := cc.lookupCalls.Load(); got != 2 {
		t.Fatalf("lookups on the day after the gap = %d, want the lookup of the gap's day kept", got)
	}
}

// A failed read of changes.json drops the memo, and the one after it cannot follow what was lost.
func TestStatusMemoDoesNotSpanAFailedRead(t *testing.T) {
	rg, cc := memoRig(t)
	rg.nextDay(cc, mcpcatalog.OriginChanges{}, errors.New("down"))
	if got := cc.lookupCalls.Load(); got != 2 {
		t.Fatalf("lookups = %d, want 2", got)
	}
	// The list that would have followed publication 0 follows nothing the memo holds now.
	rg.nextDay(cc, list(1), nil)
	if got := cc.lookupCalls.Load(); got != 3 {
		t.Fatalf("lookups = %d, want 3: the memo was dropped, so this list starts a new run", got)
	}
	rg.nextDay(cc, list(2), nil)
	if got := cc.lookupCalls.Load(); got != 3 {
		t.Fatalf("lookups = %d, want 3", got)
	}
}

// changes.json does not report the issuer or the facts, so a lookup is not reused for ever.
func TestStatusMemoLookupExpires(t *testing.T) {
	rg, cc := memoRig(t)
	days := int(statusMemoMaxAge / statusCheckEvery)
	for d := 1; d < days; d++ {
		rg.nextDay(cc, list(d), nil)
	}
	if got := cc.lookupCalls.Load(); got != 1 {
		t.Fatalf("lookups before the age bound = %d, want 1", got)
	}
	rg.nextDay(cc, list(days), nil)
	if got := cc.lookupCalls.Load(); got != 2 {
		t.Fatalf("lookups at the age bound = %d, want 2", got)
	}
}

// changes.json is read when a day's reads begin and at most every statusChangesEvery, and not at
// all when no row is due.
func TestStatusChangesReadOnlyWhenDueAndNotOften(t *testing.T) {
	fake := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, official(), notionURL))
	cc := &changingCatalog{fakeCatalog: fake, next: mcpcatalog.OriginChanges{GeneratedAt: pub(0)}}
	rg := newStatusRig(t, fake)
	rg.chk.cat = cc
	rg.check()
	if cc.calls.Load() != 0 {
		t.Fatal("changes.json was read with nothing to check")
	}
	rg.add()
	rg.check()
	if cc.calls.Load() != 1 {
		t.Fatalf("reads = %d, want 1", cc.calls.Load())
	}
	rg.clock = rg.clock.Add(statusCheckEvery)
	rg.check()
	if cc.calls.Load() != 2 {
		t.Fatalf("reads = %d, want 2", cc.calls.Load())
	}
}

// A list read is not repeated within statusChangesEvery, however many ticks come.
func TestStatusChangesIsNotReadWithinTheInterval(t *testing.T) {
	var m originMemo
	src := &changingCatalog{fakeCatalog: &fakeCatalog{}, next: mcpcatalog.OriginChanges{GeneratedAt: pub(0)}}
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	m.refresh(context.Background(), src, now)
	m.refresh(context.Background(), src, now.Add(statusChangesEvery-time.Minute))
	if src.calls.Load() != 1 {
		t.Fatalf("reads = %d, want 1", src.calls.Load())
	}
	m.refresh(context.Background(), src, now.Add(statusChangesEvery))
	if src.calls.Load() != 2 {
		t.Fatalf("reads = %d, want 2", src.calls.Load())
	}
}

// A failed read is tried again after statusChangesRetry, not after a day.
func TestStatusChangesRetriesSoonAfterAFailure(t *testing.T) {
	var m originMemo
	src := &changingCatalog{fakeCatalog: &fakeCatalog{}, nextErr: errors.New("down")}
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	m.refresh(context.Background(), src, now)
	m.refresh(context.Background(), src, now.Add(statusChangesRetry-time.Minute))
	if src.calls.Load() != 1 {
		t.Fatalf("reads = %d, want 1", src.calls.Load())
	}
	m.refresh(context.Background(), src, now.Add(statusChangesRetry))
	if src.calls.Load() != 2 {
		t.Fatalf("reads = %d, want 2", src.calls.Load())
	}
}

// A catalog that cannot read changes.json is read in full, as before.
func TestStatusWithoutAChangeSourceReadsEveryDay(t *testing.T) {
	fake := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, official(), notionURL))
	rg := newStatusRig(t, fake)
	rg.add()
	for d := 0; d < 3; d++ {
		rg.check()
		rg.clock = rg.clock.Add(statusCheckEvery)
	}
	if got := fake.lookupCalls.Load(); got != 3 {
		t.Fatalf("lookups = %d, want one a day", got)
	}
}

func lookupOf(name, version string, at time.Time) *mcpcatalog.OriginLookup {
	return &mcpcatalog.OriginLookup{Info: mcpcatalog.OriginInfo{GeneratedAt: at},
		Entry: mcpcatalog.OriginEntry{Name: name, Version: version}}
}

func startedMemo(t *testing.T) *originMemo {
	t.Helper()
	m := &originMemo{}
	m.apply(mcpcatalog.OriginChanges{GeneratedAt: pub(0), Names: map[string]struct{}{}})
	return m
}

// mcporigin judges the latest version, and a version-only change is not in changes.json (measured
// on the live file: every changed row changes a tier, a relativeTo, an unconfirmedBy or a
// warningBy), so a kept lookup of another version than the Registry's latest is not used.
func TestOriginMemoGetsOnlyTheLatestVersion(t *testing.T) {
	m := startedMemo(t)
	now := pub(1)
	m.put(m.begin(), "a/b", lookupOf("a/b", "1.0.0", pub(0)), now)
	if lk, ok := m.get("a/b", "1.0.0", now); !ok || lk == nil || lk.Entry.Version != "1.0.0" {
		t.Fatalf("same version: %v %v", lk, ok)
	}
	for _, latest := range []string{"2.0.0", ""} {
		if _, ok := m.get("a/b", latest, now); ok {
			t.Errorf("a lookup of 1.0.0 answered for the latest %q", latest)
		}
	}
}

// A name mcporigin has no entry for is asked about again each day: a 404 has no publication
// time, so a stale one could not be told from a true one.
func TestStatusMemoDoesNotKeepAnAbsentName(t *testing.T) {
	rg, cc := memoRig(t)
	delete(cc.origin, notionName)
	rg.nextDay(cc, list(1, notionName), nil) // read again, and it is not there
	rg.nextDay(cc, list(2), nil)
	rg.nextDay(cc, list(3), nil)
	if got := cc.lookupCalls.Load(); got != 4 {
		t.Fatalf("lookups = %d, want one a day for a name that is absent", got)
	}
}

// The Registry's latest moved to another version and mcporigin's tier did not change, so the list
// does not name it: the kept lookup is of the old version and is read again, whether versions/latest
// answers the new version or nothing.
func TestStatusMemoReadsAgainWhenTheLatestVersionMoved(t *testing.T) {
	for name, latestAnswer := range map[string]string{"latest moved": "2.0.0", "latest not found": "9.9.9"} {
		rg, cc := memoRig(t)
		old := cc.servers[notionName+"@1.0.0"]
		old.IsLatest = false
		cc.servers[notionName+"@1.0.0"] = old
		next := old
		next.Version, next.IsLatest = "2.0.0", true
		cc.servers[notionName+"@2.0.0"] = next
		cc.latest = map[string]string{notionName: latestAnswer}
		rg.nextDay(cc, list(1), nil)
		if got := cc.lookupCalls.Load(); got != 2 {
			t.Errorf("%s: lookups = %d, want 2", name, got)
		}
	}
}

// Another registry than the official one is not judged by mcporigin, so changes.json is not read
// for it.
func TestStatusChangesNotReadForAnotherRegistry(t *testing.T) {
	fake := fresh(latestOnly("1.0.0", mcpcatalog.StatusActive, official(), notionURL))
	fake.registry = "https://registry.example.com"
	cc := &changingCatalog{fakeCatalog: fake, next: mcpcatalog.OriginChanges{GeneratedAt: pub(0)}}
	rg := newStatusRig(t, fake)
	rg.chk.cat = cc
	rg.add()
	rg.check()
	if cc.calls.Load() != 0 {
		t.Fatalf("changes.json was read %d times for another registry", cc.calls.Load())
	}
}

// A lookup sent before a list was handled may have been answered before the publication the list
// describes; it is not stored, or a name that list names would keep its old answer.
func TestOriginMemoDropsALookupFromBeforeTheLastList(t *testing.T) {
	m := startedMemo(t)
	epoch := m.begin()
	m.apply(list(1))
	// Its answer is dated after the publication, so only the epoch tells it from a good one.
	m.put(epoch, "a/b", lookupOf("a/b", "1.0.0", pub(5)), pub(1))
	if _, ok := m.get("a/b", "1.0.0", pub(1)); ok {
		t.Fatal("a lookup begun before the list was stored")
	}
	// The same lookup begun after it is.
	m.put(m.begin(), "a/b", lookupOf("a/b", "1.0.0", pub(1)), pub(1))
	if _, ok := m.get("a/b", "1.0.0", pub(1)); !ok {
		t.Fatal("a lookup begun after the list was not stored")
	}
}

func TestOriginMemoDropsALookupOlderThanThePublication(t *testing.T) {
	m := startedMemo(t)
	m.apply(list(1))
	m.put(m.begin(), "a/b", lookupOf("a/b", "1.0.0", pub(0)), pub(1))
	if _, ok := m.get("a/b", "1.0.0", pub(1)); ok {
		t.Fatal("a lookup answered from before the last publication was stored")
	}
}

func TestOriginMemoKeepsNothingWithoutARun(t *testing.T) {
	var m originMemo
	m.put(m.begin(), "a/b", lookupOf("a/b", "1.0.0", pub(0)), pub(1))
	if _, ok := m.get("a/b", "1.0.0", pub(1)); ok {
		t.Fatal("stored before any list was handled")
	}
	m.apply(list(1)) // a list that follows nothing: the run starts here
	m.put(m.begin(), "a/b", lookupOf("a/b", "1.0.0", pub(1)), pub(1))
	m.drop(time.Time{})
	if _, ok := m.get("a/b", "1.0.0", pub(1)); ok {
		t.Fatal("kept after the run ended")
	}
	m.put(m.begin(), "a/b", lookupOf("a/b", "1.0.0", pub(1)), pub(1))
	if _, ok := m.get("a/b", "1.0.0", pub(1)); ok {
		t.Fatal("stored with no run")
	}
}

func TestOriginMemoBounds(t *testing.T) {
	m := startedMemo(t)
	// An entry that no longer fits does not leave the older one of the name behind.
	m.put(m.begin(), "a/big", lookupOf("a/big", "0.9.0", pub(0)), pub(1))
	if _, ok := m.get("a/big", "0.9.0", pub(1)); !ok {
		t.Fatal("setup: the small entry was not stored")
	}
	grown := lookupOf("a/big", "1.0.0", pub(0))
	grown.Entry.Status = mcpcatalog.RegistryStatus(strings.Repeat("x", statusMemoEntryBytes))
	m.put(m.begin(), "a/big", grown, pub(1))
	if _, ok := m.get("a/big", "0.9.0", pub(1)); ok || m.bytes != 0 {
		t.Fatalf("the older entry stayed: bytes %d", m.bytes)
	}
	big := lookupOf("a/big", "1.0.0", pub(0))
	big.Entry.Status = mcpcatalog.RegistryStatus(strings.Repeat("x", statusMemoEntryBytes))
	m.put(m.begin(), "a/big", big, pub(1))
	if _, ok := m.get("a/big", "1.0.0", pub(1)); ok {
		t.Fatal("an entry over its bound was stored")
	}

	// The total is bounded too: fill it, and the next entry is read each day instead.
	small := lookupOf("a/n", "1.0.0", pub(0))
	small.Entry.Status = mcpcatalog.RegistryStatus(strings.Repeat("x", statusMemoEntryBytes/2))
	stored := 0
	for i := 0; i < statusMemoBytes/(statusMemoEntryBytes/2)+8; i++ {
		name := "a/n" + strings.Repeat("x", i%7) + string(rune('A'+i%26)) + string(rune('a'+i/26%26)) + string(rune('a'+i/676%26))
		m.put(m.begin(), name, small, pub(1))
		if _, ok := m.get(name, "1.0.0", pub(1)); ok {
			stored++
		}
	}
	if m.bytes > statusMemoBytes || stored == 0 {
		t.Fatalf("bytes %d (bound %d), stored %d", m.bytes, statusMemoBytes, stored)
	}
	if got := len(m.entries); got != stored {
		t.Fatalf("entries %d, stored %d", got, stored)
	}
}

// A list's names are dropped from the memo as the list is handled, and the bytes with them.
func TestOriginMemoRemovesTheNamedAndCountsBytes(t *testing.T) {
	m := startedMemo(t)
	for _, n := range []string{"a/one", "a/two"} {
		m.put(m.begin(), n, lookupOf(n, "1.0.0", pub(0)), pub(1))
	}
	if m.bytes == 0 || len(m.entries) != 2 {
		t.Fatalf("bytes %d entries %d", m.bytes, len(m.entries))
	}
	m.apply(list(1, "a/one", "not/held"))
	if _, ok := m.get("a/one", "1.0.0", pub(1)); ok {
		t.Fatal("a named entry stayed")
	}
	if _, ok := m.get("a/two", "1.0.0", pub(1)); !ok {
		t.Fatal("an unnamed entry went")
	}
	m.apply(list(2, "a/two"))
	if m.bytes != 0 || len(m.entries) != 0 {
		t.Fatalf("bytes %d entries %d after both were named", m.bytes, len(m.entries))
	}
}

// The same publication read twice is not a gap.
func TestOriginMemoSamePublicationAgain(t *testing.T) {
	m := startedMemo(t)
	m.put(m.begin(), "a/b", lookupOf("a/b", "1.0.0", pub(0)), pub(0))
	m.apply(mcpcatalog.OriginChanges{GeneratedAt: pub(0), Names: map[string]struct{}{}})
	if _, ok := m.get("a/b", "1.0.0", pub(0)); !ok {
		t.Fatal("reading the same publication twice dropped the memo")
	}
}
