package mcpcatalogsrv

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
)

func TestFeaturedVerificationGatesStagingAndApply(t *testing.T) {
	rg := newFeaturedRig(t)
	t.Cleanup(func() { rg.f.Shutdown(time.Second) })
	rg.fetch()
	if w := rg.applyCopy(""); w.Code != http.StatusOK {
		t.Fatalf("apply with verification disabled: %d %s", w.Code, w.Body)
	}
	held := rg.head()
	if w := rg.admin(http.MethodPut, "/auto", `{"auto":true}`); w.Code != http.StatusOK {
		t.Fatalf("enable auto apply: %d %s", w.Code, w.Body)
	}

	rg.setClock(pub2.Add(time.Minute))
	rg.src.set(shortlistAt(pub2), nil)
	rg.fetch()
	unsigned := rg.copy()
	if unsigned.GeneratedAt != pub2.UnixMilli() {
		t.Fatal("unsigned copy was not stored with verification disabled")
	}
	rg.f.requireVerified, rg.requireVerified = true, true
	if v := rg.view(); v.Pending || v.Publication != nil || v.NextTakeInAt != nil {
		t.Fatalf("unsigned copy offered after enabling verification: %+v", v)
	}
	if w := rg.applyCopy(held.Digest); w.Code != http.StatusConflict {
		t.Fatalf("manual apply of unsigned copy: %d %s", w.Code, w.Body)
	}
	rg.f.autoApply(context.Background())
	if got := rg.head(); got.Digest != held.Digest {
		t.Fatal("auto apply took the unsigned copy")
	}

	verified := shortlistAt(pub2)
	verified.Verified = true
	rg.src.set(verified, nil)
	if !fetchDue(unsigned, true, rg.now(), true) {
		t.Fatal("the unsigned copy delayed the first verified fetch")
	}
	rg.fetch()
	if v := rg.view(); !v.Pending || v.Publication == nil || v.Publication.Digest != unsigned.Digest {
		t.Fatalf("verified publication was not staged: %+v", v)
	}
	rg.src.set(shortlistAt(pub2.Add(time.Hour)), mcpcatalog.ErrShortlistUnverified)
	rg.setClock(pub2.Add(time.Hour + time.Minute))
	w := rg.admin(http.MethodPost, "/fetch", "")
	if w.Code != http.StatusOK {
		t.Fatalf("unverified fetch: %d %s", w.Code, w.Body)
	}
	v := decode[featuredAdminWire](t, w)
	if v.TakeIn != takeInFailed || v.Fetch == nil || v.Fetch.Error != "unverified" || v.Pending || v.Publication != nil {
		t.Fatalf("unverified fetch offered a publication or hid the error: %+v", v)
	}
	if c := rg.copy(); c.Digest != unsigned.Digest || c.Body != unsigned.Body {
		t.Fatal("failed fetch replaced the copy")
	}
	if w := rg.applyCopy(held.Digest); w.Code != http.StatusConflict {
		t.Fatalf("manual apply after a failed fetch: %d %s", w.Code, w.Body)
	}
	rg.f.autoApply(context.Background())
	if got := rg.head(); got.Digest != held.Digest {
		t.Fatal("failed fetch changed the tenant's applied list")
	}
	rg.setClock(rg.now().Add(featuredRetryAfter))
	rg.src.set(verified, nil)
	rg.f.tick(context.Background())
	if got := rg.head(); got.Digest != unsigned.Digest {
		t.Fatal("a confirmed publication was not applied after the failed attempt")
	}
}
