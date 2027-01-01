package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/agy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/copilot"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/kiro"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/muse"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/harness"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

const fleetFixture = "# Workspace Guide (operating policy)\n\ndo not delete other sessions' work\n"

// instrEnv isolates HOME and every env-pinned CLI config dir, and points the fleet
// guide at a fixture instead of the image copy.
func instrEnv(t *testing.T) {
	t.Helper()
	isolateAgentConfigDirs(t)
	// Whatever opencode is installed on the machine running them must not decide these tests.
	t.Cleanup(opencode.SetBinaryForTest(""))
	notes := filepath.Join(t.TempDir(), "workspace-notes.md")
	if err := os.WriteFile(notes, []byte(fleetFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_WORKSPACE_NOTES", notes)
	topics := filepath.Join(t.TempDir(), "notes")
	if err := os.MkdirAll(topics, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(topics, "fixture.md"), []byte(topicFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_WORKSPACE_NOTES_DIR", topics)
	instrErrs = map[string]string{}
}

const topicFixture = "---\nname: af-fixture\ndescription: \"read before the fixture\"\nuser-invocable: false\n---\n# Fixture\n\ntopic body\n"

// The topic files reach claude / codex / opencode as skills under each CLI's user skills
// root; the other kinds have no such root and keep the policy's index as their only route.
func TestReconcileRegistersTopicFilesAsSkills(t *testing.T) {
	instrEnv(t)
	reconcileAgentInstructions()
	home := os.Getenv("HOME")
	for _, root := range []string{
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".codex", "skills"),
		filepath.Join(home, ".config", "opencode", "skills"),
		// muse's user skills root needs no install step and no lock-file entry — a dropped
		// SKILL.md is simply listed (ADR 0095 gate B1-5).
		filepath.Join(home, ".config", "muse", "skills"),
	} {
		b, err := os.ReadFile(filepath.Join(root, "af-fixture", "SKILL.md"))
		if err != nil {
			t.Fatalf("%s: %v", root, err)
		}
		if !strings.HasPrefix(string(b), "---\nname: af-fixture\n") || !strings.Contains(string(b), "topic body") {
			t.Fatalf("%s: unexpected content:\n%s", root, b)
		}
	}
	for _, root := range []string{
		filepath.Join(home, ".gemini", "skills"),
		filepath.Join(home, ".copilot", "skills"),
		filepath.Join(home, ".kiro", "skills"),
	} {
		if _, err := os.Stat(root); !os.IsNotExist(err) {
			t.Fatalf("%s must not be created (no verified user skills root)", root)
		}
	}
	if len(instrErrs) != 0 {
		t.Fatalf("errors: %v", instrErrs)
	}
}

// stubRTKOnPath puts a dummy `rtk` at the front of PATH.
//
// reconcileAgentInstructions() re-applies the rtk block from the durable setting
// AND claude.RTKAvailable() (= exec.LookPath("rtk")), so on a host without rtk it
// strips the block again right after the test wrote it. The tests below then
// asserted on whether the *developer's machine* happened to have rtk installed —
// green on a workspace image, red on every CI runner. Stub the binary so the
// reconcile logic is what is under test.
func stubRTKOnPath(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "rtk"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// doJSON drives the handlers through a mux registered exactly like routes.go, so a
// pattern typo here fails the test rather than silently 404ing in production.
func doJSON(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user-notes", handleUserNotesGet)
	mux.HandleFunc("PUT /user-notes", handleUserNotesPut)
	// Without memberorigin.Require, which routes.go puts around it (signed_routes.txt pins that).
	mux.HandleFunc("POST /user-notes/edit", handleUserNotesEdit)
	mux.HandleFunc("GET /user-notes/preview", handleUserNotesPreview)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatal(err)
	}
	return string(b)
}

func TestReconcileDeliversToEverySupportedKind(t *testing.T) {
	instrEnv(t)
	if err := userinstr.SaveText("Always report in Japanese.\n"); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()

	for _, tc := range []struct{ name, path string }{
		{"claude", claude.UserInstructionsPath()},
		{"codex", codex.AgentsPath()},
		{"opencode", opencode.AgentsPath()},
		{"copilot", copilot.UserInstructionsPath()},
		{"agy", agy.AgentsPath()},
		{"kiro", kiro.UserInstructionsPath()},
		{"muse", muse.AgentsPath()},
	} {
		if got := read(t, tc.path); !strings.Contains(got, "Always report in Japanese.") {
			t.Fatalf("%s: user text missing from %s:\n%s", tc.name, tc.path, got)
		}
	}
	// opencode 2 does not apply the config's instructions array, so nothing points there.
	if fileExists(instrOpencodeFile()) || opencodeRefers(instrOpencodeFile()) {
		t.Fatal("opencode: the instructions-array delivery must not be written")
	}
	// claude's managed policy is a separate layer; AF only ever writes to user memory.
	if !strings.Contains(read(t, claude.UserInstructionsPath()), "workspace guide wins") {
		t.Fatal("claude: precedence sentence missing")
	}
}

func TestReconcileComposesFleetGuideForCodexAndOpencode(t *testing.T) {
	instrEnv(t)
	reconcileAgentInstructions()
	for _, path := range []string{codex.AgentsPath(), opencode.AgentsPath(), agy.AgentsPath(), muse.AgentsPath()} {
		got := read(t, path)
		if !strings.Contains(got, "do not delete other sessions' work") {
			t.Fatalf("%s: fleet guide missing:\n%s", path, got)
		}
		if !strings.Contains(got, "<!-- agent-fleet:fleet -->") {
			t.Fatalf("%s: fleet content must be marked so the user's own text survives", path)
		}
	}
}

// Regression for docs/log/60 damage 2: agy, copilot and kiro read the workspace operating
// policy not at all. The fleet policy is the operator's, so it is delivered even when the
// user instructions are empty and every target is unticked.
func TestFleetGuideReachesTheKindsThatHadNone(t *testing.T) {
	instrEnv(t)
	off := false
	if err := userinstr.SavePrefs(userinstr.Prefs{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()

	for _, tc := range []struct{ name, path string }{
		{"copilot", copilot.FleetNotesPath()},
		{"kiro", kiro.FleetNotesPath()},
	} {
		if got := read(t, tc.path); !strings.Contains(got, "do not delete other sessions' work") {
			t.Fatalf("%s: fleet guide missing from %s:\n%s", tc.name, tc.path, got)
		}
	}
	if !strings.Contains(read(t, agy.AgentsPath()), "do not delete other sessions' work") {
		t.Fatal("agy: fleet guide missing")
	}
	// User instructions are switched off, so their artifacts must stay absent.
	if read(t, copilot.UserInstructionsPath()) != "" || read(t, kiro.UserInstructionsPath()) != "" {
		t.Fatal("user artifacts must not appear while the master switch is off")
	}
}

// fleet, user and rtk share agy's single file without breaking their order or their count.
func TestAgyFileHoldsFleetUserAndRTKInOrder(t *testing.T) {
	instrEnv(t)
	stubRTKOnPath(t)
	if err := userinstr.SaveText("AGYORDER\n"); err != nil {
		t.Fatal(err)
	}
	agy.ApplyRTK(true)
	reconcileAgentInstructions()
	reconcileAgentInstructions() // idempotent
	got := read(t, agy.AgentsPath())
	fleet := strings.Index(got, "<!-- agent-fleet:fleet -->")
	user := strings.Index(got, "<!-- agent-fleet:user-notes -->")
	rtk := strings.Index(got, "<!-- agent-fleet:rtk -->")
	if fleet < 0 || user < 0 || rtk < 0 || !(fleet < user && user < rtk) {
		t.Fatalf("order must be fleet<user<rtk (%d,%d,%d):\n%s", fleet, user, rtk, got)
	}
	if n := strings.Count(got, "<!-- agent-fleet:fleet -->"); n != 1 {
		t.Fatalf("fleet block written %d times:\n%s", n, got)
	}
}

// Regression for docs/log/60 damage 1: text the user added to AGENTS.md is not wiped on
// every start.
func TestReconcilePreservesUserWrittenTextInAgentsFile(t *testing.T) {
	instrEnv(t)
	path := codex.AgentsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# my own codex notes\n\nprefer table output\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	reconcileAgentInstructions() // the second call does the same thing (idempotent)
	got := read(t, path)
	if !strings.Contains(got, "prefer table output") {
		t.Fatalf("hand-written text was destroyed:\n%s", got)
	}
	if n := strings.Count(got, "<!-- agent-fleet:fleet -->"); n != 1 {
		t.Fatalf("fleet block written %d times:\n%s", n, got)
	}
}

// Migration regression: the unmarked fleet policy of the cp -f era is stripped exactly once
// and never stacked twice.
func TestReconcileMigratesLegacyCopiedGuide(t *testing.T) {
	instrEnv(t)
	path := codex.AgentsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := "# Workspace Guide (operating policy)\n\nOLD IMAGE TEXT\n"
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	got := read(t, path)
	if strings.Contains(got, "OLD IMAGE TEXT") {
		t.Fatalf("stale guide from the previous image survived:\n%s", got)
	}
	if n := strings.Count(got, "# Workspace Guide (operating policy)"); n != 1 {
		t.Fatalf("guide appears %d times (duplication):\n%s", n, got)
	}
}

func TestCodexFileOrderIsFleetThenUserThenRTK(t *testing.T) {
	instrEnv(t)
	if err := userinstr.SaveText("USERTEXT\n"); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	got := read(t, codex.AgentsPath())
	fleet := strings.Index(got, "<!-- agent-fleet:fleet -->")
	user := strings.Index(got, "<!-- agent-fleet:user-notes -->")
	if fleet < 0 || user < 0 || fleet > user {
		t.Fatalf("fleet block must precede the user block (%d,%d):\n%s", fleet, user, got)
	}
	if rtk := strings.Index(got, "<!-- agent-fleet:rtk -->"); rtk >= 0 && rtk < user {
		t.Fatal("rtk block must stay last")
	}
}

// Unticking a target leaves no remains behind, so "unticked but still in effect" cannot happen.
func TestUntickingATargetRemovesItsArtifact(t *testing.T) {
	instrEnv(t)
	if err := userinstr.SaveText("hello\n"); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	if read(t, copilot.UserInstructionsPath()) == "" {
		t.Fatal("precondition: copilot artifact should exist")
	}
	off := false
	if err := userinstr.SavePrefs(userinstr.Prefs{Targets: map[string]*bool{"copilot": &off}}); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	if got := read(t, copilot.UserInstructionsPath()); got != "" {
		t.Fatalf("copilot artifact survived being unticked:\n%s", got)
	}
	if read(t, claude.UserInstructionsPath()) == "" {
		t.Fatal("unticking one kind must not affect the others")
	}
	// On the opencode side the config reference has to come off as well.
	if err := userinstr.SavePrefs(userinstr.Prefs{Targets: map[string]*bool{"opencode": &off}}); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	if opencodeRefers(instrOpencodeFile()) {
		t.Fatalf("stale reference left in opencode config:\n%s", read(t, opencode.ConfigPath()))
	}
}

// A config that cannot be read is left alone, so reformatting never destroys what the user
// wrote. The instructions do not go through it (opencode 2 reads AGENTS.md), so they still apply.
func TestUnreadableOpencodeConfigIsLeftAloneAndInstructionsApply(t *testing.T) {
	instrEnv(t)
	cfg := opencode.ConfigPath()
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	raw := "{ // a comment opencode allows but encoding/json does not\n  \"permission\": {} }\n"
	if err := os.WriteFile(cfg, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := userinstr.SaveText("hello\n"); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	if read(t, cfg) != raw {
		t.Fatalf("af rewrote a config it could not parse:\n%s", read(t, cfg))
	}
	if e := instrErrs["opencode"]; e != "" {
		t.Fatalf("an unreadable config the delivery does not use was reported: %q", e)
	}
	for _, tgt := range instrState().Targets {
		if tgt.Kind == "opencode" && (!tgt.Applied || tgt.Error != "") {
			t.Fatalf("opencode row must show the AGENTS.md block in effect: %+v", tgt)
		}
	}
}

// agy shares ~/.gemini/AGENTS.md with rtk. Both blocks sit there and neither erases the other.
func TestAgyUserBlockCoexistsWithRTKBlock(t *testing.T) {
	instrEnv(t)
	stubRTKOnPath(t)
	if err := userinstr.SaveText("AGYTEXT\n"); err != nil {
		t.Fatal(err)
	}
	agy.ApplyRTK(true)
	reconcileAgentInstructions()
	got := read(t, agy.AgentsPath())
	if !strings.Contains(got, "AGYTEXT") {
		t.Fatalf("user text missing:\n%s", got)
	}
	if !strings.Contains(got, "rtk (token saver)") {
		t.Fatalf("rtk block was destroyed by the user block:\n%s", got)
	}
	if u, r := strings.Index(got, "<!-- agent-fleet:user-notes -->"), strings.Index(got, "<!-- agent-fleet:rtk -->"); u > r {
		t.Fatalf("rtk must stay last (%d,%d):\n%s", u, r, got)
	}
}

// kiro gets one AF-owned file in the global steering directory; other steering files are
// left untouched.
func TestKiroLeavesOtherSteeringFilesAlone(t *testing.T) {
	instrEnv(t)
	mine := filepath.Join(filepath.Dir(kiro.UserInstructionsPath()), "team-conventions.md")
	if err := os.MkdirAll(filepath.Dir(mine), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mine, []byte("# team\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := userinstr.SaveText("KIROTEXT\n"); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	if !strings.Contains(read(t, kiro.UserInstructionsPath()), "KIROTEXT") {
		t.Fatal("kiro artifact not written")
	}
	if err := userinstr.SaveText(""); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	if read(t, kiro.UserInstructionsPath()) != "" {
		t.Fatal("clearing the body must remove af's steering file")
	}
	if read(t, mine) != "# team\n" {
		t.Fatal("af removed a steering file that is not its own")
	}
}

func TestStateListsUnsupportedKindsWithReasons(t *testing.T) {
	instrEnv(t)
	targets := instrState().Targets
	// cursor alone is not awaiting implementation: it is structurally undeliverable, because
	// there is no local user layer.
	want := map[string]string{"cursor": "no_user_scope"}
	for _, tgt := range targets {
		if reason, ok := want[tgt.Kind]; ok {
			if tgt.Supported || tgt.Reason != reason {
				t.Fatalf("%s: want unsupported/%s, got %+v", tgt.Kind, reason, tgt)
			}
			delete(want, tgt.Kind)
		}
	}
	if len(want) > 0 {
		t.Fatalf("unsupported kinds missing from the list (they must not vanish): %v", want)
	}
}

func TestPreviewShowsWhatTheKindActuallyReads(t *testing.T) {
	instrEnv(t)
	if err := userinstr.SaveText("PREVIEWME\n"); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	var body struct {
		Path    string `json:"path"`
		Exists  bool   `json:"exists"`
		Content string `json:"content"`
	}
	w := doJSON(t, "GET", "/user-notes/preview?kind=codex", "")
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Exists || !strings.Contains(body.Content, "PREVIEWME") || body.Path != codex.AgentsPath() {
		t.Fatalf("preview did not show the composed file: %+v", body)
	}
	if w := doJSON(t, "GET", "/user-notes/preview?kind=nope", ""); w.Code != 400 {
		t.Fatalf("unknown kind should be 400, got %d", w.Code)
	}
}

func TestEditRejectsOversizeWithItsOwnCode(t *testing.T) {
	instrEnv(t)
	big, _ := json.Marshal(strings.Repeat("x", userinstr.MaxBytes+1))
	w := doJSON(t, "POST", "/user-notes/edit", fmt.Sprintf(`{"text":{"was":"","now":%s}}`, big))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "too_large") {
		t.Fatalf("want 400/too_large, got %d %s", w.Code, w.Body.String())
	}
	if userinstr.Load().Text != "" {
		t.Fatal("rejected body was written anyway")
	}
}

func TestEditSavesAndAppliesInOneCall(t *testing.T) {
	instrEnv(t)
	w := doJSON(t, "POST", "/user-notes/edit", `{"text":{"was":"","now":"ROUNDTRIP\n"}}`)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(read(t, codex.AgentsPath()), "ROUNDTRIP") {
		t.Fatal("the edit did not apply to the artifacts")
	}
	if !strings.Contains(w.Body.String(), "ROUNDTRIP") {
		t.Fatal("the answer should carry the new snapshot")
	}
}

// 🔴 muse is the one kind where BOTH apply paths land in the same file, so its two blocks
// share `~/.config/muse/AGENTS.md` with whatever the member wrote there themselves (ADR 0095
// decision 12). Three things have to hold at once and each fails silently on its own: the
// member's text survives, the fleet block precedes the user block, and neither is written
// twice.
func TestMuseFileHoldsFleetAndUserBesideTheMembersOwnText(t *testing.T) {
	instrEnv(t)
	path := muse.AgentsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# my own muse rules\n\nalways answer in Japanese\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := userinstr.SaveText("MUSEORDER\n"); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	reconcileAgentInstructions() // idempotent

	got := read(t, path)
	if !strings.Contains(got, "always answer in Japanese") {
		t.Fatalf("the member's own rules were destroyed:\n%s", got)
	}
	fleet := strings.Index(got, "<!-- agent-fleet:fleet -->")
	user := strings.Index(got, "<!-- agent-fleet:user-notes -->")
	if fleet < 0 || user < 0 || fleet > user {
		t.Fatalf("order must be fleet<user (%d,%d):\n%s", fleet, user, got)
	}
	for _, marker := range []string{"<!-- agent-fleet:fleet -->", "<!-- agent-fleet:user-notes -->"} {
		if n := strings.Count(got, marker); n != 1 {
			t.Fatalf("%s written %d times:\n%s", marker, n, got)
		}
	}
	if !strings.Contains(got, "MUSEORDER") {
		t.Fatalf("user text missing:\n%s", got)
	}
	// AF writes AGENTS.md only. CLAUDE.md is probed by muse too, and the measured precedence
	// is that AGENTS.md wins and CLAUDE.md is announced as ignored — writing both would mean
	// writing a file whose content muse says it is discarding.
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "CLAUDE.md")); !os.IsNotExist(err) {
		t.Fatal("AF must not write ~/.config/muse/CLAUDE.md")
	}
}

// The distribution status the Console shows has to measure the BLOCK, not the file: muse's
// AGENTS.md exists as soon as the fleet policy lands, so a file-existence check would report
// the member's instructions as delivered before they were written.
func TestMuseStatusMeasuresTheBlockNotTheFile(t *testing.T) {
	instrEnv(t)
	off := false
	if err := userinstr.SavePrefs(userinstr.Prefs{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	if !fileExists(muse.AgentsPath()) {
		t.Fatal("the fleet policy did not reach muse's AGENTS.md")
	}
	for _, tgt := range instrState().Targets {
		if tgt.Kind != "muse" {
			continue
		}
		if !tgt.Supported || tgt.Delivery != deliveryCompose || tgt.Path != muse.AgentsPath() {
			t.Fatalf("muse target = %+v", tgt)
		}
		// Nothing of the member's is wanted and nothing is there: applied.
		if !tgt.Applied {
			t.Fatalf("muse reports not applied while nothing is wanted: %+v", tgt)
		}
		return
	}
	t.Fatal("muse is not in the distribution status")
}

// lcpp writes no file, so its row is the only way a member can see that it receives the text
// and the only way to turn it off. The switch has to be the very one harness.SystemPrompt
// reads, or the row would be a control that controls nothing.
func TestLcppRowIsTheSwitchTheHarnessReads(t *testing.T) {
	instrEnv(t)
	if err := userinstr.SaveText("LCPPTEXT\n"); err != nil {
		t.Fatal(err)
	}
	lcppRow := func(targets []instrTarget) instrTarget {
		t.Helper()
		for _, tgt := range targets {
			if tgt.Kind == "lcpp" {
				return tgt
			}
		}
		t.Fatal("lcpp is not in the distribution status")
		return instrTarget{}
	}
	got := lcppRow(instrState().Targets)
	if !got.Supported || !got.On || !got.Applied || got.Delivery != deliveryPrompt || got.Path != "" {
		t.Fatalf("lcpp target = %+v", got)
	}
	if !strings.Contains(harness.SystemPrompt("", "lcpp"), "LCPPTEXT") {
		t.Fatal("precondition: the harness should send the text while the row is on")
	}

	w := doJSON(t, "POST", "/user-notes/edit", `{"targets":{"lcpp":{"was":true,"now":false}}}`)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var st instrStateWire
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if got := lcppRow(st.Targets); got.On || !got.Applied {
		t.Fatalf("lcpp target after unticking = %+v", got)
	}
	if strings.Contains(harness.SystemPrompt("", "lcpp"), "LCPPTEXT") {
		t.Fatal("unticked lcpp row, but the harness still sends the text")
	}
	if !strings.Contains(read(t, claude.UserInstructionsPath()), "LCPPTEXT") {
		t.Fatal("unticking lcpp must not affect the others")
	}
}

// Every supported row has a "view" button, so every supported kind needs a preview.
func TestPreviewCoversEverySupportedKind(t *testing.T) {
	instrEnv(t)
	if err := userinstr.SaveText("PREVIEWME\n"); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()
	for _, kind := range instrSupportedKinds {
		w := doJSON(t, "GET", "/user-notes/preview?kind="+kind, "")
		if w.Code != 200 {
			t.Fatalf("%s: status %d: %s", kind, w.Code, w.Body.String())
		}
		var body struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body.Content, "PREVIEWME") {
			t.Fatalf("%s: preview does not show the user text:\n%s", kind, body.Content)
		}
	}
}

// useOpencodeV2 makes the opencode delivery see an installed @opencode/cli.
func useOpencodeV2(t *testing.T) {
	t.Helper()
	pkg := filepath.Join(t.TempDir(), "node_modules", "@opencode", "cli")
	if err := os.MkdirAll(filepath.Join(pkg, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"name":"@opencode/cli","version":"2.0.28"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(pkg, "bin", "opencode.exe")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opencode.SetBinaryForTest(exe))
}

// opencode 2 does not apply the config's `instructions` array (measured on 2.0.28), so the
// member's text has to reach it through the global AGENTS.md, and the config must not keep a
// reference that only looks like delivery.
func TestReconcileDeliversUserInstructionsToOpencode2ThroughAgentsMD(t *testing.T) {
	instrEnv(t)
	useOpencodeV2(t)
	if err := userinstr.SaveText("Always report in Japanese.\n"); err != nil {
		t.Fatal(err)
	}
	reconcileAgentInstructions()

	if got := read(t, opencode.AgentsPath()); !strings.Contains(got, "Always report in Japanese.") {
		t.Fatalf("opencode 2: user text missing from AGENTS.md:\n%s", got)
	}
	if fileExists(instrOpencodeFile()) || opencodeRefers(instrOpencodeFile()) {
		t.Fatal("opencode 2: the instructions-array delivery must not be written")
	}
	var found bool
	for _, tgt := range instrState().Targets {
		if tgt.Kind == "opencode" {
			found = true
			if !tgt.Applied || tgt.Path != opencode.AgentsPath() {
				t.Fatalf("opencode 2 row must measure the AGENTS.md block: %+v", tgt)
			}
		}
	}
	if !found {
		t.Fatal("no opencode row")
	}
}
