package rmtree

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func mustWrite(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
}

// lockDir takes owner write away from dir, the way a module cache leaves its directories.
func lockDir(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	// Registered before the chmod, so a failing test still lets t.TempDir's own cleanup remove
	// the tree: cleanups run last-in first-out, which opens the innermost directory first.
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
}

func skipIfRoot(t *testing.T) {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "probe")
	if err := os.Mkdir(probe, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(probe, 0o755)
	if err := os.WriteFile(filepath.Join(probe, "f"), nil, 0o600); err == nil {
		t.Skip("permissions are not enforced here (running as root)")
	}
}

func TestRemoveAllReadOnlyDirectories(t *testing.T) {
	skipIfRoot(t)
	for name, mode := range map[string]os.FileMode{
		"0555 (no write)":  0o555,
		"0500":             0o500,
		"0300 (no read)":   0o300,
		"0000 (no access)": 0o000,
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "trashed")
			mustWrite(t, filepath.Join(root, "pkg", "mod", "a", "f.go"))
			mustWrite(t, filepath.Join(root, "pkg", "mod", "a", "deep", "g.go"))
			mustWrite(t, filepath.Join(root, "top.txt"))
			// Innermost first, so each chmod is still reachable.
			lockDir(t, filepath.Join(root, "pkg", "mod", "a", "deep"), mode)
			lockDir(t, filepath.Join(root, "pkg", "mod", "a"), mode)
			lockDir(t, filepath.Join(root, "pkg"), mode)

			// Plain RemoveAll must fail here, or this test proves nothing.
			if err := os.RemoveAll(root); err == nil {
				t.Skip("os.RemoveAll succeeded on its own; the fixture does not reproduce the failure")
			}
			if err := RemoveAll(root); err != nil {
				t.Fatalf("RemoveAll: %v", err)
			}
			if _, err := os.Lstat(root); !os.IsNotExist(err) {
				t.Fatalf("root still there: %v", err)
			}
		})
	}
}

func TestRemoveAllDoesNotFollowSymlinks(t *testing.T) {
	skipIfRoot(t)
	outside := filepath.Join(t.TempDir(), "outside")
	mustWrite(t, filepath.Join(outside, "keep.txt"))
	lockDir(t, outside, 0o555)

	root := filepath.Join(t.TempDir(), "trashed")
	mustWrite(t, filepath.Join(root, "ro", "f"))
	lockDir(t, filepath.Join(root, "ro"), 0o555)
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	if err := RemoveAll(root); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("root still there: %v", err)
	}
	fi, err := os.Stat(outside)
	if err != nil {
		t.Fatalf("the link target was removed: %v", err)
	}
	if fi.Mode().Perm() != 0o555 {
		t.Fatalf("the link target was chmod'ed to %v", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatalf("a file behind the link was removed: %v", err)
	}
}

func TestRemoveAllMissingAndPlain(t *testing.T) {
	if err := RemoveAll(filepath.Join(t.TempDir(), "nope")); err != nil {
		t.Fatalf("a missing path is not an error: %v", err)
	}
	root := filepath.Join(t.TempDir(), "plain")
	mustWrite(t, filepath.Join(root, "a", "b"))
	if err := RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
}

// A directory on another device (a mount) is neither opened up nor emptied, and the final removal
// does not walk into it either: a parent that was unreachable until the walk opened it must not
// make the writable data behind the mount deletable.
func TestRemoveAllStopsAtAMountPoint(t *testing.T) {
	skipIfRoot(t)
	root := filepath.Join(t.TempDir(), "trashed")
	mustWrite(t, filepath.Join(root, "ro", "mounted", "data.txt")) // writable parent: removable if reached
	mustWrite(t, filepath.Join(root, "ro", "plain.txt"))
	mounted := filepath.Join(root, "ro", "mounted")
	lockDir(t, filepath.Join(root, "ro"), 0o000)

	prev := devOf
	devOf = func(fi os.FileInfo) uint64 {
		if fi.Name() == "mounted" {
			return 42
		}
		return prev(fi)
	}
	t.Cleanup(func() { devOf = prev })

	if err := RemoveAll(root); err == nil {
		t.Fatal("RemoveAll went through a mount point")
	}
	if _, err := os.Stat(filepath.Join(mounted, "data.txt")); err != nil {
		t.Fatalf("what lives behind the mount was removed: %v", err)
	}
}

func openParent(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

// With keep always true the checked removal removes what RemoveAllIn removes, read-only
// directories and links included, and asks before each unlink and rmdir.
func TestRemoveAllInCheckedRemovesLikeRemoveAllIn(t *testing.T) {
	skipIfRoot(t)
	parent := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	mustWrite(t, filepath.Join(outside, "keep.txt"))
	root := filepath.Join(parent, "trashed")
	mustWrite(t, filepath.Join(root, "ro", "deep", "f"))
	mustWrite(t, filepath.Join(root, "top.txt"))
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	lockDir(t, filepath.Join(root, "ro", "deep"), 0o000)
	lockDir(t, filepath.Join(root, "ro"), 0o555)
	asked := 0
	if err := RemoveAllInChecked(openParent(t, parent), "trashed", func() bool { asked++; return true }); err != nil {
		t.Fatalf("RemoveAllInChecked: %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("root still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep.txt")); err != nil {
		t.Fatalf("a file behind the link was removed: %v", err)
	}
	// 3 files and links + 3 directories on the pass that removes them, at least.
	if asked < 6 {
		t.Fatalf("keep asked %d times, want once per removal at least", asked)
	}
}

// The first false stops it: nothing is removed after it, and the answer is ErrStopped.
func TestRemoveAllInCheckedStopsAtTheFirstNo(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "tree")
	for _, f := range []string{"a", "b", "c", "d"} {
		mustWrite(t, filepath.Join(root, "sub", f))
	}
	asked := 0
	// Asked before tree, sub and the first file, which goes; the fourth answer is no.
	err := RemoveAllInChecked(openParent(t, parent), "tree", func() bool { asked++; return asked < 4 })
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("err = %v, want ErrStopped", err)
	}
	left := 0
	for _, f := range []string{"a", "b", "c", "d"} {
		if _, err := os.Lstat(filepath.Join(root, "sub", f)); err == nil {
			left++
		}
	}
	if left != 3 {
		t.Fatalf("%d files left, want the 3 not removed before the no", left)
	}
}

// A no before the read-only retry leaves the tree's modes alone.
func TestRemoveAllInCheckedStopsBeforeOpeningUp(t *testing.T) {
	skipIfRoot(t)
	parent := t.TempDir()
	ro := filepath.Join(parent, "tree", "ro")
	mustWrite(t, filepath.Join(ro, "f"))
	lockDir(t, ro, 0o555)
	// The first pass asks before unlinking tree, ro and f, and before rmdir of ro and tree; f
	// fails with EACCES. The sixth question is the retry's, before its first chmod.
	asked := 0
	err := RemoveAllInChecked(openParent(t, parent), "tree", func() bool { asked++; return asked <= 5 })
	if asked != 6 {
		t.Fatalf("keep asked %d times, want 6", asked)
	}
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("err = %v, want ErrStopped", err)
	}
	if fi, err := os.Stat(ro); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("the read-only directory was opened up: %v %v", fi.Mode().Perm(), err)
	}
}

// A directory swapped for a link to another directory just before it is opened is not
// emptied through the link, and one swapped for a FIFO does not hang the removal.
func TestRemoveAllInCheckedNeverOpensASwappedDirectory(t *testing.T) {
	for _, tc := range []struct {
		name string
		swap func(t *testing.T, at, moved string)
	}{
		{"link to a sibling", func(t *testing.T, at, moved string) {
			if err := os.Symlink(filepath.Base(moved), at); err != nil {
				t.Error(err)
			}
		}},
		{"fifo", func(t *testing.T, at, _ string) {
			if err := unix.Mkfifo(at, 0o644); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			tree := filepath.Join(parent, "tree")
			mustWrite(t, filepath.Join(tree, "d", "f"))
			moved := filepath.Join(tree, "moved")
			prev := beforeOpenDir
			t.Cleanup(func() { beforeOpenDir = prev })
			done := false
			// Runs on the removal's goroutine: a failed setup is reported with t.Error, not t.Fatal.
			beforeOpenDir = func(name string) {
				if name != "d" || done {
					return
				}
				done = true
				if err := os.Rename(filepath.Join(tree, "d"), moved); err != nil {
					t.Error(err)
					return
				}
				tc.swap(t, filepath.Join(tree, "d"), moved)
			}
			// The parent is the tree itself, so "moved" is not in the listing being removed.
			errc := make(chan error, 1)
			go func() { errc <- RemoveAllInChecked(openParent(t, tree), "d", func() bool { return true }) }()
			select {
			case <-errc:
			case <-time.After(10 * time.Second):
				t.Fatal("the removal hung on the swapped entry")
			}
			if _, err := os.Stat(filepath.Join(moved, "f")); err != nil {
				t.Fatalf("the directory behind the swap was emptied: %v", err)
			}
		})
	}
}

// After a directory's contents are gone only rmdir is tried: an entry that took its name
// meanwhile stays.
func TestRemoveAllInCheckedRemovesTheDirectoryOnlyAsADirectory(t *testing.T) {
	parent := t.TempDir()
	d := filepath.Join(parent, "d")
	mustWrite(t, filepath.Join(d, "f"))
	asked := 0
	err := RemoveAllInChecked(openParent(t, parent), "d", func() bool {
		// Before d, before f, then before d's rmdir: swap d for a file there.
		if asked++; asked == 3 {
			if err := os.Remove(d); err != nil {
				t.Fatal(err)
			}
			mustWrite(t, d)
		}
		return true
	})
	if err == nil {
		t.Fatal("a file that took the directory's name was reported removed")
	}
	if fi, serr := os.Lstat(d); serr != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the file that took the directory's name was removed: %v", serr)
	}
}

// Permission corners RemoveAllIn handles: an empty 0000 directory goes on the first pass, and a
// 0400 one with contents goes after the retry opens it up.
func TestRemoveAllInCheckedPermissionCornersMatchRemoveAllIn(t *testing.T) {
	skipIfRoot(t)
	for _, tc := range []struct {
		name  string
		mode  os.FileMode
		files bool
	}{
		{"empty 0000", 0o000, false},
		{"0400 with contents", 0o400, true},
		{"0300 with contents", 0o300, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			d := filepath.Join(parent, "tree", "d")
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.files {
				mustWrite(t, filepath.Join(d, "f"))
			}
			lockDir(t, d, tc.mode)
			if err := RemoveAllInChecked(openParent(t, parent), "tree", func() bool { return true }); err != nil {
				t.Fatalf("RemoveAllInChecked: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(parent, "tree")); !os.IsNotExist(err) {
				t.Fatalf("still there: %v", err)
			}
		})
	}
}

func TestRemoveAllInCheckedRefusesAnythingButAChildName(t *testing.T) {
	parent := t.TempDir()
	mustWrite(t, filepath.Join(parent, "a", "f"))
	for _, name := range []string{"", ".", "..", "a/f"} {
		if err := RemoveAllInChecked(openParent(t, parent), name, func() bool { return true }); !errors.Is(err, syscall.EINVAL) {
			t.Errorf("%q: err = %v, want EINVAL", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(parent, "a", "f")); err != nil {
		t.Fatalf("something was removed: %v", err)
	}
}

// Each chmod of the read-only retry is asked for: a no after the first leaves the rest of the
// tree's modes as they were.
func TestRemoveAllInCheckedAsksBeforeEachChmod(t *testing.T) {
	skipIfRoot(t)
	parent := t.TempDir()
	a := filepath.Join(parent, "tree", "a")
	b := filepath.Join(parent, "tree", "b")
	mustWrite(t, filepath.Join(a, "f"))
	mustWrite(t, filepath.Join(b, "g"))
	lockDir(t, a, 0o555)
	lockDir(t, b, 0o555)
	// The retry walks tree, a, b in that order: once a is opened up, the next question is b's.
	opened := func(p string) bool { fi, err := os.Stat(p); return err == nil && fi.Mode().Perm() != 0o555 }
	err := RemoveAllInChecked(openParent(t, parent), "tree", func() bool { return !opened(a) })
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("err = %v, want ErrStopped", err)
	}
	if !opened(a) {
		t.Fatal("the retry never ran; the test proves nothing")
	}
	if opened(b) {
		t.Fatal("a directory was opened up after keep said no")
	}
}

// The parent can lose read permission after it was opened: unlinking through it needs none.
func TestRemoveAllInCheckedNeedsNoReadOnTheParent(t *testing.T) {
	skipIfRoot(t)
	parent := t.TempDir()
	mustWrite(t, filepath.Join(parent, "d", "f"))
	root := openParent(t, parent)
	lockDir(t, parent, 0o300)
	if err := RemoveAllInChecked(root, "d", func() bool { return true }); err != nil {
		t.Fatalf("RemoveAllInChecked: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(parent, "d")); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
}

// Go's walk stops where the first unlink fails with anything but EISDIR, EPERM or EACCES (EROFS
// on a read-only mount): the directory is not opened.
func TestRemoveAllInCheckedStopsWhereTheFirstUnlinkSaysSo(t *testing.T) {
	parent := t.TempDir()
	mustWrite(t, filepath.Join(parent, "d", "f"))
	prevU, prevO := unlinkat, beforeOpenDir
	t.Cleanup(func() { unlinkat, beforeOpenDir = prevU, prevO })
	unlinkat = func(fd int, name string, flags int) error {
		if name == "d" && flags == 0 {
			return unix.EROFS
		}
		return prevU(fd, name, flags)
	}
	beforeOpenDir = func(name string) { t.Errorf("opened %s after EROFS", name) }
	if err := RemoveAllInChecked(openParent(t, parent), "d", func() bool { return true }); !errors.Is(err, unix.EROFS) {
		t.Fatalf("err = %v, want EROFS", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "d", "f")); err != nil {
		t.Fatalf("removed past EROFS: %v", err)
	}
}

// A listing that fails is not used, even for the names it did return.
func TestRemoveAllInCheckedDropsAFailedBatch(t *testing.T) {
	parent := t.TempDir()
	mustWrite(t, filepath.Join(parent, "d", "f"))
	prev := readdirnames
	t.Cleanup(func() { readdirnames = prev })
	readdirnames = func(f *os.File, n int) ([]string, error) {
		names, _ := prev(f, n)
		return names, unix.EIO
	}
	if err := RemoveAllInChecked(openParent(t, parent), "d", func() bool { return true }); !errors.Is(err, unix.EIO) {
		t.Fatalf("err = %v, want EIO", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "d", "f")); err != nil {
		t.Fatalf("a name from the failed batch was removed: %v", err)
	}
}
