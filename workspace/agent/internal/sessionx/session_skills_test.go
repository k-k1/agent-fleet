package sessionx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/muse"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetskills"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestClaudeSkills(t *testing.T) {
	dir := t.TempDir()
	project := filepath.Join(dir, ".claude")
	user := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", user)
	// project skill with complete frontmatter (argument-hint / user-invocable are read too)
	writeFile(t, filepath.Join(project, "skills", "proofread", "SKILL.md"),
		"---\nname: proofread\ndescription: 原稿の形式整備\nargument-hint: \"<章番号>\"\n---\nbody")
	// user-invocable: false is excluded
	writeFile(t, filepath.Join(project, "skills", "internal-only", "SKILL.md"),
		"---\nname: internal-only\nuser-invocable: false\n---\nbody")
	// no name: fall back to the directory name
	writeFile(t, filepath.Join(project, "skills", "ledger", "SKILL.md"), "no frontmatter")
	// project command: a subdirectory is not part of the slash name (the file name is the invocation name)
	writeFile(t, filepath.Join(project, "commands", "git", "commit.md"),
		"---\ndescription: ステージ済みをコミット\nargument-hint: \"[message]\"\n---\nbody")
	// user skill: same name as a project one loses to it; a different name survives
	writeFile(t, filepath.Join(user, "skills", "proofread", "SKILL.md"),
		"---\nname: proofread\ndescription: user 側の同名（負けるべき）\n---\nbody")
	writeFile(t, filepath.Join(user, "skills", "handoff", "SKILL.md"),
		"---\nname: handoff\ndescription: 引き継ぎ\n---\nbody")
	// within one root, a skill beats a command
	writeFile(t, filepath.Join(project, "commands", "proofread.md"), "command twin")

	got := scanLayout(layoutOf(t, session.KindClaude), dir, dir)
	want := map[string][3]string{ // name → {source, type, description}
		"proofread": {"project", "skill", "原稿の形式整備"},
		"ledger":    {"project", "skill", ""},
		"commit":    {"project", "command", "ステージ済みをコミット"},
		"handoff":   {"user", "skill", "引き継ぎ"},
	}
	if len(got) != len(want) {
		t.Fatalf("want %d entries, got %d: %#v", len(want), len(got), got)
	}
	for _, sk := range got {
		w, ok := want[sk.Name]
		if !ok {
			t.Errorf("unexpected entry %#v", sk)
			continue
		}
		if sk.Source != w[0] || sk.Type != w[1] || sk.Description != w[2] {
			t.Errorf("%s = %#v, want source=%s type=%s desc=%q", sk.Name, sk, w[0], w[1], w[2])
		}
	}
	for _, sk := range got {
		if sk.Name == "proofread" && sk.ArgumentHint != "<章番号>" {
			t.Errorf("argument-hint not parsed: %#v", sk)
		}
	}
	// sorted by name ascending, and invoke must be the slash form
	for i := 1; i < len(got); i++ {
		if got[i-1].Name > got[i].Name {
			t.Errorf("not sorted: %s > %s", got[i-1].Name, got[i].Name)
		}
	}
	for _, sk := range got {
		if sk.Invoke != "/"+sk.Name+" " {
			t.Errorf("invoke = %q for %s", sk.Invoke, sk.Name)
		}
	}
}

// A session launched with a Subdir runs BELOW the working copy root, and claude then reads the
// .claude directory of the CWD, of every folder in between, and of the ancestors above the working
// copy — stopping at $HOME (measured 2026-09-12, docs/log/50 §10). Scanning meta.Dir alone hid all
// but one of them, so a skill the user could invoke by typing "/name" was missing from the picker.
func TestClaudeSkillsFollowsTheCWDChain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "af-claude"))
	repos := filepath.Join(home, "repos")
	dir := filepath.Join(repos, "wc")
	cwd := filepath.Join(dir, "path", "to")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	skill := func(base, name, desc string) {
		writeFile(t, filepath.Join(base, ".claude", "skills", name, "SKILL.md"),
			"---\nname: "+name+"\ndescription: "+desc+"\n---\nbody")
	}
	skill(home, "personal", "$HOME/.claude はパーソナル層＝CLAUDE_CONFIG_DIR に差し替わる（出てはいけない）")
	skill(repos, "crossrepo", "作業コピーの外・全レポ共通")
	skill(dir, "wcroot", "作業コピー直下")
	skill(cwd, "nearest", "CWD 直下")
	writeFile(t, filepath.Join(dir, "path", ".claude", "commands", "mid.md"),
		"---\ndescription: 途中の階層のコマンド\n---\nbody")
	// same name at two levels: the nearer one is what the CLI runs, so it must win here too
	skill(dir, "dup", "遠い方（負けるべき）")
	skill(cwd, "dup", "近い方")

	byName := map[string]sessionSkill{}
	for _, sk := range scanLayout(layoutOf(t, session.KindClaude), cwd, dir) {
		byName[sk.Name] = sk
	}
	if _, ok := byName["personal"]; ok {
		t.Errorf("$HOME/.claude/skills must not be scanned: %#v", byName["personal"])
	}
	for _, w := range []struct{ name, source, typ string }{
		{"nearest", "project", "skill"},
		{"mid", "project", "command"},
		{"wcroot", "project", "skill"},
		{"crossrepo", "user", "skill"}, // above the working copy: real, but not this repo's
	} {
		sk, ok := byName[w.name]
		if !ok {
			t.Errorf("%s missing from the chain: %#v", w.name, byName)
			continue
		}
		if sk.Source != w.source || sk.Type != w.typ || sk.Invoke != "/"+w.name+" " {
			t.Errorf("%s = %#v, want source=%s type=%s", w.name, sk, w.source, w.typ)
		}
	}
	if sk := byName["dup"]; sk.Description != "近い方" {
		t.Errorf("the nearer skill must win: %#v", sk)
	}
}

// codex stops at the git root and, with no .git anywhere above, reads the CWD alone (measured
// 2026-09-12 on 0.154). An SVN working copy has no .git, so offering the root's .codex/skills as
// "$name" would offer something codex cannot resolve.
func TestCodexSkillsStopsAtTheGitRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	dir := filepath.Join(home, "repos", "wc")
	cwd := filepath.Join(dir, "path", "to")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	for base, name := range map[string]string{dir: "wcroot", cwd: "nearest"} {
		writeFile(t, filepath.Join(base, ".codex", "skills", name, "SKILL.md"),
			"---\nname: "+name+"\ndescription: "+name+"\n---\nbody")
	}

	got := scanLayout(layoutOf(t, session.KindCodex), cwd, dir)
	if len(got) != 1 || got[0].Name != "nearest" {
		t.Fatalf("without .git codex reads the CWD alone, got %#v", got)
	}
	// positive control: the same tree with a git root reaches the working copy root
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	got = scanLayout(layoutOf(t, session.KindCodex), cwd, dir)
	if len(got) != 2 {
		t.Fatalf("with a git root both levels are in scope, got %#v", got)
	}
}

// The foreign entry's Path is pasted into a "read this path" prompt, so it has to resolve from the
// directory the agent actually runs in: relative while the tree is right there (unchanged for a
// session without a Subdir), absolute for a tree that sits above the CWD.
func TestForeignSkillPathResolvesFromTheCWD(t *testing.T) {
	dir := t.TempDir()
	cwd := filepath.Join(dir, "path", "to")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, ".claude", "skills", "up", "SKILL.md"), "---\nname: up\n---\nbody")
	writeFile(t, filepath.Join(cwd, ".claude", "skills", "here", "SKILL.md"), "---\nname: here\n---\nbody")

	byName := map[string]sessionSkill{}
	for _, sk := range appendForeignSkills(nil, chainUp(cwd, dir), cwd, nil, nil) {
		byName[sk.Name] = sk
	}
	if sk := byName["here"]; sk.Path != ".claude/skills/here/SKILL.md" || sk.Origin != ".claude" {
		t.Errorf("here = %#v", sk)
	}
	if sk := byName["up"]; sk.Path != filepath.Join(dir, ".claude", "skills", "up", "SKILL.md") {
		t.Errorf("a tree above the CWD needs an absolute path: %#v", sk)
	}
}

// lcpp reads a picked skill with its own read tool, which refuses anything outside the session's
// CWD (harness resolvePath). Launched into a Subdir, it must be offered neither a tree above the
// CWD nor a SKILL.md symlinked out of it; any other kind still gets the whole chain.
func TestLcppSubdirOffersOnlyReadableForeignSkills(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	dir := t.TempDir()
	cwd := filepath.Join(dir, "path", "to")
	writeFile(t, filepath.Join(dir, ".claude", "skills", "up", "SKILL.md"), "---\nname: up\n---\nbody")
	writeFile(t, filepath.Join(cwd, ".claude", "skills", "here", "SKILL.md"), "---\nname: here\n---\nbody")
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "linked", "SKILL.md"), "---\nname: linked\n---\nbody")
	if err := os.MkdirAll(filepath.Join(cwd, ".agents", "skills", "linked"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "linked", "SKILL.md"), filepath.Join(cwd, ".agents", "skills", "linked", "SKILL.md")); err != nil {
		t.Fatal(err)
	}

	list := func(name, kind string) map[string]sessionSkill {
		t.Helper()
		session.WriteMeta(session.Meta{Name: name, Dir: dir, Subdir: "path/to", Kind: kind})
		req := httptest.NewRequest(http.MethodGet, "/sessions/"+name+"/skills", nil)
		req.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		HandleSessionSkills(rec, req)
		var resp struct {
			Skills []sessionSkill `json:"skills"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		out := map[string]sessionSkill{}
		for _, sk := range resp.Skills {
			out[sk.Name] = sk
		}
		return out
	}

	lc := list("sub_lcpp", session.KindLcpp)
	if len(lc) != 1 || lc["here"].Path != ".claude/skills/here/SKILL.md" {
		t.Fatalf("lcpp should be offered only the skill inside its CWD, got %#v", lc)
	}
	// positive control: kiro (same foreign-only bucket, no CWD fence) still sees all three
	ki := list("sub_kiro", session.KindKiro)
	for _, name := range []string{"here", "up", "linked"} {
		if _, ok := ki[name]; !ok {
			t.Errorf("kiro lost %s: %#v", name, ki)
		}
	}
}

// codex: the SKILL.md convention is claude-compatible but invocation is a "$name" mention.
// The bundled .system entries get source "cli"; project .codex/skills wins over user
// $CODEX_HOME/skills, first one wins.
func TestCodexSkills(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	writeFile(t, filepath.Join(dir, ".codex", "skills", "deploy", "SKILL.md"),
		"---\nname: deploy\ndescription: project 側\n---\nbody")
	writeFile(t, filepath.Join(home, "skills", "deploy", "SKILL.md"),
		"---\nname: deploy\ndescription: user 側（負けるべき）\n---\nbody")
	writeFile(t, filepath.Join(home, "skills", "research", "SKILL.md"),
		"---\nname: research\ndescription: user スキル\n---\nbody")
	writeFile(t, filepath.Join(home, "skills", ".system", "imagegen", "SKILL.md"),
		"---\nname: imagegen\ndescription: 同梱\n---\nbody")

	got := scanLayout(layoutOf(t, session.KindCodex), dir, dir)
	byName := map[string]sessionSkill{}
	for _, sk := range got {
		byName[sk.Name] = sk
	}
	if len(got) != 3 {
		t.Fatalf("want 3, got %d: %#v", len(got), got)
	}
	if sk := byName["deploy"]; sk.Source != "project" || sk.Invoke != "$deploy " {
		t.Errorf("deploy = %#v", sk)
	}
	if sk := byName["research"]; sk.Source != "user" || sk.Invoke != "$research " {
		t.Errorf("research = %#v", sk)
	}
	if sk := byName["imagegen"]; sk.Source != "cli" {
		t.Errorf("imagegen = %#v", sk)
	}
}

// opencode: enumerates command md files (both the singular and plural directory names),
// project before user.
func TestOpencodeSkills(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeFile(t, filepath.Join(dir, ".opencode", "command", "deploy.md"),
		"---\ndescription: デプロイ\n---\nDeploy it.")
	writeFile(t, filepath.Join(dir, ".opencode", "commands", "lint.md"), "Lint it.")
	writeFile(t, filepath.Join(home, ".config", "opencode", "command", "deploy.md"),
		"---\ndescription: user 側（負けるべき）\n---\nbody")
	writeFile(t, filepath.Join(home, ".config", "opencode", "command", "share.md"),
		"---\ndescription: 共有\n---\nbody")

	got := scanLayout(layoutOf(t, session.KindOpencode), dir, dir)
	byName := map[string]sessionSkill{}
	for _, sk := range got {
		byName[sk.Name] = sk
	}
	if len(got) != 3 {
		t.Fatalf("want 3, got %d: %#v", len(got), got)
	}
	if sk := byName["deploy"]; sk.Source != "project" || sk.Description != "デプロイ" || sk.Invoke != "/deploy " {
		t.Errorf("deploy = %#v", sk)
	}
	if sk := byName["share"]; sk.Source != "user" {
		t.Errorf("share = %#v", sk)
	}
}

// cursor: the ACP advertised list wins (it holds builtin + global + project together);
// without it, fall back to the project's .cursor/commands + .cursor/skills.
func TestCursorSkills(t *testing.T) {
	dir := t.TempDir()
	name := "sk_cursor_scan"
	// The advertised list is process-wide: without this the next -count round never sees the
	// fallback.
	t.Cleanup(func() { agents.PublishCommands(name, nil) })
	writeFile(t, filepath.Join(dir, ".cursor", "commands", "probe.md"), "Say probe-ok.")
	writeFile(t, filepath.Join(dir, ".cursor", "skills", "helper", "SKILL.md"),
		"---\nname: helper\ndescription: 補助\n---\nbody")

	// advertised list has not arrived: fall back to the filesystem
	got := advertisedSkills(layoutOf(t, session.KindCursor), name, dir)
	if len(got) != 2 || got[0].Name != "helper" || got[1].Name != "probe" {
		t.Fatalf("fallback = %#v", got)
	}

	// once the advertised list arrives it is authoritative (bare names, on the assumption
	// the publisher already stripped the leading slash)
	agents.PublishCommands(name, []agents.AdvertisedCommand{
		{Name: "simplify", Description: "Find cleanups (global)"},
		{Name: "probe", Description: "AF probe (project)"},
	})
	got = advertisedSkills(layoutOf(t, session.KindCursor), name, dir)
	if len(got) != 2 {
		t.Fatalf("advertised = %#v", got)
	}
	for _, sk := range got {
		if sk.Source != "cli" || sk.Invoke != "/"+sk.Name+" " {
			t.Errorf("advertised entry = %#v", sk)
		}
	}
}

func TestHandleSessionSkills(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	// Every kind's user root is read as a foreign source now, so a real one on the test machine
	// would change the counts below.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".claude", "skills", "scout", "SKILL.md"),
		"---\nname: scout\ndescription: 調査\n---\nbody")
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir()) // the user root is empty
	// Stand in for the bundled-skill probe (never start a real claude from a test). The list
	// repeats a name the scan already found (scout — the probe sees user-level skills too), which
	// must not produce a duplicate.
	orig := claudeBundledSkills
	claudeBundledSkills = func() []string { return []string{"scout", "simplify", "dataviz"} }
	t.Cleanup(func() { claudeBundledSkills = orig })

	get := func(name string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/sessions/"+name+"/skills", nil)
		req.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		HandleSessionSkills(rec, req)
		return rec
	}

	// a claude session lists the worktree's skills
	session.WriteMeta(session.Meta{Name: "sk_claude", Dir: dir, Kind: session.KindClaude})
	rec := get("sk_claude")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct{ Skills []sessionSkill }
	resp.Skills = nil // reset so an omitempty field cannot inherit the previous element's value
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	// the worktree's own skill, plus the two bundled ones as "cli" (scout deduped, name order)
	if len(resp.Skills) != 3 || resp.Skills[0].Name != "dataviz" || resp.Skills[1].Name != "scout" || resp.Skills[2].Name != "simplify" {
		t.Fatalf("skills = %#v", resp.Skills)
	}
	if s := resp.Skills[1]; s.Source != "project" || s.Invoke != "/scout " {
		t.Errorf("scout = %#v", s)
	}
	if s := resp.Skills[0]; s.Source != "cli" || s.Type != "skill" || s.Invoke != "/dataviz " || s.Path != "" {
		t.Errorf("bundled dataviz = %#v", s)
	}

	// a codex session lists the native ones (.codex/skills, invoked as "$name") plus the
	// foreign ones (scout from .claude/skills — an injection candidate, so it carries
	// path/origin and an empty invoke)
	t.Setenv("CODEX_HOME", t.TempDir())
	writeFile(t, filepath.Join(dir, ".codex", "skills", "probe", "SKILL.md"),
		"---\nname: probe\ndescription: 検証\n---\nbody")
	session.WriteMeta(session.Meta{Name: "sk_codex", Dir: dir, Kind: session.KindCodex})
	rec = get("sk_codex")
	if rec.Code != http.StatusOK {
		t.Fatalf("codex status = %d", rec.Code)
	}
	resp.Skills = nil // reset so an omitempty field cannot inherit the previous element's value
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Skills) != 2 {
		t.Fatalf("codex skills = %#v", resp.Skills)
	}
	for _, sk := range resp.Skills {
		switch sk.Name {
		case "probe":
			if sk.Invoke != "$probe " || sk.Path != "" {
				t.Errorf("native probe = %#v", sk)
			}
		case "scout":
			if sk.Invoke != "" || sk.Path != ".claude/skills/scout/SKILL.md" || sk.Origin != ".claude" {
				t.Errorf("foreign scout = %#v", sk)
			}
		default:
			t.Errorf("unexpected %#v", sk)
		}
	}

	// a kiro session has no native skills, only foreign ones (injection works for any kind)
	session.WriteMeta(session.Meta{Name: "sk_kiro", Dir: dir, Kind: session.KindKiro})
	rec = get("sk_kiro")
	resp.Skills = nil // reset so an omitempty field cannot inherit the previous element's value
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Skills) != 2 { // .claude/scout + .codex/probe, both foreign
		t.Fatalf("kiro skills = %#v", resp.Skills)
	}
	for _, sk := range resp.Skills {
		if sk.Invoke != "" || sk.Path == "" {
			t.Errorf("kiro entry should be foreign: %#v", sk)
		}
	}

	// lcpp has no native skills either (ADR 0093 decision 5: "スキルは foreign のみ") — same
	// shape as kiro, not the default (no-skills) bucket.
	session.WriteMeta(session.Meta{Name: "sk_lcpp", Dir: dir, Kind: session.KindLcpp})
	rec = get("sk_lcpp")
	resp.Skills = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Skills) != 2 { // .claude/scout + .codex/probe, both foreign
		t.Fatalf("lcpp skills = %#v", resp.Skills)
	}
	for _, sk := range resp.Skills {
		if sk.Invoke != "" || sk.Path == "" {
			t.Errorf("lcpp entry should be foreign: %#v", sk)
		}
	}

	// muse with NO live host: `skill/list` has no session to ask about, so the picker falls back
	// to the foreign (injection) entries — which is also what muse had before P2-23 built the
	// native half. The fallback matters more than it looks: a native list that does not exist
	// must not claim `.agents/skills`, or a stopped session's picker would lose them entirely.
	session.WriteMeta(session.Meta{Name: "sk_muse", Dir: dir, Kind: session.KindMuse})
	rec = get("sk_muse")
	resp.Skills = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Skills) != 2 { // .claude/scout + .codex/probe, both foreign
		t.Fatalf("muse skills = %#v", resp.Skills)
	}
	for _, sk := range resp.Skills {
		if sk.Invoke != "" || sk.Path == "" {
			t.Errorf("muse entry should be foreign: %#v", sk)
		}
	}

	// an unsupported kind (shell) yields empty rather than an error: a forward-compatible contract
	session.WriteMeta(session.Meta{Name: "sk_shell", Dir: dir, Kind: session.KindShell})
	rec = get("sk_shell")
	if rec.Code != http.StatusOK {
		t.Fatalf("shell status = %d", rec.Code)
	}
	resp.Skills = nil // reset so an omitempty field cannot inherit the previous element's value
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Skills) != 0 {
		t.Fatalf("shell skills should be empty: %#v", resp.Skills)
	}

	// unknown session: 404
	if rec := get("sk_nope"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing session status = %d", rec.Code)
	}
}

// The launch modal asks before any session exists: the list comes from the repository's
// working copy (plus ?subdir=) for the ?kind= it is about to start, and nothing that needs a
// running process is consulted — not even a session that happens to share the repo.
func TestHandleRepoSkills(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	orig := claudeBundledSkills
	claudeBundledSkills = func() []string { return []string{"simplify"} }
	t.Cleanup(func() { claudeBundledSkills = orig })
	origMuse := museNativeSkills
	museNativeSkills = func(string) []muse.Skill {
		t.Error("a session-less list asked a muse host")
		return nil
	}
	t.Cleanup(func() { museNativeSkills = origMuse })

	dir := filepath.Join(home, "repos", "demo")
	writeFile(t, filepath.Join(dir, ".claude", "skills", "scout", "SKILL.md"),
		"---\nname: scout\ndescription: 調査\n---\nbody")
	writeFile(t, filepath.Join(dir, "web", ".claude", "commands", "lint.md"), "lint it")
	writeFile(t, filepath.Join(dir, ".agents", "skills", "importer", "SKILL.md"), "body")
	writeFile(t, filepath.Join(dir, ".cursor", "commands", "probe.md"), "Say probe-ok.")

	get := func(query string) (int, []sessionSkill) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/repos/demo/skills?"+query, nil)
		req.SetPathValue("name", "demo")
		rec := httptest.NewRecorder()
		HandleRepoSkills(rec, req)
		var resp struct{ Skills []sessionSkill }
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, resp.Skills
	}
	names := func(sk []sessionSkill) map[string]sessionSkill {
		out := map[string]sessionSkill{}
		for _, s := range sk {
			out[s.Name] = s
		}
		return out
	}

	// claude at the root: native scout + bundled simplify, .agents/importer as foreign; the
	// subdir's command is not visible from the root.
	code, sk := get("kind=claude")
	by := names(sk)
	if code != http.StatusOK || len(sk) != 3 || by["scout"].Invoke != "/scout " || by["simplify"].Source != "cli" || by["importer"].Path != ".agents/skills/importer/SKILL.md" {
		t.Fatalf("claude = %d %#v", code, sk)
	}
	// with ?subdir= the CWD moves down: the folder's own command appears, and a foreign tree
	// that now sits above the CWD is addressed absolutely.
	_, sk = get("kind=claude&subdir=web")
	by = names(sk)
	if by["lint"].Invoke != "/lint " || by["importer"].Path != filepath.Join(dir, ".agents", "skills", "importer", "SKILL.md") {
		t.Fatalf("claude subdir = %#v", sk)
	}
	// codex: "$name" and .agents/skills is native.
	_, sk = get("kind=codex")
	by = names(sk)
	if by["importer"].Invoke != "$importer " || by["scout"].Path == "" {
		t.Fatalf("codex = %#v", sk)
	}
	// muse with no session: the file-based fallback, .agents/skills back as foreign.
	_, sk = get("kind=muse")
	by = names(sk)
	if len(sk) != 2 || by["importer"].Path == "" || by["importer"].Invoke != "" {
		t.Fatalf("muse = %#v", sk)
	}
	// cursor with no session: the project's own command files.
	_, sk = get("kind=cursor")
	if by = names(sk); by["probe"].Invoke != "/probe " {
		t.Fatalf("cursor = %#v", sk)
	}
	// shell and a missing kind: empty, not an error.
	for _, q := range []string{"kind=shell", ""} {
		if code, sk := get(q); code != http.StatusOK || len(sk) != 0 {
			t.Errorf("%q = %d %#v", q, code, sk)
		}
	}
	// an escaping subdir and an unknown repo are refused.
	if code, _ := get("kind=claude&subdir=../x"); code != http.StatusBadRequest {
		t.Errorf("escaping subdir = %d", code)
	}
	// A symlink inside the repo that leads out of it is refused, not followed: the outside
	// tree's skills must not be listed. One that stays inside, and a subdir that does not
	// exist yet, are fine.
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, ".claude", "skills", "secret", "SKILL.md"), "body")
	if err := os.Symlink(outside, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "web"), filepath.Join(dir, "in")); err != nil {
		t.Fatal(err)
	}
	if code, sk := get("kind=claude&subdir=out"); code != http.StatusBadRequest {
		t.Errorf("subdir through an escaping symlink = %d %#v", code, sk)
	}
	if code, sk := get("kind=claude&subdir=in"); code != http.StatusOK || names(sk)["lint"].Invoke != "/lint " {
		t.Errorf("subdir through an inside symlink = %d %#v", code, sk)
	}
	if code, _ := get("kind=claude&subdir=not/yet"); code != http.StatusOK {
		t.Errorf("missing subdir = %d", code)
	}
	req := httptest.NewRequest(http.MethodGet, "/repos/nope/skills?kind=claude", nil)
	req.SetPathValue("name", "nope")
	rec := httptest.NewRecorder()
	HandleRepoSkills(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing repo = %d", rec.Code)
	}
}

// A missing registration on the CP side is caught by the control-plane test of the same
// shape (session_skills_routes). This one pins the registration in the Agent's own route table.
func TestSessionSkillsRouteRegistered(t *testing.T) {
	mux := buildMux()
	req := httptest.NewRequest(http.MethodGet, "/sessions/x/skills", nil)
	if _, pattern := mux.Handler(req); pattern != "GET /sessions/{name}/skills" {
		t.Errorf("resolved to %q", pattern)
	}
}

// The native half for muse (ADR 0095 P2-23): rows come off MSP's `skill/list`, are invocable as
// "/selector " (the driver turns that into a `skill` part), and take `.agents/skills` OUT of the
// foreign entries — muse resolves that convention itself, so offering it twice would give the
// member a native row and an injection row for one skill.
func TestMuseNativeSkills(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	dir := t.TempDir()
	// The frontmatter name deliberately differs from the selector the host reports. A tree whose
	// names agree would be deduped by name alone, and this test would pass with the convention
	// exclusion removed — measured by mutation, which is why it is written this way.
	writeFile(t, filepath.Join(dir, ".agents", "skills", "importer", "SKILL.md"),
		"---\nname: importer-legacy\ndescription: 取り込み\n---\nbody")
	writeFile(t, filepath.Join(dir, ".claude", "skills", "scout", "SKILL.md"),
		"---\nname: scout\ndescription: 調査\n---\nbody")

	orig := museNativeSkills
	museNativeSkills = func(string) []muse.Skill {
		return []muse.Skill{
			{Selector: "importer", DisplayName: "importer", Description: "取り込み", Source: "project"},
			{Selector: "plan", DisplayName: "plan", Description: "計画", Source: "bundled"},
			{Selector: "acme:deploy", DisplayName: "deploy", Description: "配備", Source: "plugin", ArgumentHint: "<env>"},
		}
	}
	t.Cleanup(func() { museNativeSkills = orig })

	session.WriteMeta(session.Meta{Name: "sk_muse_live", Dir: dir, Kind: session.KindMuse})
	req := httptest.NewRequest(http.MethodGet, "/sessions/sk_muse_live/skills", nil)
	req.SetPathValue("name", "sk_muse_live")
	rec := httptest.NewRecorder()
	HandleSessionSkills(rec, req)
	var resp struct{ Skills []sessionSkill }
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}

	byName := map[string]sessionSkill{}
	for _, s := range resp.Skills {
		byName[s.Name] = s
	}
	if s := byName["importer"]; s.Invoke != "/importer " || s.Source != "project" || s.Path != "" {
		t.Errorf("project skill = %#v", s)
	}
	if s := byName["plan"]; s.Invoke != "/plan " || s.Source != "cli" {
		t.Errorf("bundled skill = %#v", s)
	}
	// A plugin skill's scope is "came with the tool", and its argument hint survives the mapping.
	if s := byName["acme:deploy"]; s.Source != "cli" || s.ArgumentHint != "<env>" {
		t.Errorf("plugin skill = %#v", s)
	}
	// The other convention still arrives by injection…
	if s := byName["scout"]; s.Path == "" || s.Invoke != "" {
		t.Errorf("scout should still be foreign: %#v", s)
	}
	// …and .agents/skills does not, because the native list already owns it — not even under a
	// name the native list does not use.
	if s, ok := byName["importer-legacy"]; ok {
		t.Errorf("`.agents/skills` was offered as a foreign entry as well: %#v", s)
	}
}

// A skill the member set up for one kind is offered to the others as a foreign entry: claude's
// issue-to-pr reaches codex and muse, codex's reaches claude, muse's reaches both. A session
// never gets its own root back as foreign while its native list covers it, the fleet topic
// skills AF writes into every root stay out, and a project skill of the same name wins.
func TestUserSkillsOfOtherKindsAreForeign(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	home := t.TempDir()
	t.Setenv("HOME", home)
	claudeRoot := filepath.Join(t.TempDir(), "claude")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeRoot)
	codexRoot := filepath.Join(t.TempDir(), "codex")
	t.Setenv("CODEX_HOME", codexRoot)
	orig := claudeBundledSkills
	claudeBundledSkills = func() []string { return nil }
	t.Cleanup(func() { claudeBundledSkills = orig })
	origMuse := museNativeSkills
	t.Cleanup(func() { museNativeSkills = origMuse })

	dir := t.TempDir()
	skill := func(root, name, extra string) {
		writeFile(t, filepath.Join(root, name, "SKILL.md"), "---\nname: "+name+"\ndescription: d\n"+extra+"---\n")
	}
	skill(filepath.Join(claudeRoot, "skills"), "issue-to-pr", "")
	skill(filepath.Join(claudeRoot, "skills"), "hidden", "user-invocable: false\n")
	skill(filepath.Join(claudeRoot, "skills"), "scout", "") // also a project skill below
	writeFile(t, filepath.Join(claudeRoot, "skills", "af-build", "SKILL.md"),
		"---\nname: af-build\ndescription: d\n---\n"+fleetskills.Marker+"\nbody")
	skill(filepath.Join(codexRoot, "skills"), "cx-only", "")
	museRoot := filepath.Join(home, ".config", "muse", "skills")
	skill(museRoot, "muse-only", "")
	skill(filepath.Join(dir, ".claude", "skills"), "scout", "")

	list := func(name, kind string) map[string]sessionSkill {
		t.Helper()
		session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: kind})
		req := httptest.NewRequest(http.MethodGet, "/sessions/"+name+"/skills", nil)
		req.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		HandleSessionSkills(rec, req)
		var resp struct{ Skills []sessionSkill }
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		out := map[string]sessionSkill{}
		for _, s := range resp.Skills {
			if _, dup := out[s.Name]; dup {
				t.Errorf("%s: %s listed twice", kind, s.Name)
			}
			out[s.Name] = s
		}
		if _, ok := out["hidden"]; ok {
			t.Errorf("%s: a user-invocable: false skill was offered", kind)
		}
		// claude lists its own root natively, fleet skills included; only the foreign route
		// leaves them out.
		if s, ok := out["af-build"]; ok && s.Path != "" {
			t.Errorf("%s: the fleet skill came in as foreign: %#v", kind, s)
		}
		if s := out["scout"]; s.Source != "project" {
			t.Errorf("%s: scout = %#v, want the project copy", kind, s)
		}
		return out
	}
	foreign := func(kind string, got map[string]sessionSkill, name, origin, root string) {
		t.Helper()
		s, ok := got[name]
		want := filepath.Join(root, name, "SKILL.md")
		if !ok || s.Invoke != "" || s.Source != "user" || s.Origin != origin || s.Path != want {
			t.Errorf("%s: %s = %#v (present %v), want a user foreign entry from %s at %s", kind, name, s, ok, origin, want)
		}
	}

	cl := list("u_claude", session.KindClaude)
	if s := cl["issue-to-pr"]; s.Invoke != "/issue-to-pr " {
		t.Errorf("claude: its own skill should stay native: %#v", s)
	}
	foreign("claude", cl, "cx-only", ".codex", filepath.Join(codexRoot, "skills"))
	foreign("claude", cl, "muse-only", ".muse", museRoot)

	cx := list("u_codex", session.KindCodex)
	if s := cx["cx-only"]; s.Invoke != "$cx-only " {
		t.Errorf("codex: its own skill should stay native: %#v", s)
	}
	foreign("codex", cx, "issue-to-pr", ".claude", filepath.Join(claudeRoot, "skills"))
	foreign("codex", cx, "muse-only", ".muse", museRoot)

	// No live host: muse's own root has no native list to live in, so it comes in as foreign.
	museNativeSkills = func(string) []muse.Skill { return nil }
	mu := list("u_muse", session.KindMuse)
	foreign("muse", mu, "issue-to-pr", ".claude", filepath.Join(claudeRoot, "skills"))
	foreign("muse", mu, "cx-only", ".codex", filepath.Join(codexRoot, "skills"))
	foreign("muse", mu, "muse-only", ".muse", museRoot)

	// lcpp's file tools cannot read outside its CWD, so it is offered none of the user roots.
	lc := list("u_lcpp", session.KindLcpp)
	for _, name := range []string{"issue-to-pr", "cx-only", "muse-only"} {
		if s, ok := lc[name]; ok {
			t.Errorf("lcpp: %s offered from a root its tools cannot read: %#v", name, s)
		}
	}

	// Live host: `skill/list` already covers muse's own root. The selector differs from the
	// frontmatter name on purpose — with matching names the dedupe alone would hide a missing
	// root exclusion (measured by mutation).
	museNativeSkills = func(string) []muse.Skill {
		return []muse.Skill{{Selector: "muse-only-sel", Source: "user"}}
	}
	mu = list("u_muse_live", session.KindMuse)
	if s := mu["muse-only-sel"]; s.Invoke != "/muse-only-sel " {
		t.Errorf("muse live: its own skill should be the native row: %#v", s)
	}
	if s, ok := mu["muse-only"]; ok {
		t.Errorf("muse live: its own root came back as foreign too: %#v", s)
	}
	foreign("muse", mu, "issue-to-pr", ".claude", filepath.Join(claudeRoot, "skills"))
}

func TestPiStoppedSkillPickerOffersOnlyFleetTopics(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	const frontmatter = "---\nname: member-skill\ndescription: A personal skill\n---\n"
	writeFile(t, filepath.Join(home, ".agents", "skills", "member-skill", "SKILL.md"), frontmatter)
	writeFile(t, filepath.Join(home, ".agents", "skills", "missing-description", "SKILL.md"), "---\nname: missing-description\n---\n")
	writeFile(t, filepath.Join(home, ".agents", "skills", "numeric-description", "SKILL.md"), "---\nname: numeric-description\ndescription: 123\n---\n")
	writeFile(t, filepath.Join(repo, ".claude", "skills", "foreign", "SKILL.md"), "---\nname: foreign\ndescription: A foreign skill\n---\n")
	writeFile(t, filepath.Join(repo, ".pi", "skills", "project-skill", "SKILL.md"), "---\nname: project-skill\ndescription: A project skill\n---\n")
	topics := t.TempDir()
	t.Setenv("AF_WORKSPACE_NOTES_DIR", topics)
	writeFile(t, filepath.Join(topics, "probe.md"), "---\nname: af-probe\ndescription: A fleet skill\n---\n")
	writeFile(t, filepath.Join(topics, "unknown.md"), "---\nname: af-unknown\ndescription: 123\n---\n")
	writeFile(t, filepath.Join(home, ".agents", "skills", ".gitignore"), "ignored-skill/\n")
	for _, name := range []string{".hidden-skill", "node_modules", "ignored-skill"} {
		writeFile(t, filepath.Join(home, ".agents", "skills", name, "SKILL.md"), frontmatter)
	}
	const name = "pi-native-skills"
	if err := session.WriteMetaChecked(session.Meta{Name: name, Dir: repo, Kind: session.KindPi}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/sessions/"+name+"/skills", nil)
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	HandleSessionSkills(rec, req)
	var reply struct{ Skills []sessionSkill }
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || rec.Code != http.StatusOK || len(reply.Skills) != 1 {
		t.Fatalf("Pi skills response = %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	if fleet := reply.Skills[0]; fleet.Invoke != "/skill:af-probe " || fleet.Source != "cli" || fleet.Path != "" {
		t.Fatalf("Pi did not offer the installed fleet skill: %+v", reply.Skills)
	}
}

// layoutOf is kind's registered agents.SkillsLayout.
func layoutOf(t *testing.T, kind string) agents.SkillsLayout {
	t.Helper()
	l, ok := skillsLayoutOf(kind)
	if !ok {
		t.Fatalf("%s has no SkillsLayout", kind)
	}
	return l
}

// Every agent kind declares where its skills come from; shell and ssm run no chat and declare
// nothing.
func TestSkillsLayoutCoversEveryAgentKind(t *testing.T) {
	for _, k := range RegisteredKinds() {
		_, ok := skillsLayoutOf(k)
		if want := k != session.KindShell && k != session.KindSSM; ok != want {
			t.Errorf("%s: has a SkillsLayout = %v, want %v", k, ok, want)
		}
	}
	// The kinds whose user root other kinds are offered, in registration order.
	var shared []string
	for _, r := range sharedSkillRoots() {
		shared = append(shared, r.kind+" "+r.origin)
	}
	if got, want := strings.Join(shared, ", "), "claude .claude, codex .codex, grok .grok, muse .muse"; got != want {
		t.Errorf("shared skill roots = %s, want %s", got, want)
	}
}
