package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// Claude settings: read/write a curated subset of the workspace's claude
// settings.json (Remote Control, push notifications, and the RTK PreToolUse hook)
// so the Console can toggle them. Changes take effect for NEW claude sessions
// (claude reads settings at startup). Unknown keys in the file are preserved.

// ConfigDir resolves where claude reads/writes its state. P3-5 stage 2 relocates
// plaintext claude state out of home via CLAUDE_CONFIG_DIR; when unset it is the
// classic ~/.claude. Both settings.json and projects/*.jsonl live under this dir,
// so session resume detection must agree with it (see SessionJSONLExists).
func ConfigDir() string { return paths.ClaudeConfigDir() }

func settingsPath() string {
	return filepath.Join(ConfigDir(), "settings.json")
}

// claudeJSONPath is claude's per-user state file (project trust, onboarding, …).
// With CLAUDE_CONFIG_DIR set claude reads/writes it under that dir — NOT home.
func claudeJSONPath() string {
	return filepath.Join(ConfigDir(), ".claude.json")
}

// ensureFolderTrusted prepares .claude.json so an interactive claude session
// starts straight at the prompt: (1) it marks onboarding complete, and (2) it
// pre-accepts the directory-trust dialog for dir. Both are NOT skipped by
// --dangerously-skip-permissions.
//
//	hasCompletedOnboarding: when this is unset, claude re-runs the SETUP WIZARD,
//	  whose first step is "Select login method" — so a .claude.json that lost this
//	  flag (e.g. after a re-login or a workspace recreate) makes every session show
//	  the login screen EVEN WHEN credentials are valid. (This was the real cause of
//	  "claude auth not passing": creds were fine; onboarding was re-prompting login.)
//	hasTrustDialogAccepted: the per-dir "Is this a project you trust?" prompt that
//	  otherwise stalls a fresh dir (every repo, and /home/dev after node→dev).
//
// A linked git worktree whose .claude/settings.json pre-approves tools (permissions.allow)
// is judged by the MAIN checkout's trust, not its own (measured, 2.1.288/2.1.289: the
// dialog reappears with only the worktree trusted and goes away once the main checkout is).
// So the main checkout is trusted too; an explicit false there is overwritten.
//
// It also lists the member's identity in lowerAutoWindowAskedOf so the CLI's one-off
// "Autocompact now defaults to …" picker is not opened for it (autocompact.go for the limits).
//
// Writes once, only when something changed, atomically (rename), to minimize racing
// with claude's own writes.
func ensureFolderTrusted(dir string) {
	if dir == "" {
		return
	}
	// A file that cannot be updated leaves the CLI to ask its dialogs itself; the launch goes on.
	_ = updateClaudeJSON(true, func(root map[string]any) bool {
		changed := false
		if v, _ := root["hasCompletedOnboarding"].(bool); !v {
			root["hasCompletedOnboarding"] = true
			changed = true
		}
		if _, ok := root["theme"]; !ok {
			root["theme"] = "dark"
			changed = true
		}
		projects, _ := root["projects"].(map[string]any)
		if projects == nil {
			projects = map[string]any{}
		}
		for _, d := range append([]string{dir}, mainCheckoutOf(dir)...) {
			entry, _ := projects[d].(map[string]any)
			if entry == nil {
				entry = map[string]any{}
			}
			if trusted, _ := entry["hasTrustDialogAccepted"].(bool); !trusted {
				entry["hasTrustDialogAccepted"] = true
				projects[d] = entry
				root["projects"] = projects
				changed = true
			}
		}
		if markAutocompactPickerAnswered(root) {
			changed = true
		}
		return changed
	})
}

// claudeJSONMu serialises this process's read-modify-write cycles on .claude.json; the lock file
// does the same across Agent processes. The CLI's own writes are not covered (nothing can).
var claudeJSONMu sync.Mutex

// updateClaudeJSON is the one read-modify-write of .claude.json: under both locks, mutate edits
// the parsed root and reports whether it changed anything, the result goes out through a unique
// temp file and a rename (onto the link's target when the file is a symlink), and is read back.
// repair=true replaces an unparsable file (the old one is kept as .corrupt); false returns an
// error instead, for callers that must know the write took.
func updateClaudeJSON(repair bool, mutate func(root map[string]any) bool) error {
	claudeJSONMu.Lock()
	defer claudeJSONMu.Unlock()
	p := claudeJSONPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(p+".af-lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) //nolint:errcheck
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	root := map[string]any{}
	if b, err := os.ReadFile(p); err == nil {
		if json.Unmarshal(b, &root) != nil {
			if !repair {
				return fmt.Errorf("%s is not valid JSON; move it aside (the CLI recreates it) and start the session again", p)
			}
			_ = os.WriteFile(p+".corrupt", b, 0o600)
			root = map[string]any{}
		}
	}
	if !mutate(root) {
		return nil
	}
	b, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".claude.json.af-tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), p)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
		return werr
	}
	return nil
}

// approvalSuffixLen is how many trailing characters of a key the CLI stores in
// customApiKeyResponses (it never stores the key itself).
const approvalSuffixLen = 20

// approveAPIKey pre-answers the CLI's "Detected a custom API key in your environment - use
// this API key?" prompt for key, the way the CLI records a Yes: the key's last 20 characters in
// customApiKeyResponses.approved. The prompt preselects No, which would run the session on the
// claude.ai login, so an explicit anthropic-api session must never reach it (ADR 0128
// decision 3). The key is also removed from .rejected, where an earlier No would otherwise win.
// Only the suffix the CLI itself would store is written; the file is the member's own 0600 state.
// The approval takes effect only in a process whose environment carries that key, which is only
// ever an anthropic-api session's. An error means the approval is not on disk: the caller must
// refuse the launch rather than start a pane that waits on the prompt.
func approveAPIKey(key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	// A key this short would be stored whole; Anthropic keys are far longer, so refuse rather
	// than write a secret into the file.
	if len(key) <= approvalSuffixLen {
		return fmt.Errorf("the API key is too short to pre-approve without storing it whole")
	}
	suffix := key[len(key)-approvalSuffixLen:]
	err := updateClaudeJSON(false, func(root map[string]any) bool {
		resp, _ := root["customApiKeyResponses"].(map[string]any)
		if resp == nil {
			resp = map[string]any{}
		}
		approved, _ := resp["approved"].([]any)
		rejected, _ := resp["rejected"].([]any)
		has := func(l []any) bool {
			for _, v := range l {
				if s, _ := v.(string); s == suffix {
					return true
				}
			}
			return false
		}
		if has(approved) && !has(rejected) {
			return false
		}
		if !has(approved) {
			approved = append(approved, suffix)
		}
		kept := make([]any, 0, len(rejected))
		for _, v := range rejected {
			if s, _ := v.(string); s != suffix {
				kept = append(kept, v)
			}
		}
		resp["approved"], resp["rejected"] = approved, kept
		root["customApiKeyResponses"] = resp
		return true
	})
	if err != nil {
		return err
	}
	// Read back: an approval that is not on disk would leave the pane on the prompt.
	b, err := os.ReadFile(claudeJSONPath())
	if err != nil {
		return err
	}
	var back struct {
		R struct {
			Approved []string `json:"approved"`
		} `json:"customApiKeyResponses"`
	}
	if json.Unmarshal(b, &back) != nil || !slices.Contains(back.R.Approved, suffix) {
		return fmt.Errorf("the API key approval did not reach %s", claudeJSONPath())
	}
	return nil
}

// mainCheckoutOf returns the main checkout's root when dir is a linked git worktree
// (its .git is a file "gitdir: <common>/worktrees/<name>"), else nil. Read from the files
// rather than exec'd git: this runs on every launch and must not depend on PATH.
//
// The checkout is core.worktree of <common>/config when set (submodules and
// --separate-git-dir, where <common> is not <checkout>/.git); otherwise the parent of a
// <common> named ".git". Anything else (a bare repository) yields nil: guessing would
// write trust for a directory that is not a checkout. Known gap: a --separate-git-dir store
// named ".git" without core.worktree is indistinguishable from a plain checkout, so its
// parent is returned (harmless extra entry; the real main stays untrusted as before).
func mainCheckoutOf(dir string) []string {
	b, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		return nil
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return nil
	}
	gitdir = strings.TrimSpace(gitdir)
	if !filepath.IsAbs(gitdir) {
		gitdir = filepath.Join(dir, gitdir)
	}
	gitdir = filepath.Clean(gitdir) // git accepts a trailing "/" or "/."
	worktrees := filepath.Dir(gitdir)
	if filepath.Base(worktrees) != "worktrees" {
		return nil
	}
	common := filepath.Dir(worktrees)
	if wt := coreWorktree(common); wt != "" {
		return []string{wt}
	}
	if filepath.Base(common) != ".git" {
		return nil
	}
	return []string{filepath.Dir(common)}
}

// coreWorktree returns core.worktree from <common>/config as an absolute path, or "". It
// asks git (sections, key case, last-wins, quoting and comments are git's to parse); with
// git absent or the key unset the answer is "" and the caller falls back to the layout rule.
func coreWorktree(common string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "config", "--file", filepath.Join(common, "config"),
		"--includes", "--null", "--get", "core.worktree").Output()
	v := strings.TrimSuffix(string(out), "\x00") // --null: a value may itself end in a newline
	if err != nil || v == "" {
		return ""
	}
	if !filepath.IsAbs(v) {
		v = filepath.Join(common, v)
	}
	return filepath.Clean(v)
}

// settingsMu serializes read-modify-write cycles on settings.json inside this process, so
// concurrent PUTs cannot drop one side's change. Against claude's own writes the defence is
// writeSettings' tmp+rename, which keeps a torn JSON file from ever appearing.
var settingsMu sync.Mutex

func readSettings() map[string]any {
	m := map[string]any{}
	if b, err := os.ReadFile(settingsPath()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// readSettingsForWrite is readSettings for a read-modify-write: only a file that does not exist yet
// reads as empty. A file that cannot be read or decoded is an error, because writing the toggles
// over an empty map would replace the member's env, hooks and permissions with nothing.
func readSettingsForWrite() (map[string]any, error) {
	b, err := os.ReadFile(settingsPath())
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if m == nil {
		return nil, errors.New("settings.json is not a JSON object")
	}
	return m, nil
}

func writeSettings(m map[string]any) error {
	p := settingsPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	// tmp+rename, the same practice as ensureFolderTrusted: dying halfway leaves no partial JSON.
	tmp := p + ".af-tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func settingBool(m map[string]any, key string) bool {
	v, _ := m[key].(bool)
	return v
}

// hooksMap preserves the user's hook events while Fleet installs its own commands.
func hooksMap(m map[string]any) map[string]any {
	h, _ := m["hooks"].(map[string]any)
	if h == nil {
		h = map[string]any{}
	}
	return h
}

// hookCommandMatches compares command arguments, allowing a working alternate agent
// path for status hooks. Fleet writes absolute paths; relative commands,
// mentions inside scripts, and prompt hooks are not ours.
func hookCommandMatches(h any, command string) bool {
	hm, _ := h.(map[string]any)
	if hm["type"] != "command" {
		return false
	}
	cmd, _ := hm["command"].(string)
	got, want := strings.Fields(cmd), strings.Fields(command)
	if len(got) != len(want) || len(want) == 0 {
		return false
	}
	if len(want) >= 2 && want[1] == "session-status" {
		if !filepath.IsAbs(got[0]) {
			return false
		}
		got, want = got[1:], want[1:]
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// preToolUseHasCommand accepts an empty matcher to search all PreToolUse entries.
func preToolUseHasCommand(hooks map[string]any, matcher, command string) bool {
	arr, _ := hooks["PreToolUse"].([]any)
	for _, e := range arr {
		em, _ := e.(map[string]any)
		if matcher != "" && em["matcher"] != matcher {
			continue
		}
		list, _ := em["hooks"].([]any)
		for _, h := range list {
			if hookCommandMatches(h, command) {
				return true
			}
		}
	}
	return false
}

func ensurePreToolUseCommand(hooks map[string]any, matcher, command string) {
	if preToolUseHasCommand(hooks, matcher, command) {
		return
	}
	arr, _ := hooks["PreToolUse"].([]any)
	hooks["PreToolUse"] = append(arr, map[string]any{
		"matcher": matcher,
		"hooks":   []any{map[string]any{"type": "command", "command": command}},
	})
}

// removePreToolUseCommand removes individual managed hooks, preserving siblings
// and entry attributes when a user groups commands under the same matcher.
func removePreToolUseCommand(hooks map[string]any, command string) {
	arr, _ := hooks["PreToolUse"].([]any)
	out := []any{}
	for _, e := range arr {
		em, _ := e.(map[string]any)
		list, _ := em["hooks"].([]any)
		kept := []any{}
		removed := false
		for _, h := range list {
			if hookCommandMatches(h, command) {
				removed = true
				continue
			}
			kept = append(kept, h)
		}
		if !removed {
			out = append(out, e)
			continue
		}
		if len(kept) != 0 {
			em["hooks"] = kept
			out = append(out, e)
		}
	}
	if len(out) == 0 {
		delete(hooks, "PreToolUse")
	} else {
		hooks["PreToolUse"] = out
	}
}

const rtkHookCommand = "rtk hook claude"

func rtkEnabled(m map[string]any) bool {
	return preToolUseHasCommand(hooksMap(m), "", rtkHookCommand)
}

// setRTK toggles only RTK's command, preserving user and session-state hooks.
func setRTK(m map[string]any, on bool) {
	hooks := hooksMap(m)
	if on {
		ensurePreToolUseCommand(hooks, "Bash", rtkHookCommand)
	} else {
		removePreToolUseCommand(hooks, rtkHookCommand)
	}
	if len(hooks) == 0 {
		delete(m, "hooks")
	} else {
		m["hooks"] = hooks
	}
}

// RTKAvailable reports whether the rtk binary is in the image (shared with the
// codex/opencode rtk toggle in package main's agent_rtk.go).
func RTKAvailable() bool {
	_, err := exec.LookPath("rtk")
	return err == nil
}

// idleCompactionKey is Claude Code's switch for compacting a long conversation while the session
// is idle, just before the 1-hour prompt cache expires. The CLI treats an absent key as on, so
// reading it with settingBool would report off for exactly the sessions that compact.
const idleCompactionKey = "idleCompaction"

func idleCompactionEnabled(m map[string]any) bool {
	v, ok := m[idleCompactionKey].(bool)
	return !ok || v
}

func settingsBody(m map[string]any) map[string]any {
	return map[string]any{
		"remoteControlAtStartup":            settingBool(m, "remoteControlAtStartup"),
		"agentPushNotifEnabled":             settingBool(m, "agentPushNotifEnabled"),
		"skipDangerousModePermissionPrompt": settingBool(m, "skipDangerousModePermissionPrompt"),
		idleCompactionKey:                   idleCompactionEnabled(m),
		"autoCompactAuto":                   autoCompactAuto(m),
		"rtk_enabled":                       rtkEnabled(m),
		"rtk_available":                     RTKAvailable(),
		// The deployment kept the telemetry gate variables, so Remote Control cannot start
		// however the toggle is set; the Console says so next to it.
		"telemetryGatesKept": TelemetryGatesKept(),
	}
}

// HandleSettingsGet serves GET /claude/settings for the Console toggles.
func HandleSettingsGet(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, settingsBody(readSettings()))
}

type settingsReq struct {
	RemoteControlAtStartup *bool `json:"remoteControlAtStartup"`
	AgentPushNotifEnabled  *bool `json:"agentPushNotifEnabled"`
	IdleCompaction         *bool `json:"idleCompaction"`
	AutoCompactAuto        *bool `json:"autoCompactAuto"`
	RTK                    *bool `json:"rtk"`
}

// HandleSettingsPut serves PUT /claude/settings.
func HandleSettingsPut(w http.ResponseWriter, r *http.Request) {
	var req settingsReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	m, err := readSettingsForWrite()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", err.Error())
		return
	}
	if req.RemoteControlAtStartup != nil {
		m["remoteControlAtStartup"] = *req.RemoteControlAtStartup
	}
	if req.AgentPushNotifEnabled != nil {
		m["agentPushNotifEnabled"] = *req.AgentPushNotifEnabled
	}
	if req.IdleCompaction != nil {
		m[idleCompactionKey] = *req.IdleCompaction
	}
	if req.AutoCompactAuto != nil {
		if *req.AutoCompactAuto {
			delete(m, autoCompactWindowKey)
		} else {
			m[autoCompactWindowKey] = autoCompactFullWindow
		}
	}
	if req.RTK != nil {
		setRTK(m, *req.RTK)
	}
	if err := writeSettings(m); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, settingsBody(m))
}
