package sessionx

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// A subdir in a space must stay in that space with symlinks followed: the busy and being-deleted
// tests looked at the space, so a link out of it (into another space) would put an agent in a
// folder nobody checked. A plain folder and a link that stays inside still work, by space and by
// dir alike, and the refusal writes no meta (#5577).
func TestCreateInASpaceRefusesASubdirLinkedOutOfIt(t *testing.T) {
	p := newCreateProbe(t)
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	sp, err := spacex.Create("here")
	if err != nil {
		t.Fatal(err)
	}
	other, err := spacex.Create("there")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sp.Dir, "notes", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other.Dir, filepath.Join(sp.Dir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sp.Dir, "notes"), filepath.Join(sp.Dir, "in")); err != nil {
		t.Fatal(err)
	}
	// A busy space B is what the outward link would reach.
	p.meta(session.Meta{Name: "busy", Kind: session.KindClaude, Dir: other.Dir, Origin: session.OriginUser})
	sessionAliveFn = func(m session.Meta) bool { return m.Name == "busy" }

	for _, tc := range []struct {
		name   string
		body   map[string]any
		status int
	}{
		{"plain folder by space", map[string]any{"space": map[string]any{"folder": sp.Folder}, "subdir": "notes/deep"}, http.StatusCreated},
		{"inward link by space", map[string]any{"space": map[string]any{"folder": sp.Folder}, "subdir": "in/deep"}, http.StatusCreated},
		{"outward link by space", map[string]any{"space": map[string]any{"folder": sp.Folder}, "subdir": "out"}, http.StatusBadRequest},
		{"outward link with allow_busy", map[string]any{"space": map[string]any{"folder": sp.Folder, "allow_busy": true}, "subdir": "out"}, http.StatusBadRequest},
		{"plain folder by dir", map[string]any{"dir": sp.Dir, "subdir": "notes"}, http.StatusCreated},
		{"outward link by dir", map[string]any{"dir": sp.Dir, "subdir": "out"}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Each create may leave a session; none of them makes the space busy here.
			metas := len(session.ListMetas())
			tc.body["kind"] = "claude"
			rec := p.post(tc.body, "")
			if rec.Code != tc.status {
				t.Fatalf("create = %d %s, want %d", rec.Code, rec.Body, tc.status)
			}
			if tc.status != http.StatusBadRequest {
				return
			}
			if code := spaceErrCode(t, rec.Body.Bytes()); code != "bad_subdir" || !strings.Contains(rec.Body.String(), "space") {
				t.Fatalf("refusal = %s, want bad_subdir naming the space", rec.Body)
			}
			if got := len(session.ListMetas()); got != metas {
				t.Fatalf("the refused create wrote a meta: %d -> %d", metas, got)
			}
		})
	}

	// Outside a space a subdir link is the working copy's own business, as before.
	if err := os.Symlink(other.Dir, filepath.Join(p.repo, "out")); err != nil {
		t.Fatal(err)
	}
	if rec := p.post(map[string]any{"kind": "claude", "dir": p.repo, "subdir": "out"}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("a linked subdir in a repository = %d %s, want 201", rec.Code, rec.Body)
	}
}

// launchGate holds the launch of the first create that reaches it until released, so a second
// create can arrive while the first is between its busy test and its meta's publication.
type launchGate struct {
	mu      sync.Mutex
	held    bool
	reached chan struct{}
	release chan struct{}
}

func gateFirstLaunch(fail bool) *launchGate {
	g := &launchGate{reached: make(chan struct{}), release: make(chan struct{})}
	launchTmuxFn = func(session.Meta, bool) error {
		g.mu.Lock()
		first := !g.held
		g.held = true
		g.mu.Unlock()
		if first {
			close(g.reached)
			<-g.release
			if fail {
				return errors.New("probe: launch refused")
			}
		}
		return nil
	}
	return g
}

// startGated posts body in the background and waits until its launch is held.
func startGated(t *testing.T, p *createProbe, g *launchGate, body map[string]any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- p.post(body, "") }()
	select {
	case <-g.reached:
	case rec := <-done:
		t.Fatalf("the first create ended before its launch: %d %s", rec.Code, rec.Body)
	case <-time.After(10 * time.Second):
		t.Fatal("the first create never reached its launch")
	}
	return done
}

// Two creates reaching one idle space at once: the one that arrives while the other is still
// launching is refused with 409 space_busy, before its meta could exist, and names the create in
// flight. "Here anyway" and a shell still start (#5577).
func TestConcurrentCreatesInOneSpace(t *testing.T) {
	p := newCreateProbe(t)
	sp, err := spacex.Create("shared")
	if err != nil {
		t.Fatal(err)
	}
	g := gateFirstLaunch(false)
	space := map[string]any{"folder": sp.Folder}
	done := startGated(t, p, g, map[string]any{"kind": "claude", "title": "First run", "space": space})

	rec := p.post(map[string]any{"kind": "codex", "space": space}, "")
	var e struct {
		Error struct{ Code, Message, Session, Display string } `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	if rec.Code != http.StatusConflict || e.Error.Code != "space_busy" {
		t.Fatalf("second create = %d %s, want 409 space_busy", rec.Code, rec.Body)
	}
	if e.Error.Display != "First run" || e.Error.Session != "" || !strings.Contains(e.Error.Message, "First run") {
		t.Fatalf("refusal names %+v, want the create in flight titled First run", e.Error)
	}
	// A spawned child without the shared-copy opt-in meets the create in flight too.
	if rec := p.post(spawn("parent1", map[string]any{"space": space}), ""); rec.Code != http.StatusConflict || spaceErrCode(t, rec.Body.Bytes()) != "space_busy" {
		t.Fatalf("spawn next to a create in flight = %d %s, want 409 space_busy", rec.Code, rec.Body)
	}
	if rec := p.post(map[string]any{"kind": "shell", "space": space}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("a shell next to a create in flight = %d %s, want 201", rec.Code, rec.Body)
	}
	if rec := p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": sp.Folder, "allow_busy": true}}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("allow_busy next to a create in flight = %d %s, want 201", rec.Code, rec.Body)
	}

	close(g.release)
	if rec := <-done; rec.Code != http.StatusCreated {
		t.Fatalf("first create = %d %s, want 201", rec.Code, rec.Body)
	}
	// Published and stopped since: the space is free again, so the reservation is gone too.
	if rec := p.post(map[string]any{"kind": "codex", "space": space}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("create once the first was published = %d %s, want 201", rec.Code, rec.Body)
	}
	if n := len(spaceLaunches.inFlight); n != 0 {
		t.Fatalf("reservations left after every create ended: %d", n)
	}
}

// A create that gives up after reserving the space leaves no reservation behind.
func TestFailedCreateReleasesTheSpace(t *testing.T) {
	p := newCreateProbe(t)
	sp, err := spacex.Create("kept")
	if err != nil {
		t.Fatal(err)
	}
	g := gateFirstLaunch(true)
	space := map[string]any{"folder": sp.Folder}
	done := startGated(t, p, g, map[string]any{"kind": "claude", "space": space})
	close(g.release)
	if rec := <-done; rec.Code == http.StatusCreated {
		t.Fatalf("first create = %d, want its launch to fail", rec.Code)
	}
	if rec := p.post(map[string]any{"kind": "claude", "space": space}, ""); rec.Code != http.StatusCreated {
		t.Fatalf("create after a failed one = %d %s, want 201", rec.Code, rec.Body)
	}
}

// A space this create just made is reserved from the moment it is listed: a create naming it by
// folder while the maker is still launching is refused.
func TestCreateInANewSpaceReservesIt(t *testing.T) {
	p := newCreateProbe(t)
	g := gateFirstLaunch(false)
	done := startGated(t, p, g, map[string]any{"kind": "claude", "space": map[string]any{"name": "fresh"}})
	sps, err := spacex.List()
	if err != nil || len(sps) != 1 {
		t.Fatalf("spaces = %+v, %v", sps, err)
	}
	rec := p.post(map[string]any{"kind": "claude", "space": map[string]any{"folder": sps[0].Folder}}, "")
	if rec.Code != http.StatusConflict || spaceErrCode(t, rec.Body.Bytes()) != "space_busy" {
		t.Fatalf("create in a space being started = %d %s, want 409 space_busy", rec.Code, rec.Body)
	}
	close(g.release)
	if rec := <-done; rec.Code != http.StatusCreated {
		t.Fatalf("first create = %d %s, want 201", rec.Code, rec.Body)
	}
}
