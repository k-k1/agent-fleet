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
// attachment is never without a hold, however late the response is handled. A hold that cannot
// be written does not fail the upload; the grace period covers it until the composer's own hold.
func handleMemoPasteImage(w http.ResponseWriter, r *http.Request) {
	dir := memoImagesDir()
	if r.URL.Query().Get("hold") != "1" {
		sessionx.SavePastedImageTo(w, r, dir)
		return
	}
	sessionx.SavePastedImageStored(w, r, dir, func(name string) {
		memoImageHoldMu.Lock()
		defer memoImageHoldMu.Unlock()
		_ = holdMemoImage(dir, name)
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
// memo that took the image was created. The cost is hygiene only: a memo deleted within this
// window leaves its file for a later sweep.
const memoImageGCGrace = 10 * time.Minute

// memoImageHoldTTL is how long an unsent composer draft keeps its images without being renewed.
//
// A hold is one file's lease, kept beside it as .hold-<name> whose mtime is the last renewal, so
// it survives an Agent restart. It is acquired when a composer uploads the image, renewed while
// a person comes back to that composer, and released when the image is removed, the memo is
// added or the page closes. Expiry is only for a draft whose page went away without a release
// (a crash, a discarded tab). It is long because renewal must not run on a timer: a request from
// an unattended tab counts as activity and would keep the workspace from stopping when idle.
const memoImageHoldTTL = 7 * 24 * time.Hour

const memoImageHoldPrefix = ".hold-"

// memoImageHoldMu makes a sweep and a change of holds exclude each other: a hold is either seen
// by the sweep or placed after it, never answered as taken for a file being deleted.
var memoImageHoldMu sync.Mutex

// holdMemoImage takes or renews the hold on one stored image. A file that is gone gets none.
// Callers hold memoImageHoldMu.
func holdMemoImage(dir, name string) error {
	if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	marker := filepath.Join(dir, memoImageHoldPrefix+name)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return err
	}
	// Rewriting an empty file need not move its mtime on every filesystem.
	now := time.Now()
	return os.Chtimes(marker, now, now)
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
	if err := os.Chtimes(filepath.Join(dir, name), now, now); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Remove(marker)
}

// handleMemoImageHold renews ({names}) or releases ({names, release:true}) a composer's holds on
// the images of its unsent draft. 204 once every name is done; names of files that are gone
// count as done.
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
	apply := holdMemoImage
	if in.Release {
		apply = releaseMemoImage
	}
	dir := memoImagesDir()
	memoImageHoldMu.Lock()
	defer memoImageHoldMu.Unlock()
	var firstErr error
	for _, n := range in.Names {
		if err := apply(dir, n); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "write_failed", firstErr.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// sweepMemoImageHolds answers which images are held, and removes the holds that expired or whose
// image is gone. Callers hold memoImageHoldMu.
func sweepMemoImageHolds(dir string, entries []os.DirEntry) map[string]bool {
	present := make(map[string]bool, len(entries))
	for _, e := range entries {
		present[e.Name()] = true
	}
	cutoff := time.Now().Add(-memoImageHoldTTL)
	held := map[string]bool{}
	for _, e := range entries {
		name, ok := strings.CutPrefix(e.Name(), memoImageHoldPrefix)
		if !ok {
			continue
		}
		info, err := e.Info()
		if present[name] && (err != nil || info.ModTime().After(cutoff)) {
			held[name] = true // an unreadable hold counts as live: when in doubt, keep
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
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

// handleMemoImageGC prunes memo images no longer referenced by any memo. The Console —
// which holds the full memo list — POSTs the basenames still in use ({keep:[...]}) and
// the agent unlinks every other paste-* file that no open composer holds (memoImageHoldTTL) and
// that was stored or released more than memoImageGCGrace ago.
// Best-effort disk hygiene: the bytes are in ~/.cache, so a miss just leaves a stale file
// until the next sweep. Only paste-* files are ever removed (the in-flight ".paste-*" temp
// files are left alone).
func handleMemoImageGC(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Keep []string `json:"keep"`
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
	entries, _ := os.ReadDir(dir)
	held := sweepMemoImageHolds(dir, entries)
	cutoff := time.Now().Add(-memoImageGCGrace)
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
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"removed": removed})
}
