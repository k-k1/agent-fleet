package fsx

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/filemeta"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/imagegen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/pathguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// Read-only file browser for the Console explorer (docs/17 P3-5 stage 2). Rooted at
// the browse root (default = home) with a denylist so sensitive state is never
// listed or read. Plaintext Claude state lives outside the browse root via
// CLAUDE_CONFIG_DIR; the encrypted secrets store stays in home but is denylisted.

func BrowseRoot() string {
	if r := os.Getenv("AF_BROWSE_ROOT"); r != "" {
		return r
	}
	return paths.HomeDir()
}

// scratchRoot is the agent's own per-user temp/scratch base (e.g. /tmp/claude-1000),
// where the harness places each session's scratchpad. It sits OUTSIDE the browse root,
// so SendUserFile paths from there (a shared preview PNG, a generated report) would
// otherwise be un-openable. The browser is allowed to READ under it: it holds only
// agent-authored scratch — credentials live under home and are denylisted. Listing the
// tree is unaffected (still rooted at home); this only widens direct file/download reads.
func scratchRoot() string {
	return filepath.Join(os.TempDir(), "claude-"+strconv.Itoa(os.Getuid()))
}

// AgentFleetDocsRoot is staged by the Control Plane per membership role and mounted
// read-only into the workspace. It is outside home, so add it explicitly to the
// read-only file-view roots; this lets the Console open the user guide without
// duplicating its Markdown in the frontend bundle. AGENT_DOCS_DIR overrides the
// fixed container path for runtimes without a mount seam (AF_RUNTIME=native,
// docs/log/34, where the CP stages docs under the workspace dataDir instead). NOTE:
// distinct from the CP-side AF_DOCS_DIR (the staging SOURCE, control-plane/internal/guidestage).
func AgentFleetDocsRoot() string {
	if d := os.Getenv("AGENT_DOCS_DIR"); d != "" {
		return d
	}
	return "/usr/local/share/agent-fleet/docs"
}

// AllowedReadRoots are the absolute roots the file browser may serve a file from when the
// query path is itself absolute (a SendUserFile path that landed outside the browse root).
// The browse root comes first so an absolute path under home maps back to a home-relative
// display path.
func AllowedReadRoots() []string {
	return []string{BrowseRoot(), scratchRoot(), AgentFleetDocsRoot()}
}

// codexGeneratedImagesRoot is the sole readable exception beneath Codex's
// otherwise-private state directory. image_gen writes its finished images here;
// auth, configuration, sessions, and every other CODEX_HOME child remain denied.
func codexGeneratedImagesRoot() string {
	return filepath.Join(paths.CodexHome(), "generated_images")
}

// isCodexGeneratedImagesPath reports whether p is the generated-images root or
// one of its descendants. It prevents the File tree and search APIs from
// enumerating this private-state exception: generated files are reachable only
// through the concrete userfile path attached to a Codex transcript.
func isCodexGeneratedImagesPath(p string) bool {
	root, err := filepath.Abs(codexGeneratedImagesRoot())
	if err != nil {
		return false
	}
	full, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, full)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolveAbs handles an absolute query path (see SafeBrowsePath). It serves the file only
// when it sits under an allowed read root, returning the absolute path plus a display path
// (home-relative when under the browse root, else the absolute path). Denylisted paths
// under the browse root are refused.
func resolveAbs(clean, root string) (full, rel string, ok bool) {
	// CODEX_HOME is normally beneath the browse root, where .codex is denied.
	// Check the one generated-image subdirectory first so this narrow read-only
	// exception is not swallowed by that broader denylist.
	if isCodexGeneratedImagesPath(clean) {
		return clean, clean, true
	}
	for _, ar := range AllowedReadRoots() {
		r, err := filepath.Rel(ar, clean)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			continue // not under this root
		}
		r = filepath.ToSlash(r)
		if r == "." {
			r = ""
		}
		if ar == root {
			if IsDenied(r) {
				return "", "", false
			}
			return clean, r, true
		}
		return clean, clean, true // under a non-home root (scratch or staged docs): display the absolute path
	}
	return "", "", false
}

// fsDeny lists browse-root-relative paths that are never exposed.
var fsDeny = map[string]bool{
	".claude":             true, // plaintext claude state (also relocated via CLAUDE_CONFIG_DIR)
	".claude.json":        true, // claude keeps this in home even with CLAUDE_CONFIG_DIR
	".config/agent-fleet": true, // encrypted secrets store + connection state
	// The other half of the same tree (ADR 0087 decision 4): session ledger, chat working
	// directories, pending-permission payloads. Moving it out of .config for the EFS I/O
	// must not move it out of the denylist.
	".local/state/agent-fleet": true,
	// The data volume: terminal scrollback, the cleanup archive of removed sessions' transcripts,
	// the usage ledger and the on-demand database data dirs.
	".local/share/agent-fleet": true,
	".ssh":                     true,
	".git-credentials":         true,
	".local/share/opencode":    true, // opencode auth.json (API keys) + session db
	".codex":                   true, // codex auth.json (tokens) + sessions + helper bins
	".gemini":                  true, // agy OAuth token (plaintext) + conversation DBs
	".copilot":                 true, // copilot auth token (plaintext without a keychain) + session store
	".cursor":                  true, // cursor chats/store.db + transcripts + hooks/cli config
	".config/cursor":           true, // cursor auth.json (accessToken/refreshToken in plaintext)
	".grok":                    true, // Grok auth.json, transcripts and session stores
	".kiro":                    true, // kiro settings + v2 session store (sessions/cli)
	".local/share/kiro-cli":    true, // kiro auth (data.sqlite3 auth_kv, effectively plaintext) + classic store
	".aws":                     true, // SSM login: SSO token cache + generated configs
	".config/muse":             true, // muse auth.json (account login or API key) + settings + user rules
	// Two paths, not one: this half is every muse session's full transcript plus the
	// user-wide session-name authority (ADR 0095 decision 9, the same reason opencode's and
	// kiro's stores are here).
	".local/share/muse": true,
}

func IsDenied(rel string) bool {
	rel = filepath.ToSlash(rel)
	for d := range fsDeny {
		if rel == d || strings.HasPrefix(rel, d+"/") {
			return true
		}
	}
	return false
}

// isDeniedOrAncestor extends IsDenied to the folders that CONTAIN a denied entry (".config",
// ".local", ".local/share", and the browse root itself). Reads keep IsDenied: listing ".config"
// is fine, its denied child simply does not appear. Writes need the wider rule, because moving or
// removing an ancestor carries the denied entry with it, out from under the denylist.
func isDeniedOrAncestor(rel string) bool {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	if rel == "" || rel == "." || IsDenied(rel) {
		return true
	}
	for d := range fsDeny {
		if strings.HasPrefix(d, rel+"/") {
			return true
		}
	}
	return false
}

// fsWriteRefused is the extra gate every mutating handler applies after the ordinary path checks:
// neither the spelled path nor the path AFTER symlink resolution may be a denied entry, its
// descendant or its ancestor. The resolved form is what stops an alias (alias -> .local) from
// reaching an ancestor that the spelled path does not name.
//
// allowRoot admits a destination folder that IS the browse root, but only when it is spelled that
// way (rel == ""). A symlinked folder that merely resolves to the root is refused: the caller
// would judge the files written there by names that no longer say where they land.
func fsWriteRefused(full, rel string, allowRoot bool) bool {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	if rel == "" && !allowRoot {
		return true
	}
	if rel != "" && isDeniedOrAncestor(rel) {
		return true
	}
	resolved, ok := pathguard.ResolveUnder(full, BrowseRoot())
	if !ok {
		return true
	}
	resolved = filepath.ToSlash(resolved)
	if resolved == "." {
		return !(allowRoot && rel == "")
	}
	return isDeniedOrAncestor(resolved)
}

// writeRefusedMsg is the 403 the Console already renders for a refused mutation.
const writeRefusedMsg = "this path is protected and cannot be changed"

// spaceProtectedCode / spaceProtectedMsg refuse deleting or renaming ~/spaces, a space's folder or
// its marker (spacex.Protected). The Console words the code (err.space_protected).
const (
	spaceProtectedCode = "space_protected"
	spaceProtectedMsg  = "this is a space's folder or its marker file; delete the space from Spaces in the Console instead"
)

// spaceHolderCode / spaceHolderMsg refuse deleting or renaming a real folder that contains where
// ~/spaces really is (spacex.HoldsSpaces): a folder above the target of a linked ~/spaces, or home
// under a wider browse root. The Console words the code (err.space_holder).
const (
	spaceHolderCode = "space_holder"
	spaceHolderMsg  = "this folder contains the place where ~/spaces keeps the spaces, so deleting or renaming it would take them with it"
)

// refuseSpaceChange answers 403 and true when deleting or renaming one of the entries at targets (or
// putting something onto it) would break a space: ~/spaces itself, a space's folder or marker, or
// a real folder that contains where ~/spaces really is. Every path is checked for the first kind
// before any for the second, so a rename between the two answers the older code.
func refuseSpaceChange(w http.ResponseWriter, targets ...string) bool {
	for _, p := range targets {
		if spacex.Protected(p) {
			httpx.WriteErr(w, http.StatusForbidden, spaceProtectedCode, spaceProtectedMsg)
			return true
		}
	}
	for _, p := range targets {
		if spacex.HoldsSpaces(p, BrowseRoot()) {
			httpx.WriteErr(w, http.StatusForbidden, spaceHolderCode, spaceHolderMsg)
			return true
		}
	}
	return false
}

// SafeBrowsePath resolves a query path to an absolute file the browser may serve, plus a
// display path. Two forms are accepted:
//   - browse-root-relative (no leading slash): the form the Console's file tree and FileView
//     use. Joined onto the browse root; traversal above the root and denylisted paths are
//     rejected.
//   - absolute (leading slash): a SendUserFile path that resolved outside the browse root
//     (e.g. a /tmp/claude-<uid> scratchpad, left absolute by toBrowseRel). Served only when
//     it sits under an allowed read root — the browse root itself, the scratch base, or the
//     role-scoped documentation mount — so a shared scratchpad or user-guide file opens in
//     the viewer instead of erroring. See resolveAbs.
func SafeBrowsePath(p string) (full, rel string, ok bool) {
	root := BrowseRoot()
	p = strings.TrimSpace(p)
	if filepath.IsAbs(p) {
		return resolveAbs(filepath.Clean(p), root)
	}
	var pok bool
	full, rel, pok = pathguard.Resolve(root, p)
	if !pok {
		return "", "", false
	}
	rel = filepath.ToSlash(rel)
	if IsDenied(rel) {
		return "", "", false
	}
	return full, rel, true
}

// fsResolvedOK re-validates full AFTER symlink resolution against the browse
// root + denylist. The lexical checks in SafeBrowsePath cannot see a symlink
// like ~/repos/x → ~/.ssh; the file-READ path is defended separately (openat2
// RESOLVE_BENEATH|NO_SYMLINKS), but listing and the mutating handlers operate on
// the plain path and need this re-check. A not-yet-existing suffix (mkdir /
// upload / rename targets) is fine as long as every EXISTING component resolves
// and the resolved base stays in bounds.
func fsResolvedOK(full string) bool { return fsResolvedOKUnder(full, BrowseRoot(), true) }

// fsQueryResolvedOK is the tree/search variant: a RELATIVE query re-checks
// against the browse root (+denylist); an ABSOLUTE query (a scratch/docs read
// root, or an absolute path under home) re-checks against whichever allowed
// read root admitted it — otherwise a symlink under home could still expose
// denylisted / out-of-root METADATA (listings, name search) even though the
// content read itself is openat2-guarded.
func fsQueryResolvedOK(q, full string) bool {
	if !filepath.IsAbs(strings.TrimSpace(q)) {
		return fsResolvedOK(full)
	}
	if r, err := filepath.Rel(BrowseRoot(), full); err == nil &&
		r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return fsResolvedOKUnder(full, BrowseRoot(), true)
	}
	for _, ar := range []string{scratchRoot(), AgentFleetDocsRoot()} {
		if r, err := filepath.Rel(ar, full); err == nil &&
			r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return fsResolvedOKUnder(full, ar, false) // read-only roots carry no denylist
		}
	}
	return false
}

func fsResolvedOKUnder(full, root string, applyDeny bool) bool {
	rel, ok := pathguard.ResolveUnder(full, root)
	if !ok {
		return false
	}
	return rel == "." || !applyDeny || !IsDenied(filepath.ToSlash(rel))
}

// safeWritableBrowsePath deliberately keeps mutations inside the user's home.
// SafeBrowsePath also admits read-only roots (scratch and the role-scoped guide),
// which must never become writable through the file API.
func safeWritableBrowsePath(p string) (full, rel string, ok bool) {
	if filepath.IsAbs(strings.TrimSpace(p)) {
		return "", "", false
	}
	return SafeBrowsePath(p)
}

// SafeWritableResolvedBrowsePath is the gate for a folder something will WRITE into on its own
// (imagegen's out_dir): the writable path rules plus the checks the upload route applies — the
// path as it resolves through symlinks stays inside the browse root, and neither spelling is a
// denied entry, its descendant or its ancestor. A folder that does not exist yet is judged by
// its nearest existing parent.
func SafeWritableResolvedBrowsePath(p string) (full, rel string, ok bool) {
	full, rel, ok = safeWritableBrowsePath(p)
	if !ok || !fsResolvedOK(full) || fsWriteRefused(full, rel, true) {
		return "", "", false
	}
	// No symlink on the way: the folder is later written through an fd opened without following
	// one, so a link that merely points at an ordinary folder is refused here as well.
	if resolved, rok := pathguard.ResolveUnder(full, BrowseRoot()); !rok || filepath.ToSlash(resolved) != strings.Trim(filepath.ToSlash(rel), "/") {
		return "", "", false
	}
	return full, rel, true
}

// OpenOutDirSink is imagegen.BrowseOpenDir: the gate again, then the folder as an fd.
func OpenOutDirSink(rel string) (imagegen.DirSink, error) {
	_, rel, ok := SafeWritableResolvedBrowsePath(rel)
	if !ok || rel == "" {
		return nil, errors.New("out_dir is not a folder this workspace may write to")
	}
	d, err := openUploadDir(rel, true)
	if err != nil {
		return nil, errors.New("out_dir is not a folder this workspace may write to")
	}
	return outDirSink{d}, nil
}

type outDirSink struct{ d *uploadDir }

func (s outDirSink) WriteFile(name string, data []byte) error {
	return s.d.store(name, bytes.NewReader(data), int64(len(data)), true)
}

func (s outDirSink) Close() error { s.d.close(); return nil }

type fsEntry struct {
	Name string `json:"name"`
	Type string `json:"type"` // dir | file
	Size int64  `json:"size"`
	// Mtime is the entry's modification time in unix SECONDS, and rides on directories as
	// well as files: "newest first" and "3 minutes ago" cannot be written without it
	// (ADR 0080 decision 2). Generated images happen to sort by name because their filename
	// carries a unixnano stamp, but that is true of generated images alone — a folder of
	// screenshots has no such luck.
	//
	// An older Agent does not send it (the Agent ships separately from the Console: native
	// installs, pinned versions). A reader that gets none falls back to name order and shows
	// no relative time; it must not compare versions to decide, the same rule as thumb's
	// advisory argument in fs_thumb.go.
	Mtime int64 `json:"mtime,omitempty"`
	// Preview and Images describe what is INSIDE a directory entry, and are filled only when
	// the caller asked with `peek=<n>` (ADR 0080 P2). They exist so a folder card can show a
	// cover picture and a count: the alternative is one `fs/tree` per card, which is what
	// decision 9 refused. Advisory like `thumb` — an older Agent sends neither and the reader
	// draws the plain folder icon it always drew.
	Preview []fsPreview `json:"preview,omitempty"`
	Images  int         `json:"images,omitempty"`
}

// fsPreview names one picture inside a directory. The mtime rides along because the reader
// builds a thumbnail URL from it: without a version the answer is `max-age=60` instead of
// `immutable`, and every folder card would re-ask on the way back (fs_thumb.go).
type fsPreview struct {
	Name  string `json:"name"`
	Mtime int64  `json:"mtime,omitempty"`
}

const (
	// The most preview names one folder can carry. A cover is one picture; the cap is what
	// keeps a future mosaic from needing a wire change, and what bounds this per listing.
	peekMaxNames = 4
	// How many directories in one listing are looked into at all, and for how long. A listing
	// must stay a listing: peeking is one ReadDir plus a stat per file INSIDE each folder, and
	// a browse root full of repositories would otherwise turn one request into thousands of
	// stats. Past either bound the remaining folders simply carry no preview — advisory, so
	// there is no error to render.
	peekMaxDirs = 60
	peekBudget  = 300 * time.Millisecond
	// Directories remembered. Each is a handful of names; a miss costs one ReadDir.
	peekMemoMax = 512
)

// peekNames reads the `peek` query value: how many preview names the caller wants, or 0 for
// none. Out of range is "none" rather than an error — same rule as thumbEdge.
func peekNames(raw string) int {
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > peekMaxNames {
		return 0
	}
	return n
}

type peekResult struct {
	preview []fsPreview
	images  int
}

// Memoized by the directory's own mtime, which changes whenever an entry is added or removed —
// exactly when a cover or a count can change. The gallery re-lists every 20 seconds while a
// session runs, and re-walking every subfolder that often would spend a shared host's I/O to
// discover the same answer.
//
// Deliberately NOT sessionx's countGeneratedImages, which memoizes the same way: that one
// answers the SESSION wire, counts only, and lives in another package. Reaching across for it
// would tie the file listing to the session list; the shared part is one ReadDir loop.
var peekMemo = struct {
	mu sync.Mutex
	m  map[string]peekEntry
}{m: map[string]peekEntry{}}

type peekEntry struct {
	mod time.Time
	res peekResult
}

// peekDir answers "what is in this folder" for a folder card: how many pictures, and the
// newest few by name. Always computes peekMaxNames of them so the memo does not depend on
// what any one caller asked for.
//
// `rel` is `full`'s browse-relative form and is what the denylist is checked against; the memo
// is keyed on `full` alone because one directory has exactly one of them.
func peekDir(full, rel string, mod time.Time) peekResult {
	peekMemo.mu.Lock()
	hit, ok := peekMemo.m[full]
	peekMemo.mu.Unlock()
	if ok && hit.mod.Equal(mod) {
		return hit.res
	}

	// Read outside the lock: one slow folder must not hold up the rest of the listing.
	ents, err := os.ReadDir(full)
	if err != nil {
		return peekResult{}
	}
	var res peekResult
	for _, e := range ents {
		// filemeta is the single axis for "is this an image" (decision 3), and it also leaves
		// out imagegen's half-written ".image-*" temporaries, which carry no extension.
		if !e.Type().IsRegular() || filemeta.ImageContentType(e.Name()) == "" {
			continue // a link or special file is never counted or offered as a cover
		}
		if IsDenied(filepath.Join(rel, e.Name())) {
			continue
		}
		res.images++
		fi, err := e.Info()
		if err != nil {
			continue
		}
		res.preview = insertNewest(res.preview, fsPreview{Name: e.Name(), Mtime: fi.ModTime().Unix()})
	}

	peekMemo.mu.Lock()
	if len(peekMemo.m) > peekMemoMax {
		peekMemo.m = map[string]peekEntry{} // a rebuild is one ReadDir per folder still on screen
	}
	peekMemo.m[full] = peekEntry{mod: mod, res: res}
	peekMemo.mu.Unlock()
	return res
}

// insertNewest keeps the newest peekMaxNames entries, newest first, with the name as a
// tiebreak so two pictures written in the same second cannot swap places between two listings.
func insertNewest(list []fsPreview, p fsPreview) []fsPreview {
	at := len(list)
	for i, e := range list {
		if p.Mtime > e.Mtime || (p.Mtime == e.Mtime && p.Name < e.Name) {
			at = i
			break
		}
	}
	if at >= peekMaxNames {
		return list
	}
	if len(list) < peekMaxNames {
		list = append(list, fsPreview{})
	}
	copy(list[at+1:], list[at:])
	list[at] = p
	return list
}

func HandleTree(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("path")
	full, rel, ok := SafeBrowsePath(q)
	if !ok || isCodexGeneratedImagesPath(full) || !fsQueryResolvedOK(q, full) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_path", "invalid path")
		return
	}
	ents, err := os.ReadDir(full)
	if err != nil {
		httpx.WriteErr(w, http.StatusNotFound, "not_dir", "cannot list: "+rel)
		return
	}
	// `peek=<n>` is the gallery asking what is inside each SUBFOLDER, so a folder card can
	// show a cover and a count. Bounded hard (peekMaxDirs / peekBudget): a listing must stay
	// a listing.
	peek := peekNames(r.URL.Query().Get("peek"))
	peeked, peekDeadline := 0, time.Now().Add(peekBudget)
	var previewPaths []string

	// The denylist is also checked against the folder as it RESOLVES: a start reached through
	// a symlink inside the root (alias -> .local/share) would otherwise list, and peek into,
	// what the denylist hides under the real folder (imagesDenyBase, fs_images.go).
	denyBase := imagesDenyBase(full)
	out := []fsEntry{}
	for _, e := range ents {
		childRel := filepath.Join(rel, e.Name())
		denyRel := childRel
		if denyBase != nil {
			denyRel = path.Join(*denyBase, e.Name())
		}
		if IsDenied(childRel) || IsDenied(denyRel) {
			continue
		}
		// A space's marker is the Agent's, not the member's: shown, it invites the delete that
		// would drop the space.
		if e.Name() == spacex.MarkerFile && spacex.Protected(filepath.Join(full, e.Name())) {
			continue
		}
		fe := fsEntry{Name: e.Name(), Type: "file"}
		if e.IsDir() {
			fe.Type = "dir"
		}
		// One Info() for both fields, and for directories too: it is a single lstat that
		// ReadDir has usually already paid for, and Size and Mtime come out of the same
		// call. (Size stays meaningless for a directory, as it always was.)
		fi, err := e.Info()
		if err == nil {
			if !e.IsDir() {
				fe.Size = fi.Size()
			}
			fe.Mtime = fi.ModTime().Unix()
		}
		if peek > 0 && e.IsDir() && err == nil && peeked < peekMaxDirs && time.Now().Before(peekDeadline) {
			peeked++
			childFull := filepath.Join(full, e.Name())
			res := peekDir(childFull, denyRel, fi.ModTime())
			fe.Images = res.images
			fe.Preview = res.preview
			if len(fe.Preview) > peek {
				fe.Preview = fe.Preview[:peek]
			}
			for _, p := range fe.Preview {
				previewPaths = append(previewPaths, filepath.Join(childFull, p.Name))
			}
		}
		out = append(out, fe)
	}
	// `warm=<edge>` is the gallery saying "I am about to ask for a thumbnail of every image
	// in here". Filling the cache in the background turns those requests from ~95 ms decodes
	// into ~44 µs cache reads (measured; fs_thumb.go). The listing does not wait for it, and
	// the file tree — which lists code folders constantly — never sends the parameter.
	if edge := thumbEdge(r.URL.Query().Get("warm")); edge > 0 {
		go warmThumbDir(full, edge)
		// The covers are in OTHER folders, so warming this one does not reach them. Without
		// this a folder page (the generated root is exactly that) warms nothing at all, and
		// every cover is a cold ~50 ms decode.
		if len(previewPaths) > 0 {
			go warmThumbList(previewPaths, edge)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type == "dir" // dirs first
		}
		return out[i].Name < out[j].Name
	})
	// root: the absolute browse root, so the Console can build an absolute path for a
	// row ("Copy path"). It's the same for every entry, so it rides on the response.
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"path": rel, "entries": out, "root": BrowseRoot()})
}

const defaultMaxUpload = 64 << 20 // 64 MiB per file unless AF_UPLOAD_MAX overrides

func MaxUploadBytes() int64 {
	if v := os.Getenv("AF_UPLOAD_MAX"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return defaultMaxUpload
}

// HandleUpload writes uploaded files into a directory (multipart, field "file",
// one or more). Guards: the target dir is inside the browse root and not denied;
// each destination name is reduced to its base and re-checked against
// denylist/traversal; a per-file size cap applies. A name collision returns 409
// with the conflicting names unless ?overwrite=1. Writes go via a temp file +
// rename so a failed upload never leaves a partial file.
//
// A target that does not exist YET is created rather than refused. The generation pane's
// reference-image picker uploads into `generated/console/inputs`, which no workspace has until
// something has already been generated there — so on a workspace that has never made a picture,
// refusing here made "drop a reference image" fail with nothing the member could do about it
// (measured on a freshly started workspace: `not_dir`, and the pane says only "could not
// upload"). It is the same reasoning imagegen's own resolveOutDir states for out_dir: a folder
// named for work that has not happened yet cannot be expected to exist.
//
// 🔴 Only when it is MISSING. A path that exists and is not a directory is still refused: that
// one is a real mistake — uploading "into" a file would either fail late or clobber it — and the
// path has already passed safeWritableBrowsePath, the same gate resolveOutDir uses, so creating
// it cannot escape the browse root or the denylist.
func HandleUpload(w http.ResponseWriter, r *http.Request) {
	dirFull, dirRel, ok := safeWritableBrowsePath(r.URL.Query().Get("path"))
	if ok {
		ok = fsResolvedOK(dirFull)
	}
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_path", "invalid path")
		return
	}
	if fsWriteRefused(dirFull, dirRel, true) {
		httpx.WriteErr(w, http.StatusForbidden, "denied", writeRefusedMsg)
		return
	}
	// Opened (and, when missing, created component by component) through fds with no symlink on
	// the way, so a folder that is or became a link is refused before anything is created or
	// written in a place the denylist was not judged against.
	dir, err := openUploadDir(dirRel, true)
	if err != nil {
		switch {
		case errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV):
			httpx.WriteErr(w, http.StatusForbidden, "denied", "symlinked destination folders are not allowed")
		case errors.Is(err, unix.ENOTDIR):
			httpx.WriteErr(w, http.StatusBadRequest, "not_dir", "target is not a directory")
		case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM), errors.Is(err, unix.EROFS):
			httpx.WriteErr(w, http.StatusInternalServerError, "mkdir_failed", "could not create "+dirRel)
		default:
			httpx.WriteErr(w, http.StatusBadRequest, "not_dir", "target is not a directory")
		}
		return
	}
	defer dir.close()
	overwrite := r.URL.Query().Get("overwrite") == "1"
	max := MaxUploadBytes()
	mr, err := r.MultipartReader()
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_form", "expected multipart/form-data")
		return
	}
	written := []string{}
	conflicts := []string{}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_part", err.Error())
			return
		}
		if part.FormName() != "file" || part.FileName() == "" {
			continue
		}
		name := filepath.Base(part.FileName())
		if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') || strings.ContainsRune(name, filepath.Separator) {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid filename")
			return
		}
		if isDeniedOrAncestor(filepath.Join(dirRel, name)) {
			httpx.WriteErr(w, http.StatusForbidden, "denied", "destination not allowed")
			return
		}
		if !overwrite && dir.exists(name) {
			conflicts = append(conflicts, name)
			continue
		}
		switch err := dir.store(name, part, max, overwrite); {
		case err == nil:
			written = append(written, name)
		case errors.Is(err, errUploadExists):
			conflicts = append(conflicts, name)
		case errors.Is(err, errUploadTooLarge):
			httpx.WriteErr(w, http.StatusRequestEntityTooLarge, "too_large", "file exceeds AF_UPLOAD_MAX")
			return
		default:
			httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", "upload failed")
			return
		}
	}
	if len(conflicts) > 0 && !overwrite {
		httpx.WriteJSON(w, http.StatusConflict, map[string]any{"path": dirRel, "written": written, "conflicts": conflicts})
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"path": dirRel, "written": written, "conflicts": conflicts})
}

// HandleMkdir creates a new directory at path. The parent must already exist
// (os.Mkdir, not MkdirAll — no accidental deep create). 409 if it exists.
func HandleMkdir(w http.ResponseWriter, r *http.Request) {
	full, rel, ok := safeWritableBrowsePath(r.URL.Query().Get("path"))
	if !ok || rel == "" || !fsResolvedOK(full) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_path", "invalid path")
		return
	}
	if fsWriteRefused(full, rel, false) {
		httpx.WriteErr(w, http.StatusForbidden, "denied", writeRefusedMsg)
		return
	}
	if _, err := os.Stat(full); err == nil {
		httpx.WriteErr(w, http.StatusConflict, "exists", "already exists: "+rel)
		return
	}
	if err := os.Mkdir(full, 0o755); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "mkdir_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"path": rel})
}

// HandleNewFile creates an empty file at path (O_EXCL => 409 if it exists).
func HandleNewFile(w http.ResponseWriter, r *http.Request) {
	full, rel, ok := safeWritableBrowsePath(r.URL.Query().Get("path"))
	if !ok || rel == "" || !fsResolvedOK(full) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_path", "invalid path")
		return
	}
	if fsWriteRefused(full, rel, false) {
		httpx.WriteErr(w, http.StatusForbidden, "denied", writeRefusedMsg)
		return
	}
	f, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsExist(err) {
			httpx.WriteErr(w, http.StatusConflict, "exists", "already exists: "+rel)
			return
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "create_failed", err.Error())
		return
	}
	_ = f.Close()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"path": rel})
}

// HandleRename moves from -> to within the browse root. Both ends are guarded
// (traversal + denylist); the destination must not already exist.
func HandleRename(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	srcFull, srcRel, ok1 := safeWritableBrowsePath(q.Get("from"))
	dstFull, dstRel, ok2 := safeWritableBrowsePath(q.Get("to"))
	if !ok1 || !ok2 || srcRel == "" || dstRel == "" || !fsResolvedOK(srcFull) || !fsResolvedOK(dstFull) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_path", "invalid path")
		return
	}
	if fsWriteRefused(srcFull, srcRel, false) || fsWriteRefused(dstFull, dstRel, false) {
		httpx.WriteErr(w, http.StatusForbidden, "denied", writeRefusedMsg)
		return
	}
	// The destination too: renaming a folder onto the marker's place while the marker is missing
	// would leave a directory there that the repair never replaces.
	if refuseSpaceChange(w, srcFull, dstFull) {
		return
	}
	if _, err := os.Stat(srcFull); err != nil {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such path: "+srcRel)
		return
	}
	if _, err := os.Stat(dstFull); err == nil {
		httpx.WriteErr(w, http.StatusConflict, "exists", "already exists: "+dstRel)
		return
	}
	if err := os.Rename(srcFull, dstFull); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "rename_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"path": dstRel})
}

// HandleDelete removes a file or directory (recursive). Refuses the browse
// root and denylisted paths (SafeBrowsePath). The Console confirms first.
func HandleDelete(w http.ResponseWriter, r *http.Request) {
	full, rel, ok := safeWritableBrowsePath(r.URL.Query().Get("path"))
	if !ok || rel == "" || !fsResolvedOK(full) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_path", "invalid path")
		return
	}
	if fsWriteRefused(full, rel, false) {
		httpx.WriteErr(w, http.StatusForbidden, "denied", writeRefusedMsg)
		return
	}
	if refuseSpaceChange(w, full) {
		return
	}
	if _, err := os.Stat(full); err != nil {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such path: "+rel)
		return
	}
	if err := os.RemoveAll(full); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": rel})
}

// lfsPointerMagic is the first line of a Git LFS pointer file.
const lfsPointerMagic = "version https://git-lfs.github.com/spec/v1"

// isLFSPointer reports whether b is a Git LFS pointer placeholder (a small text
// file standing in for an un-fetched binary). Mirrors CodeLeaf's isLfsPointerHead
// with the same size bounds (pointers are ~120–200 bytes).
func isLFSPointer(b []byte) bool {
	if len(b) < 50 || len(b) > 1024 {
		return false
	}
	return bytes.HasPrefix(b, []byte(lfsPointerMagic))
}
