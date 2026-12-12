package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/installx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/jdkvendor"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Toolchain selection (node via nvm, java via Temurin / Corretto), stored per-
// workspace and applied by the entrypoint on container start. The Console reads
// the available java versions (detected from the image) and the current choice,
// and writes the selection. The entrypoint applies it to the agent process on
// container start; in addition, every session/shell launched afterward re-reads
// the selection and injects it (resolvedToolchains / toolchainShellPrefix /
// applyToolchainEnv) so a Console change takes effect on the NEXT launch without a
// Stop → Start.

func toolchainsPath() string {
	return filepath.Join(homeDir(), ".config", "agent-fleet", "toolchains.json")
}

type toolchains struct {
	Node string `json:"node"`
	Java string `json:"java"`
	// Go: ""/"system" keeps the baked /usr/local/go (or none, on a lean rootfs);
	// a version string selects an on-demand toolchain the entrypoint installs
	// into the home via `workspace-agent install-go` (docs/log/35 §35.7.2-5).
	Go       string `json:"go,omitempty"`
	Timezone string `json:"timezone"`
	// AgentUpdate: member opt-in to update the baked CLIs (claude/opencode/codex) to
	// latest at container start. Only honored when the operator allows it (the
	// entrypoint gates on AF_AGENT_SELF_UPDATE_ALLOWED); a Stop→Start reverts to the
	// image versions when turned off. Persists in the home volume like the rest.
	AgentUpdate bool `json:"agentUpdate,omitempty"`
}

// defaultTimezone is the initial per-user timezone (entrypoint exports TZ from it,
// so session timestamps, the shell, and claude all use it). JST per request.
const defaultTimezone = "Asia/Tokyo"

// tzOptions are common zones offered in the Console; any IANA name is accepted.
var tzOptions = []string{
	"Asia/Tokyo", "UTC", "Asia/Shanghai", "Asia/Kolkata", "Asia/Singapore",
	"Europe/London", "Europe/Berlin", "America/New_York", "America/Los_Angeles",
}

func readToolchains() toolchains {
	t := toolchains{}
	if b, err := os.ReadFile(toolchainsPath()); err == nil {
		_ = json.Unmarshal(b, &t)
	}
	if t.Timezone == "" {
		t.Timezone = defaultTimezone
	}
	return t
}

// tzNameRe guards the timezone against shell/path injection (entrypoint exports it
// and resolves /usr/share/zoneinfo/<tz>). IANA names: letters, digits, _ + - / .
var tzNameRe = regexp.MustCompile(`^[A-Za-z0-9_+./-]{1,64}$`)

// toolchainVerRe guards node/java/go the same way: ""/"system" or a dotted numeric
// version. The values feed shell exports and path/glob lookups (ShellQuote defends
// today, but one unquoted use would turn a free-form string into injection).
var toolchainVerRe = regexp.MustCompile(`^(system|[0-9]{1,3}(\.[0-9]{1,4}){0,2})?$`)

// JDK discovery (installed ids, installable set, JAVA_HOME resolution) lives in jdk.go
// and internal/jdkvendor, which searches both /usr/lib/jvm and the per-user home volume.

// nodeOptions are the versions the Console offers for nvm. "system" keeps the
// image's base node.
//
// Even majors only — those are the lines node.js promotes to LTS — and a new one is
// offered from its April/May release, not from the October it becomes LTS: 26.0.0 shipped
// 2026-05-05 and until it is listed here a member has no way to ask for it at all.
// Nothing here needs to be on disk: node_install.go downloads whatever is picked and
// installedNodeMajors() tells the picker which majors already are.
//
// A major leaves the list once it is out of maintenance and nobody is on it (18 went when
// 26 arrived; it had been end-of-life since 2025-04). Retiring one only stops OFFERING it —
// what an existing selection needs is nodeOptionsFor.
var nodeOptions = []string{"system", "20", "22", "24", "26"}

// nodeOptionsFor is nodeOptions plus `current`, and every caller that answers "what may be
// selected" goes through it. Retiring a major must not break the workspace of whoever still
// has it: without this the Console's <select> holds a value matching no <option>, which
// browsers render as the FIRST option — the member reads "20" while their sessions run 18 —
// and handleNodeInstall rejects their own stored choice as unsupported.
func nodeOptionsFor(current string) []string {
	if current == "" || !majorOnlyRe.MatchString(current) {
		return nodeOptions
	}
	for _, v := range nodeOptions {
		if v == current {
			return nodeOptions
		}
	}
	return append(append([]string{}, nodeOptions...), current)
}

// goOptions includes the selected version so it stays visible before download.
func goOptions(current string) []string {
	opts := []string{"system"}
	seen := map[string]bool{}
	if pin := readBuildPins()["go"]; pin != "" {
		opts = append(opts, pin)
		seen[pin] = true
	}
	for _, v := range installedGoVersions() {
		if !seen[v] {
			opts = append(opts, v)
			seen[v] = true
		}
	}
	if validGoInstallVersion(current) && !seen[current] {
		opts = append(opts, current)
	}
	return opts
}

func validGoInstallVersion(version string) bool {
	return version != "" && version != "system" && toolchainVerRe.MatchString(version)
}

// nodeBinFor returns the bin dir of the highest installed patch of `major` under the
// home nvm dir, or "" when that major is not installed (session launch never runs a
// network install).
//
// ⚠️ Compare the version NUMERICALLY. This used to be `sort.Strings` + take the last,
// which is the same "glob and take an index" trap docs/log/70 §70.5.1 records for the
// JDK — and it is wrong the moment two patches differ in digit count, because '2' < '9'
// lexicographically:
//
//	['v22.23.1', 'v22.23.2', 'v22.9.0']  -> last is v22.9.0, not v22.23.2
//
// That is not hypothetical: the entrypoint runs `nvm install <major>` on every boot, so
// a long-lived home accumulates patches of the same major (a live workspace was already
// holding v22.23.1 and v22.23.2), and one older v22.9.x is enough to silently pin every
// session to the old node.
func nodeBinFor(major string) string {
	root := filepath.Join(homeDir(), ".nvm", "versions", "node")
	m, _ := filepath.Glob(filepath.Join(root, "v"+major+".*", "bin"))
	best, bestVer := "", []int(nil)
	for _, bin := range m {
		name := filepath.Base(filepath.Dir(bin)) // "v22.23.2"
		v := parseDotted(strings.TrimPrefix(name, "v"))
		if v == nil {
			continue
		}
		if bestVer == nil || compareDotted(v, bestVer) > 0 {
			best, bestVer = bin, v
		}
	}
	return best
}

// parseDotted turns "22.23.2" into []int{22,23,2}; nil when any component is not a
// number (nvm also holds named dirs like "system" / aliases, which must not win).
func parseDotted(s string) []int {
	parts := strings.Split(s, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

// compareDotted compares two dotted version vectors component by component; a shorter
// prefix sorts lower ("22.23" < "22.23.1").
func compareDotted(a, b []int) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// resolvedToolchains resolves the current selection to concrete values for
// injection into freshly-launched sessions/shells. node uses the highest installed
// patch of the chosen major under the home nvm dir (must already be installed —
// session launch won't run a network install); java resolves the selected JDK
// across the search dirs (/usr/lib/jvm then the home volume); go resolves the
// on-demand GOROOT (or the baked one when its pin matches); tz is honored only if
// its zoneinfo exists. Empty strings mean "no override".
func resolvedToolchains() (javaHome, nodeBin, goRoot, tz string) {
	t := readToolchains()
	if t.Java != "" {
		javaHome = javaHomeFor(t.Java)
	}
	if t.Node != "" && t.Node != "system" {
		nodeBin = nodeBinFor(t.Node)
	}
	goRoot = goRootFor(t.Go)
	if t.Timezone != "" {
		if _, err := os.Stat("/usr/share/zoneinfo/" + t.Timezone); err == nil {
			tz = t.Timezone
		}
	}
	return
}

// toolchainShellPrefix is an `sh -c` prefix that exports the selected toolchain
// for a tmux-launched program (tmux runs the pane command via /bin/sh -c, so the
// existing PATH expands via "$PATH"). Empty when nothing is selected. The new java
// / node / go bins are prepended, so they win over the entrypoint's stale ones.
func toolchainShellPrefix() string {
	jh, nodeBin, goRoot, tz := resolvedToolchains()
	var b strings.Builder
	if jh != "" {
		b.WriteString("export JAVA_HOME=" + session.ShellQuote(jh) + "; ")
		b.WriteString("export PATH=" + session.ShellQuote(jh+"/bin") + ":\"$PATH\"; ")
	}
	if nodeBin != "" {
		b.WriteString("export PATH=" + session.ShellQuote(nodeBin) + ":\"$PATH\"; ")
	}
	if goRoot != "" {
		b.WriteString("export GOROOT=" + session.ShellQuote(goRoot) + "; ")
		b.WriteString("export PATH=" + session.ShellQuote(goRoot+"/bin") + ":\"$PATH\"; ")
	}
	if tz != "" {
		b.WriteString("export TZ=" + session.ShellQuote(tz) + "; ")
	}
	return b.String()
}

// applyToolchainEnv overlays the selected toolchain onto a process environment (the
// default shell in handlePTY, launched directly from Go). It rewrites a single PATH
// entry (avoiding duplicate keys, where getenv would keep the first/stale one).
func applyToolchainEnv(env []string) []string {
	jh, nodeBin, goRoot, tz := resolvedToolchains()
	if jh == "" && nodeBin == "" && goRoot == "" && tz == "" {
		return env
	}
	path := ""
	out := make([]string, 0, len(env)+4)
	for _, e := range env {
		switch {
		case strings.HasPrefix(e, "PATH="):
			path = strings.TrimPrefix(e, "PATH=")
		case jh != "" && strings.HasPrefix(e, "JAVA_HOME="):
			// dropped; re-added below
		case goRoot != "" && strings.HasPrefix(e, "GOROOT="):
			// dropped; re-added below
		case tz != "" && strings.HasPrefix(e, "TZ="):
			// dropped; re-added below
		default:
			out = append(out, e)
		}
	}
	if nodeBin != "" {
		path = nodeBin + ":" + path
	}
	if goRoot != "" {
		out = append(out, "GOROOT="+goRoot)
		path = goRoot + "/bin:" + path
	}
	if jh != "" {
		out = append(out, "JAVA_HOME="+jh)
		path = jh + "/bin:" + path
	}
	if tz != "" {
		out = append(out, "TZ="+tz)
	}
	out = append(out, "PATH="+path)
	return out
}

func handleToolchainsGet(w http.ResponseWriter, r *http.Request) {
	t := readToolchains()
	pins := readBuildPins()
	rustPin := pins["rust"]
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"node":           t.Node,
		"java":           t.Java,
		"go":             t.Go,
		"timezone":       t.Timezone,
		"agentUpdate":    t.AgentUpdate,
		"java_available": javaOptions(),           // offered for selection (installed ∪ installable)
		"java_installed": installedJavaIDs(),      // present on disk now (ready without a download)
		"java_versions":  installedJavaVersions(), // JDK id → the version its JAVA_HOME resolves to
		"node_options":   nodeOptionsFor(t.Node),
		// nodeOptions is a FIXED list, so — exactly like java — it offers
		// versions that may not be on disk. Without this the Console cannot tell the two
		// apart, and selecting an absent one silently did nothing (docs/decisions/0068).
		"node_installed": installedNodeMajors(),
		"node_versions":  installedNodeVersions(), // major → the patch sessions get
		"go_options":     goOptions(t.Go),
		"go_version":     pins["go"],
		"go_baked":       fileExecutable("/usr/local/go/bin/go"),
		"go_ready":       goRootFor(t.Go) != "",
		"rust_version":   rustPin,
		"rust_baked":     fileExecutable("/usr/local/bin/rustc"),
		"rust_ready":     installx.RustReady(homeDir(), rustPin),
		"tz_options":     tzOptions,
	})
}

func handleToolchainsPut(w http.ResponseWriter, r *http.Request) {
	var req toolchains
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Timezone == "" {
		req.Timezone = defaultTimezone
	}
	if !tzNameRe.MatchString(req.Timezone) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_timezone", "invalid timezone name")
		return
	}
	if !toolchainVerRe.MatchString(req.Node) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_node", "invalid node version")
		return
	}
	if _, _, isID := jdkvendor.Parse(req.Java); !isID && !toolchainVerRe.MatchString(req.Java) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_java", "invalid java version")
		return
	}
	if !toolchainVerRe.MatchString(req.Go) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_go", "invalid go version")
		return
	}
	// Under toolchainsMu, so an uninstall cannot remove a major between reading the
	// selection and staging it; and replaced atomically, so no reader ever sees a
	// truncated file and takes it for "nothing selected".
	toolchainsMu.Lock()
	err := saveToolchains(req)
	toolchainsMu.Unlock()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", err.Error())
		return
	}
	handleToolchainsGet(w, r)
}

func saveToolchains(t toolchains) error {
	path := toolchainsPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(t, "", "  ")
	return writeToolchainsAtomic(path, append(data, '\n'))
}

// writeToolchainsAtomic replaces p with b through a temp file and a rename.
func writeToolchainsAtomic(p string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(p), ".toolchains-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

type languageInstallStatus struct {
	State   string `json:"state"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

type languageInstall struct {
	mu     sync.Mutex
	status languageInstallStatus
}

func (j *languageInstall) snapshot() languageInstallStatus {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status.State == "" {
		return languageInstallStatus{State: "idle"}
	}
	return j.status
}

func (j *languageInstall) start(version string, install func() error) languageInstallStatus {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.status.State == "installing" {
		return j.status
	}
	j.status = languageInstallStatus{State: "installing", Version: version}
	go func() {
		err := install()
		j.mu.Lock()
		defer j.mu.Unlock()
		if err != nil {
			j.status.State = "error"
			j.status.Error = err.Error()
			return
		}
		j.status.State = "done"
	}()
	return j.status
}

var goInstaller, rustInstaller languageInstall

func handleLanguageInstall(w http.ResponseWriter, r *http.Request) {
	language := r.PathValue("language")
	var job *languageInstall
	switch language {
	case "go":
		job = &goInstaller
	case "rust":
		job = &rustInstaller
	default:
		httpx.WriteErr(w, http.StatusNotFound, "unknown_language", "unknown language toolchain")
		return
	}
	if r.Method == http.MethodGet {
		httpx.WriteJSON(w, http.StatusOK, job.snapshot())
		return
	}
	var req struct {
		Version string `json:"version"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	version := req.Version
	var install func() error
	switch language {
	case "go":
		if validGoInstallVersion(version) {
			selection := readToolchains().Go
			activate := (selection == "" || selection == "system") && !fileExecutable("/usr/local/go/bin/go")
			install = func() error {
				if goRootFor(version) == "" {
					if err := installGo(version); err != nil {
						return err
					}
				}
				if activate {
					return activateInstalledGo(version, selection)
				}
				return nil
			}
		}
	case "rust":
		if version != "" && version == readBuildPins()["rust"] && toolchainVerRe.MatchString(version) {
			install = func() error { return installRust(version) }
		}
	}
	if install == nil {
		httpx.WriteErr(w, http.StatusBadRequest, "unsupported_version", "this toolchain version is not offered by the workspace")
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, job.start(version, install))
}

func activateInstalledGo(version, previousSelection string) error {
	toolchainsMu.Lock()
	defer toolchainsMu.Unlock()
	t := readToolchains()
	// A member can change the starting selection while the download is running.
	if t.Go != previousSelection {
		return nil
	}
	t.Go = version
	return saveToolchains(t)
}

func installRust(version string) error {
	root := filepath.Join(agentFleetShareDir(), "rust")
	unlock, _, err := installLock(root, true)
	if err != nil {
		return err
	}
	defer unlock()
	if installx.RustReady(homeDir(), version) {
		return nil
	}
	stage, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	return installx.InstallRust(ctx, homeDir(), stage, version)
}
