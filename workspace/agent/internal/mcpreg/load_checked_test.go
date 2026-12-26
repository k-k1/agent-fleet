package mcpreg

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadCheckedTellsUnreadableFromEmpty(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, err := LoadChecked(); err != nil {
		t.Fatalf("no files: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(tenantCachePath()), 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(tenantCachePath(), `{"fetchedAt":1,"servers":[{"id":"t1","name":"calendar","transport":"http","url":"https://mcp.example.com/","enabled":true}]}`)
	put(optOutPath(), `{"ids":["t1"]}`)
	reg, err := LoadChecked()
	if err != nil || defIn(reg, "t1").Origin != OriginTenant || defIn(reg, "t1").Enabled {
		t.Fatalf("%+v %v", reg, err)
	}
	for _, p := range []string{tenantCachePath(), optOutPath()} {
		whole, _ := os.ReadFile(p)
		put(p, "{")
		if _, err := LoadChecked(); err == nil {
			t.Errorf("%s is damaged and reads as empty", filepath.Base(p))
		}
		if _, err := Load(); err != nil {
			t.Errorf("the Console's list fails with it: %v", err)
		}
		put(p, string(whole))
	}
}
