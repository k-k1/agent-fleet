package main

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Several tenants of one address (ADR 0152 addendum 2026-12-22, #6605).

func tenantServer(t *testing.T, slugs ...string) (*fakeServer, *app) {
	t.Helper()
	f := newFake(t, false).withTenants(slugs...)
	a, _, _ := testApp(t, f)
	return f, a
}

func loginAs(t *testing.T, a *app, f *fakeServer, slug string) {
	t.Helper()
	args := []string{"login", f.origin}
	if slug != "" {
		args = append(args, "--tenant", slug)
	}
	if rc := a.runArgs(args...); rc != 0 {
		t.Fatalf("login %v rc=%d stderr=%s stdout=%s", args, rc, a.stderr, a.stdout)
	}
}

func setOf(a *app, origin string) *originSet {
	o := a.store.inspectOrigin(origin)
	return &o
}

func TestTwoTenantsOnOneAddressKeepSeparateDevicesAndNames(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	loginAs(t, a, f, "team-b")

	set := setOf(a, f.origin)
	prim := set.primary()
	if prim == nil || !prim.usable || prim.rec.Tenant != "team-a" || prim.rec.Alias != hostAlias(f.origin) {
		t.Fatalf("primary = %+v", prim)
	}
	if prim.slot.dir != a.store.originDir(f.origin) {
		t.Fatalf("the first tenant must keep the address's folder, got %s", prim.slot.dir)
	}
	b := set.bySlug("team-b")
	if b == nil || b.slot.primary || !b.usable {
		t.Fatalf("team-b = %+v", b)
	}
	if want := a.store.tenantSlot(f.origin, "team-b", b.rec.Membership).dir; b.slot.dir != want {
		t.Fatalf("team-b folder %s, want %s", b.slot.dir, want)
	}
	if b.rec.Alias != tenantAlias(f.origin, "team-b", b.rec.Membership) || b.rec.Alias == prim.rec.Alias {
		t.Fatalf("alias %q", b.rec.Alias)
	}
	if !strings.HasPrefix(b.rec.Alias, "af-ssht-") || !strings.HasPrefix(prim.rec.Alias, "af-ssh-") {
		t.Fatalf("aliases %q %q", prim.rec.Alias, b.rec.Alias)
	}
	if set.claim == nil || set.claim.PrimaryMembership != prim.rec.Membership {
		t.Fatalf("claim = %+v", set.claim)
	}
	// Both devices are pinned under their own alias, and each alias names its owner.
	for _, v := range []*view{prim, b} {
		if _, has, _ := a.store.pinned(v.rec.Alias); !has {
			t.Errorf("%s: nothing pinned", v.rec.Alias)
		}
		if o := set.owners[v.rec.Alias]; o.origin != f.origin || o.membership != v.rec.Membership {
			t.Errorf("%s: owner %+v", v.rec.Alias, o)
		}
	}
	// The page asked for team-b by its slug, in the new parameter, and never as `tenant`.
	f.mu.Lock()
	pages := append([]url.Values(nil), f.pages...)
	f.mu.Unlock()
	if len(pages) != 2 || pages[0].Get("tenant_slug") != "" || pages[1].Get("tenant_slug") != "team-b" || pages[1].Get("tenant") != "" {
		t.Fatalf("pages = %v", pages)
	}
	// Two devices, two device ids, two keys.
	if prim.rec.DeviceID == b.rec.DeviceID || prim.rec.Fingerprint == b.rec.Fingerprint {
		t.Fatal("the two tenants share a device")
	}
}

func TestSecondTenantOnADifferentWorkspaceGetsItsOwnHostKey(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	f.mu.Lock()
	f.tenantKeys["team-b"] = testHostKey(t)
	want := f.tenantKeys["team-b"]
	f.mu.Unlock()
	loginAs(t, a, f, "")
	loginAs(t, a, f, "team-b")
	b := setOf(a, f.origin).bySlug("team-b")
	if got, _, _ := a.store.pinned(b.rec.Alias); got != want {
		t.Fatalf("team-b pinned %q, want its own key", got)
	}
	if got, _, _ := a.store.pinned(hostAlias(f.origin)); got != f.hostKey {
		t.Fatalf("team-a pin was disturbed: %q", got)
	}
}

func TestLoginStopsBeforeTheBrowserWhenTheAddressHasADeviceAndNoTenantIsNamed(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	opened := 0
	a.openBrowser = func(string) error { opened++; return nil }
	a.errs().Reset()
	rc := a.runArgs("login", f.origin)
	msg := a.errs().String()
	if rc != exitFailed || opened != 0 || !strings.Contains(msg, "already signed in") || !strings.Contains(msg, "--tenant <slug>") {
		t.Fatalf("rc=%d opened=%d stderr=%s", rc, opened, msg)
	}
}

func TestLoginStopsWhenTheSlugIsAlreadyHeldHere(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	loginAs(t, a, f, "team-b")
	opened := 0
	a.openBrowser = func(string) error { opened++; return nil }
	a.errs().Reset()
	for _, slug := range []string{"team-a", "team-b"} {
		rc := a.runArgs("login", f.origin, "--tenant", slug)
		msg := a.errs().String()
		if rc != exitFailed || opened != 0 || !strings.Contains(msg, "as tenant "+slug) {
			t.Fatalf("%s: rc=%d opened=%d stderr=%s", slug, rc, opened, msg)
		}
	}
}

func TestLoginTenantAgainstAnOlderServerKeepsTheOldRule(t *testing.T) {
	f := newFake(t, false) // no labels
	a, _, errOut := testApp(t, f)
	loginOK(t, a, f)
	opened := 0
	a.openBrowser = func(string) error { opened++; return nil }
	rc := a.runArgs("login", f.origin, "--tenant", "team-b")
	if rc != exitFailed || opened != 0 || !strings.Contains(errOut.String(), "does not support --tenant") {
		t.Fatalf("rc=%d opened=%d stderr=%s", rc, opened, errOut)
	}
}

func TestLoginTenantLabelsALegacyDeviceFirst(t *testing.T) {
	f := newFake(t, false) // a device made while the server did not label
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	if d.Membership != "" {
		t.Fatal("an older server must not label")
	}
	f.withTenants("team-a", "team-b")
	f.mu.Lock()
	f.devTenant[d.DeviceID] = "team-a"
	f.mu.Unlock()
	loginAs(t, a, f, "team-b")
	set := setOf(a, f.origin)
	prim := set.primary()
	if prim.rec.DeviceID != d.DeviceID || prim.rec.Tenant != "team-a" || !prim.usable || set.claim == nil {
		t.Fatalf("legacy device not labelled in place: %+v claim=%+v", prim, set.claim)
	}
	if prim.rec.Fingerprint != d.Fingerprint || prim.rec.Alias != d.Alias {
		t.Fatal("labelling changed the device's key or alias")
	}
	if set.bySlug("team-b") == nil {
		t.Fatal("team-b was not added")
	}
}

func TestLoginReReadsAfterTheApprovalAndSendsNothingWhenTheSlugAppearedMeanwhile(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	b, _, _ := testApp(t, f)
	b.store = a.store
	release := make(chan struct{})
	opened := make(chan struct{})
	a.openBrowser = func(page string) error { close(opened); <-release; return browserApproves(t, f, page, nil) }
	var wg sync.WaitGroup
	var rc int
	wg.Add(1)
	go func() { defer wg.Done(); rc = a.runArgs("login", f.origin, "--tenant", "team-b") }()
	<-opened
	if brc := b.runArgs("login", f.origin, "--tenant", "team-b"); brc != 0 {
		t.Fatalf("second login rc=%d stderr=%s", brc, b.stderr)
	}
	exchanges := len(f.requests("/ssh/login/exchange"))
	close(release)
	wg.Wait()
	if rc == 0 || len(f.requests("/ssh/login/exchange")) != exchanges {
		t.Fatalf("the late login should stop without an exchange: rc=%d", rc)
	}
	if n := len(setOf(a, f.origin).devices()); n != 2 {
		t.Fatalf("%d devices", n)
	}
}

func TestLoginRevokesTheNewDeviceWhenTheAnswerIsForAnotherTenant(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	// The browser's choice is team-a although --tenant said team-b (a server that ignores the slug).
	f.mu.Lock()
	f.defaultTenant = "team-a"
	f.mu.Unlock()
	a.openBrowser = func(page string) error {
		u, _ := url.Parse(page)
		q := u.Query()
		q.Del("tenant_slug")
		u.RawQuery = q.Encode()
		return browserApproves(t, f, u.String(), nil)
	}
	before := snapshot(t, a.store.root)
	rc := a.runArgs("login", f.origin, "--tenant", "team-b")
	if rc == 0 {
		t.Fatal("login must fail")
	}
	f.mu.Lock()
	revoked := 0
	for _, r := range f.revoked {
		if r {
			revoked++
		}
	}
	f.mu.Unlock()
	if revoked != 1 {
		t.Fatalf("revoked = %d, want the new device revoked", revoked)
	}
	after := snapshot(t, a.store.root)
	for p := range after {
		if _, had := before[p]; !had && !strings.HasSuffix(p, ".lock") {
			t.Errorf("a failed login left %s", p)
		}
	}
}

func TestLoginRevokesTheNewDeviceWhenAnOlderServerIgnoresTenant(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	rc := a.runArgs("login", f.origin, "--tenant", "team-a")
	if rc != exitFailed || !strings.Contains(errOut.String(), "does not name the tenant") {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	if _, err := a.store.loadDevice(f.origin); err == nil {
		t.Fatal("a device was stored")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.revoked) != 1 {
		t.Fatalf("revoked %v", f.revoked)
	}
}

func TestTenantSelectorFailsClosedBeforeAnyNetwork(t *testing.T) {
	f, a := tenantServer(t, "team-a")
	loginAs(t, a, f, "")
	n := len(f.requests(""))
	for _, cmd := range []string{"trust", "config", "logout"} {
		if rc := a.runArgs(cmd, f.origin, "--tenant", "nobody"); rc != exitNotReady {
			t.Errorf("%s --tenant nobody: rc=%d stderr=%s", cmd, rc, a.stderr)
		}
	}
	if got := len(f.requests("")); got != n {
		t.Errorf("a selector with no match asked the server %d time(s)", got-n)
	}
	if rc := a.runArgs("login", f.origin, "--tenant", "Not A Slug"); rc != exitUsage {
		t.Errorf("a bad slug: rc=%d", rc)
	}
}

func TestSlotFolderNamesFollowTheBinding(t *testing.T) {
	a := tenantFolder("team-a", "mem1")
	if a == tenantFolder("team-a", "mem2") || !strings.HasPrefix(a, "team-a-") || len(a) != len("team-a-")+8 {
		t.Fatalf("folder %q", a)
	}
	if got := tenantFolder(strings.Repeat("x", 40), "m"); len(got) != 32+1+8 {
		t.Fatalf("a long slug is cut to 32: %q", got)
	}
	// A reserved Windows name never appears bare.
	if strings.EqualFold(tenantFolder("con", "m"), "con") {
		t.Fatal("bare con")
	}
	if al := tenantAlias("https://af.example.com", strings.Repeat("y", 40), "m"); len(al) > 74 || !plainKnownHostName(al) {
		t.Fatalf("alias %q", al)
	}
}

func filesNamed(t *testing.T, root, base string) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && filepath.Base(p) == base {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// errs returns the stderr buffer of a test app.
func (a *app) errs() *bytes.Buffer { return a.stderr.(*bytes.Buffer) }

// The answer names a tenant this computer has no device for, but not the one --tenant asked for:
// no other check catches it, so the device must be revoked rather than stored under that name.
func TestLoginRevokesTheNewDeviceWhenTheAnswerIsForAThirdTenant(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b", "team-c")
	loginAs(t, a, f, "")
	f.mu.Lock()
	f.defaultTenant = "team-c"
	f.mu.Unlock()
	a.openBrowser = func(page string) error {
		u, _ := url.Parse(page)
		q := u.Query()
		q.Del("tenant_slug")
		u.RawQuery = q.Encode()
		return browserApproves(t, f, u.String(), nil)
	}
	revoked := revokedCount(f)
	if rc := a.runArgs("login", f.origin, "--tenant", "team-b"); rc == 0 || !strings.Contains(a.errs().String(), "not team-b") {
		t.Fatalf("rc=%d stderr=%s", rc, a.errs())
	}
	if revokedCount(f) != revoked+1 || len(setOf(a, f.origin).devices()) != 1 {
		t.Fatalf("revoked %d->%d, devices %d", revoked, revokedCount(f), len(setOf(a, f.origin).devices()))
	}
}
