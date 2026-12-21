package sessionx

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// forkTranscriptLines is a claude conversation whose second prompt (uuid u2) is the fork point.
func forkTranscriptLines(t *testing.T) string {
	t.Helper()
	user := func(uuid, text string) map[string]any {
		return map[string]any{"type": "user", "uuid": uuid, "sessionId": "src",
			"message": map[string]any{"role": "user", "content": text}}
	}
	asst := func(uuid string) map[string]any {
		return map[string]any{"type": "assistant", "uuid": uuid, "sessionId": "src",
			"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "ok"}}}}
	}
	var b strings.Builder
	for _, l := range []map[string]any{user("u1", "ALPHA"), asst("a1"), user("u2", "BETA"), asst("a2")} {
		raw, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.String()
}

// forkSlotJSONLs lists the transcripts under cfg other than the source's.
func forkSlotJSONLs(t *testing.T, cfg, srcSid string) []string {
	t.Helper()
	all, err := filepath.Glob(filepath.Join(cfg, "projects", "*", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range all {
		if filepath.Base(p) != srcSid+".jsonl" {
			out = append(out, p)
		}
	}
	return out
}

// pointForkMarkers lists the first-launch markers on disk (claude's own store, which is private).
func pointForkMarkers(t *testing.T) []string {
	t.Helper()
	dir := filepath.Dir(agents.NewSidStore("claude-pointfork").Path("x"))
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".") { // the store's own staging directory
			out = append(out, e.Name())
		}
	}
	return out
}

// A point fork whose launch fails before its meta is saved leaves no transcript and no marker:
// the retry runs under a new slug and nothing else would ever read or remove them.
func TestPointForkLaunchFailureLeavesNoOrphanedTranscriptOrMarker(t *testing.T) {
	p := newCreateProbe(t)
	cfg := filepath.Join(p.home, ".claude-fork-discard")
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	// new-session fails while the file exists; has-session always says there is no pane.
	logPath, failFile := failableTmux(t)
	bin := filepath.Join(filepath.Dir(logPath), "tmux")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TMUX_TEST_LOG\"\ncase \"$1\" in has-session) exit 1 ;; esac\ncase \"$*\" in *new-session*) [ -e \"$TMUX_TEST_FAIL\" ] && exit 1 ;; esac\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	src := session.Meta{Name: "fork-orphan-src", Dir: p.repo, Kind: session.KindClaude, Driver: session.DriverTUI}
	session.WriteMeta(src)
	srcSid := session.UUID(src.Dir, src.Name)
	pdir := filepath.Join(cfg, "projects", "-fork-discard")
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, srcSid+".jsonl"), []byte(forkTranscriptLines(t)), 0o600); err != nil {
		t.Fatal(err)
	}

	// First attempt: the pane cannot start, after the launch plan has written the transcript.
	if err := os.WriteFile(failFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rec := forkReq(t, src.Name, `{"at":"u2"}`)
	if rec.Code == http.StatusCreated {
		t.Fatalf("first fork = %d %s, want a launch failure", rec.Code, rec.Body)
	}
	if got := forkSlotJSONLs(t, cfg, srcSid); len(got) != 0 {
		t.Fatalf("the failed fork left a transcript behind: %v", got)
	}
	if got := session.ListMetas(); len(got) != 1 || got[0].Name != src.Name {
		t.Fatalf("the failed fork published a session: %v", got)
	}
	if got := pointForkMarkers(t); len(got) != 0 {
		t.Fatalf("the failed fork left a first-launch marker behind: %v", got)
	}

	// Retry under a new slug: it works, and the two attempts left exactly one transcript.
	if err := os.Remove(failFile); err != nil {
		t.Fatal(err)
	}
	rec = forkReq(t, src.Name, `{"at":"u2"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("retry fork = %d %s", rec.Code, rec.Body)
	}
	var wire struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil || wire.Name == "" {
		t.Fatalf("retry body: %v %s", err, rec.Body)
	}
	got := forkSlotJSONLs(t, cfg, srcSid)
	want := session.UUID(src.Dir, wire.Name) + ".jsonl"
	if len(got) != 1 || filepath.Base(got[0]) != want {
		t.Fatalf("transcripts after the retry = %v, want only %s", got, want)
	}
	if !claude.SessionJSONLExists(session.UUID(src.Dir, wire.Name)) {
		t.Fatal("the published fork has no transcript")
	}
}

type discardRecorderAgent struct {
	agents.Agent
	discarded *[]string
}

func (a discardRecorderAgent) DiscardForkLaunch(m session.Meta) error {
	*a.discarded = append(*a.discarded, m.Name)
	return nil
}

// Files under a pane that could not be stopped are not ours to delete: the discard waits for the
// slot to be quiet, and a tmux that cannot answer counts as a pane that may be running.
func TestDiscardUnpublishedForkSkipsASlotWhosePaneMayBeAlive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		list    string // what the fake tmux does for list-sessions
		discard bool
	}{
		{"pane listed", `printf '%s\n' "$AF_TEST_PANE_NAME"`, false},
		{"tmux cannot answer", `exit 2`, false},
		{"no pane", `exit 0`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logPath, _ := failableTmux(t)
			bin := filepath.Join(filepath.Dir(logPath), "tmux")
			t.Setenv("AF_TEST_PANE_NAME", session.TmuxName("fork-live"))
			if err := os.WriteFile(bin, []byte("#!/bin/sh\ncase \"$1\" in list-sessions) "+tc.list+" ;; esac\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			var got []string
			ag := discardRecorderAgent{Agent: AgentOf(session.KindClaude), discarded: &got}
			discardUnpublishedLaunch(ag, session.Meta{Name: "fork-live", Dir: t.TempDir(), Kind: session.KindClaude, ForkFrom: "src"})
			if tc.discard != (len(got) == 1) {
				t.Errorf("discarded = %v, want discard=%v", got, tc.discard)
			}
		})
	}
}

// The meta cannot be written after the pane started (here: the sessions directory is read-only).
// The pane is stopped, and the fork's transcript and marker go with it.
func TestPointForkMetaWriteFailureLeavesNoOrphanedTranscriptOrMarker(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a read-only directory does not stop root")
	}
	p := newCreateProbe(t)
	cfg := filepath.Join(p.home, ".claude-fork-discard")
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	logPath, _ := failableTmux(t)
	bin := filepath.Join(filepath.Dir(logPath), "tmux")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$TMUX_TEST_LOG\"\ncase \"$1\" in has-session) exit 1 ;; esac\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	src := session.Meta{Name: "fork-meta-src", Dir: p.repo, Kind: session.KindClaude, Driver: session.DriverTUI}
	session.WriteMeta(src)
	srcSid := session.UUID(src.Dir, src.Name)
	pdir := filepath.Join(cfg, "projects", "-fork-discard")
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, srcSid+".jsonl"), []byte(forkTranscriptLines(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(session.MetaDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(session.MetaDir(), 0o700) })

	rec := forkReq(t, src.Name, `{"at":"u2"}`)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), errCodeMetaWriteFailed) {
		t.Fatalf("fork = %d %s, want meta_write_failed", rec.Code, rec.Body)
	}
	log, _ := os.ReadFile(logPath)
	if !strings.Contains(string(log), "new-session ") || !strings.Contains(string(log), "kill-session -t ") {
		t.Fatalf("the unpublished pane was not started and stopped: %s", log)
	}
	if got := forkSlotJSONLs(t, cfg, srcSid); len(got) != 0 {
		t.Fatalf("the unpublished fork left a transcript behind: %v", got)
	}
	if got := pointForkMarkers(t); len(got) != 0 {
		t.Fatalf("the unpublished fork left a marker behind: %v", got)
	}
}
