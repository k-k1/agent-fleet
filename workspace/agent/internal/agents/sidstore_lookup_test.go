package agents

import (
	"os"
	"testing"
)

func TestSidStoreLookupTellsNoneFromUnreadable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := NewSidStore("lookup-sid")
	if v, err := s.Lookup("slot"); v != "" || err != nil {
		t.Fatalf("none = %q, %v", v, err)
	}
	s.Write("slot", " id\n")
	if v, err := s.Lookup("slot"); v != "id" || err != nil {
		t.Fatalf("stored = %q, %v", v, err)
	}
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	if err := os.Chmod(s.Path("slot"), 0); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Lookup("slot"); v != "" || err == nil {
		t.Fatalf("unreadable = %q, %v; want an error", v, err)
	}
}
