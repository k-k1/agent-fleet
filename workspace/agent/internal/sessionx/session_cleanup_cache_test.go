package sessionx

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cleanupx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// cacheFixture is a home with one cache subtree populated and every kind of owner the scan
// has to recognise. All files are back-dated past the grace window unless a test says not.
type cacheFixture struct {
	home string
	old  time.Time
}

func newCacheFixture(t *testing.T) *cacheFixture {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", "")
	// A real home always has the session store; the scan refuses to judge without one.
	if err := os.MkdirAll(session.MetaDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	return &cacheFixture{home: home, old: time.Now().Add(-48 * time.Hour)}
}

// dir makes <feature>/<name>/a.png (size n) and back-dates both.
func (f *cacheFixture) dir(t *testing.T, feature, name string, n int) string {
	t.Helper()
	d := filepath.Join(cleanupx.CacheRoot(), feature, name)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, "a.png")
	if err := os.WriteFile(p, bytes.Repeat([]byte{1}, n), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{p, d} {
		if err := os.Chtimes(x, f.old, f.old); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func metaFor(name string) session.Meta {
	return session.Meta{Name: name, Dir: "/home/dev/repos/app", Kind: session.KindClaude}
}

func sid(m session.Meta) string { return session.UUID(m.Dir, m.Name) }

func marshalMetaT(t *testing.T, m session.Meta) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func manifestWith(t *testing.T, metas ...session.Meta) []byte {
	t.Helper()
	type s struct {
		Name string `json:"name"`
		Meta string `json:"meta"`
	}
	var ss []s
	for _, m := range metas {
		ss = append(ss, s{Name: m.Name, Meta: marshalMetaT(t, m)})
	}
	b, err := json.Marshal(map[string]any{"id": "x", "sessions": ss})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func orphanNames(o cleanupx.CacheOrphans) []string {
	var out []string
	for _, d := range o.Dirs {
		out = append(out, d.Name)
	}
	sort.Strings(out)
	return out
}

// TestCacheCleanupCandidates: one row per feature with something to take, a keep row when
// the scan cannot be trusted, nothing when there is nothing.
func TestCacheCleanupCandidates(t *testing.T) {
	f := newCacheFixture(t)
	if got := cacheCleanupCandidates(time.Now()); len(got) != 0 {
		t.Fatalf("empty cache produced rows: %+v", got)
	}
	f.dir(t, cleanupx.CacheFeaturePasted, sid(metaFor("sgone01")), 3)
	f.dir(t, cleanupx.CacheFeaturePasted, sid(metaFor("sgone02")), 4)
	got := cacheCleanupCandidates(time.Now())
	if len(got) != 1 {
		t.Fatalf("rows = %+v, want one pasted row", got)
	}
	c := got[0]
	if c.Type != "cache" || c.Action != "delete_cache" || c.ID != cleanupx.CacheFeaturePasted || c.Safety != "safe" ||
		c.Dirs != 2 || c.Bytes != 7 || c.ReasonKey != cleanReasonCacheOrphan {
		t.Fatalf("row = %+v", c)
	}

	if err := os.MkdirAll(session.MetaDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(session.MetaDir(), "sbroken.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	got = cacheCleanupCandidates(time.Now())
	for _, c := range got {
		if c.Action != "" || c.Safety != "keep" || c.ReasonKey != cleanReasonCacheUnsafe {
			t.Fatalf("unsafe scan offered an action: %+v", c)
		}
	}
	// codex-view-image does not exist in this home: nothing to judge, so no row. The keep
	// row is only for a subtree that has directories the scan could not clear.
	if len(got) != 1 || got[0].ID != cleanupx.CacheFeaturePasted {
		t.Fatalf("rows = %+v, want one keep row for pasted", got)
	}
}

// TestCacheCandidatePartial (re-review ①): a scan cut short still offers what it fully
// checked, but the row says it is partial; one that could check nothing is a keep row.
func TestCacheCandidatePartial(t *testing.T) {
	f := newCacheFixture(t)
	old := cleanupx.CacheScanMaxEntries
	t.Cleanup(func() { cleanupx.CacheScanMaxEntries = old })
	for _, n := range []string{"sgone01", "sgone02"} {
		f.dir(t, cleanupx.CacheFeaturePasted, sid(metaFor(n)), 1)
	}
	// One entry for the first listing slot and two for its walk (dir + file): the first
	// directory completes, the second never starts.
	cleanupx.CacheScanMaxEntries = 3
	got := cacheCleanupCandidates(time.Now())
	if len(got) != 1 || got[0].Action != "delete_cache" || !got[0].Truncated || got[0].Dirs != 1 ||
		got[0].ReasonKey != cleanReasonCachePartial {
		t.Fatalf("rows = %+v, want one partial delete row covering the one checked dir", got)
	}
	// No budget at all: nothing finished, and the next survey would end the same way — a
	// keep row that says pressing again will not help, not "partial".
	cleanupx.CacheScanMaxEntries = 0
	got = cacheCleanupCandidates(time.Now())
	if len(got) != 1 || got[0].Action != "" || got[0].Safety != "keep" || got[0].Truncated ||
		got[0].ReasonKey != cleanReasonCacheStuck {
		t.Fatalf("rows = %+v, want one stuck keep row that offers nothing", got)
	}
}

// TestCacheCandidateUnreadable (third review ②): a folder that cannot be read gets its own
// note, which says surveying again will not help — not the budget's "survey again".
func TestCacheCandidateUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 000 directory anyway")
	}
	f := newCacheFixture(t)
	d := f.dir(t, cleanupx.CacheFeaturePasted, sid(metaFor("sgone01")), 1)
	f.dir(t, cleanupx.CacheFeaturePasted, sid(metaFor("sgone02")), 1)
	hidden := filepath.Join(d, "sub")
	if err := os.Mkdir(hidden, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(hidden, 0o700) })
	got := cacheCleanupCandidates(time.Now())
	if len(got) != 1 || got[0].Action != "delete_cache" || got[0].Dirs != 1 || got[0].Unreadable != 1 ||
		got[0].Truncated || got[0].ReasonKey != cleanReasonCacheUnread {
		t.Fatalf("rows = %+v, want the readable dir offered with the unreadable note", got)
	}
}

// TestCacheReasonOrder (sixth review, minor): when states coincide the row names the one to
// fix first, and an unreadable folder is never hidden behind "too big".
func TestCacheReasonOrder(t *testing.T) {
	cases := []struct {
		found cleanupx.CacheOrphans
		want  string
	}{
		{cleanupx.CacheOrphans{}, cleanReasonCacheOrphan},
		{cleanupx.CacheOrphans{Truncated: true}, cleanReasonCachePartial},
		{cleanupx.CacheOrphans{Stuck: true}, cleanReasonCacheStuck},
		{cleanupx.CacheOrphans{Stuck: true, Unreadable: 1}, cleanReasonCacheUnread},
		{cleanupx.CacheOrphans{Truncated: true, Unreadable: 2}, cleanReasonCacheUnread},
		{cleanupx.CacheOrphans{Stalled: true, Unreadable: 1}, cleanReasonCacheStalled},
	}
	for _, c := range cases {
		if got := cacheReason(c.found); got != c.want {
			t.Errorf("cacheReason(%+v) = %s, want %s", c.found, got, c.want)
		}
	}
}

// TestCacheOrphansKeepForkAncestors (seventh review M2): a fork's history carries its
// ancestors' pasted paths, so their directories stay while any descendant lives — through
// ForkSids for the whole chain, and through a claude fork's ForkFrom for forks made before it.
func TestCacheOrphansKeepForkAncestors(t *testing.T) {
	f := newCacheFixture(t)
	grand, parent := metaFor("sgrand1"), metaFor("sparent")
	child := metaFor("schild1")
	child.ForkSids = forkSids(metaFor("sparent")) // as if parent had no ancestry
	child.ForkSids = append([]string{sid(grand)}, child.ForkSids...)
	session.WriteMeta(child)
	legacy := metaFor("slegacy")
	legacyParent := metaFor("slparnt")
	legacy.ForkFrom = sid(legacyParent) // claude: the source slot's sid
	session.WriteMeta(legacy)
	gone := metaFor("sgone01")
	for _, m := range []session.Meta{grand, parent, legacyParent, gone} {
		f.dir(t, cleanupx.CacheFeaturePasted, sid(m), 1)
	}
	got, err := cleanupx.ScanCacheOrphans(cleanupx.CacheFeaturePasted, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if g := orphanNames(got); len(g) != 1 || g[0] != sid(gone) {
		t.Fatalf("orphans = %v, want only the unrelated %s", g, sid(gone))
	}
}

// TestForkSidsCarryTheWholeChain: a fork of a fork records both ancestors, nearest last.
func TestForkSidsCarryTheWholeChain(t *testing.T) {
	a := metaFor("sa00001")
	b := metaFor("sb00001")
	b.ForkSids = forkSids(a)
	got := forkSids(b)
	if len(got) != 2 || got[0] != sid(a) || got[1] != sid(b) {
		t.Fatalf("forkSids = %v, want [%s %s]", got, sid(a), sid(b))
	}
	if len(b.ForkSids) != 1 {
		t.Fatal("forkSids modified its source's slice")
	}
}

// TestCacheOrphansTrashedForkKeepsAncestors (eighth review, medium 1): a fork in the trash
// would bring its ancestors' paths back into use on restore, so it protects them as a live
// fork does.
func TestCacheOrphansTrashedForkKeepsAncestors(t *testing.T) {
	f := newCacheFixture(t)
	a := metaFor("sforka1")
	b := metaFor("sforkb1")
	b.ForkSids = forkSids(a)
	if err := os.MkdirAll(cleanupx.CleanupArchiveDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanupx.CleanupArchiveDir(), "b.json"), manifestWith(t, b), 0o600); err != nil {
		t.Fatal(err)
	}
	f.dir(t, cleanupx.CacheFeaturePasted, sid(a), 1)
	got, err := cleanupx.ScanCacheOrphans(cleanupx.CacheFeaturePasted, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Dirs) != 0 {
		t.Fatalf("orphans = %v — the ancestor of a trashed fork was offered", orphanNames(got))
	}
}

// TestCacheOrphansWithoutSessionStore (eighth review, medium 2): a workspace that never had a
// session has no session store but may have assistant-chat pastes. Those are still judged;
// only session folders are left alone, and the row says why.
func TestCacheOrphansWithoutSessionStore(t *testing.T) {
	f := newCacheFixture(t)
	if err := os.Remove(session.MetaDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(chatx.ChatDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	gone := "chat-" + chatx.RandUUID()
	f.dir(t, cleanupx.CacheFeaturePasted, gone, 1)
	got, err := cleanupx.ScanCacheOrphans(cleanupx.CacheFeaturePasted, time.Now(), nil)
	if err != nil {
		t.Fatalf("a workspace with no sessions yet: %v", err)
	}
	if g := orphanNames(got); len(g) != 1 || g[0] != gone || got.Unjudged != 0 {
		t.Fatalf("orphans = %v unjudged=%d, want the gone chat and nothing unjudged", g, got.Unjudged)
	}
	// A session folder with no store to judge it: left alone, counted, and named on the row.
	f.dir(t, cleanupx.CacheFeaturePasted, sid(metaFor("sgone01")), 1)
	rows := cacheCleanupCandidates(time.Now())
	if len(rows) != 1 || rows[0].Action != "delete_cache" || rows[0].Dirs != 1 || rows[0].Unjudged != 1 ||
		rows[0].ReasonKey != cleanReasonCacheNoStore {
		t.Fatalf("rows = %+v, want the chat offered and the session folder unjudged", rows)
	}
}

// TestForkMetaRecordsAncestry (eighth review L3a): what a fork writes carries the chain the
// scan relies on — not only the helper that builds it.
func TestForkMetaRecordsAncestry(t *testing.T) {
	src := metaFor("sfsrc01")
	src.ForkSids = []string{sid(metaFor("sfgrand"))}
	m := forkMeta(src, "sfnew01", "title", "", "")
	if len(m.ForkSids) != 2 || m.ForkSids[0] != sid(metaFor("sfgrand")) || m.ForkSids[1] != sid(src) {
		t.Fatalf("forkMeta ForkSids = %v", m.ForkSids)
	}
}
