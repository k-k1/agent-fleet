package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A store written before CustomAPI existed reads as no connection, and one carrying it reads back
// under its JSON name. The store is a fixed plaintext file, so a changed tag fails here.
func TestCustomAPIConnStoredShape(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	write := func(body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(Path()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(Path(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"opencode":{"MY_KEY":"v"}}`)
	d, err := Load()
	if err != nil || d.CustomAPI != nil {
		t.Fatalf("older store: err=%v custom=%+v", err, d.CustomAPI)
	}
	write(`{"customApi":{"provider":"mine","url":"http://10.0.0.5:8080/v1","apiKey":"k"}}`)
	d, err = Load()
	if err != nil || d.CustomAPI == nil || *d.CustomAPI != (CustomAPIConn{Provider: "mine", URL: "http://10.0.0.5:8080/v1", APIKey: "k"}) {
		t.Fatalf("stored store: err=%v custom=%+v", err, d.CustomAPI)
	}
	if err := Update(func(d *Data) error { d.Claude = "y"; return nil }); err != nil {
		t.Fatal(err)
	}
	if d, _ = Load(); d.CustomAPI == nil || d.CustomAPI.URL == "" {
		t.Fatal("an unrelated update dropped the connection")
	}
}

// A snapshot loaded before the connection was written must not put the old state back on Save,
// and a snapshot that changed the connection itself wins.
func TestSaveKeepsStoredCustomAPIForAStaleSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stale, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := Update(func(d *Data) error {
		d.CustomAPI = &CustomAPIConn{Provider: "mine", URL: "https://a.example.test"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stale.Grafana = &GrafanaCreds{URL: "https://g.example.test", Token: "t"}
	if err := stale.Save(); err != nil {
		t.Fatal(err)
	}
	got, _ := Load()
	if got.CustomAPI == nil || got.CustomAPI.URL != "https://a.example.test" || got.Grafana == nil {
		t.Fatalf("after stale Save: custom=%+v grafana=%+v", got.CustomAPI, got.Grafana)
	}
	got.CustomAPI = &CustomAPIConn{Provider: "mine", URL: "https://b.example.test"}
	if err := got.Save(); err != nil {
		t.Fatal(err)
	}
	if again, _ := Load(); again.CustomAPI == nil || again.CustomAPI.URL != "https://b.example.test" {
		t.Fatalf("own change lost: %+v", again.CustomAPI)
	}
}

// A Save that fails must not leave the baseline behind the adopted connection: a retry after the
// connection was deleted would read the adopted one as the caller's own edit and bring it back.
func TestSaveRetryAfterFailedWriteDoesNotResurrectCustomAPI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Update(func(d *Data) error {
		d.CustomAPI = &CustomAPIConn{Provider: "mine", URL: "https://a.example.test"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stale, _ := Load()
	if err := Update(func(d *Data) error {
		d.CustomAPI = &CustomAPIConn{Provider: "mine", URL: "https://b.example.test"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	prev := writeTemp
	writeTemp = func(*os.File, []byte) (int, error) { return 0, errors.New("disk full") }
	err := stale.Save()
	writeTemp = prev
	if err == nil {
		t.Fatal("Save should have failed")
	}
	if err := Update(func(d *Data) error { d.CustomAPI = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := stale.Save(); err != nil {
		t.Fatal(err)
	}
	if got, _ := Load(); got.CustomAPI != nil {
		t.Fatalf("deleted connection came back: %+v", got.CustomAPI)
	}
}

// A Data that never came from Load keeps the stored connection unless it sets one.
func TestSaveOfAnUnloadedDataKeepsCustomAPI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := Update(func(d *Data) error {
		d.CustomAPI = &CustomAPIConn{Provider: "mine", URL: "https://a.example.test"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d := &Data{Git: map[string]GitEntry{}, Grafana: &GrafanaCreds{URL: "https://g.example.test", Token: "t"}}
	if err := d.Save(); err != nil {
		t.Fatal(err)
	}
	if got, _ := Load(); got.CustomAPI == nil || got.CustomAPI.URL != "https://a.example.test" {
		t.Fatalf("lost: %+v", got.CustomAPI)
	}
}

// A Save that fails after adopting the stored MCP sign-ins must keep the baseline with them: a
// retry after the sign-in was removed would read the adopted one as the caller's edit.
func TestSaveRetryAfterFailedWriteDoesNotResurrectMCPOAuth(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stale, _ := Load() // no sign-ins yet
	if err := Update(func(d *Data) error {
		d.MCPOAuth = []MCPOAuthGrant{{ServerID: "t-a", SignInID: "g1"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	prev := writeTemp
	writeTemp = func(*os.File, []byte) (int, error) { return 0, errors.New("disk full") }
	err := stale.Save()
	writeTemp = prev
	if err == nil {
		t.Fatal("Save should have failed")
	}
	if err := Update(func(d *Data) error { d.MCPOAuth = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := stale.Save(); err != nil {
		t.Fatal(err)
	}
	if got, _ := Load(); len(got.MCPOAuth) != 0 {
		t.Fatalf("removed sign-in came back: %+v", got.MCPOAuth)
	}
}
