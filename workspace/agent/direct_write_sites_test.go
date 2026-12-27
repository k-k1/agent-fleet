package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const directWriteSites = "testdata/direct-write-sites.txt"

var directWrite = regexp.MustCompile(`\bos\.WriteFile\(`)

// TestDirectWriteSitesAreFrozen fails when a file gains a direct os.WriteFile. That call empties
// the file before filling it, so a reader, a crash or a full disk can leave it cut: that is how
// deletion locks were lost and conversations left the list (#7199), and the compiler cannot say.
func TestDirectWriteSitesAreFrozen(t *testing.T) {
	want := map[string]int{}
	b, err := os.ReadFile(filepath.FromSlash(directWriteSites))
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range strings.Split(string(b), "\n") {
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		var n int
		var f string
		if _, err := fmt.Sscanf(ln, "%d %s", &n, &f); err != nil {
			t.Fatalf("%s: bad line %q: %v", directWriteSites, ln, err)
		}
		want[f] = n
	}

	got := map[string]int{}
	err = filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "testdata" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, ln := range strings.Split(string(src), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(ln), "//") {
				if n := len(directWrite.FindAllString(ln, -1)); n > 0 {
					got[filepath.ToSlash(p)] += n
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("the scan found no call at all; it would accept anything")
	}
	for f, n := range got {
		if n > want[f] {
			t.Errorf("%s has %d direct os.WriteFile calls, %d recorded: write state with fstore.WriteFileAtomic, or see the rule at the top of %s", f, n, want[f], directWriteSites)
		}
	}
	for f, n := range want {
		if got[f] < n {
			t.Errorf("%s records %d calls for %s, which has %d: lower the line so the list only shrinks", directWriteSites, n, f, got[f])
		}
	}
}
