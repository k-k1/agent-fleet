package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// memoImageClock asks the Agent for the time a client sends back as listedAt.
func memoImageClock(t *testing.T) int64 {
	t.Helper()
	rec := httptest.NewRecorder()
	handleMemoImageGCClock(rec, httptest.NewRequest(http.MethodGet, "/memos/images/gc", nil))
	var out struct {
		Now int64 `json:"now"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || out.Now == 0 {
		t.Fatalf("clock = %d %s (%v)", rec.Code, rec.Body, err)
	}
	return out.Now
}

func sendMemoImageGC(body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	handleMemoImageGC(rec, httptest.NewRequest(http.MethodPost, "/memos/images/gc", bytes.NewReader(b)))
	return rec
}

// postMemoImageGC sweeps with a keep list that was just read.
func postMemoImageGC(t *testing.T, keep []string) int {
	t.Helper()
	return postMemoImageGCListedAt(t, keep, memoImageClock(t))
}

func postMemoImageGCListedAt(t *testing.T, keep []string, listedAt int64) int {
	t.Helper()
	rec := sendMemoImageGC(map[string]any{"keep": keep, "listedAt": listedAt})
	if rec.Code != http.StatusOK {
		t.Fatalf("gc status = %d, body %s", rec.Code, rec.Body)
	}
	var out struct {
		Removed int `json:"removed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("gc body: %v", err)
	}
	return out.Removed
}

// TestMemoImageGCSparesYoungFiles pins the grace period: a sweep whose keep list does not
// name a file still leaves it when it was stored less than memoImageGCGrace ago, and removes
// it once it is older.
func TestMemoImageGCSparesYoungFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := memoImagesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-memoImageGCGrace - time.Minute)
	write := func(name string, mtime time.Time) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	write("paste-1.png", old)        // orphan past the grace: removed
	write("paste-2.png", old)        // named by the keep list: kept
	write("paste-3.png", time.Now()) // orphan inside the grace: kept
	write(".paste-tmp", old)         // an upload's temp file: never touched
	write("notes.txt", old)          // not a paste file: never touched
	// Stored just now after a client stalled before the closing boundary: the temp file's
	// last write, and so the mtime, is old, but the name's stamp is not. Kept.
	stalled := fmt.Sprintf("paste-%d-build.log", time.Now().UnixNano())
	write(stalled, old)
	stalledImage := fmt.Sprintf("paste-%d.png", time.Now().UnixNano())
	write(stalledImage, old)

	if got := postMemoImageGC(t, []string{"paste-2.png"}); got != 1 {
		t.Errorf("removed = %d, want 1", got)
	}
	for name, want := range map[string]bool{
		"paste-1.png": false,
		"paste-2.png": true,
		"paste-3.png": true,
		".paste-tmp":  true,
		"notes.txt":   true,
		stalled:       true,
		stalledImage:  true,
	} {
		_, err := os.Stat(filepath.Join(dir, name))
		if got := err == nil; got != want {
			t.Errorf("%s present = %v, want %v", name, got, want)
		}
	}
}

// TestMemoImageGCKeepsUploadItsClientHasNotSeen replays #4827: an upload is stored, and a
// sweep from a client that has not read its response yet (so its keep list cannot name the
// file) runs before that response arrives. The file must survive for the composer to show.
func TestMemoImageGCKeepsUploadItsClientHasNotSeen(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	up, body := uploadMemoImage(t, "/memos/paste-image")

	// The sweep runs with the response still unread: nothing in the keep list names it.
	if got := postMemoImageGC(t, nil); got != 0 {
		t.Errorf("removed = %d, want 0", got)
	}

	// Only now does the client read the response.
	if !strings.HasPrefix(up.Name, "paste-") {
		t.Fatalf("upload body %s", body)
	}
	if _, err := os.Stat(up.Path); err != nil {
		t.Fatalf("upload swept before its client saw it: %v", err)
	}
}

type memoUpload struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// memoUploadRequest is a multipart upload of one small image.
func memoUploadRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", "shot.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("\x89PNG\r\n\x1a\n"))
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, target, &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

// uploadMemoImage stores one image through the handler and returns the parsed and raw answer.
func uploadMemoImage(t *testing.T, target string) (memoUpload, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	handleMemoPasteImage(rec, memoUploadRequest(t, target))
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload status = %d, body %s", rec.Code, rec.Body)
	}
	var up memoUpload
	if err := json.Unmarshal(rec.Body.Bytes(), &up); err != nil {
		t.Fatalf("upload body %s: %v", rec.Body, err)
	}
	return up, rec.Body.String()
}

func postMemoImageHold(t *testing.T, release bool, names ...string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"names": names, "release": release})
	rec := httptest.NewRecorder()
	handleMemoImageHold(rec, httptest.NewRequest(http.MethodPost, "/memos/images/hold", bytes.NewReader(body)))
	return rec.Code
}

// storeOldMemoImage puts an image in the store that was stored well past the grace period, so
// only a hold or a keep list can save it.
func storeOldMemoImage(t *testing.T, name string) string {
	t.Helper()
	dir := memoImagesDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	ageMemoFile(t, p, memoImageGCGrace+time.Minute)
	return p
}

func ageMemoFile(t *testing.T, path string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// holdMemoImage puts a fresh hold on a stored image and returns its path.
func holdMemoImage(t *testing.T, name string) string {
	t.Helper()
	marker := filepath.Join(memoImagesDir(), memoImageHoldPrefix+name)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return marker
}

// onHeader runs a check at the moment the answer's header is written.
type onHeader struct {
	*httptest.ResponseRecorder
	check func(code int)
}

func (w onHeader) WriteHeader(code int) {
	w.check(code)
	w.ResponseRecorder.WriteHeader(code)
}

func memoFileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// TestMemoImageUploadIsStoredHeld: an upload that asks for a hold has one before its answer
// starts; one that does not ask has none, so its file ages out as before.
func TestMemoImageUploadIsStoredHeld(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for target, want := range map[string]int{"/memos/paste-image": 0, "/memos/paste-image?hold=1": 1} {
		before := len(memoHolds(t))
		answered := false
		rec := httptest.NewRecorder()
		handleMemoPasteImage(onHeader{rec, func(code int) {
			answered = true
			if got := len(memoHolds(t)) - before; code != http.StatusCreated || got != want {
				t.Errorf("%s: answering %d with %d new holds, want 201 with %d", target, code, got, want)
			}
		}}, memoUploadRequest(t, target))
		if !answered {
			t.Errorf("%s: no answer", target)
		}
	}
}

func memoHolds(t *testing.T) []string {
	t.Helper()
	holds, err := filepath.Glob(filepath.Join(memoImagesDir(), memoImageHoldPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return holds
}

// TestMemoImageUploadFailsWithoutItsHold: an upload whose hold cannot be written is refused and
// leaves nothing, rather than showing an attachment the next sweep would take.
func TestMemoImageUploadFailsWithoutItsHold(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := memoImagesDir()
	t.Cleanup(func() { memoImageWriteFile = os.WriteFile })
	// os.WriteFile can fail after it created the file.
	memoImageWriteFile = func(name string, data []byte, perm os.FileMode) error {
		if err := os.WriteFile(name, data, perm); err != nil {
			t.Error(err)
		}
		return errors.New("no space left on device")
	}
	rec := httptest.NewRecorder()
	handleMemoPasteImage(rec, memoUploadRequest(t, "/memos/paste-image?hold=1"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if got, _ := filepath.Glob(filepath.Join(dir, "*")); len(got) != 0 {
		t.Errorf("left behind: %v", got)
	}
}

// TestMemoImageHoldOutlivesTheGrace is #5013: a draft open in one tab for longer than the grace
// period keeps its attachment through a sweep another tab asks for, until its hold expires.
func TestMemoImageHoldOutlivesTheGrace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	img := storeOldMemoImage(t, "paste-1.png")
	marker := holdMemoImage(t, "paste-1.png")

	ageMemoFile(t, marker, memoImageHoldTTL-time.Hour)
	if got := postMemoImageGC(t, nil); got != 0 || !memoFileExists(img) {
		t.Fatalf("removed = %d, image present = %v; want the held image kept", got, memoFileExists(img))
	}

	// A renewal restarts the lease.
	if code := postMemoImageHold(t, false, "paste-1.png"); code != http.StatusNoContent {
		t.Fatalf("renewal status = %d", code)
	}
	if info, err := os.Lstat(marker); err != nil || time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("renewed hold: %v, %v", info, err)
	}

	// Abandoned: nobody renewed it. The sweep that finds it expired starts the grace, and one
	// after the grace collects the image.
	ageMemoFile(t, marker, memoImageHoldTTL+time.Minute)
	if got := postMemoImageGC(t, nil); got != 0 || !memoFileExists(img) {
		t.Fatalf("removed = %d, image present = %v; want the grace started", got, memoFileExists(img))
	}
	if info, err := os.Lstat(img); err != nil || time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("image after the expiry: %v, %v; want it dated now", info, err)
	}
	ageMemoFile(t, marker, memoImageHoldTTL+memoImageGCGrace+2*time.Minute)
	ageMemoFile(t, img, memoImageGCGrace+time.Minute)
	if got := postMemoImageGC(t, nil); got != 1 || memoFileExists(img) || memoFileExists(marker) {
		t.Fatalf("removed = %d, image present = %v, hold present = %v; want both gone", got, memoFileExists(img), memoFileExists(marker))
	}
}

// TestMemoImageHoldComesBackWithinTheGrace: a person who returns after the expiry was found, but
// before the image is collected, has a held draft again; a memo saved then gets a full grace.
func TestMemoImageHoldComesBackWithinTheGrace(t *testing.T) {
	for name, release := range map[string]bool{"renewed": false, "saved": true} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			img := storeOldMemoImage(t, "paste-1.png")
			marker := holdMemoImage(t, "paste-1.png")
			// Expired for longer than the age the image is given below: the sweep must not take
			// that image for one whose grace has not started.
			ageMemoFile(t, marker, memoImageHoldTTL+2*memoImageGCGrace)
			ageMemoFile(t, img, memoImageHoldTTL+2*memoImageGCGrace)
			if got := postMemoImageGC(t, nil); got != 0 { // starts the grace
				t.Fatalf("removed = %d by the sweep that found the expiry", got)
			}
			ageMemoFile(t, img, memoImageGCGrace-time.Second)

			if code := postMemoImageHold(t, release, "paste-1.png"); code != http.StatusNoContent {
				t.Fatalf("status = %d", code)
			}
			if release {
				info, err := os.Lstat(img)
				if err != nil || time.Since(info.ModTime()) > time.Minute || memoFileExists(marker) {
					t.Fatalf("after the release: %v, %v, hold present = %v; want a full grace and no hold", info, err, memoFileExists(marker))
				}
			} else {
				ageMemoFile(t, img, memoImageGCGrace+time.Minute) // only the hold can save it now
			}
			if got := postMemoImageGC(t, nil); got != 0 || !memoFileExists(img) {
				t.Fatalf("removed = %d, image present = %v", got, memoFileExists(img))
			}
		})
	}
}

// staleEntry is a directory entry whose Info is as old as the listing, as os.ReadDir gives where
// the filesystem reports no entry types.
type staleEntry struct {
	os.DirEntry
	info os.FileInfo
}

func (e staleEntry) Info() (os.FileInfo, error) { return e.info, nil }

// TestMemoImageExpiryGraceWithStaleListing: the sweep that starts a grace does not judge the
// image by what the listing said before.
func TestMemoImageExpiryGraceWithStaleListing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	img := storeOldMemoImage(t, "paste-1.png")
	ageMemoFile(t, holdMemoImage(t, "paste-1.png"), memoImageHoldTTL+time.Second)
	t.Cleanup(func() { memoImageReadDir = os.ReadDir })
	memoImageReadDir = func(dir string) ([]os.DirEntry, error) {
		all, err := os.ReadDir(dir)
		for i, e := range all {
			info, ierr := e.Info()
			if ierr != nil {
				return nil, ierr
			}
			all[i] = staleEntry{e, info}
		}
		return all, err
	}
	if got := postMemoImageGC(t, nil); got != 0 || !memoFileExists(img) {
		t.Fatalf("removed = %d, image present = %v", got, memoFileExists(img))
	}
}

// TestMemoImageSweepKeepsOnFailure: a sweep that cannot list the whole directory, or cannot
// start the grace of an expired hold, deletes nothing.
func TestMemoImageSweepKeepsOnFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	img := storeOldMemoImage(t, "paste-1.png")
	marker := holdMemoImage(t, "paste-1.png")

	t.Cleanup(func() { memoImageReadDir, memoImageChtimes = os.ReadDir, os.Chtimes })
	memoImageReadDir = func(dir string) ([]os.DirEntry, error) {
		all, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		var part []os.DirEntry
		for _, e := range all {
			if e.Name() == "paste-1.png" {
				part = append(part, e)
			}
		}
		return part, errors.New("input/output error")
	}
	rec := sendMemoImageGC(map[string]any{"keep": []string{}, "listedAt": memoImageClock(t)})
	if rec.Code != http.StatusInternalServerError || !memoFileExists(img) {
		t.Fatalf("partial listing: status = %d, image present = %v", rec.Code, memoFileExists(img))
	}
	memoImageReadDir = os.ReadDir

	ageMemoFile(t, marker, memoImageHoldTTL+time.Minute)
	memoImageChtimes = func(string, time.Time, time.Time) error { return errors.New("input/output error") }
	if code := postMemoImageHold(t, true, "paste-1.png"); code != http.StatusInternalServerError {
		t.Errorf("failed release = %d, want 500", code)
	}
	if got := postMemoImageGC(t, nil); got != 0 || !memoFileExists(img) {
		t.Fatalf("removed = %d, image present = %v; want it kept without a grace", got, memoFileExists(img))
	}
}

// TestMemoImageReleaseStartsTheGrace: a released image is spared for one more grace period (the
// sweeping tab may have listed the memos before the one that took the image), then collected.
func TestMemoImageReleaseStartsTheGrace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	img := storeOldMemoImage(t, "paste-1.png")
	holdMemoImage(t, "paste-1.png")
	if code := postMemoImageHold(t, true, "paste-1.png"); code != http.StatusNoContent {
		t.Fatalf("release status = %d", code)
	}
	if memoFileExists(filepath.Join(memoImagesDir(), memoImageHoldPrefix+"paste-1.png")) {
		t.Fatal("the hold outlived its release")
	}
	// A renewal that was overtaken by the release does not bring the hold back.
	postMemoImageHold(t, false, "paste-1.png")
	if memoFileExists(filepath.Join(memoImagesDir(), memoImageHoldPrefix+"paste-1.png")) {
		t.Fatal("a late renewal undid the release")
	}
	if got := postMemoImageGC(t, nil); got != 0 || !memoFileExists(img) {
		t.Fatalf("removed = %d right after the release, want 0", got)
	}
	ageMemoFile(t, img, memoImageGCGrace+time.Minute)
	if got := postMemoImageGC(t, nil); got != 1 {
		t.Fatalf("removed = %d past the grace, want 1", got)
	}
}

// TestMemoImageGCRefusesStaleKeepList replays #6468: a tab reads the memo list and freezes, a memo
// takes an image and its hold is released, and the tab wakes up after that image's grace has run
// out. Its list cannot name the image, so the sweep must be refused rather than delete it.
func TestMemoImageGCRefusesStaleKeepList(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const frozen = memoImageGCGrace + 2*time.Minute // the age of everything the tab knows
	listedAt := memoImageClock(t) - frozen.Milliseconds()
	img := storeOldMemoImage(t, "paste-1.png")
	marker := holdMemoImage(t, "paste-1.png")
	if code := postMemoImageHold(t, true, "paste-1.png"); code != http.StatusNoContent || memoFileExists(marker) {
		t.Fatalf("release status = %d, hold present = %v", code, memoFileExists(marker))
	}
	ageMemoFile(t, img, memoImageGCGrace+time.Minute) // released a minute after the list was read

	for name, body := range map[string]map[string]any{
		"list older than the grace":     {"keep": []string{}, "listedAt": listedAt},
		"list of unknown age (old tab)": {"keep": []string{}},
	} {
		rec := sendMemoImageGC(body)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "stale_keep_list") {
			t.Errorf("%s: status = %d, body %s; want 409 stale_keep_list", name, rec.Code, rec.Body)
		}
		if !memoFileExists(img) {
			t.Fatalf("%s: the saved memo's image was deleted", name)
		}
	}

	// A list read again names the image; the sweep is then accepted.
	if got := postMemoImageGC(t, []string{"paste-1.png"}); got != 0 || !memoFileExists(img) {
		t.Fatalf("removed = %d with a fresh list naming the image", got)
	}
}

// TestMemoImageGCAcceptsListWithinGrace: a list younger than the grace still sweeps orphans, and
// an image released since that list was read is always inside its own grace.
func TestMemoImageGCAcceptsListWithinGrace(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	orphan := storeOldMemoImage(t, "paste-1.png")
	taken := storeOldMemoImage(t, "paste-2.png")
	const stall = memoImageGCGrace - time.Minute
	ageMemoFile(t, taken, stall-time.Second) // released a second after the list was read
	if got := postMemoImageGCListedAt(t, nil, memoImageClock(t)-stall.Milliseconds()); got != 1 {
		t.Errorf("removed = %d, want 1", got)
	}
	if memoFileExists(orphan) || !memoFileExists(taken) {
		t.Errorf("orphan present = %v, taken image present = %v", memoFileExists(orphan), memoFileExists(taken))
	}
}

// TestMemoImageGCListAgeBounds pins the edges of an accepted list to the millisecond listedAt has.
func TestMemoImageGCListAgeBounds(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Now().Truncate(time.Millisecond)
	t.Cleanup(func() { memoImageNow = time.Now })
	memoImageNow = func() time.Time { return now }
	for _, c := range []struct {
		name string
		age  time.Duration
		want int
	}{
		{"as old as the grace", memoImageGCGrace, http.StatusConflict},
		{"a millisecond younger than the grace", memoImageGCGrace - time.Millisecond, http.StatusOK},
		{"read this instant", 0, http.StatusOK},
		{"a millisecond in the future", -time.Millisecond, http.StatusConflict},
	} {
		rec := sendMemoImageGC(map[string]any{"keep": []string{}, "listedAt": now.Add(-c.age).UnixMilli()})
		if rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d", c.name, rec.Code, c.want)
		}
	}
}

// TestMemoImageGCJudgesListAndFilesByOneTime: the list is accepted just inside the grace, and
// reading the directory takes long enough that an image released after the list was read passes
// its own grace meanwhile. It must be judged by the time the list was accepted at.
func TestMemoImageGCJudgesListAndFilesByOneTime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	orphan := storeOldMemoImage(t, "paste-1.png")
	taken := storeOldMemoImage(t, "paste-2.png")
	// Behind the real clock, so that a cutoff taken from time.Now is caught as well.
	accepted := time.Now().Add(-5 * time.Second).Truncate(time.Millisecond)
	now := accepted
	t.Cleanup(func() { memoImageNow, memoImageReadDir = time.Now, os.ReadDir })
	memoImageNow = func() time.Time { return now }
	memoImageReadDir = func(dir string) ([]os.DirEntry, error) {
		now = now.Add(3 * time.Second)
		return os.ReadDir(dir)
	}
	listedAt := accepted.Add(-memoImageGCGrace + time.Second)
	released := listedAt.Add(time.Second)
	if err := os.Chtimes(taken, released, released); err != nil {
		t.Fatal(err)
	}
	if got := postMemoImageGCListedAt(t, nil, listedAt.UnixMilli()); got != 1 {
		t.Errorf("removed = %d, want 1", got)
	}
	if memoFileExists(orphan) || !memoFileExists(taken) {
		t.Errorf("orphan present = %v, taken image present = %v", memoFileExists(orphan), memoFileExists(taken))
	}
}

// TestMemoImageHoldNamesTheMissingImages is #6503: the draft of a tenant left unvisited is not
// renewed, so its hold expires and a sweep takes the file. The renewal on the person's return has
// to name it, and only it.
func TestMemoImageHoldNamesTheMissingImages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	gone := storeOldMemoImage(t, "paste-1.png")
	kept := storeOldMemoImage(t, "paste-2.png")
	marker := holdMemoImage(t, "paste-2.png")
	goneMarker := filepath.Join(memoImagesDir(), memoImageHoldPrefix+"paste-1.png")
	if err := os.WriteFile(goneMarker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ageMemoFile(t, goneMarker, memoImageHoldTTL+memoImageGCGrace+2*time.Minute)
	ageMemoFile(t, gone, memoImageHoldTTL+2*memoImageGCGrace)
	// The first sweep past the expiry starts the image's grace; the next one after it removes it.
	if got := postMemoImageGC(t, nil); got != 0 {
		t.Fatalf("removed = %d by the sweep that finds the hold expired", got)
	}
	ageMemoFile(t, gone, memoImageGCGrace+time.Minute)
	if got := postMemoImageGC(t, nil); got != 1 || memoFileExists(gone) || !memoFileExists(kept) {
		t.Fatalf("removed = %d, expired present = %v, held present = %v", got, memoFileExists(gone), memoFileExists(kept))
	}

	renew := func(release bool, names ...string) (int, []string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"names": names, "release": release})
		rec := httptest.NewRecorder()
		handleMemoImageHold(rec, httptest.NewRequest(http.MethodPost, "/memos/images/hold", bytes.NewReader(body)))
		if rec.Code != http.StatusOK {
			return rec.Code, nil
		}
		var ans memoImageHoldAnswer
		if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
			t.Fatalf("hold body %s: %v", rec.Body, err)
		}
		return rec.Code, ans.Missing
	}
	if code, missing := renew(false, "paste-1.png", "paste-2.png"); code != http.StatusOK || !slices.Equal(missing, []string{"paste-1.png"}) {
		t.Errorf("renewal = %d, missing %v, want 200 naming paste-1.png", code, missing)
	}
	if code, _ := renew(false, "paste-2.png"); code != http.StatusNoContent || !memoFileExists(marker) {
		t.Errorf("renewal of a present image = %d, hold present = %v", code, memoFileExists(marker))
	}
	// A release has nothing to report: the draft has already let go.
	if code, _ := renew(true, "paste-1.png"); code != http.StatusNoContent {
		t.Errorf("release of a missing image = %d", code)
	}
}

// TestMemoImageHoldReportsWhatItKnowsWhenPartOfTheBatchFails: a name that cannot be renewed or
// looked at must neither hide the ones known to be gone nor pass for a present file.
func TestMemoImageHoldReportsWhatItKnowsWhenPartOfTheBatchFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storeOldMemoImage(t, "paste-2.png")
	holdMemoImage(t, "paste-2.png")
	renew := func(names ...string) (int, memoImageHoldAnswer) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"names": names})
		rec := httptest.NewRecorder()
		handleMemoImageHold(rec, httptest.NewRequest(http.MethodPost, "/memos/images/hold", bytes.NewReader(body)))
		var ans memoImageHoldAnswer
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil {
				t.Fatalf("hold body %s: %v", rec.Body, err)
			}
		}
		return rec.Code, ans
	}
	real := memoImageChtimes
	t.Cleanup(func() { memoImageChtimes = real })

	memoImageChtimes = func(string, time.Time, time.Time) error { return errors.New("disk trouble") }
	if code, ans := renew("paste-1.png", "paste-2.png"); code != http.StatusOK || !ans.Partial || !slices.Equal(ans.Missing, []string{"paste-1.png"}) {
		t.Errorf("mixed batch = %d %+v, want 200 partial naming paste-1.png", code, ans)
	}
	if code, _ := renew("paste-2.png"); code != http.StatusInternalServerError {
		t.Errorf("failed renewal = %d, want 500", code)
	}
	// A name too long to stat: it cannot be said to be there or gone.
	memoImageChtimes = func(string, time.Time, time.Time) error { return nil }
	unreadable := "paste-" + strings.Repeat("x", 300)
	if code, _ := renew(unreadable); code != http.StatusInternalServerError {
		t.Errorf("unreadable file = %d, want 500", code)
	}
}

// TestMemoImageHoldEdges: a file that is gone gets no hold, a hold whose image is gone is swept,
// releasing what nothing holds changes nothing, and a name cannot leave the store.
func TestMemoImageHoldEdges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	img := storeOldMemoImage(t, "paste-1.png")
	dir := memoImagesDir()

	if code := postMemoImageHold(t, false, "paste-9.png"); code != http.StatusOK {
		t.Errorf("hold of a missing file = %d", code)
	}
	if memoFileExists(filepath.Join(dir, memoImageHoldPrefix+"paste-9.png")) {
		t.Error("a missing file got a hold")
	}
	orphan := filepath.Join(dir, memoImageHoldPrefix+"paste-8.png")
	if err := os.WriteFile(orphan, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	postMemoImageHold(t, true, "paste-1.png")
	if got := postMemoImageGC(t, nil); got != 1 || memoFileExists(img) {
		t.Errorf("removed = %d, want the never-held image gone", got)
	}
	if memoFileExists(orphan) {
		t.Error("a hold without its image survived the sweep")
	}
	for _, bad := range []string{"../paste-1.png", "notes.txt", "", memoImageHoldPrefix + "paste-1.png"} {
		if code := postMemoImageHold(t, false, bad); code != http.StatusBadRequest {
			t.Errorf("hold of %q = %d, want 400", bad, code)
		}
	}
}
