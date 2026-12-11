package fsx

import (
	"bufio"
	"context"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/searchquery"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// Recursive filename search for the Console file browser (the FILES improvements): the
// tree endpoint (HandleTree) is one level deep, so the rail's filter could only
// match already-expanded rows. This walks the whole subtree so a query matches
// every file under the root — not just what's loaded.
//
// It shells out to ripgrep (`rg --files`), which is in the workspace image and
// honours each repo's .gitignore, so node_modules / build output are skipped for
// free (a naive filepath.WalkDir would descend into them). Results are still run
// through the same denylist and capped + time-bounded so a huge tree can't hang
// or flood the response.

const (
	fsSearchDefaultLimit = 500
	fsSearchMaxLimit     = 2000
	fsSearchTimeout      = 5 * time.Second
)

// HandleSearch: GET /fs/search?path=<root>&q=<query>&limit=<n>[&syntax=terms]
// Returns home-relative paths of files under <root> whose path (relative to the
// root) contains <query>, case-insensitively. Console callers can opt in to term matching.
func HandleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	qPath := r.URL.Query().Get("path")
	terms := []searchquery.Term{{Text: q}}
	syntax := ""
	if r.URL.Query().Get("syntax") == searchquery.Syntax {
		syntax = searchquery.Syntax
		terms = searchquery.Parse(q)
	}
	answer := func(results []string, truncated, includeRoot bool) {
		out := map[string]any{"results": results, "truncated": truncated}
		if syntax != "" {
			out["syntax"] = syntax
		}
		if includeRoot {
			out["root"] = BrowseRoot()
		}
		httpx.WriteJSON(w, http.StatusOK, out)
	}
	full, rel, ok := SafeBrowsePath(qPath)
	if !ok || isCodexGeneratedImagesPath(full) || !fsQueryResolvedOK(qPath, full) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_path", "invalid path")
		return
	}
	for i := range terms {
		terms[i].Text = strings.ToLower(terms[i].Text)
	}
	if q == "" || len(terms) == 0 {
		answer([]string{}, false, false)
		return
	}
	if fi, err := os.Stat(full); err != nil || !fi.IsDir() {
		httpx.WriteErr(w, http.StatusNotFound, "not_dir", "cannot search: "+rel)
		return
	}
	limit := fsSearchDefaultLimit
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		if n > fsSearchMaxLimit {
			n = fsSearchMaxLimit
		}
		limit = n
	}

	ctx, cancel := context.WithTimeout(r.Context(), fsSearchTimeout)
	defer cancel()
	// --files: list files, honouring .gitignore per repo. --sort path: deterministic
	// order so the capped slice is the alphabetically-first matches. -g '!.git':
	// never descend into git internals (still shown by --hidden otherwise).
	args := []string{"--files", "--hidden", "--sort", "path", "-g", "!.git"}
	// The start as it RESOLVES (as /fs/tree does): a start reached through a link that points at
	// the browse root or another folder lists files whose spelled paths no denylist entry
	// matches. nil means the start is outside the browse root (scratch / docs), where no
	// denylist applies.
	denyBase := imagesDenyBase(full)
	scopeRel := rel
	if denyBase != nil {
		scopeRel = *denyBase
	}
	if scopeRel == "" {
		// Home search is intentionally the non-working-copy scope. Avoid the
		// large package/cache trees that are useful on disk but noisy in a file
		// picker; repos has its own explicit search scope in the Console.
		for _, glob := range []string{"!repos", "!.cache", "!.local", "!.npm", "!.gradle", "!.cargo/registry", "!.rustup"} {
			args = append(args, "-g", glob)
		}
	}
	cmd := exec.CommandContext(ctx, "rg", args...)
	cmd.Dir = full
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		answer([]string{}, false, false)
		return
	}
	if err := cmd.Start(); err != nil {
		// rg missing / unstartable: degrade to an empty result rather than 500.
		answer([]string{}, false, false)
		return
	}

	results := []string{}
	truncated := false
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text() // path relative to `full`, slash-separated
		if line == "" || !searchquery.Matches(terms, strings.ToLower(line)) {
			continue
		}
		// home-relative path: what the tree rows and FileView use to open a file.
		homeRel := line
		if rel != "" {
			homeRel = path.Join(rel, line)
		}
		if IsDenied(homeRel) || (denyBase != nil && IsDenied(path.Join(*denyBase, line))) {
			continue
		}
		// A space's marker is left out as the tree leaves it out (HandleTree); a file of the same
		// name anywhere else is found as before.
		if path.Base(line) == spacex.MarkerFile && spacex.Protected(filepath.Join(full, filepath.FromSlash(line))) {
			continue
		}
		results = append(results, homeRel)
		if len(results) >= limit {
			truncated = true
			break
		}
	}
	cancel() // stop rg once we've collected enough / hit the timeout
	_ = cmd.Wait()
	sort.Strings(results)
	answer(results, truncated, true)
}
