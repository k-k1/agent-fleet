package keepsignins

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// Run is `workspace-agent keep-sign-ins`, which the entrypoint runs before any agent CLI. It
// exits 1 when something was left undone; the next start does it again.
func Run([]string) {
	log.SetFlags(0)
	log.SetPrefix("[entrypoint] keep: ")
	keep := os.Getenv("AF_WS_KEEP")
	if keep == "" {
		return
	}
	if err := Sync(paths.HomeDir(), keep); err != nil {
		log.Fatal(err)
	}
}

// homeState is homeStatePath. Pending are the units a restore has not finished: until it has,
// their copies must not be overwritten from a home that lacks them.
type homeState struct {
	ID      string   `json:"id"`
	Pending []string `json:"pending,omitempty"`
}

// Sync brings the copies on keep and the sign-ins in home together. Which side is right depends
// on whose home this is:
//
//   - The ids match: the home is the member's own, and it wins, deletions included. Otherwise a
//     login the member signed out of would come back.
//   - They do not (a home built new, or from the golden snapshot, which carries the id of the
//     home it was taken from): what the copies have and the home lacks is restored.
//   - keep has no id: the home gets a new one, never the one it came with: two members' homes
//     from one golden snapshot would share it, and a later home from the same snapshot would
//     pass for the member's own. Normally nothing was ever copied. If copies are there without
//     their id, whose home this is cannot be told, and they are restored rather than deleted.
//
// Units are independent: one that fails is reported and does not hold up the others.
func Sync(home, keep string) error {
	copies := filepath.Join(keep, keepDir)
	idPath := filepath.Join(copies, keepIDName)
	b, err := os.ReadFile(idPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	id := strings.TrimSpace(string(b))
	st := readHomeState(home)
	if id == "" || st.ID != id {
		restore, adopt := true, id == ""
		if adopt {
			left, err := regularFiles(copies)
			if err != nil {
				return err
			}
			id, restore = newID(), len(left) > 0
		}
		st = homeState{ID: id}
		if restore {
			for _, u := range units {
				st.Pending = append(st.Pending, u.name)
			}
		}
		// The ids go before the first copy, so a run cut short is finished by the next one as an
		// ordinary start instead of being taken for a new home.
		if err := writeHomeState(home, st); err != nil {
			return err
		}
		if adopt {
			if err := fstore.WriteFileAtomic(idPath, []byte(id+"\n"), 0o600); err != nil {
				return err
			}
		}
	}

	var errs []error
	var pending []string
	for _, u := range units {
		if slices.Contains(st.Pending, u.name) {
			if err := u.restore(home, copies); err != nil {
				errs = append(errs, fmt.Errorf("the %s sign-in was not restored: %w", u.name, err))
				pending = append(pending, u.name)
			}
			continue
		}
		if err := u.save(home, copies); err != nil {
			errs = append(errs, fmt.Errorf("the %s sign-in was not copied: %w", u.name, err))
		}
	}
	if len(pending) != len(st.Pending) {
		st.Pending = pending
		errs = append(errs, writeHomeState(home, st))
	}
	return errors.Join(errs...)
}

// readHomeState answers the zero value for a file that is missing or unreadable: such a home is
// treated as a new one, which restores and deletes nothing.
func readHomeState(home string) homeState {
	var st homeState
	b, err := os.ReadFile(filepath.Join(home, homeStatePath))
	if err != nil || json.Unmarshal(b, &st) != nil {
		return homeState{}
	}
	return st
}

func writeHomeState(home string, st homeState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return fstore.WriteFileAtomic(filepath.Join(home, homeStatePath), append(b, '\n'), 0o600)
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// save makes the copy equal to the home. What cannot be read leaves the copy as it was.
func (u unit) save(home, copies string) error {
	if u.db != nil {
		dst := filepath.Join(copies, u.db.path)
		b, err := u.db.extract(filepath.Join(home, u.db.path))
		if err != nil {
			return err
		}
		if b == nil {
			return removeFile(dst)
		}
		return writeChanged(dst, b, 0o600)
	}
	for _, p := range u.paths() {
		if err := mirror(filepath.Join(home, p), filepath.Join(copies, p)); err != nil {
			return err
		}
	}
	return nil
}

// restore puts the copy into a home that is not signed in. A home that is keeps its own login:
// the member signed in there after the copy was made.
//
// All of the copy is read before the home is touched, and a write that fails takes back the ones
// before it: a CLI may run before the next start, and half a login it has changed since could not
// be told from one of the member's own.
func (u unit) restore(home, copies string) error {
	own, err := u.ownLogin(home, copies)
	if err != nil || own {
		return err
	}
	if u.db != nil {
		done, err := u.db.restore(filepath.Join(copies, u.db.path), filepath.Join(home, u.db.path))
		if done {
			log.Printf("the %s sign-in was restored", u.name)
		}
		return err
	}
	var files []file
	for _, p := range u.paths() {
		names, err := regularFiles(filepath.Join(copies, p))
		if err != nil {
			return err
		}
		for _, f := range names {
			c, err := readFile(filepath.Join(copies, p, f))
			if err != nil {
				return err
			}
			c.path = filepath.Join(home, p, f)
			files = append(files, c)
		}
	}
	var undo []func() error
	for _, c := range files {
		old, err := readFile(c.path)
		if err == nil {
			undo = append(undo, func() error { return writeChanged(old.path, old.content, old.perm) })
		} else if missing(err) {
			undo = append(undo, func() error { return removeFile(c.path) })
		}
		if err := writeChanged(c.path, c.content, c.perm); err != nil {
			errs := []error{err}
			for _, f := range undo {
				errs = append(errs, f())
			}
			return errors.Join(errs...)
		}
	}
	if len(files) > 0 {
		log.Printf("the %s sign-in was restored", u.name)
	}
	return nil
}

type file struct {
	path    string
	content []byte
	perm    os.FileMode
}

func readFile(p string) (file, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return file{}, err
	}
	if !fi.Mode().IsRegular() {
		return file{}, fmt.Errorf("%s is not a file", p)
	}
	b, err := os.ReadFile(p)
	return file{p, b, fi.Mode().Perm()}, err
}

// regularFiles lists the regular files at p, relative to it: "." when p is a file itself,
// nothing when it does not exist. p may be reached through a link, but a link inside a
// directory is passed over, and so is anything that is not a plain file (opening a pipe would
// wait for ever).
func regularFiles(p string) ([]string, error) {
	real, err := filepath.EvalSymlinks(p)
	if missing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	err = filepath.WalkDir(real, func(q string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(real, q)
		out = append(out, rel)
		return err
	})
	return out, err
}

// missing reports that a path does not exist, a file in the place of one of its directories
// included.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// mirror makes dst hold the regular files of src and no others.
func mirror(src, dst string) error {
	want, err := regularFiles(src)
	if err != nil {
		return err
	}
	for _, f := range want {
		if err := copyFile(filepath.Join(src, f), filepath.Join(dst, f)); err != nil {
			return err
		}
	}
	have, err := regularFiles(dst)
	if err != nil {
		return err
	}
	for _, f := range have {
		if !slices.Contains(want, f) {
			if err := removeFile(filepath.Join(dst, f)); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	f, err := readFile(src)
	if err != nil {
		return err
	}
	return writeChanged(dst, f.content, f.perm)
}

// writeChanged leaves an equal file alone: a start normally changes nothing, and the keep volume
// is a file system every workspace shares.
func writeChanged(dst string, b []byte, perm os.FileMode) error {
	if fi, err := os.Lstat(dst); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm() == perm {
		if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, b) {
			return nil
		}
	}
	return fstore.WriteFileAtomic(dst, b, perm)
}

func removeFile(p string) error {
	if err := os.Remove(p); err != nil && !missing(err) {
		return err
	}
	return nil
}
