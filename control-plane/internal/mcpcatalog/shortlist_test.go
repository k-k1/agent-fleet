package mcpcatalog

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestShortlistRecorded(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/shortlist.json", readTestdata(t, "mcporigin/shortlist.json"))
	s, err := testOrigin(t, fs).Shortlist(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Prominence.Source != "tranco" || s.Prominence.Top != 10000 || len(s.Servers) != 6 {
		t.Fatalf("shortlist = %+v", s)
	}
	var org, prom int
	for _, srv := range s.Servers {
		for _, r := range srv.Remotes {
			switch b := BadgeFor(&r.Verdict); {
			case r.ListedBy.Organisation != "":
				org++
				if b.Badge != BadgeOfficial || b.Organisation != r.ListedBy.Organisation {
					t.Errorf("%s: %+v listed by %q", srv.Name, b, r.ListedBy.Organisation)
				}
			case r.ListedBy.Prominence != nil:
				prom++
				// Prominence selects; it never makes a domain's remote Official.
				if b.Badge != BadgePublisherOwnDomain {
					t.Errorf("%s: %+v listed by prominence", srv.Name, b)
				}
			}
		}
	}
	if org == 0 || prom == 0 {
		t.Fatalf("organisation %d, prominence %d", org, prom)
	}
}

func TestShortlistUnavailable(t *testing.T) {
	fs := newFakeServer(t)
	s, err := testOrigin(t, fs).Shortlist(context.Background())
	if !errors.Is(err, ErrShortlistUnavailable) {
		t.Fatalf("404: %v", err)
	}
	if s.Servers != nil {
		t.Fatal("an unavailable shortlist returned servers")
	}
	fs.handle("/v0/shortlist.json", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	if _, err := testOrigin(t, fs).Shortlist(context.Background()); err == nil || errors.Is(err, ErrShortlistUnavailable) {
		t.Fatalf("503 is a failed fetch, not an absent list: %v", err)
	}
}

func TestShortlistValidation(t *testing.T) {
	good := readTestdata(t, "mcporigin/shortlist.json")
	info := func(m map[string]any) map[string]any { return m["info"].(map[string]any) }
	server := func(m map[string]any, i int) map[string]any { return m["servers"].([]any)[i].(map[string]any) }
	remote := func(m map[string]any, s, r int) map[string]any {
		return server(m, s)["remotes"].([]any)[r].(map[string]any)
	}
	// Server 0 is Atlassian (two remotes, organisation), server 4 is listed by prominence.
	cases := map[string]func(m map[string]any){
		"schemaVersion 2":       func(m map[string]any) { info(m)["schemaVersion"] = 2 },
		"source not official":   func(m map[string]any) { info(m)["source"] = "https://registry.example.com" },
		"generatedAt missing":   func(m map[string]any) { delete(info(m), "generatedAt") },
		"prominence missing":    func(m map[string]any) { delete(m, "prominence") },
		"prominence not tranco": func(m map[string]any) { m["prominence"].(map[string]any)["source"] = "alexa" },
		"prominence top 0":      func(m map[string]any) { m["prominence"].(map[string]any)["top"] = 0 },
		"servers missing":       func(m map[string]any) { delete(m, "servers") },
		"servers empty":         func(m map[string]any) { m["servers"] = []any{} },
		"index missing":         func(m map[string]any) { delete(remote(m, 0, 1), "index") },
		"url missing":           func(m map[string]any) { delete(remote(m, 0, 0), "url") },
		"name listed twice":     func(m map[string]any) { m["servers"] = append(m["servers"].([]any), server(m, 0)) },
		"name missing":          func(m map[string]any) { delete(server(m, 0), "name") },
		"version missing":       func(m map[string]any) { delete(server(m, 0), "version") },
		"no remotes":            func(m map[string]any) { server(m, 0)["remotes"] = []any{} },
		"remote index repeated": func(m map[string]any) { remote(m, 0, 1)["index"] = 0 },
		"tier third-party": func(m map[string]any) {
			remote(m, 0, 0)["tier"] = "third-party"
			delete(remote(m, 0, 0), "relativeTo")
		},
		"tier unknown":                func(m map[string]any) { remote(m, 0, 0)["tier"] = "official" },
		"relativeTo missing":          func(m map[string]any) { delete(remote(m, 0, 0), "relativeTo") },
		"relativeTo empty":            func(m map[string]any) { remote(m, 0, 0)["relativeTo"] = map[string]any{} },
		"relativeTo name with domain": func(m map[string]any) { remote(m, 4, 0)["relativeTo"].(map[string]any)["name"] = "Microsoft" },
		"relativeTo registrable with org": func(m map[string]any) {
			remote(m, 0, 0)["relativeTo"].(map[string]any)["registrableDomain"] = "atlassian.com"
		},
		"listedBy both": func(m map[string]any) {
			remote(m, 4, 0)["listedBy"].(map[string]any)["organisation"] = "microsoft"
		},
		"listedBy none": func(m map[string]any) { remote(m, 0, 0)["listedBy"] = map[string]any{} },
		"listedBy prominence no domain": func(m map[string]any) {
			delete(remote(m, 4, 0)["listedBy"].(map[string]any)["prominence"].(map[string]any), "domain")
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			fs := newFakeServer(t)
			fs.json("/v0/shortlist.json", mutateJSON(t, good, mutate))
			s, err := testOrigin(t, fs).Shortlist(context.Background())
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("err = %v, want ErrMalformed", err)
			}
			if s.Servers != nil {
				t.Fatal("a rejected shortlist returned servers")
			}
		})
	}
}

// A rejected publication leaves the list a caller holds as it was: nothing of it is returned.
func TestShortlistEmptyKeepsHeldList(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/shortlist.json", readTestdata(t, "mcporigin/shortlist.json"))
	oc := testOrigin(t, fs)
	held, err := oc.Shortlist(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	fs.json("/v0/shortlist.json", mutateJSON(t, readTestdata(t, "mcporigin/shortlist.json"), func(m map[string]any) {
		m["servers"] = []any{}
	}))
	next, err := oc.Shortlist(context.Background())
	if !errors.Is(err, ErrMalformed) {
		t.Fatalf("empty shortlist: %v", err)
	}
	if err == nil {
		held = next
	}
	if len(held.Servers) != 6 {
		t.Fatalf("held list has %d servers", len(held.Servers))
	}
}

func TestShortlistCheckNewer(t *testing.T) {
	at := time.Date(2026, 12, 8, 20, 56, 12, 0, time.UTC)
	now := at.Add(10 * time.Minute)
	s := Shortlist{Info: OriginInfo{GeneratedAt: at}}
	if err := s.CheckNewer(time.Time{}, now); err != nil {
		t.Errorf("first list: %v", err)
	}
	if err := s.CheckNewer(at.Add(-time.Hour), now); err != nil {
		t.Errorf("newer: %v", err)
	}
	for _, held := range []time.Time{at, at.Add(time.Second)} {
		if err := s.CheckNewer(held, now); !errors.Is(err, ErrShortlistNotNewer) {
			t.Errorf("held %v: %v", held, err)
		}
	}
	// A clock a little behind mcporigin's is tolerated; a publication dated far ahead is
	// refused, first list included, since the copy would then refuse every real one after it.
	if err := s.CheckNewer(time.Time{}, at.Add(-MaxShortlistSkew)); err != nil {
		t.Errorf("within the skew: %v", err)
	}
	for _, held := range []time.Time{{}, at.Add(-time.Hour)} {
		if err := s.CheckNewer(held, at.Add(-MaxShortlistSkew-time.Second)); !errors.Is(err, ErrShortlistFuture) {
			t.Errorf("future, held %v: %v", held, err)
		}
	}
}
