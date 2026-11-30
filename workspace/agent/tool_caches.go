package main

// The package-manager caches in home: how big each one is, and emptying one on request.
//
//   GET    /cleanup/tool-caches        → the rows the Settings "Machine" tab shows
//   DELETE /cleanup/tool-caches/{name} → empty that cache
//
// These are not Agent Fleet's own leftovers (cleanup_cache.go counts those). They belong to
// go, npm (npx too), uv, pip, Maven and Gradle, grow without bound, and were measured at 34G (go-build) and 41G
// (npm) in one home (docs/log/116). go, npm, uv, pip and Maven are regenerable: emptying one
// costs the next build or install a slower first run and nothing else. The two Gradle rows
// are not: a removed version is downloaded again only with access to services.gradle.org, so
// they are manual-only and not a candidate for any automatic policy (gradlecache).
//
// Manual only, never on a timer (docs/log/116), with one exception: go-build is trimmed by last
// use when home runs low (internal/gocachetrim, #4560). npm cannot evict by age; Go can, by mtime.
//
// The walk touches hundreds of thousands of files, so it runs only when the Console asks
// (a button, not on opening the tab) and the answer is held briefly.

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gocachetrim"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gradlecache"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/rmtree"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// toolCache is one cache the Machine tab offers to empty.
type toolCache struct {
	Name string
	// env names the variable that moves the cache, if set in the Agent's environment;
	// envSub is appended to it (npm's cache variable names the parent of _cacache).
	env, envSub string
	// rel is the default location under home.
	rel string
	// users says whether a running process could be using this cache (argv as read from
	// /proc). Emptying it under a running build or install can fail that run.
	users func(argv []string) bool
	// noFollow refuses a cache directory that is itself a symlink. These rows' directories
	// sit beside unrelated data (~/.m2/settings.xml, the rest of ~/.npm), so a link there
	// could point anywhere and emptying "through" it would delete what it points at.
	noFollow bool
	// plan, when set, makes the row partial: only what it lists is sized and removed, and
	// the directory itself and the rest of it stay (internal/gradlecache).
	plan func(dir string) gradlecache.Plan
}

// isSymlink reports whether p's last element is a symlink.
func isSymlink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

var toolCaches = []toolCache{
	{Name: "go-build", env: "GOCACHE", rel: ".cache/go-build", users: argvRuns("go")},
	{Name: "npm", env: "npm_config_cache", envSub: "_cacache", rel: ".npm/_cacache", users: argvRunsNode("npm", "npx")},
	{Name: "uv", env: "UV_CACHE_DIR", rel: ".cache/uv", users: argvRuns("uv", "uvx")},
	{Name: "pip", env: "PIP_CACHE_DIR", rel: ".cache/pip", users: argvRunsPip},
	// Maven has no environment variable for the local repository (only -Dmaven.repo.local
	// or settings.xml), so the default location is the only one. The directory is
	// ~/.m2/repository, never ~/.m2: settings.xml and settings-security.xml live beside it.
	{Name: "maven", rel: ".m2/repository", users: argvRunsMaven, noFollow: true},
	// Gradle is partial rows: only versions no project pins (internal/gradlecache). The
	// directories are caches/ and wrapper/dists, never ~/.gradle (gradle.properties lives there).
	{Name: "gradle-caches", env: "GRADLE_USER_HOME", envSub: "caches", rel: ".gradle/caches", users: argvRunsGradle, noFollow: true, plan: planGradleCaches},
	{Name: "gradle-wrapper", env: "GRADLE_USER_HOME", envSub: "wrapper/dists", rel: ".gradle/wrapper/dists", users: argvRunsGradle, noFollow: true, plan: planGradleDists},
	{Name: "npx", env: "npm_config_cache", envSub: "_npx", rel: ".npm/_npx", users: argvRunsNpx, noFollow: true},
}

func (c toolCache) dir() string {
	if v := os.Getenv(c.env); c.env != "" && v != "" && filepath.IsAbs(v) {
		return filepath.Join(v, c.envSub)
	}
	return filepath.Join(homeDir(), c.rel)
}

// overlapsSpaces reports whether dir is ~/spaces, inside it, or holds it, by its own spelling or
// once links are resolved (emptyDir follows a link, and a cache variable can name any path).
// ~/spaces is the member's own work, kept by Recreate (ADR 0142): a cache variable aimed there
// (PIP_CACHE_DIR=~/spaces) would otherwise make the report call it reclaimable and the empty
// button, the Gradle plan and the go-build trim delete it. The survey, the delete, the trim and
// the home breakdown all ask this one question.
func overlapsSpaces(dir string) bool {
	if dir == "" {
		return false
	}
	spaces := spacex.Root()
	for _, d := range pathSpellings(dir) {
		for _, s := range pathSpellings(spaces) {
			if pathWithin(d, s) || pathWithin(s, d) {
				return true
			}
		}
	}
	return false
}

// pathSpellings returns p cleaned and, when it differs, p with its links resolved. A tail that
// does not exist yet is resolved through its deepest existing parent.
func pathSpellings(p string) []string {
	clean := filepath.Clean(p)
	out := []string{clean}
	rest := ""
	for cur := clean; ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			if full := filepath.Join(real, rest); full != clean {
				out = append(out, full)
			}
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
	return out
}

// pathWithin reports whether p is root or lies under it (both cleaned, absolute).
func pathWithin(p, root string) bool {
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}

func findToolCache(name string) (toolCache, bool) {
	for _, c := range toolCaches {
		if c.Name == name {
			return c, true
		}
	}
	return toolCache{}, false
}

// argvRuns matches a process whose program is one of names.
func argvRuns(names ...string) func([]string) bool {
	return func(argv []string) bool {
		if len(argv) == 0 {
			return false
		}
		base := filepath.Base(argv[0])
		for _, n := range names {
			if base == n {
				return true
			}
		}
		return false
	}
}

// argvRunsNode also matches the node-run form: /proc shows npm as `node /…/bin/npm-cli.js`
// (or `node /…/bin/npm`), not as npm.
func argvRunsNode(names ...string) func([]string) bool {
	direct := argvRuns(names...)
	return func(argv []string) bool {
		if direct(argv) {
			return true
		}
		if len(argv) < 2 || filepath.Base(argv[0]) != "node" {
			return false
		}
		script := strings.TrimSuffix(filepath.Base(argv[1]), ".js")
		for _, n := range names {
			if script == n || script == n+"-cli" {
				return true
			}
		}
		return false
	}
}

// argvRunsMaven matches mvn / mvnd, the wrapper (a shell script, so `sh ./mvnw`), and the
// JVM Maven itself runs in (classworlds launcher or -Dmaven.multiModuleProjectDirectory).
// Any other java process is deliberately not matched: a blanket java block would refuse
// whenever an unrelated JVM runs.
func argvRunsMaven(argv []string) bool {
	if argvRuns("mvn", "mvnd", "mvnw")(argv) {
		return true
	}
	if len(argv) > 1 && isShell(argv[0]) && argvRuns("mvnw", "mvn")(argv[1:2]) {
		return true
	}
	// Maven's own arguments count only on a JVM: a shell or editor that merely has the
	// string in its argv is not a build.
	if len(argv) == 0 || filepath.Base(argv[0]) != "java" {
		return false
	}
	for _, a := range argv[1:] {
		if a == "org.codehaus.plexus.classworlds.launcher.Launcher" ||
			strings.HasPrefix(a, "-Dmaven.multiModuleProjectDirectory") {
			return true
		}
	}
	return false
}

// argvRunsNpx matches npx and any running npm. `npm exec` / `npm x` use _npx, but picking the
// subcommand out of argv is unsafe: global options take values as separate arguments
// (`npm --cache /p exec`), so the first non-flag word is not reliably the subcommand.
// Treating every npm as a user errs toward refusing, which the npm row already does.
var argvRunsNpx = argvRunsNode("npx", "npm")

func isShell(prog string) bool {
	switch filepath.Base(prog) {
	case "sh", "bash", "dash", "zsh":
		return true
	}
	return false
}

// argvRunsPip matches pip and `python -m pip`.
func argvRunsPip(argv []string) bool {
	if argvRuns("pip", "pip3")(argv) {
		return true
	}
	for i := 1; i+1 < len(argv); i++ {
		if argv[i] == "-m" && argv[i+1] == "pip" {
			return strings.HasPrefix(filepath.Base(argv[0]), "python")
		}
	}
	return false
}

// procRoot is /proc; a variable so tests can point it at a fake tree.
var procRoot = "/proc"

// cacheUsers returns the pids of processes that could be using c. Only this container's
// processes are visible, which is exactly the set that shares this home.
func cacheUsers(c toolCache) []int {
	ents, _ := os.ReadDir(procRoot)
	var pids []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(procRoot, e.Name(), "cmdline"))
		if err != nil || len(raw) == 0 {
			continue
		}
		if c.users(strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")) {
			pids = append(pids, pid)
		}
	}
	return pids
}

type toolCacheRow struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
	// Busy lists the pids that could be using the cache right now; the Console disables the
	// button and a DELETE answers 409 while it is non-empty.
	Busy []int `json:"busy,omitempty"`
	// Skipped is why a partial row offers nothing (its pinned versions could not be read).
	Skipped string `json:"skipped,omitempty"`
	usagePlace
}

type toolCacheUsage struct {
	Caches []toolCacheRow `json:"caches"`
	// Truncated = a walk hit its entry cap; the figures are lower bounds.
	Truncated  bool   `json:"truncated,omitempty"`
	MeasuredAt string `json:"measured_at"`
	// GoTrim is the last automatic go-build trim since the Agent started; absent when none ran.
	GoTrim *gocachetrim.Result `json:"go_trim,omitempty"`
}

const (
	toolCacheUsageTTL = 30 * time.Second
	// Per cache: the measured go-build at 34G was well under this.
	toolCacheMaxEntries = 2_000_000
)

var toolCacheUsageCache struct {
	mu  sync.Mutex
	at  time.Time
	val *toolCacheUsage
}

// handleToolCacheUsage (GET /cleanup/tool-caches).
func handleToolCacheUsage(w http.ResponseWriter, r *http.Request) {
	toolCacheUsageCache.mu.Lock()
	defer toolCacheUsageCache.mu.Unlock()
	now := time.Now()
	if toolCacheUsageCache.val == nil || now.Sub(toolCacheUsageCache.at) > toolCacheUsageTTL {
		toolCacheUsageCache.val = measureToolCaches(now)
		toolCacheUsageCache.at = now
	}
	httpx.WriteJSON(w, http.StatusOK, toolCacheUsageCache.val)
}

func measureToolCaches(now time.Time) *toolCacheUsage {
	u := &toolCacheUsage{MeasuredAt: now.UTC().Format(time.RFC3339), Caches: []toolCacheRow{}, GoTrim: gocachetrim.Last()}
	for _, c := range toolCaches {
		dir := c.dir()
		if _, err := os.Stat(dir); err != nil {
			continue // not installed or never used: no row
		}
		if c.noFollow && isSymlink(dir) {
			continue // never walked or emptied through a link; see toolCache.noFollow
		}
		if overlapsSpaces(dir) {
			continue // no row, so no button: see overlapsSpaces
		}
		row := toolCacheRow{Name: c.Name, Busy: cacheUsers(c), usagePlace: placeOf(dir)}
		if c.plan != nil {
			p := c.plan(dir)
			row.Skipped = p.Skipped
			var trunc bool
			row.Bytes, row.Files, trunc = measureGradlePlan(p)
			u.Truncated = u.Truncated || trunc
		} else {
			budget := toolCacheMaxEntries
			row.Bytes, row.Files = walkSize(dir, &budget)
			u.Truncated = u.Truncated || budget <= 0
		}
		u.Caches = append(u.Caches, row)
	}
	return u
}

// handleDeleteToolCache (DELETE /cleanup/tool-caches/{name}) empties one cache.
//
// The directory itself stays and only its contents go: with $AF_WS_SCRATCH it is a symlink
// into the task disk (entrypoint.sh), and removing the link would move the cache back onto
// home. The busy check runs again here rather than trusting the survey: a build may have
// started since.
func handleDeleteToolCache(w http.ResponseWriter, r *http.Request) {
	c, ok := findToolCache(r.PathValue("name"))
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_cache", "unknown cache: "+r.PathValue("name"))
		return
	}
	if pids := cacheUsers(c); len(pids) > 0 {
		httpx.WriteErr(w, http.StatusConflict, "cache_in_use", c.Name+" is in use by pid "+joinInts(pids))
		return
	}
	if overlapsSpaces(c.dir()) {
		httpx.WriteErr(w, http.StatusConflict, "cache_overlaps_spaces", c.Name+" cache directory overlaps ~/spaces, which holds your own work and is never emptied here")
		return
	}
	if c.noFollow && isSymlink(c.dir()) {
		httpx.WriteErr(w, http.StatusConflict, "cache_is_symlink", c.Name+" cache directory is a symlink; empty its target by hand")
		return
	}
	var bytes int64
	var files int
	var err error
	if c.plan != nil {
		p := c.plan(c.dir())
		if p.Skipped != "" {
			httpx.WriteErr(w, http.StatusConflict, "pins_unknown", c.Name+": "+p.Skipped)
			return
		}
		// The survey walk above can take seconds; look again right before removing.
		if pids := cacheUsers(c); len(pids) > 0 {
			httpx.WriteErr(w, http.StatusConflict, "cache_in_use", c.Name+" is in use by pid "+joinInts(pids))
			return
		}
		bytes, files, err = emptyGradlePlan(p)
	} else {
		bytes, files, err = emptyDir(c.dir())
	}
	toolCacheUsageCache.mu.Lock()
	toolCacheUsageCache.val = nil
	toolCacheUsageCache.mu.Unlock()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toolCacheEmptied{Name: c.Name, Bytes: bytes, Files: files})
}

// toolCacheEmptied is what emptying a cache took.
type toolCacheEmptied struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
}

// emptyDir removes everything inside dir (following dir itself if it is a symlink) and
// reports what it held. A missing dir is already empty.
func emptyDir(dir string) (bytes int64, files int, err error) {
	real, err := filepath.EvalSymlinks(dir)
	if os.IsNotExist(err) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	budget := toolCacheMaxEntries
	bytes, files = walkSize(real, &budget)
	ents, err := os.ReadDir(real)
	if err != nil {
		return 0, 0, err
	}
	for _, e := range ents {
		if rerr := removeTree(filepath.Join(real, e.Name())); rerr != nil && err == nil {
			err = rerr
		}
	}
	return bytes, files, err
}

// removeTree is os.RemoveAll that also gets through read-only directories (Go's module
// cache leaves them); see rmtree.RemoveAll.
func removeTree(p string) error { return rmtree.RemoveAll(p) }

func joinInts(xs []int) string {
	s := make([]string, len(xs))
	for i, x := range xs {
		s[i] = strconv.Itoa(x)
	}
	return strings.Join(s, ", ")
}

// --- Gradle rows (internal/gradlecache decides what no project pins) ---

func planGradleCaches(dir string) gradlecache.Plan {
	return gradlecache.PlanCaches(dir, gitx.ReposRoot(), homeDir())
}

func planGradleDists(dir string) gradlecache.Plan {
	return gradlecache.PlanDists(dir, gitx.ReposRoot(), homeDir())
}

func argvRunsGradle(argv []string) bool { return gradlecache.ArgvRuns(argv) }

// measureGradlePlan sizes what the plan would remove.
func measureGradlePlan(p gradlecache.Plan) (bytes int64, files int, truncated bool) {
	budget := toolCacheMaxEntries
	for _, d := range p.Remove {
		b, f := walkSize(d, &budget)
		bytes, files = bytes+b, files+f
	}
	return bytes, files, budget <= 0
}

// emptyGradlePlan removes the planned directories, re-checking each is still a real
// directory (not swapped for a link since the plan was made).
func emptyGradlePlan(p gradlecache.Plan) (bytes int64, files int, err error) {
	bytes, files, _ = measureGradlePlan(p)
	for _, d := range p.Remove {
		if fi, lerr := os.Lstat(d); lerr != nil || !fi.IsDir() {
			continue
		}
		if rerr := removeTree(d); rerr != nil && err == nil {
			err = rerr
		}
	}
	return bytes, files, err
}

// goBuildCacheDir is where the go-build row lives, for the automatic trim. "" (no trim) when
// GOCACHE overlaps ~/spaces.
func goBuildCacheDir() string {
	c, _ := findToolCache("go-build")
	if d := c.dir(); !overlapsSpaces(d) {
		return d
	}
	return ""
}
