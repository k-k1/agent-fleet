package main

// The disk side of cleanup: how much the Agent's own leftovers take, and the one delete
// that reclaims cache directories nothing can reach any more.
//
//   GET    /cleanup/usage            → the breakdown the Settings "Machine" tab shows
//   DELETE /cleanup/cache/{feature}  → delete_cache, the action of a "cache" survey row
//
// Why a breakdown and not the home disk figure: that figure is a statfs of the filesystem
// home sits on, which is the whole host (other members included) everywhere but a
// dedicated box. A cleanup button next to it would promise to move a number it barely
// touches. These are the bytes a cleanup can actually give back.
//
// The walk is a du, so it is on demand only — never on the 4-second stats path, which on
// EFS would be ADR 0087's metadata storm again — and held for a short while so a tab
// switched back and forth does not walk twice.

import (
	"errors"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/cleanupx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fsx"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/homeusage"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/rmtree"
	"golang.org/x/sys/unix"
)

// handleDeleteCacheOrphans (DELETE /cleanup/cache/{feature}) deletes the unreachable
// directories of one cache subtree. The scan runs again here rather than trusting the
// survey the Console showed: a restore in between makes a directory reachable again.
//
// No gz archive, unlike every other delete in the cleanup family: the directories belong
// to sessions that are already gone for good (not on the shelf, not in the trash), so there
// is nothing a restore could reattach them to.
func handleDeleteCacheOrphans(w http.ResponseWriter, r *http.Request) {
	feature := r.PathValue("feature")
	valid := false
	for _, f := range cleanupx.CacheOrphanFeatures {
		valid = valid || f == feature
	}
	if !valid {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_feature", "unknown cache: "+feature)
		return
	}
	removed, err := cleanupx.RemoveCacheOrphans(feature, time.Now())
	if errors.Is(err, cleanupx.ErrCacheScanUnsafe) {
		httpx.WriteErr(w, http.StatusConflict, "cache_scan_unsafe", err.Error())
		return
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "delete_failed", err.Error())
		return
	}
	invalidateCleanupUsage()
	httpx.WriteJSON(w, http.StatusOK, cacheDeleteResult{
		Feature: feature, Dirs: len(removed.Dirs), Files: removed.Files, Bytes: removed.Bytes,
		Truncated: removed.Truncated, Unreadable: removed.Unreadable,
		Stalled: removed.Stalled, Stuck: removed.Stuck, Failed: removed.Failed,
	})
}

// cacheDeleteResult is what a delete_cache reclaimed. Truncated = the scan stopped at its
// budget, so only part was taken and the next survey lists the rest; Unreadable = folders
// left out because something inside could not be read.
type cacheDeleteResult struct {
	Feature    string `json:"feature"`
	Dirs       int    `json:"dirs"`
	Files      int    `json:"files"`
	Bytes      int64  `json:"bytes"`
	Truncated  bool   `json:"truncated,omitempty"`
	Unreadable int    `json:"unreadable,omitempty"`
	// Stalled / Stuck: nothing could be taken, and pressing again will not change that —
	// said here so a 200 with zero is not read as "nothing left".
	Stalled bool `json:"stalled,omitempty"`
	Stuck   bool `json:"stuck,omitempty"`
	// Failed counts the folders that could not be removed; the answer is still 200 because
	// the others may be gone.
	Failed int `json:"failed,omitempty"`
}

type usagePart struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
	usagePlace
}

// usagePlace says where a figure lives, so the Machine tab can show the folder and open it
// (in the Files tree, or as a gallery). Path is for reading (home shown as "~"); Browse is the
// same folder relative to the browse root, which is what the Console's file tree and gallery
// take — "" when the folder lies outside the browse root and cannot be opened from there.
type usagePlace struct {
	Path   string `json:"path,omitempty"`
	Browse string `json:"browse,omitempty"`
}

func placeOf(abs string) usagePlace {
	p := usagePlace{Path: abs}
	if home := homeDir(); home != "" {
		if abs == home {
			p.Path = "~"
		} else if strings.HasPrefix(abs, home+string(filepath.Separator)) {
			p.Path = "~/" + abs[len(home)+1:]
		}
	}
	if rel, err := filepath.Rel(fsx.BrowseRoot(), abs); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		p.Browse = filepath.ToSlash(rel)
	}
	return p
}

// usageOrphans is the part of the cache a delete_cache can take. OK false = the scan could
// not prove reachability (cleanupx.ErrCacheScanUnsafe) and nothing is offered.
type usageOrphans struct {
	OK    bool  `json:"ok"`
	Bytes int64 `json:"bytes"`
	Files int   `json:"files"`
	Dirs  int   `json:"dirs"`
	// Unjudged counts session folders not judged because the session store is missing, so
	// the figure covers the chat folders only. Its own field: it is not "too many files".
	Unjudged int `json:"unjudged,omitempty"`
}

type cleanupUsage struct {
	Cache struct {
		Bytes int64       `json:"bytes"`
		Files int         `json:"files"`
		Parts []usagePart `json:"parts"`
		usagePlace
	} `json:"cache"`
	Orphans usageOrphans `json:"orphans"`
	Trash   struct {
		Bytes    int64 `json:"bytes"`
		Archives int   `json:"archives"`
		// Oldest is the date (YYYY-MM-DD, UTC) of the oldest archive, "" when the trash is
		// empty — with nothing expiring on its own (ADR 0097), how far back it goes is what
		// tells a person whether "delete permanently: older ones" is worth pressing.
		Oldest string `json:"oldest,omitempty"`
		usagePlace
	} `json:"trash"`
	// Truncated = the walk hit its entry cap; the figures are lower bounds.
	Truncated  bool   `json:"truncated,omitempty"`
	MeasuredAt string `json:"measured_at"`
}

const (
	cleanupUsageTTL = 30 * time.Second
	// A cap on the walk. The measured cache is ~9k files; this is two orders of magnitude
	// above, so it only bites on something pathological, where a slow answer is worse than
	// a lower bound.
	cleanupUsageMaxEntries = 500_000
)

var cleanupUsageCache struct {
	mu  sync.Mutex
	at  time.Time
	val *cleanupUsage
}

// invalidateCleanupUsage drops the held answer after anything that changes it, so the tab
// reopened after a cleanup shows the new figure rather than the one from before.
func invalidateCleanupUsage() {
	cleanupUsageCache.mu.Lock()
	cleanupUsageCache.val = nil
	cleanupUsageCache.mu.Unlock()
}

// handleCleanupUsage (GET /cleanup/usage).
func handleCleanupUsage(w http.ResponseWriter, r *http.Request) {
	cleanupUsageCache.mu.Lock()
	defer cleanupUsageCache.mu.Unlock()
	now := time.Now()
	if cleanupUsageCache.val == nil || now.Sub(cleanupUsageCache.at) > cleanupUsageTTL {
		cleanupUsageCache.val = measureCleanupUsage(now)
		cleanupUsageCache.at = now
	}
	httpx.WriteJSON(w, http.StatusOK, cleanupUsageCache.val)
}

func measureCleanupUsage(now time.Time) *cleanupUsage {
	u := &cleanupUsage{MeasuredAt: now.UTC().Format(time.RFC3339)}
	budget := cleanupUsageMaxEntries

	root := cleanupx.CacheRoot()
	ents, _ := os.ReadDir(root)
	loose := usagePart{usagePlace: placeOf(root)} // files directly under the root: its place is the root
	for _, e := range ents {
		p := filepath.Join(root, e.Name())
		if !e.IsDir() {
			if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
				loose.Bytes += info.Size()
				loose.Files++
			}
			continue
		}
		part := usagePart{Name: e.Name(), usagePlace: placeOf(p)}
		part.Bytes, part.Files = walkSize(p, &budget)
		u.Cache.Parts = append(u.Cache.Parts, part)
	}
	u.Cache.usagePlace = placeOf(root)
	if loose.Files > 0 {
		// Files directly under the root belong to no feature; "" is the Console's "other".
		u.Cache.Parts = append(u.Cache.Parts, loose)
	}
	sort.Slice(u.Cache.Parts, func(i, j int) bool { return u.Cache.Parts[i].Bytes > u.Cache.Parts[j].Bytes })
	for _, p := range u.Cache.Parts {
		u.Cache.Bytes += p.Bytes
		u.Cache.Files += p.Files
	}

	// Each orphan scan gets the same budget a delete would, not what the walk above left over:
	// a large cache would otherwise leave nothing for reachability and show "can't tell" for
	// a figure the cleanup itself can compute. Each is bounded on its own, and so is the time
	// it holds the cleanup lock. A feature that cannot be judged makes the figure unknown
	// rather than a lower bound mixed with a zero.
	u.Orphans.OK = true
	for _, feature := range cleanupx.CacheOrphanFeatures {
		found, err := cleanupx.ScanCacheOrphans(feature, now, nil)
		if err != nil || found.Stalled || found.Stuck {
			u.Orphans = usageOrphans{}
			break
		}
		u.Orphans.Bytes += found.Bytes
		u.Orphans.Files += found.Files
		u.Orphans.Dirs += len(found.Dirs)
		u.Orphans.Unjudged += found.Unjudged
		u.Truncated = u.Truncated || found.Truncated
	}

	u.Trash.usagePlace = placeOf(cleanupStoreDir())
	tents, _ := os.ReadDir(cleanupStoreDir())
	for _, e := range tents {
		if e.IsDir() {
			// A deleted space's folder (space_delete.go): the bytes a purge gives back.
			if strings.HasSuffix(e.Name(), ".space") {
				b, _ := walkSize(filepath.Join(cleanupStoreDir(), e.Name()), &budget)
				u.Trash.Bytes += b
			}
			continue
		}
		if info, err := e.Info(); err == nil {
			u.Trash.Bytes += info.Size()
		}
		if strings.HasSuffix(e.Name(), ".tar.gz") {
			u.Trash.Archives++
			// Archive ids start with their UTC time (newCleanupID), so the name alone dates them.
			if len(e.Name()) >= 15 {
				if at, err := time.Parse("20060102-150405", e.Name()[:15]); err == nil {
					if d := at.Format("2006-01-02"); u.Trash.Oldest == "" || d < u.Trash.Oldest {
						u.Trash.Oldest = d
					}
				}
			}
		}
	}
	u.Truncated = u.Truncated || budget <= 0
	return u
}

// walkSize sums the regular files under dir, spending one unit of budget per entry and
// stopping when it runs out.
func walkSize(dir string, budget *int) (bytes int64, files int) {
	return measureWalk(func(visit fs.WalkDirFunc) error { return filepath.WalkDir(dir, visit) }, budget)
}

// walkSizeIn is walkSize for name inside the opened directory root ("." for root itself): it
// counts what a removal through root would reach, so no path is read and no link is followed,
// name's own included, and any name the kernel allows is walked (fs.FS refuses invalid UTF-8).
func walkSizeIn(root *os.Root, name string, budget *int) (bytes int64, files int) {
	dir, err := rmtree.OpenPath(root)
	if err != nil {
		return 0, 0
	}
	defer dir.Close()
	sizeAt(int(dir.Fd()), name, false, budget, &bytes, &files)
	return bytes, files
}

// sizeAt spends the budget as walkSize spends it, so that when it runs out the same entries have
// been counted: names in order, a directory known from its parent's listing (the type readdir
// gives) visited even when it cannot be stat'ed, and one more unit for a directory that cannot
// be read (filepath.WalkDir calls back a second time with the error), whose partial listing is
// still used.
func sizeAt(dirfd int, name string, listedDir bool, budget *int, bytes *int64, files *int) {
	if *budget <= 0 {
		return
	}
	*budget--
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if !listedDir {
			return
		}
	} else {
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFREG:
			*bytes += st.Size
			*files++
			return
		case unix.S_IFDIR:
		default:
			return
		}
	}
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if *budget > 0 {
			*budget--
		}
		return
	}
	d := os.NewFile(uintptr(fd), name)
	defer d.Close()
	ents, err := d.ReadDir(-1)
	if err != nil {
		if *budget <= 0 {
			return
		}
		*budget--
	}
	sort.Slice(ents, func(i, j int) bool { return ents[i].Name() < ents[j].Name() })
	for _, e := range ents {
		if *budget <= 0 {
			return
		}
		sizeAt(fd, e.Name(), e.IsDir(), budget, bytes, files)
	}
}

func measureWalk(walk func(fs.WalkDirFunc) error, budget *int) (bytes int64, files int) {
	_ = walk(func(_ string, d fs.DirEntry, err error) error {
		if *budget <= 0 {
			return filepath.SkipAll
		}
		*budget--
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			bytes += info.Size()
			files++
		}
		return nil
	})
	return bytes, files
}

// --- the whole-home breakdown (internal/homeusage) ---------------------------------------
//
//   POST /cleanup/home/measure → start one walk in the background (single flight)
//   GET  /cleanup/home         → {running, scanned, result}: result is the last finished walk
//
// Never on the 4-second stats path (docs/log/116); the walk itself is homeusage's.

var homeUsageRunner homeusage.Runner

// homeRoots lists the classified directories for home. The tool-cache rows come from
// toolCaches, so a GOCACHE pointed to another place inside home is still filed where the
// button would empty it. One pointed outside home is not walked and is left out rather than
// listed with a zero; the Tool caches section still measures it. ~/spaces holds the member's
// own work and is never reclaimable: Recreate keeps it and Clean home deletes it with the rest;
// a cache row that overlaps it is left out (overlapsSpaces).
func homeRoots(home string) map[string]homeusage.Root {
	at := func(rel ...string) string { return filepath.Join(append([]string{home}, rel...)...) }
	r := map[string]homeusage.Root{
		at(".cache"):                   {Cat: homeusage.CatToolCache, Part: ".cache"},
		at(".npm"):                     {Cat: homeusage.CatToolCache, Part: ".npm"},
		at(".gradle"):                  {Cat: homeusage.CatToolCache, Part: ".gradle"},
		at(".m2"):                      {Cat: homeusage.CatToolCache, Part: ".m2"},
		at("go", "pkg", "mod"):         {Cat: homeusage.CatToolCache, Part: "go/pkg/mod"},
		at(".bun", "install", "cache"): {Cat: homeusage.CatToolCache, Part: ".bun/install/cache"},
		at(".cargo", "registry"):       {Cat: homeusage.CatToolCache, Part: ".cargo/registry"},
		at(".local"):                   {Cat: homeusage.CatTools, Part: ".local"},
		at(".nvm"):                     {Cat: homeusage.CatTools, Part: ".nvm"},
		at(".bun"):                     {Cat: homeusage.CatTools, Part: ".bun"},
		at("go"):                       {Cat: homeusage.CatTools, Part: "go"},
		at(".sdkman"):                  {Cat: homeusage.CatTools, Part: ".sdkman"},
		at(".jdks"):                    {Cat: homeusage.CatTools, Part: ".jdks"},
		at(".rustup"):                  {Cat: homeusage.CatTools, Part: ".rustup"},
		at(".cargo"):                   {Cat: homeusage.CatTools, Part: ".cargo"},
		at(".pyenv"):                   {Cat: homeusage.CatTools, Part: ".pyenv"},
		at(".android"):                 {Cat: homeusage.CatTools, Part: ".android"},
		at(".af-work"):                 {Cat: homeusage.CatAfWork, Part: ".af-work"},
		at("spaces"):                   {Cat: homeusage.CatSpaces, Part: "spaces"},
		at(".af-projects"):             {Cat: homeusage.CatAgent, Part: ".af-projects"},
		paths.AgentDataDir():           {Cat: homeusage.CatAgent, Part: ".local/share/agent-fleet"},
		cleanupx.CacheRoot():           {Cat: homeusage.CatAgent, Part: ".cache/agent-fleet"},
		cleanupStoreDir():              {Cat: homeusage.CatTrash, Part: "trash", Reclaimable: true},
		// No part: the copies are listed one by one, and a "repos" line would only hold the
		// folder itself and loose files beside the copies (it read as "60 KB of source").
		gitx.ReposRoot(): {Cat: homeusage.CatSource},
	}
	for _, c := range toolCaches {
		// A partial row (Gradle) frees only part of its folder, so the folder is not "reclaimable".
		// A row overlapping ~/spaces is no root: it would overwrite the Spaces root (or sit
		// inside it) and file the member's own work as reclaimable.
		if d := c.dir(); c.plan == nil && strings.HasPrefix(d, home+string(filepath.Separator)) && !overlapsSpaces(d) {
			r[d] = homeusage.Root{Cat: homeusage.CatToolCache, Part: c.Name, Reclaimable: true}
		}
	}
	return r
}

// homeUsageConfig wires the walk to this Agent's places and its af-work judgement, so the
// orphans it marks are exactly what the leftovers button removes.
func homeUsageConfig() homeusage.Config {
	home := homeDir()
	return homeusage.Config{
		Home: home, Repos: gitx.ReposRoot(), AfWork: filepath.Join(home, ".af-work"),
		Roots: homeRoots(home),
		Place: func(abs string) homeusage.Place {
			p := placeOf(abs)
			return homeusage.Place{Path: p.Path, Browse: p.Browse}
		},
		AfWorkOrphans: func() (map[string]bool, bool) {
			if _, ok := afWorkKnownNames(); !ok {
				return nil, false
			}
			orphans := map[string]bool{}
			for _, l := range afWorkLeftovers(home, afWorkRoots(home), nil) {
				orphans[l.name] = true
			}
			return orphans, true
		},
	}
}

// handleHomeUsage (GET /cleanup/home).
func handleHomeUsage(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, homeUsageRunner.Snapshot())
}

// handleMeasureHomeUsage (POST /cleanup/home/measure). 202 whether it started a walk or one
// was already running: either way the caller polls GET for the result.
func handleMeasureHomeUsage(w http.ResponseWriter, r *http.Request) {
	homeUsageRunner.Start(homeUsageConfig)
	httpx.WriteJSON(w, http.StatusAccepted, homeUsageRunner.Snapshot())
}
