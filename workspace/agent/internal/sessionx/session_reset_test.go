package sessionx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const clearedSID = "22222222-0000-4000-8000-00000000000b"

// writeLog puts a conversation log where claude would, one user row and one answer per pair.
func writeLog(t *testing.T, cfg, id string, says ...string) {
	t.Helper()
	dir := filepath.Join(cfg, "projects", "-tmp-repo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i, s := range says {
		u := id + "-" + strconv.Itoa(i)
		b.WriteString(`{"type":"user","uuid":"` + u + `","timestamp":"2027-01-01T00:00:00Z","message":{"role":"user","content":"` + s + `"}}` + "\n")
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

type messagesPage struct {
	Messages []struct {
		Idx      int    `json:"idx"`
		Text     string `json:"text"`
		Reset    bool   `json:"reset"`
		AnchorID string `json:"anchorId"`
	} `json:"messages"`
	Cursor  int  `json:"cursor"`
	Reset   bool `json:"reset"`
	HasMore bool `json:"hasMore"`
}

func pageOf(t *testing.T, name, query string) (messagesPage, []string) {
	t.Helper()
	var p messagesPage
	if err := json.Unmarshal(getMessagesBody(t, name, query), &p); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range p.Messages {
		texts = append(texts, m.Text)
	}
	return p, texts
}

// A mirror that holds the conversation when /clear arrives goes on from its cursor into the divider
// and the new one, and pages back across it.
func TestMessagesRunOnAcrossAReset(t *testing.T) {
	c := newCarriedEnv(t, "")
	_ = c
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: dir})
	slot := session.UUID(dir, "s")
	writeLog(t, cfg, slot, "one", "two")
	first, texts := pageOf(t, "s", "tail=1&limit=50")
	if !slices.Equal(texts, []string{"one", "two"}) || first.Cursor != 2 {
		t.Fatalf("before: %q cursor %d", texts, first.Cursor)
	}

	t.Setenv("AF_SESSION_NAME", "s")
	writeLog(t, cfg, clearedSID, "three")
	claude.NormalizeHookStartSID(clearedSID, "clear")

	next, texts := pageOf(t, "s", "since="+strconv.Itoa(first.Cursor))
	if next.Reset || !slices.Equal(texts, []string{"Conversation reset", "three"}) || next.Cursor != 4 {
		t.Fatalf("after: %q cursor %d reset %v", texts, next.Cursor, next.Reset)
	}
	if !next.Messages[0].Reset || next.Messages[1].AnchorID == "" {
		t.Errorf("divider %+v, current turn %+v", next.Messages[0], next.Messages[1])
	}
	older, texts := pageOf(t, "s", "before=2&limit=50")
	if older.HasMore || !slices.Equal(texts, []string{"one", "two"}) {
		t.Fatalf("older: %q hasMore %v", texts, older.HasMore)
	}
	for _, m := range older.Messages {
		if m.AnchorID != "" {
			t.Errorf("a turn of the left conversation offers a fork: %+v", m)
		}
	}
}

// /clear gives the coordinator its block again, composed from what the project says now, and keeps
// it for a later compaction. Nobody without one gets one.
func TestTheCoordinatorGetsItsBlockAfterAReset(t *testing.T) {
	p := newCoordinatorProbe(t)
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	first := p.coordinator(nil)
	slot := session.UUID(first.Dir, first.Name)
	writeLog(t, cfg, slot, "one")
	now, err := projectx.Get(p.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := projectx.Update(t.Context(), now.ID, now.Revision, projectx.Draft{Name: now.Name, Instructions: "Changed.",
		Repos: []projectx.RepoRef{{Folder: "app"}}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_SESSION_NAME", first.Name)

	out := runHook(t, clearedSID, "clear", "0")
	if !strings.Contains(out, "Changed.") || !strings.Contains(out, "you do not implement") {
		t.Fatalf("after /clear the hook printed %q", out)
	}
	if stored, _ := projectPrompts.Read(first.Name); !strings.Contains(stored.Block, "Changed.") {
		t.Errorf("the block of a later compaction: %q", stored.Block)
	}
	// A stop right after /clear can leave no log: the launch after it is claude's "startup".
	if out = runHook(t, clearedSID, "startup", "0"); !strings.Contains(out, "Changed.") {
		t.Errorf("the launch of the emptied conversation printed %q", out)
	}
	claude.NoteTalked(slot)
	if out = runHook(t, clearedSID, "startup", "0"); out != "" {
		t.Errorf("startup after a turn printed %q", out)
	}

	status, member := p.signed(HandleProjectLaunch, map[string]any{"kind": "claude", "project_id": p.project.ID,
		"project_repo": "app", "initial_prompt": "Look."})
	if status/100 != 2 {
		t.Fatalf("launch: %d %v", status, member)
	}
	m, _ := session.ReadMeta(member["name"].(string))
	writeLog(t, cfg, session.UUID(m.Dir, m.Name), "hi")
	t.Setenv("AF_SESSION_NAME", m.Name)
	if out = runHook(t, "33333333-0000-4000-8000-00000000000c", "clear", "0"); out != "" {
		t.Errorf("a session with no block got %q", out)
	}
}

// A repository session has a block after a compaction, so a reset gives it back too.
func TestTheRepositorySessionGetsItsBlockAfterAReset(t *testing.T) {
	project := repoSessionEnv(t)
	writeCoordinatorRef(project, coordinatorRef{})
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	m := readChildMeta(t, "repo")
	m.Kind = session.KindClaude
	saveMeta(t, m)
	if err := repositoryBlocks.Write("repo", repositoryBlock{Project: project, Block: "Look after app."}); err != nil {
		t.Fatal(err)
	}
	writeLog(t, cfg, session.UUID(m.Dir, m.Name), "one")
	t.Setenv("AF_SESSION_NAME", "repo")
	if out := runHook(t, clearedSID, "clear", "0"); !strings.Contains(out, "Look after app.") {
		t.Errorf("after /clear the repository session got %q", out)
	}
}

// A stop after the new log appeared and before the block did: the resume gives it, once.
func TestAResumeOfAClearedConversationGivesTheBlock(t *testing.T) {
	project := repoSessionEnv(t)
	writeCoordinatorRef(project, coordinatorRef{})
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	m := readChildMeta(t, "repo")
	m.Kind = session.KindClaude
	saveMeta(t, m)
	if err := repositoryBlocks.Write("repo", repositoryBlock{Project: project, Block: "Look after app."}); err != nil {
		t.Fatal(err)
	}
	writeLog(t, cfg, session.UUID(m.Dir, m.Name), "one")
	t.Setenv("AF_SESSION_NAME", "repo")
	claude.NormalizeHookStartSID(clearedSID, "clear")
	writeLog(t, cfg, clearedSID, "/clear")
	if out := runHook(t, clearedSID, "resume", "0"); !strings.Contains(out, "Look after app.") || !strings.Contains(out, claude.ResetBlockMarker) {
		t.Errorf("the resume got %q", out)
	}
}

// A fork that was reset shows its own empty conversation, not its source's again.
func TestAResetForkDoesNotPreviewItsSource(t *testing.T) {
	c := newCarriedEnv(t, "")
	_ = c
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	dir := t.TempDir()
	source := "44444444-0000-4000-8000-00000000000d"
	writeLog(t, cfg, source, "from the source")
	session.WriteMeta(session.Meta{Name: "f", Kind: session.KindClaude, Dir: dir, ForkFrom: source})
	slot := session.UUID(dir, "f")
	if _, texts := pageOf(t, "f", "tail=1&limit=50"); !slices.Equal(texts, []string{"from the source"}) {
		t.Fatalf("before the fork wrote anything: %q", texts)
	}
	writeLog(t, cfg, slot, "own")
	t.Setenv("AF_SESSION_NAME", "f")
	claude.NormalizeHookStartSID(clearedSID, "clear")
	if _, texts := pageOf(t, "f", "tail=1&limit=50"); !slices.Equal(texts, []string{"own", "Conversation reset"}) {
		t.Errorf("after the reset: %q", texts)
	}
}

// The route a hook process hands a change to: it records one of a claude session of this Workspace.
func TestTheAgentTakesAChangeFromAHook(t *testing.T) {
	c := newCarriedEnv(t, "")
	_ = c
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: "s", Kind: session.KindClaude, Dir: dir})
	slot := session.UUID(dir, "s")
	writeLog(t, cfg, slot, "one")
	post := func(name string) (int, string) {
		body := `{"live":"` + clearedSID + `","source":"clear","at":` + strconv.FormatInt(time.Now().UnixNano(), 10) + `}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/conversation-switch", strings.NewReader(body))
		req.SetPathValue("name", name)
		HandleClaudeConversation(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, _ := post("nobody"); code != http.StatusNotFound {
		t.Errorf("an unknown session: %d", code)
	}
	if code, body := post("s"); code != http.StatusOK || !strings.Contains(body, `"held":true`) || claude.LiveSID(slot) != clearedSID {
		t.Errorf("%d %s, live %q", code, body, claude.LiveSID(slot))
	}
}
