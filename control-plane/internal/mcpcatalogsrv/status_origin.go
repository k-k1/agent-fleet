package mcpcatalogsrv

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
)

// The daily check's reads of mcporigin. Each row's check looks its name up, though most names
// have not changed since the day before. mcporigin's changes.json lists the names whose remotes
// were added, removed or changed against the previous publication, so a name it does not list
// keeps the lookup the checker already holds, and the check does not ask again. The Registry's
// reads stay as they are: only mcporigin's has such a list.
//
// What is kept is the answer of an earlier read of this process, never something rebuilt from
// the stored snapshot, so a hit and a miss give the checker the same lookup. Nothing is kept
// across a restart, and on any doubt the memo is dropped and every name is read, as before.
const (
	// statusChangesEvery is how often changes.json is read: it is published daily, and a day
	// that was missed is a gap anyway. statusChangesRetry is the wait after a read that failed.
	statusChangesEvery = 6 * time.Hour
	statusChangesRetry = 30 * time.Minute
	// statusMemoMaxAge is the longest a lookup is reused. changes.json reports a tier, a
	// relativeTo, an unconfirmedBy and a warningBy, not the issuer's host or the facts the
	// Console shows, so a lookup is read again after this long whatever the list says.
	statusMemoMaxAge = 7 * 24 * time.Hour
	// statusMemoBytes bounds the memo by the JSON size of what it holds; statusMemoEntryBytes
	// bounds one entry, so a name with a very long answer is read every day, as before.
	statusMemoBytes      = 16 << 20
	statusMemoEntryBytes = 64 << 10
)

// changeSource is what a Catalog offers when it can read mcporigin's changes.json
// (*mcpcatalog.OriginClient through sources). A Catalog without it is read in full.
type changeSource interface {
	Changes(ctx context.Context) (mcpcatalog.OriginChanges, error)
}

// originMemo holds the lookups the checker may reuse. kept is the generatedAt of the last
// changes.json handled: while it is set, every list since the oldest entry was handled in
// order, and each removed the names it named. The zero value is an empty memo that keeps nothing.
type originMemo struct {
	mu sync.Mutex
	// kept is zero when there is no unbroken run of lists to rely on; nothing is stored then.
	kept time.Time
	// epoch counts the times kept moved or the memo was dropped. A lookup started in an earlier
	// one is not stored: it may have been answered before the publication the list describes.
	epoch   uint64
	readAt  time.Time
	entries map[string]memoEntry
	bytes   int
}

type memoEntry struct {
	// lk is nil for a name mcporigin had no entry for.
	lk   *mcpcatalog.OriginLookup
	at   time.Time
	size int
}

// refresh reads changes.json when it is due and applies it. A failed read drops the memo: the
// next list can no longer be shown to follow the one before it.
func (m *originMemo) refresh(ctx context.Context, src changeSource, now time.Time) {
	m.mu.Lock()
	if !m.readAt.IsZero() && now.Sub(m.readAt) < statusChangesEvery {
		m.mu.Unlock()
		return
	}
	m.readAt = now
	m.mu.Unlock()
	ch, err := src.Changes(ctx)
	if err != nil {
		log.Printf("mcp catalog status: mcporigin changes.json: %v; every name is read", err)
		m.mu.Lock()
		m.drop(time.Time{})
		m.readAt = now.Add(statusChangesRetry - statusChangesEvery)
		m.mu.Unlock()
		return
	}
	m.apply(ch)
}

// apply handles one publication's list. It follows the last one only when it says it was
// compared with exactly that, and lists every name that changed; any other list ends the run,
// and the memo starts again from this publication.
func (m *originMemo) apply(ch mcpcatalog.OriginChanges) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case !m.kept.IsZero() && ch.GeneratedAt.Equal(m.kept):
		return // the publication handled already
	case ch.Complete() && !m.kept.IsZero() && ch.PreviousGeneratedAt.Equal(m.kept) && ch.GeneratedAt.After(m.kept):
		for name := range ch.Names {
			m.remove(name)
		}
		m.kept = ch.GeneratedAt
		m.epoch++
	default:
		m.drop(ch.GeneratedAt)
	}
}

// drop empties the memo and restarts it from the publication kept, zero for none.
func (m *originMemo) drop(kept time.Time) {
	m.entries, m.bytes = nil, 0
	m.kept = kept
	m.epoch++
}

func (m *originMemo) remove(name string) {
	if e, ok := m.entries[name]; ok {
		m.bytes -= e.size
		delete(m.entries, name)
	}
}

// begin returns the epoch a lookup that is about to be sent belongs to.
func (m *originMemo) begin() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.epoch
}

// get returns the kept answer for name. latest is the Registry's latest version of the name:
// mcporigin judges the latest version, and a version-only change is not in changes.json, so an
// entry for another version than the Registry's latest is read again. ok is false when there is
// nothing to reuse; a nil lookup with ok set is a name mcporigin has no entry for.
func (m *originMemo) get(name, latest string, now time.Time) (lk *mcpcatalog.OriginLookup, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, found := m.entries[name]
	if !found || m.kept.IsZero() {
		return nil, false
	}
	if now.Sub(e.at) >= statusMemoMaxAge {
		m.remove(name)
		return nil, false
	}
	if e.lk != nil && (latest == "" || e.lk.Entry.Version != latest) {
		return nil, false
	}
	return e.lk, true
}

// put keeps the answer of a lookup begun in epoch. It keeps nothing when the run of lists
// is broken or moved on meanwhile, when the answer is older than the publication last handled,
// or when it does not fit the bounds.
func (m *originMemo) put(epoch uint64, name string, lk *mcpcatalog.OriginLookup, now time.Time) {
	size := 0
	if lk != nil {
		b, err := json.Marshal(lk)
		if err != nil || len(b) > statusMemoEntryBytes {
			m.mu.Lock()
			m.remove(name)
			m.mu.Unlock()
			return
		}
		size = len(b)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.kept.IsZero() || m.epoch != epoch || (lk != nil && lk.Info.GeneratedAt.Before(m.kept)) {
		return
	}
	var old int
	if e, ok := m.entries[name]; ok {
		old = e.size
	}
	if m.bytes-old+size > statusMemoBytes {
		m.remove(name)
		return
	}
	if m.entries == nil {
		m.entries = map[string]memoEntry{}
	}
	m.entries[name] = memoEntry{lk: lk, at: now, size: size}
	m.bytes += size - old
}

// refreshChanges reads changes.json when it is due, if the catalog can and reads the registry
// mcporigin judges. For another registry nothing is looked up at mcporigin (Official is never
// set), so nothing is read of it here either.
func (c *Checker) refreshChanges(ctx context.Context) {
	if c.cat.Registry() != mcpcatalog.DefaultRegistryURL {
		return
	}
	if src, ok := c.cat.(changeSource); ok {
		c.memo.refresh(ctx, src, c.now())
	}
}

// originLookup is mcporigin's lookup of name for a check whose Registry reads found latest as
// the name's latest version: the memo's answer when it holds one, else the request, which waits
// for the upstream budget. A name mcporigin has no entry for is (nil, nil).
func (c *Checker) originLookup(ctx context.Context, name, latest string) (*mcpcatalog.OriginLookup, error) {
	if lk, ok := c.memo.get(name, latest, c.now()); ok {
		return lk, nil
	}
	if err := c.upstream(ctx); err != nil {
		return nil, err
	}
	epoch := c.memo.begin()
	info, e, err := c.cat.Lookup(ctx, name)
	switch {
	case err == nil:
		lk := &mcpcatalog.OriginLookup{Info: info, Entry: e}
		c.memo.put(epoch, name, lk, c.now())
		return lk, nil
	case errors.Is(err, mcpcatalog.ErrNotFound):
		// Not kept: a 404 carries no publication time, so a stale one answered just after a
		// list named the name could not be told from a true one, and would stand for a week.
		return nil, nil
	}
	return nil, err
}
