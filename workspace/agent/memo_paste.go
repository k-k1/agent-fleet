package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// Memo image attachments (docs/log/21 image attachments). A memo is membership-scoped and syncs across
// devices — an image shared from an Android phone's share sheet, or dragged into the memo
// composer, is uploaded here and later flushed into whichever session the user picks.
// Because the memo (and its images) aren't tied to a session or conversation, they live
// in a single per-container dir rather than under a session/conv key. Storage, serving
// and size limits reuse the paste-image helpers (session_paste.go); the CP flush composer
// embeds each image's absolute path so the target agent opens it with its Read tool,
// exactly like the session/chat paste flow.

// memoImagesDir is where a membership's memo images live in the workspace container.
func memoImagesDir() string {
	return filepath.Join(homeDir(), ".cache", "agent-fleet", "memo-images")
}

// handleMemoPasteImage saves one uploaded memo image (multipart, field "file") and
// returns {path, name}. The path is absolute so a later flush can reference it. With ?hold=1
// the file is stored held (see memoImageHoldTTL): an open composer asks for it, so its
// attachment is never without a hold, however late the response is handled. An upload whose hold
// cannot be written fails, because nothing later would place it.
func handleMemoPasteImage(w http.ResponseWriter, r *http.Request) {
	dir := memoImagesDir()
	if r.URL.Query().Get("hold") != "1" {
		sessionx.SavePastedImageTo(w, r, dir)
		return
	}
	sessionx.SavePastedImageVia(w, r, dir, func(tmp, dest string) error {
		memoImageHoldMu.Lock()
		defer memoImageHoldMu.Unlock()
		marker := filepath.Join(dir, memoImageHoldPrefix+filepath.Base(dest))
		if err := memoImageWriteFile(marker, nil, 0o600); err != nil {
			_ = os.Remove(marker) // it can fail after creating the file
			return err
		}
		if err := os.Rename(tmp, dest); err != nil {
			_ = os.Remove(marker)
			return err
		}
		return nil
	})
}

// handleMemoPastedImage serves a stored memo image by basename (GET) for the Console
// thumbnail / preview.
func handleMemoPastedImage(w http.ResponseWriter, r *http.Request) {
	sessionx.ServePastedImageFrom(w, memoImagesDir(), r.PathValue("file"))
}

// memoImageGCGrace is how long a stored memo image is spared by the sweep even when no
// keep list names it and nothing holds it. The keep list cannot name an upload whose response
// has not reached its client yet (the name is chosen here, at store time), so without this a
// sweep racing an upload that asked for no hold deletes a file its client is about to use. It
// also runs from a hold's release: the sweeping tab may have read the memo list just before the
// memo that took the image was created. That covers only a list younger than the grace, so a
// sweep with an older one is refused (handleMemoImageGC). The cost is hygiene only: a memo
// deleted within this window leaves its file for a later sweep.
const memoImageGCGrace = 10 * time.Minute

// memoImageHoldTTL is how long an unsent composer draft keeps its images without being renewed.
//
// A hold is one file's lease, kept beside it as .hold-<name> whose mtime is the last renewal, so
// it survives an Agent restart. It is acquired when a composer uploads the image, renewed while
// a person comes back to that composer, and released when the image is removed, the memo is
// added or the page closes. A renewal never creates a hold, so one that arrives after the
// release cannot bring it back. Expiry is only for a draft whose page went away without a
// release (a crash, a discarded tab); the sweep that finds it only starts the image's grace.
// It is long because renewal must not run on a timer: a request from
// an unattended tab counts as activity and would keep the workspace from stopping when idle.
const memoImageHoldTTL = 7 * 24 * time.Hour

const memoImageHoldPrefix = ".hold-"

// memoImageHoldMu makes a sweep and a change of holds exclude each other: a hold is either seen
// by the sweep or placed after it, never answered as taken for a file being deleted.
var memoImageHoldMu sync.Mutex

// The os calls a test makes fail.
var (
	memoImageChtimes   = os.Chtimes
	memoImageReadDir   = os.ReadDir
	memoImageWriteFile = os.WriteFile
)

// memoImageNow is the clock a sweep is judged by; a test fixes it.
var memoImageNow = time.Now

// renewMemoImage restarts the lease of a held image; one that is not held stays so. Callers hold
// memoImageHoldMu.
func renewMemoImage(dir, name string) error {
	now := time.Now()
	err := memoImageChtimes(filepath.Join(dir, memoImageHoldPrefix+name), now, now)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// releaseMemoImage drops the hold on one image and starts its grace period. An image nothing
// holds is left as it is. Callers hold memoImageHoldMu.
func releaseMemoImage(dir, name string) error {
	marker := filepath.Join(dir, memoImageHoldPrefix+name)
	if _, err := os.Lstat(marker); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	// The grace first: dropping the hold of a file still dated by its upload would leave it bare.
	now := time.Now()
	if err := memoImageChtimes(filepath.Join(dir, name), now, now); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Remove(marker)
}

// memoImageHoldAnswer is the answer of a renewal that names images this workspace no longer has.
// Partial says that another name could not be renewed or looked at, so the caller asks again soon.
type memoImageHoldAnswer struct {
	Missing []string `json:"missing"`
	Partial bool     `json:"partial,omitempty"`
}

// handleMemoImageHold renews ({names}) or releases ({names, release:true}) a composer's holds on
// the images of its unsent draft. 204 once every name is done; one that is not held counts as
// done. A renewal that names an image with no file answers 200 {missing}: nothing renews a draft
// left unvisited, so its hold can expire and a sweep take the file, and this is how the composer
// learns to ask for it again.
func handleMemoImageHold(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Names   []string `json:"names"`
		Release bool     `json:"release"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	for _, n := range in.Names {
		if n != filepath.Base(n) || !strings.HasPrefix(n, "paste-") {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid file")
			return
		}
	}
	apply := renewMemoImage
	if in.Release {
		apply = releaseMemoImage
	}
	dir := memoImagesDir()
	memoImageHoldMu.Lock()
	defer memoImageHoldMu.Unlock()
	var firstErr error
	var missing []string
	for _, n := range in.Names {
		if err := apply(dir, n); err != nil && firstErr == nil {
			firstErr = err
		}
		if in.Release {
			continue
		}
		// Only "does not exist" counts as missing: the composer drops what is named here. A file
		// that cannot be looked at is a failure, not a present one.
		switch _, err := os.Lstat(filepath.Join(dir, n)); {
		case errors.Is(err, fs.ErrNotExist):
			missing = append(missing, n)
		case err != nil && firstErr == nil:
			firstErr = err
		}
	}
	// What is known to be gone is told even when another name failed.
	if len(missing) > 0 {
		httpx.WriteJSON(w, http.StatusOK, memoImageHoldAnswer{Missing: missing, Partial: firstErr != nil})
		return
	}
	if firstErr != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", firstErr.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// sweepMemoImageHolds answers which images this sweep must leave alone for their hold, and
// removes the holds whose image is gone. An expired hold still spares its image in the sweep that
// first finds it, which starts the image's grace; the hold stays until the image goes, so a
// person who comes back within the grace can renew it. entries must be the whole directory: a
// hold missing from it is a draft's image deleted. Callers hold memoImageHoldMu.
func sweepMemoImageHolds(dir string, entries []os.DirEntry) map[string]bool {
	byName := make(map[string]os.DirEntry, len(entries))
	for _, e := range entries {
		byName[e.Name()] = e
	}
	now := time.Now()
	held := map[string]bool{}
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), memoImageHoldPrefix)
		if !ok {
			continue
		}
		image, ok := byName[name]
		if !ok {
			_ = os.Remove(filepath.Join(dir, e.Name()))
			continue
		}
		hold, err := e.Info()
		if err != nil {
			held[name] = true // unreadable: when in doubt, keep
			continue
		}
		expiry := hold.ModTime().Add(memoImageHoldTTL)
		if now.Before(expiry) {
			held[name] = true
			continue
		}
		// An image dated after the expiry has its grace running already. Info can be as old as
		// the listing, so a grace started here is judged by the next sweep, not by this one; one
		// that could not be started is tried again there.
		if info, err := image.Info(); err != nil || !info.ModTime().After(expiry) {
			held[name] = true
			_ = memoImageChtimes(filepath.Join(dir, name), now, now)
		}
	}
	return held
}

// memoImageStoredAt is when a memo image was stored: the later of its mtime and the
// paste-<unixnano> stamp in its name. The mtime alone is the temp file's last write, which
// a client that stalls before the multipart's closing boundary can leave far older than
// the rename; the stamp is taken after the copy, just before the rename.
func memoImageStoredAt(name string, mtime time.Time) time.Time {
	digits := strings.TrimPrefix(name, "paste-")
	if i := strings.IndexAny(digits, ".-"); i >= 0 {
		digits = digits[:i]
	}
	if ns, err := strconv.ParseInt(digits, 10, 64); err == nil {
		if stamp := time.Unix(0, ns); stamp.After(mtime) {
			return stamp
		}
	}
	return mtime
}

// memoImageGCClock is the answer of handleMemoImageGCClock.
type memoImageGCClock struct {
	Now int64 `json:"now"` // Unix milliseconds
}

// handleMemoImageGCClock answers this Agent's time. A sweeping client asks for it before it reads
// the memo list and sends it back as the sweep's listedAt. It is this clock and not the client's
// because the sweep compares it with file times: a device whose clock is off would pass an old
// list as a fresh one.
func handleMemoImageGCClock(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, memoImageGCClock{Now: memoImageNow().UnixMilli()})
}

// handleMemoImageGC prunes memo images no longer referenced by any memo. The Console —
// which holds the full memo list — POSTs the basenames still in use ({keep:[...], listedAt})
// and the agent unlinks every other paste-* file that no open composer holds (memoImageHoldTTL)
// and that was stored or released more than memoImageGCGrace ago.
//
// listedAt is when the client began to read that list, by handleMemoImageGCClock. A list as old
// as the grace is refused with 409: a tab frozen after reading it cannot name a memo saved since,
// whose image may be past its grace by now. So is one with no listedAt (a page loaded before the
// field existed, the likeliest to have been frozen) or one from the future (the clock was set
// back), because their age is unknown.
//
// Best-effort disk hygiene: the bytes are in ~/.cache, so a miss just leaves a stale file
// until the next sweep. Only paste-* files are ever removed (the in-flight ".paste-*" temp
// files are left alone).
func handleMemoImageGC(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Keep     []string `json:"keep"`
		ListedAt int64    `json:"listedAt"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	keep := make(map[string]bool, len(in.Keep))
	for _, k := range in.Keep {
		keep[filepath.Base(k)] = true
	}
	dir := memoImagesDir()
	memoImageHoldMu.Lock()
	defer memoImageHoldMu.Unlock()
	// Read once, under the lock, for both the list and the files: an image released after the list
	// was read is then newer than any cutoff that accepts the list.
	now := memoImageNow()
	cutoff := now.Add(-memoImageGCGrace)
	if listed := time.UnixMilli(in.ListedAt); !listed.After(cutoff) || listed.After(now) {
		httpx.WriteErr(w, http.StatusConflict, "stale_keep_list", "the keep list is too old, or its age is unknown")
		return
	}
	entries, err := memoImageReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		// A partial listing can show an image without its hold.
		httpx.WriteErr(w, http.StatusInternalServerError, "read_failed", err.Error())
		return
	}
	held := sweepMemoImageHolds(dir, entries)
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "paste-") || keep[name] || held[name] {
			continue
		}
		// An unreadable mtime counts as young: when in doubt, keep.
		info, err := e.Info()
		if err != nil || memoImageStoredAt(name, info.ModTime()).After(cutoff) {
			continue
		}
		if os.Remove(filepath.Join(dir, name)) == nil {
			removed++
			_ = os.Remove(filepath.Join(dir, memoImageHoldPrefix+name))
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"removed": removed})
}
