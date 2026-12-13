package mcpcatalogsrv

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func featuredSample() mcpcatalog.FeaturedList {
	read := time.Date(2026, 12, 8, 14, 35, 59, 123e6, time.UTC)
	return mcpcatalog.FeaturedList{
		GeneratedAt:    time.Date(2026, 12, 8, 20, 56, 12, 0, time.UTC),
		SpecVersion:    "0.24-draft",
		ProminenceList: "648YX",
		Remotes: []mcpcatalog.FeaturedRemote{
			{Name: "com.atlassian/atlassian-mcp-server", Version: "2.0.0", Title: "Atlassian", RemoteIndex: 0,
				URL: "https://mcp.atlassian.com/v2/mcp", URLUnchanged: true, Tier: mcpcatalog.TierFirstParty,
				RelativeTo: &mcpcatalog.RelativeTo{Organisation: "atlassian", Name: "Atlassian"},
				IssuerHost: "auth.atlassian.com", ReadAt: &read, ListedBy: mcpcatalog.ListedBy{Organisation: "atlassian"}},
			{Name: "com.example/mcp", Version: "1.0.0", RemoteIndex: 2,
				URL: "https://mcp.example.com/t/…?key=…", Tier: mcpcatalog.TierFirstParty,
				RelativeTo: &mcpcatalog.RelativeTo{Domain: "example.com", RegistrableDomain: "example.com"},
				ListedBy:   mcpcatalog.ListedBy{Prominence: &mcpcatalog.ProminenceListing{Source: "tranco", Domain: "example.com", Top: 10000}}},
			// Not tiers a shortlist lists, but every column must read back as written.
			{Name: "com.example/warn", Version: "3", RemoteIndex: 0, URL: "https://warn.example/mcp",
				Tier: mcpcatalog.TierWarning, WarningBy: "lookalike", ListedBy: mcpcatalog.ListedBy{Organisation: "x"}},
			{Name: "com.example/unconfirmed", Version: "4", RemoteIndex: 1, URL: "https://u.example/mcp",
				Tier: mcpcatalog.TierUnconfirmed, UnconfirmedBy: "not-read", ListedBy: mcpcatalog.ListedBy{Organisation: "y"}},
		},
	}
}

// TestFeaturedStoreRoundTrip: a list applied and read back is the same list with the same
// digest, which an approval names; the shortlist copy's body likewise.
func TestFeaturedStoreRoundTrip(t *testing.T) {
	cp := newFakeCP(t)
	ctx := context.Background()
	l := featuredSample()
	now := time.UnixMilli(1_800_000_000_000)
	head, rows, err := featuredForStore(l, "admin1", now)
	if err != nil {
		t.Fatal(err)
	}
	// The copy is the publication applied, as after a fetch.
	body, err := featuredBody(l)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.st.RecordMCPShortlistFetch(ctx, body, head.Digest, head.GeneratedAt, head.GeneratedAt, false); err != nil {
		t.Fatal(err)
	}
	audit := store.AuditLog{ID: store.NewID(), TenantID: cp.tenant.ID, ActorKind: "user", ActorID: "admin1",
		Action: "mcp.featured.apply", Target: cp.tenant.Slug, At: store.NowTS()}
	if err := cp.st.ApplyTenantMCPFeatured(ctx, cp.tenant.ID, "", false, false, head, rows, audit); err != nil {
		t.Fatal(err)
	}
	h, got, err := cp.st.GetTenantMCPFeatured(ctx, cp.tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	back, err := featuredFromStore(h, got)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, l) || mustDigest(t, back) != mustDigest(t, l) || h.AppliedAt != now.UnixMilli() || h.AppliedBy != "admin1" {
		t.Fatalf("read back:\n%+v\nwant\n%+v", back, l)
	}

	// Rows that do not read back as applied are an error, never a list to approve against.
	tampered := append([]store.MCPFeaturedRemoteRow(nil), got...)
	tampered[1].URL = "https://mcp.example.com/t/x"
	if _, err := featuredFromStore(h, tampered); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("tampered rows: %v", err)
	}
	tampered = append([]store.MCPFeaturedRemoteRow(nil), got...)
	tampered[0].RelativeTo = "{"
	if _, err := featuredFromStore(h, tampered); err == nil {
		t.Fatal("unreadable relativeTo read back")
	}
	// Nothing held: the empty list, whatever rows there are.
	if e, err := featuredFromStore(store.MCPFeaturedHead{}, got); err != nil || len(e.Remotes) != 0 {
		t.Fatalf("not held: %+v %v", e, err)
	}

	body, err = featuredBody(l)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := featuredFromBody(body, mustDigest(t, l)); err != nil || !reflect.DeepEqual(b, l) {
		t.Fatalf("body: %+v %v", b, err)
	}
	if _, err := featuredFromBody(body, strings.Repeat("0", 64)); err == nil {
		t.Fatal("body with another digest read back")
	}
}

func mustDigest(t *testing.T, l mcpcatalog.FeaturedList) string {
	t.Helper()
	d, err := l.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestFeaturedForStoreRefusesWhatWouldNotReadBack: a list whose times would not read back as
// written (out of range, not UTC, not whole milliseconds) or whose remote list is nil is
// refused before an apply and before it becomes the copy, so a tenant never holds a list it
// cannot read. Most of these lists pass a JSON round trip with their digest, so only storage's
// form shows the difference; a time past year 9999 in UTC is refused by JSON encoding itself.
func TestFeaturedForStoreRefusesWhatWouldNotReadBack(t *testing.T) {
	epoch := time.Unix(0, 0).UTC()
	far := time.Date(9999, 12, 31, 23, 59, 59, 0, time.FixedZone("W", -3600)).UTC()
	micro := time.Date(2026, 12, 11, 0, 0, 0, 123456000, time.UTC)
	tokyo := time.Date(2026, 12, 11, 9, 0, 0, 0, time.FixedZone("JST", 9*3600))
	for name, mutate := range map[string]func(l *mcpcatalog.FeaturedList){
		"readAt at the epoch":         func(l *mcpcatalog.FeaturedList) { l.Remotes[0].ReadAt = &epoch },
		"readAt past 9999":            func(l *mcpcatalog.FeaturedList) { l.Remotes[0].ReadAt = &far },
		"readAt in microseconds":      func(l *mcpcatalog.FeaturedList) { l.Remotes[0].ReadAt = &micro },
		"readAt not in UTC":           func(l *mcpcatalog.FeaturedList) { l.Remotes[0].ReadAt = &tokyo },
		"generatedAt at the epoch":    func(l *mcpcatalog.FeaturedList) { l.GeneratedAt = epoch },
		"generatedAt past 9999":       func(l *mcpcatalog.FeaturedList) { l.GeneratedAt = far },
		"generatedAt in microseconds": func(l *mcpcatalog.FeaturedList) { l.GeneratedAt = micro },
		"generatedAt not in UTC":      func(l *mcpcatalog.FeaturedList) { l.GeneratedAt = tokyo },
		"nil remotes":                 func(l *mcpcatalog.FeaturedList) { l.Remotes = nil },
	} {
		t.Run(name, func(t *testing.T) {
			l := featuredSample()
			mutate(&l)
			if _, _, err := featuredForStore(l, "admin1", time.Now()); err == nil {
				t.Error("kept for an apply")
			}
			if _, err := featuredBody(l); err == nil {
				t.Error("kept as the copy")
			}
		})
	}
	// The sample itself, and an empty list, are kept.
	for _, l := range []mcpcatalog.FeaturedList{featuredSample(), {GeneratedAt: featuredSample().GeneratedAt, Remotes: []mcpcatalog.FeaturedRemote{}}} {
		if _, _, err := featuredForStore(l, "admin1", time.Now()); err != nil {
			t.Errorf("%d remotes: %v", len(l.Remotes), err)
		}
	}
	if _, err := featuredHead(mcpcatalog.FeaturedList{GeneratedAt: far}, "admin1", time.Now()); err == nil {
		t.Error("head of an unencodable list")
	}
}
