package secrets

import (
	"errors"
	"os"
	"testing"
)

func addGrafana(t *testing.T, label, url string) string {
	t.Helper()
	var id string
	if err := Update(func(d *Data) error {
		c, err := d.PutGrafanaConn(GrafanaCreds{OpsConnMeta: OpsConnMeta{Label: label}, URL: url, Token: "t"})
		id = c.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// A snapshot loaded before another writer added or removed a connection must not put the old
// list back when it saves a change to something else.
func TestSaveKeepsStoredOpsConnsForAStaleSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	addGrafana(t, "prod", "https://prod.example.test")
	stale, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	addGrafana(t, "stg", "https://stg.example.test")
	if err := Update(func(d *Data) error {
		_, err := d.PutCloudWatchConn(CloudWatchConn{AWSProfileRef: AWSProfileRef{Profile: "p"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stale.Claude = "x"
	if err := stale.Save(); err != nil {
		t.Fatal(err)
	}
	got, _ := Load()
	if g := got.GrafanaConns(); len(g) != 2 || g[1].Label != "stg" {
		t.Fatalf("grafana after a stale Save = %+v", g)
	}
	if cw := got.CloudWatchConns(); len(cw) != 1 {
		t.Fatalf("cloudwatch after a stale Save = %+v", cw)
	}
	if got.Claude != "x" {
		t.Fatal("the stale snapshot's own change was lost")
	}
}

// A caller that changed one tool's connections wins for that tool and still adopts the other
// tools' stored lists.
func TestSaveOfOneToolKeepsTheOthersStored(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	id := addGrafana(t, "prod", "https://prod.example.test")
	stale, _ := Load()
	if err := Update(func(d *Data) error {
		_, err := d.PutAWSConn(AWSConn{AWSProfileRef: AWSProfileRef{Profile: "p"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !stale.RemoveGrafanaConn(id) {
		t.Fatal("remove")
	}
	if err := stale.Save(); err != nil {
		t.Fatal(err)
	}
	got, _ := Load()
	if len(got.GrafanaConns()) != 0 {
		t.Fatalf("own removal lost: %+v", got.GrafanaConns())
	}
	if len(got.AWSConns()) != 1 {
		t.Fatalf("AWS added meanwhile was dropped: %+v", got.AWSConns())
	}
}

// A Save that fails after adopting the stored list keeps the baseline with it: a retry after a
// connection was removed must not read the adopted one as the caller's edit.
func TestSaveRetryAfterFailedWriteDoesNotResurrectOpsConn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stale, _ := Load()
	id := addGrafana(t, "", "https://prod.example.test")
	prev := writeTemp
	writeTemp = func(*os.File, []byte) (int, error) { return 0, errors.New("disk full") }
	err := stale.Save()
	writeTemp = prev
	if err == nil {
		t.Fatal("Save should have failed")
	}
	if err := Update(func(d *Data) error { d.RemoveGrafanaConn(id); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := stale.Save(); err != nil {
		t.Fatal(err)
	}
	if got, _ := Load(); len(got.GrafanaConns()) != 0 {
		t.Fatalf("removed connection came back: %+v", got.GrafanaConns())
	}
}

// A Data that never came from Load keeps the stored connections unless it sets some.
func TestSaveOfAnUnloadedDataKeepsOpsConns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	addGrafana(t, "", "https://prod.example.test")
	d := &Data{Git: map[string]GitEntry{}, Claude: "x"}
	if err := d.Save(); err != nil {
		t.Fatal(err)
	}
	if got, _ := Load(); len(got.GrafanaConns()) != 1 {
		t.Fatalf("lost: %+v", got.GrafanaConns())
	}
}

// Zabbix connections ride the same per-tool baseline: a stale snapshot that changed something
// else keeps a Zabbix connection another writer added, and its password with it.
func TestSaveKeepsStoredZabbixConnsForAStaleSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	stale, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := Update(func(d *Data) error {
		_, err := d.PutZabbixConn(ZabbixConn{URL: "https://zabbix.example.test", User: "ro", Password: "pw"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stale.Claude = "x"
	if err := stale.Save(); err != nil {
		t.Fatal(err)
	}
	got, _ := Load()
	z := got.ZabbixConns()
	if len(z) != 1 || z[0].Password != "pw" || z[0].ID == "" {
		t.Fatalf("zabbix after a stale Save = %+v", z)
	}
}
