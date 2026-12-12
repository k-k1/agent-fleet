package mcpcatalogsrv

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
)

// TestFeaturedOffFetchesNothing: with the catalog off (AF_MCP_CATALOG=off makes FromEnv nil),
// main's Featured is nil and its Run returns at once, so the switch also stops the daily fetch.
func TestFeaturedOffFetchesNothing(t *testing.T) {
	t.Setenv(envSwitch, "off")
	f := NewFeatured(nil, FromEnv())
	if f != nil {
		t.Fatalf("NewFeatured with the catalog off = %v, want nil", f)
	}
	done := make(chan struct{})
	go func() {
		f.Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run of a nil Featured did not return")
	}
}

// TestFeaturedOn: AF_MCP_CATALOG_FEATURED is read as AF_MCP_CATALOG is: on by default, the same
// words, spaces and case ignored, anything else off.
func TestFeaturedOn(t *testing.T) {
	for v, want := range map[string]bool{
		"": true, "1": true, "true": true, " ON ": true, "yes": true,
		"0": false, "false": false, "Off": false, " no ": false, "maybe": false,
	} {
		t.Setenv(envFeatured, v)
		if got := FeaturedOn(); got != want {
			t.Errorf("%s=%q: FeaturedOn() = %v, want %v", envFeatured, v, got, want)
		}
	}
}

// shortlistCat is the rig's catalog with its shortlist, as FromEnv's catalog is.
type shortlistCat struct {
	*fakeCatalog
	src *fakeShortlist
}

func (c shortlistCat) Shortlist(ctx context.Context) (mcpcatalog.Shortlist, error) {
	return c.src.Shortlist(ctx)
}

// TestFeaturedSwitch: with the catalog on, AF_MCP_CATALOG_FEATURED decides whether main gets a
// featured service. Off (or the catalog off, which wins), there is none, so the daily fetch,
// the read-ahead and the automatic apply never run; on, the service fetches.
func TestFeaturedSwitch(t *testing.T) {
	rg := newFeaturedRig(t)
	cat := shortlistCat{fakeCatalog: rg.cat, src: rg.src}
	cases := []struct {
		name     string
		featured string
		cat      Catalog
		want     bool
	}{
		{"both on", "", cat, true},
		{"featured off", "off", cat, false},
		{"catalog off", "", nil, false},
		{"both off", "off", nil, false},
	}
	for _, c := range cases {
		t.Setenv(envFeatured, c.featured)
		f := NewFeaturedFromEnv(rg.cp.st, c.cat)
		if (f != nil) != c.want {
			t.Fatalf("%s: service = %v, want %v", c.name, f != nil, c.want)
		}
		if f == nil {
			continue
		}
		before := rg.src.calls.Load()
		go f.Run(context.Background())
		deadline := time.Now().Add(5 * time.Second)
		for rg.src.calls.Load() == before && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		f.Shutdown(5 * time.Second)
		if rg.src.calls.Load() == before {
			t.Fatalf("%s: the service fetched nothing", c.name)
		}
	}
}

// TestFeaturedSwitchRoutes: with the featured list alone off, the take-in and the member's view
// say so (mcp_catalog_featured_off) and the admin's view sets featuredOff; with the catalog off
// too, they answer mcp_catalog_off as before. The admin still reads what is held either way.
func TestFeaturedSwitchRoutes(t *testing.T) {
	for _, c := range []struct {
		catalogOn bool
		code      string
	}{{true, codeFeaturedOff}, {false, codeOff}} {
		rg := newFeaturedRig(t)
		rg.catalogOn = c.catalogOn
		if w := rg.serve(nil, http.MethodPost, "/api/admin/tenants/acme/mcp-catalog-featured/fetch", ""); errCode(t, w) != c.code {
			t.Fatalf("catalogOn=%v take-in: %s", c.catalogOn, w.Body.String())
		}
		if w := rg.serve(nil, http.MethodGet, "/api/mcp-catalog/featured", ""); errCode(t, w) != c.code {
			t.Fatalf("catalogOn=%v member: %s", c.catalogOn, w.Body.String())
		}
		w := rg.serve(nil, http.MethodGet, "/api/admin/tenants/acme/mcp-catalog-featured", "")
		if w.Code != http.StatusOK {
			t.Fatalf("catalogOn=%v view: %s", c.catalogOn, w.Body.String())
		}
		v := decode[featuredAdminWire](t, w)
		if v.Served || v.FeaturedOff != c.catalogOn {
			t.Fatalf("catalogOn=%v view: served %v featuredOff %v", c.catalogOn, v.Served, v.FeaturedOff)
		}
	}
	// On: served, not off.
	if v := newFeaturedRig(t).view(); !v.Served || v.FeaturedOff {
		t.Fatalf("on: %+v", v)
	}
}
