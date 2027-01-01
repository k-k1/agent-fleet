package sessionx

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// publishSession writes the metas an injection needs: nothing is recorded for a session that has none.
func publishSession(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		session.WriteMeta(session.Meta{Name: n, Dir: t.TempDir(), Kind: session.KindClaude})
	}
}

// A sender that read the session before its delete records after it: the text must not come back
// to disk, where nothing would remove it again.
func TestInjectionIsNotRecordedForADeletedSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	publishSession(t, "sgone1")
	recordOperatorInjection("sgone1", "before")
	WithSessionMetaLock(func() {
		release, err := session.RemoveMetaAndLineage("sgone1")
		if err != nil {
			t.Fatal(err)
		}
		release()
	})
	if err := RemoveSessionInjections("sgone1"); err != nil {
		t.Fatal(err)
	}
	recordOperatorInjection("sgone1", "after")
	if _, err := os.Stat(SessionInjectionsPath("sgone1")); !os.IsNotExist(err) {
		t.Fatalf("a late record outlived the session: %v", err)
	}
}

// Operator-injected prompts (docs/log/30 ②) must tag ONLY the matching user turns, leaving the
// user's own prompts and assistant turns untouched — even when an assistant happens to echo
// the injected text.
func TestOperatorInjectionTagging(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	publishSession(t, "slot01")
	recordOperatorInjection("slot01", "  リファクタして  ") // trimmed on store
	recordOperatorInjection("slot01", "テストも直して")
	recordOperatorInjection("slot01", "リファクタして")            // dup of the first (post-trim) — no growth
	recordInjection("slot01", "スマホから返信", TurnSourceDiscord) // chat-bridge origin (docs/log/37 P2a)

	if got := operatorInjections("slot01"); len(got) != 3 {
		t.Fatalf("store should hold 3 distinct texts, got %d: %v", len(got), got)
	}

	turns := []transcript.Turn{
		{Role: "user", Text: "リファクタして"},      // operator (matches, trimmed)
		{Role: "user", Text: "自分で打った質問"},     // user's own — untagged
		{Role: "assistant", Text: "テストも直して"}, // assistant echo — never tagged (role guard)
		{Role: "user", Text: "  テストも直して  "},  // operator (matches after trim)
		{Role: "user", Text: "スマホから返信"},      // chat bridge → "discord"
	}
	tagInjectedTurns("slot01", turns)

	want := []string{TurnSourceOperator, "", "", TurnSourceOperator, TurnSourceDiscord}
	for i, w := range want {
		if turns[i].Source != w {
			t.Errorf("turn %d (%q %q): Source = %q, want %q", i, turns[i].Role, turns[i].Text, turns[i].Source, w)
		}
	}
}

// A session with no operator injections is a cheap no-op — nothing gets tagged.
func TestOperatorInjectionTaggingEmpty(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	turns := []transcript.Turn{{Role: "user", Text: "ふつうの入力"}}
	tagInjectedTurns("slot02", turns)
	if turns[0].Source != "" {
		t.Errorf("no injections recorded, want empty Source, got %q", turns[0].Source)
	}
}

// The store stays bounded: past the cap, only the newest maxOperatorInjections survive.
func TestOperatorInjectionCap(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	publishSession(t, "slot03")
	for i := 0; i < maxOperatorInjections+20; i++ {
		recordOperatorInjection("slot03", string(rune('A'+i%26))+"-prompt-"+itoa(i))
	}
	if got := len(operatorInjections("slot03")); got != maxOperatorInjections {
		t.Fatalf("store not capped: len = %d, want %d", got, maxOperatorInjections)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// Schedule-driven injections (docs/log/38) tag with their own origins — and a slash-command
// injection must tag its <command-*> tag-block turn (either tag order), since the
// transcript never contains the raw "/scout" text that was recorded.
func TestScheduleInjectionTaggingCommandForm(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	publishSession(t, "slot04")
	recordInjection("slot04", "/scout", TurnSourceSchedule)
	recordInjection("slot04", "/review 今日の差分", TurnSourceScheduleManual)

	turns := []transcript.Turn{
		// Skill invocation (measured on 2.1.215): <command-message> FIRST.
		{Role: "user", Text: "<command-message>scout</command-message>\n<command-name>/scout</command-name>"},
		// Built-in style: <command-name> first, args carried separately.
		{Role: "user", Text: "<command-name>/review</command-name><command-message>review</command-message><command-args>今日の差分</command-args>"},
		// Prose merely quoting the tag must NOT match (leading-tag guard).
		{Role: "user", Text: "この <command-name>/scout</command-name> という記録について教えて"},
		{Role: "user", Text: "/scout"}, // raw text form still matches directly
	}
	tagInjectedTurns("slot04", turns)

	want := []string{TurnSourceSchedule, TurnSourceScheduleManual, "", TurnSourceSchedule}
	for i, w := range want {
		if turns[i].Source != w {
			t.Errorf("turn %d (%q): Source = %q, want %q", i, turns[i].Text, turns[i].Source, w)
		}
	}
}

// scheduleInjectionSource is the report_to-independent half of the whitelist: ONLY a
// schedule origin passes, so it can gate "remember this even without report_to" without
// turning plain Console input into an operator badge.
func TestScheduleInjectionSource(t *testing.T) {
	for in, want := range map[string]string{
		"schedule":        TurnSourceSchedule,
		"schedule-manual": TurnSourceScheduleManual,
		"":                "",
		"operator":        "",
		"evil-badge":      "",
	} {
		if got := scheduleInjectionSource(in); got != want {
			t.Errorf("scheduleInjectionSource(%q) = %q, want %q", in, got, want)
		}
	}
}

// badgeOriginOf is the only place that maps one injection to one mirror badge. This table
// exists so TUI and managed cannot drift the way two separately written switches did, where
// one side dropped an origin. "" means "the user typed it themselves = no badge" and must
// never be filled in here — fill it and plain input starts wearing an operator badge.
func TestBadgeOriginOf(t *testing.T) {
	cases := []struct{ peerFrom, reportTo, source, want string }{
		{peerFrom: "sender", want: turnSourcePeer},
		{peerFrom: "sender", source: "schedule", want: turnSourcePeer}, // peer wins
		{reportTo: "conv1", want: TurnSourceOperator},
		{reportTo: "conv1", source: "schedule", want: TurnSourceSchedule},
		{source: "schedule", want: TurnSourceSchedule},              // scheduled run with report OFF
		{source: "schedule-manual", want: TurnSourceScheduleManual}, // fired by hand
		{want: ""},                       // plain Console input
		{source: "evil-badge", want: ""}, // unknown without report_to counts as plain input
	}
	for _, c := range cases {
		if got := badgeOriginOf(c.peerFrom, c.reportTo, c.source); got != c.want {
			t.Errorf("badgeOriginOf(%q, %q, %q) = %q, want %q", c.peerFrom, c.reportTo, c.source, got, c.want)
		}
	}
}

// injectionSource whitelists what callers may record: schedule origins pass through,
// anything unknown (or empty) degrades to operator — no arbitrary badge strings.
func TestInjectionSourceWhitelist(t *testing.T) {
	for in, want := range map[string]string{
		"schedule":        TurnSourceSchedule,
		"schedule-manual": TurnSourceScheduleManual,
		"":                TurnSourceOperator,
		"evil-badge":      TurnSourceOperator,
	} {
		if got := injectionSource(in); got != want {
			t.Errorf("injectionSource(%q) = %q, want %q", in, got, want)
		}
	}
}

// claude is typed its image paths backticked (claude.QuoteImagePaths), so its turn records
// that form; an injected image-bearing prompt must still carry its source badge.
func TestInjectionTaggingQuotedImagePaths(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const p = "/home/dev/.cache/agent-fleet/pasted/sid/paste-1.png"
	publishSession(t, "slot05")
	recordInjection("slot05", "確認して Open the following file(s) with the Read tool: "+p, TurnSourceSchedule)
	turns := []transcript.Turn{
		{Role: "user", Text: "確認して Open the following file(s) with the Read tool: `" + p + "`"}, // claude
		{Role: "user", Text: "確認して Open the following file(s) with the Read tool: " + p},        // other kinds, older turns
	}
	tagInjectedTurns("slot05", turns)
	for i, tr := range turns {
		if tr.Source != TurnSourceSchedule {
			t.Errorf("turn %d: Source = %q, want %q", i, tr.Source, TurnSourceSchedule)
		}
	}
}

// claude is typed the prompt without its held bidi controls (claude.ShapePrompt), and records
// it that way; a scheduled prompt pasted with an LRM must still carry its source badge.
func TestInjectionTaggingHeldBidiRemoved(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	publishSession(t, "slot06")
	recordInjection("slot06", "日報\u200e をまとめて", TurnSourceSchedule)
	turns := []transcript.Turn{{Role: "user", Text: "日報 をまとめて"}}
	tagInjectedTurns("slot06", turns)
	if turns[0].Source != TurnSourceSchedule {
		t.Errorf("Source = %q, want %q", turns[0].Source, TurnSourceSchedule)
	}
}

// A Managed driver takes attachments beside the text, so the record has the text without them,
// while the log of some kinds has them in the turn (#7455). Codex's form is as measured on 0.180.0.
func TestTagInjectedTurnsWithAttachments(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const (
		png   = "/p/pasted/k/paste-1.png"
		txt   = "/p/pasted/k/paste-3-a.txt"
		pic   = `<image name=[Image #1] path="` + png + `"></image>`
		list  = "\n\n添付ファイル:\n" + txt
		line  = " Look at the following file(s): " + png + " " + txt
		block = "[agent-fleet:project id=p1]\nTest both.\n[/agent-fleet:project]"
		task  = block + "\n\nWhat is in the picture?"
	)
	held := agents.MarkHeldInstruction("run it", time.Unix(1_800_000_000, 0))
	cases := []struct {
		name, kind, record string
		files              []string
		logged             string
		hit                bool
	}{
		{"codex picture and task", session.KindCodex, task, []string{png}, task + pic, true},
		{"codex picture alone", session.KindCodex, block, []string{png}, block + pic, true},
		{"codex picture and a file", session.KindCodex, task, []string{png, txt}, task + list + pic, true},
		{"codex task that ends like a list", session.KindCodex, task + list, []string{txt}, task + list + list, true},
		{"codex held instruction", session.KindCodex, "run it", []string{png}, held + pic, true},
		{"codex task that ends like a held mark", session.KindCodex, held, []string{png}, held + pic, true},
		{"pi held instruction", session.KindPi, "run it", []string{png, txt}, held + line, true},
		{"pi task that ends like a held mark", session.KindPi, held, []string{png, txt}, held + line, true},
		{"codex other words", session.KindCodex, "run it", []string{png}, "run it now" + pic, false},
		{"codex other picture", session.KindCodex, "run it", []string{png}, "run it" + strings.Replace(pic, "paste-1", "paste-9", 1), false},
		{"codex words like a list", session.KindCodex, "run it", nil, "run it" + list, false},
		{"codex words like a tag", session.KindCodex, "run it", nil, "run it" + pic, false},
		{"pi files", session.KindPi, task, []string{png, txt}, task + line, true},
		{"pi words like the line", session.KindPi, "run it", nil, "run it" + line, false},
		{"a kind that adds nothing", session.KindClaude, "run it", []string{png}, "run it" + pic, false},
	}
	for i, c := range cases {
		name := fmt.Sprintf("satt%02d", i)
		session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: c.kind})
		storeInjection(name, injectedPrompt{Text: c.record, Source: TurnSourceSchedule, Block: block, Files: c.files})
		turns := []transcript.Turn{{Role: "user", Text: c.logged}}
		tagInjectedTurns(name, turns)
		if got := turns[0].Source == TurnSourceSchedule; got != c.hit || turns[0].Project != c.hit {
			t.Errorf("%s: source %q, project %v, want a match %v", c.name, turns[0].Source, turns[0].Project, c.hit)
		}
	}
}

// The same text sent with other files is another record: the earlier turn keeps its badge, and the
// latest origin still wins for the text alone.
func TestTheSameTextWithOtherFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.WriteMeta(session.Meta{Name: "ssame1", Dir: t.TempDir(), Kind: session.KindCodex})
	tag := func(path string) string { return `<image name=[Image #1] path="` + path + `"></image>` }
	recordInjection("ssame1", "review", TurnSourceSchedule, "/p/a.png")
	recordInjection("ssame1", "review", TurnSourceOperator)
	recordInjection("ssame1", "review", TurnSourceSchedule, "/p/b.png")
	recordInjection("ssame1", "review", TurnSourceMCP)
	turns := []transcript.Turn{
		{Role: "user", Text: "review" + tag("/p/a.png")},
		{Role: "user", Text: "review" + tag("/p/b.png")},
		{Role: "user", Text: "review"},
	}
	tagInjectedTurns("ssame1", turns)
	for i, want := range []string{TurnSourceSchedule, TurnSourceSchedule, TurnSourceMCP} {
		if turns[i].Source != want {
			t.Errorf("turn %d: source %q, want %q", i, turns[i].Source, want)
		}
	}
	if n := len(operatorInjections("ssame1")); n != 3 {
		t.Errorf("%d records, want 3", n)
	}
}

// An input with a source and files of its own is recorded with them.
func TestAManagedInputRecordsItsFiles(t *testing.T) {
	p := newProjectProbe(t)
	m := p.launch(map[string]any{"kind": "codex", "driver": "managed", "initial_prompt": "Look.", "project_files": true})
	lease, err := lifegate.Enter(context.Background(), m.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	rec := httptest.NewRecorder()
	run := arrival{Time: time.Now(), run: true}
	handleManagedInputPrompt(lease, rec, m, "check this", []string{"/p/a.png"}, "", "", TurnSourceSchedule, "",
		agents.ScheduleRef{}, nil, true, true, run)
	if sent := p.sent[len(p.sent)-1]; !sent.RunAt.Equal(run.Time) {
		t.Errorf("sent as of a run of %v", sent.RunAt)
	}
	turns := []transcript.Turn{{Role: "user", Text: `check this<image name=[Image #1] path="/p/a.png"></image>`}}
	tagInjectedTurns(m.Name, turns)
	if turns[0].Source != TurnSourceSchedule {
		t.Errorf("status %d %s, source %q", rec.Code, rec.Body, turns[0].Source)
	}
}

// A session is an orphan only when nothing of its meta is left: an unreadable one is in doubt and
// one set aside as broken can be repaired.
func TestOrphanInjections(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", "")
	names := []string{"sorph1", "sorph2", "sorph3", "sorph4"}
	publishSession(t, names...)
	for _, n := range names {
		recordOperatorInjection(n, "text of "+n)
	}
	if err := os.Remove(session.MetaPath("sorph1")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(session.MetaPath("sorph2"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(session.MetaPath("sorph3"), brokenMetaName("sorph3")); err != nil {
		t.Fatal(err)
	}
	got, err := OrphanInjections()
	if err != nil || !slices.Equal(got, []string{"sorph1"}) {
		t.Fatalf("orphans = %q, %v", got, err)
	}
	for name, want := range map[string]bool{"sorph1": true, "sorph2": false, "sorph4": false} {
		removed, err := RemoveOrphanInjections(name)
		if err != nil || removed != want {
			t.Errorf("%s: removed = %v, %v; want %v", name, removed, err, want)
		}
		if _, err := os.Stat(SessionInjectionsPath(name)); os.IsNotExist(err) != want {
			t.Errorf("%s: stat = %v", name, err)
		}
	}

	// Without the session directory every record would look orphaned.
	if err := os.RemoveAll(session.MetaDir()); err != nil {
		t.Fatal(err)
	}
	if got, err := OrphanInjections(); err == nil || got != nil {
		t.Fatalf("no session directory: orphans = %q, %v", got, err)
	}
}

// What a killed Agent left unfinished holds the prompt's text too. A finished record stays.
func TestClearStagedInjections(t *testing.T) {
	// A home is a name, not a pattern: as one, this would match its neighbour home1.
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home1"))
	publishSession(t, "sother1")
	recordOperatorInjection("sother1", "kept")
	other := filepath.Join(injectionStore.Dir(), fstore.StagingSubdir, "sother1.123")
	if err := os.WriteFile(other, []byte("prompt"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(root, "home[1]"))
	if err := ClearStagedInjections(); err != nil {
		t.Fatalf("no store yet: %v", err)
	}
	publishSession(t, "sstage1")
	recordOperatorInjection("sstage1", "kept")
	dir := injectionStore.Dir()
	staged := []string{filepath.Join(dir, fstore.StagingSubdir, "sgone2.123"), filepath.Join(dir, ".restore-456")}
	for _, p := range staged {
		if err := os.WriteFile(p, []byte("prompt"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := ClearStagedInjections(); err != nil {
		t.Fatal(err)
	}
	for _, p := range staged {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s stayed: %v", filepath.Base(p), err)
		}
	}
	if got := operatorInjections("sstage1"); !slices.Equal(got, []string{"kept"}) {
		t.Errorf("record = %q", got)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("a file of another home: %v", err)
	}

	// A directory that cannot be listed may hold such a copy, so it is reported.
	if err := os.RemoveAll(filepath.Join(dir, fstore.StagingSubdir)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fstore.StagingSubdir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ClearStagedInjections(); err == nil {
		t.Error("a staging directory that cannot be listed was not reported")
	}
}
