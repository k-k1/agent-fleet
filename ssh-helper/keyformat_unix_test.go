//go:build !windows

package main

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// A umask that clears the owner's read bit must not turn the converted key into a file its owner
// cannot read: the temporary file is created narrower than 0600 by such a umask, and the switch
// would then replace a readable key with an unreadable one.
func TestKeyFormatUmaskCannotMakeTheNewKeyUnreadable(t *testing.T) {
	s, d, priv, warns := keyFixture(t)
	writeLegacyKey(t, s, d, priv)
	// The lock file exists already, as it does on a machine that has logged in before.
	release, err := s.lockOrigin(s.originDir(d.Origin), time.Second, true)
	if err != nil {
		t.Fatal(err)
	}
	release()
	old := syscall.Umask(0o400)
	t.Cleanup(func() { syscall.Umask(old) })

	if got, err := s.loadKey(d); err != nil || !got.Equal(priv) {
		t.Fatalf("first load: %v", err)
	}
	fi, err := os.Stat(keyPath(s, d))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want -rw-------", fi.Mode().Perm())
	}
	if !isOpenSSHKey(readKey(t, s, d)) {
		t.Fatal("not converted")
	}
	if got, err := s.loadKey(d); err != nil || !got.Equal(priv) {
		t.Fatalf("second load: %v", err)
	}
	if len(warns.list()) != 0 {
		t.Fatalf("warnings: %v", warns.list())
	}
}
