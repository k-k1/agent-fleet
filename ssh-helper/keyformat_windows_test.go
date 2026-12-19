//go:build windows

package main

import (
	"bytes"
	"os"
	"syscall"
	"testing"
)

// What the POSIX-semantics replace refuses must leave the old file untouched and be reported: a
// reader that opened the key without FILE_SHARE_DELETE (os.Open does not grant it, and a tool
// that reads the key may not either), and a read-only key file.
func TestKeyFormatWindowsReplaceRefusalsLeaveTheOldFile(t *testing.T) {
	t.Run("a reader without FILE_SHARE_DELETE", func(t *testing.T) {
		s, d, priv, warns := keyFixture(t)
		old := writeLegacyKey(t, s, d, priv)
		f, err := os.Open(keyPath(s, d))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		got, err := s.loadKey(d)
		if err != nil || !got.Equal(priv) {
			t.Fatalf("the key must still load: %v", err)
		}
		if !bytes.Equal(readKey(t, s, d), old) || len(leftovers(t, s, d)) != 0 || len(warns.list()) != 1 {
			t.Fatalf("file changed %v, leftovers %v, warnings %v", !bytes.Equal(readKey(t, s, d), old), leftovers(t, s, d), warns.list())
		}
		// Once the reader is gone the next command converts it.
		f.Close()
		if _, err := s.loadKey(d); err != nil || !isOpenSSHKey(readKey(t, s, d)) {
			t.Fatalf("not converted after the reader closed: %v", err)
		}
	})
	t.Run("a read-only key file", func(t *testing.T) {
		s, d, priv, warns := keyFixture(t)
		old := writeLegacyKey(t, s, d, priv)
		p, _ := syscall.UTF16PtrFromString(keyPath(s, d))
		if err := syscall.SetFileAttributes(p, syscall.FILE_ATTRIBUTE_READONLY); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.SetFileAttributes(p, syscall.FILE_ATTRIBUTE_NORMAL) })
		if got, err := s.loadKey(d); err != nil || !got.Equal(priv) {
			t.Fatalf("the key must still load: %v", err)
		}
		if !bytes.Equal(readKey(t, s, d), old) || len(leftovers(t, s, d)) != 0 || len(warns.list()) != 1 {
			t.Fatalf("file changed %v, leftovers %v, warnings %v", !bytes.Equal(readKey(t, s, d), old), leftovers(t, s, d), warns.list())
		}
	})
}
