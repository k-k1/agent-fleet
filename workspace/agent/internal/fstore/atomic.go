package fstore

import (
	"os"
	"path/filepath"
)

// WriteFileAtomic replaces dst with b in one rename, creating its directory (0700) when it is
// missing: a reader, a crash or a full disk leaves the old content or the new, never a cut file.
// The directory is not synced: after a power cut the last write may be missing, but not cut. A
// caller that also deletes dst needs its own lock, or a write under way brings the file back.
func WriteFileAtomic(dst string, b []byte, perm os.FileMode) error {
	return WriteFileAtomicChecked(dst, b, perm, nil)
}

// WriteFileAtomicChecked runs check after staging the replacement and, if the
// check succeeds, renames it immediately. It does not lock external writers.
func WriteFileAtomicChecked(dst string, b []byte, perm os.FileMode, check func() error) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".af-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	return os.Rename(tmp.Name(), dst)
}
