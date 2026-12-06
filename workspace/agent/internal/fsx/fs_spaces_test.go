package fsx

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// withSpace points home and the browse root at a temporary directory and makes one space there.
func withSpace(t *testing.T) (home string, sp spacex.Space) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_BROWSE_ROOT", home)
	sp, err := spacex.Create("Draft")
	if err != nil {
		t.Fatal(err)
	}
	return home, sp
}

func errCode(t *testing.T, body []byte) string {
	t.Helper()
	var resp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &resp)
	return resp.Error.Code
}

// The file browser refuses to delete or rename ~/spaces, a space's folder or its marker
// (#5231): each of those is the space delete's job, and a renamed folder breaks --resume.
func TestSpaceFolderAndMarkerCannotBeDeletedOrRenamed(t *testing.T) {
	home, sp := withSpace(t)
	if err := os.Symlink(filepath.Join(home, "spaces"), filepath.Join(home, "alias")); err != nil {
		t.Fatal(err)
	}
	rel := "spaces/" + sp.Folder
	for _, p := range []string{"spaces", rel, rel + "/" + spacex.MarkerFile, "alias/" + sp.Folder} {
		rec := fsCall(HandleDelete, "/fs/delete?path="+p)
		if rec.Code != http.StatusForbidden || errCode(t, rec.Body.Bytes()) != spaceProtectedCode {
			t.Errorf("delete %s = %d %s, want 403 %s", p, rec.Code, rec.Body.String(), spaceProtectedCode)
		}
		rec = fsCall(HandleRename, "/fs/rename?from="+p+"&to=moved")
		if rec.Code != http.StatusForbidden || errCode(t, rec.Body.Bytes()) != spaceProtectedCode {
			t.Errorf("rename %s = %d %s, want 403 %s", p, rec.Code, rec.Body.String(), spaceProtectedCode)
		}
	}
	if _, ok := spacex.Lookup(sp.Folder); !ok {
		t.Fatal("the space is gone")
	}
	if _, err := os.Lstat(filepath.Join(sp.Dir, spacex.MarkerFile)); err != nil {
		t.Fatalf("the marker is gone: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(home, "moved")); err == nil {
		t.Fatal("something was renamed")
	}
}

// Files inside a space stay the member's: they are renamed and deleted as anywhere else.
func TestFilesInsideASpaceStayEditable(t *testing.T) {
	_, sp := withSpace(t)
	rel := "spaces/" + sp.Folder
	if err := os.WriteFile(filepath.Join(sp.Dir, "notes.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(sp.Dir, "drafts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := fsCall(HandleRename, "/fs/rename?from="+rel+"/notes.md&to="+rel+"/notes2.md"); rec.Code != http.StatusOK {
		t.Fatalf("rename inside a space = %d %s", rec.Code, rec.Body.String())
	}
	if rec := fsCall(HandleDelete, "/fs/delete?path="+rel+"/drafts"); rec.Code != http.StatusOK {
		t.Fatalf("delete inside a space = %d %s", rec.Code, rec.Body.String())
	}
}

// A folder made by hand under ~/spaces is no space and can be deleted.
func TestFolderMadeByHandUnderSpacesCanBeDeleted(t *testing.T) {
	home, _ := withSpace(t)
	if err := os.Mkdir(filepath.Join(home, "spaces", "by-hand"), 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := fsCall(HandleDelete, "/fs/delete?path=spaces/by-hand"); rec.Code != http.StatusOK {
		t.Fatalf("delete of a folder made by hand = %d %s", rec.Code, rec.Body.String())
	}
}

// The tree leaves a space's marker out; the same file name elsewhere is listed.
func TestTreeHidesTheSpaceMarker(t *testing.T) {
	home, sp := withSpace(t)
	if err := os.WriteFile(filepath.Join(sp.Dir, "notes.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := treeEntries(t, "path=spaces/"+sp.Folder)
	if _, shown := got[spacex.MarkerFile]; shown {
		t.Fatal("the tree lists the space's marker")
	}
	if _, ok := got["notes.md"]; !ok {
		t.Fatalf("the tree lost the space's files: %v", got)
	}
	other := filepath.Join(home, "elsewhere")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, spacex.MarkerFile), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := treeEntries(t, "path=elsewhere")[spacex.MarkerFile]; !ok {
		t.Fatal("a file of the same name outside ~/spaces was hidden")
	}
}

// While a space's marker is missing, nothing can be renamed into its place: a folder there would
// keep the repair from ever writing the marker back.
func TestNothingCanBeRenamedOntoAMissingMarker(t *testing.T) {
	_, sp := withSpace(t)
	rel := "spaces/" + sp.Folder
	if err := os.Remove(filepath.Join(sp.Dir, spacex.MarkerFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(sp.Dir, "drafts"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := fsCall(HandleRename, "/fs/rename?from="+rel+"/drafts&to="+rel+"/"+spacex.MarkerFile)
	if rec.Code != http.StatusForbidden || errCode(t, rec.Body.Bytes()) != spaceProtectedCode {
		t.Fatalf("rename onto the missing marker = %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := spacex.Lookup(sp.Folder); !ok {
		t.Fatal("the space was lost")
	}
}

// The name search leaves a space's marker out, and finds a file of the same name anywhere else,
// including below a folder of that name.
func TestSearchHidesOnlyTheSpaceMarker(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg not installed")
	}
	home, sp := withSpace(t)
	mustMkdir(t, filepath.Join(sp.Dir, "sub"))
	mustWrite(t, filepath.Join(sp.Dir, "sub", spacex.MarkerFile), "{}")
	mustMkdir(t, filepath.Join(home, "notes", spacex.MarkerFile))
	mustWrite(t, filepath.Join(home, "notes", spacex.MarkerFile, "inside.txt"), "x")
	mustMkdir(t, filepath.Join(home, "notes", "copy"))
	mustWrite(t, filepath.Join(home, "notes", "copy", spacex.MarkerFile), "{}")
	rec := fsCall(HandleSearch, "/fs/search?path=&q=af-space")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Results []string `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range out.Results {
		got[r] = true
	}
	rel := "spaces/" + sp.Folder
	if got[rel+"/"+spacex.MarkerFile] {
		t.Errorf("the search lists the space's marker: %v", out.Results)
	}
	for _, want := range []string{
		rel + "/sub/" + spacex.MarkerFile,
		"notes/" + spacex.MarkerFile + "/inside.txt",
		"notes/copy/" + spacex.MarkerFile,
	} {
		if !got[want] {
			t.Errorf("the search lost %s: %v", want, out.Results)
		}
	}
}

// ~/spaces moved behind a link (~/spaces -> ~/data/store): the real folders above its target
// cannot be deleted or renamed either, since that takes every space with it. A folder that only
// holds a link into the store, and a link to the folder, are the member's to change.
func TestFolderHoldingLinkedSpacesCannotBeDeletedOrRenamed(t *testing.T) {
	home, sp := withSpace(t)
	data := filepath.Join(home, "data")
	store := filepath.Join(data, "store")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(home, "spaces"), store); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(store, filepath.Join(home, "spaces")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(store, filepath.Join(home, "other", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(data, filepath.Join(home, "data-alias")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"data"} {
		rec := fsCall(HandleDelete, "/fs/delete?path="+p)
		if rec.Code != http.StatusForbidden || errCode(t, rec.Body.Bytes()) != spaceHolderCode {
			t.Errorf("delete %s = %d %s, want 403 %s", p, rec.Code, rec.Body.String(), spaceHolderCode)
		}
		rec = fsCall(HandleRename, "/fs/rename?from="+p+"&to=moved")
		if rec.Code != http.StatusForbidden || errCode(t, rec.Body.Bytes()) != spaceHolderCode {
			t.Errorf("rename %s = %d %s, want 403 %s", p, rec.Code, rec.Body.String(), spaceHolderCode)
		}
	}
	// Renaming something onto it is refused too (it exists, so it would only 409; the guard comes first).
	rec := fsCall(HandleRename, "/fs/rename?from=other&to=data")
	if rec.Code != http.StatusForbidden || errCode(t, rec.Body.Bytes()) != spaceHolderCode {
		t.Errorf("rename onto data = %d %s, want 403 %s", rec.Code, rec.Body.String(), spaceHolderCode)
	}
	if _, ok := spacex.Lookup(sp.Folder); !ok {
		t.Fatal("the space is gone")
	}
	// The link to the folder and the folder that only holds a link go as before.
	for _, p := range []string{"data-alias", "other"} {
		rec := fsCall(HandleDelete, "/fs/delete?path="+p)
		if rec.Code != http.StatusOK {
			t.Errorf("delete %s = %d %s, want 200", p, rec.Code, rec.Body.String())
		}
	}
	if _, err := os.Lstat(data); err != nil {
		t.Fatalf("deleting the link removed the folder: %v", err)
	}
}

// A rename between a protected entry and a folder holding the spaces answers the older code, which
// names what is protected.
func TestRenameBetweenProtectedAndHolderKeepsTheOlderCode(t *testing.T) {
	home, _ := withSpace(t)
	data := filepath.Join(home, "data")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(home, "spaces"), filepath.Join(data, "store")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(data, "store"), filepath.Join(home, "spaces")); err != nil {
		t.Fatal(err)
	}
	rec := fsCall(HandleRename, "/fs/rename?from=data&to=spaces")
	if rec.Code != http.StatusForbidden || errCode(t, rec.Body.Bytes()) != spaceProtectedCode {
		t.Fatalf("rename data -> spaces = %d %s, want 403 %s", rec.Code, rec.Body.String(), spaceProtectedCode)
	}
}

// A browse root above home: home holds ~/spaces (a plain directory) and is refused too, with the
// holder code; with the browse root at home, home is the root and is refused as always.
func TestHomeBelowAWiderBrowseRootHoldsTheSpaces(t *testing.T) {
	home, _ := withSpace(t)
	t.Setenv("AF_BROWSE_ROOT", filepath.Dir(home))
	rec := fsCall(HandleDelete, "/fs/delete?path="+filepath.Base(home))
	if rec.Code != http.StatusForbidden || errCode(t, rec.Body.Bytes()) != spaceHolderCode {
		t.Fatalf("delete home = %d %s, want 403 %s", rec.Code, rec.Body.String(), spaceHolderCode)
	}
	if _, err := os.Lstat(filepath.Join(home, "spaces")); err != nil {
		t.Fatal(err)
	}
}
