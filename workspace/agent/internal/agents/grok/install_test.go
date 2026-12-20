package grok

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallBinaryChecksDigestAndVersionBeforeReplacing(t *testing.T) {
	dir := t.TempDir()
	stage := filepath.Join(dir, "stage")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(dir, "grok")
	if err := os.WriteFile(local, []byte("current"), 0o755); err != nil {
		t.Fatal(err)
	}
	candidate := []byte("#!/bin/sh\nprintf '%s\\n' 'grok 2.0.21 (abcdefgh, public 1.0.112) [unified]'\n")
	fetch := func(dst string) error { return os.WriteFile(dst, candidate, 0o600) }
	digest := fmt.Sprintf("%x", sha256.Sum256(candidate))
	for _, check := range []struct{ version, digest string }{
		{"2.0.21", strings.Repeat("0", 64)},
		{"2.0.20", digest},
	} {
		if err := installBinary(stage, local, check.version, check.digest, fetch); err == nil {
			t.Fatal("an unverified candidate replaced the installed CLI")
		}
		if data, err := os.ReadFile(local); err != nil || string(data) != "current" {
			t.Fatalf("installed binary changed on failure: %q, %v", data, err)
		}
	}
	if err := installBinary(stage, local, "2.0.21", digest, fetch); err != nil {
		t.Fatal(err)
	}
	if version := installedVersion(local); version != "2.0.21" {
		t.Fatalf("installed version = %q", version)
	}
	for _, other := range []string{"agent", "gork", "agent-host", "cursor-agent"} {
		if _, err := os.Lstat(filepath.Join(dir, other)); !os.IsNotExist(err) {
			t.Fatalf("install created or touched %q", other)
		}
	}
}

func TestPinnedBinaryChecksBytesWithoutExecuting(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "grok")
	marker := filepath.Join(dir, "ran")
	// An executable can report the pinned version regardless of its contents.
	data := []byte("#!/bin/sh\ntouch \"$(dirname \"$0\")/ran\"\nprintf '%s\\n' 'grok 2.0.21 (abcdefgh, public 1.0.112) [unified]'\n")
	if err := os.WriteFile(binary, data, 0o700); err != nil {
		t.Fatal(err)
	}
	if isPinnedBinary(binary, strings.Repeat("0", 64)) {
		t.Fatal("accepted an executable with the wrong digest")
	}
	if !isPinnedBinary(binary, fmt.Sprintf("%x", sha256.Sum256(data))) {
		t.Fatal("rejected an executable with the pinned digest")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("checking the binary ran it: %v", err)
	}
}
