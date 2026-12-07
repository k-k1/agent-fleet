package secrets

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writePlainStore(t *testing.T, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(Path()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A store written before #5778 holds one connection per tool and no id: it lists as that one
// connection under PrimaryOpsConnID, without a reconnect.
func TestOpsConnsReadAStoreWithOneConnection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	writePlainStore(t, `{"grafana":{"url":"https://g.example.test","token":"t"},`+
		`"cloudwatch":{"profile":"prod"},"aws":{"profile":"prod","write":true}}`)
	d, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	g := d.GrafanaConns()
	if len(g) != 1 || g[0].ID != PrimaryOpsConnID || g[0].URL != "https://g.example.test" || g[0].Token != "t" {
		t.Fatalf("grafana = %+v", g)
	}
	if cw := d.CloudWatchConns(); len(cw) != 1 || cw[0].ID != PrimaryOpsConnID || cw[0].Profile != "prod" {
		t.Fatalf("cloudwatch = %+v", cw)
	}
	if a := d.AWSConns(); len(a) != 1 || a[0].ID != PrimaryOpsConnID || !a[0].Write {
		t.Fatalf("aws = %+v", a)
	}
	if d.Grafana.ID != "" {
		t.Fatal("listing wrote the effective id into the stored connection")
	}
	empty := &Data{}
	if len(empty.GrafanaConns()) != 0 || len(empty.CloudWatchConns()) != 0 || len(empty.AWSConns()) != 0 {
		t.Fatal("a store with no connection lists one")
	}
}

func TestPutAndRemoveOpsConns(t *testing.T) {
	d := &Data{}
	prod, err := d.PutGrafanaConn(GrafanaCreds{OpsConnMeta: OpsConnMeta{Label: " Prod "}, URL: "https://p", Token: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if prod.Label != "prod" || !ValidOpsConnID(prod.ID) || prod.ID == PrimaryOpsConnID {
		t.Fatalf("first put = %+v", prod)
	}
	if d.Grafana == nil || d.Grafana.ID != prod.ID || d.GrafanaMore != nil {
		t.Fatalf("the first connection must land in the field older releases read: %+v / %+v", d.Grafana, d.GrafanaMore)
	}
	stg, err := d.PutGrafanaConn(GrafanaCreds{OpsConnMeta: OpsConnMeta{Label: "stg"}, URL: "https://s", Token: "b"})
	if err != nil || stg.ID == prod.ID || len(d.GrafanaMore) != 1 || d.GrafanaMore[0].ID != stg.ID {
		t.Fatalf("second put = %+v, %v; more = %+v", stg, err, d.GrafanaMore)
	}

	if _, err := d.PutGrafanaConn(GrafanaCreds{OpsConnMeta: OpsConnMeta{Label: "PROD"}}); !errors.Is(err, ErrOpsLabelTaken) {
		t.Fatalf("a label another connection holds: %v", err)
	}
	if _, err := d.PutGrafanaConn(GrafanaCreds{OpsConnMeta: OpsConnMeta{Label: "a b"}}); !errors.Is(err, ErrOpsLabelInvalid) {
		t.Fatalf("an invalid label: %v", err)
	}
	if _, err := d.PutGrafanaConn(GrafanaCreds{OpsConnMeta: OpsConnMeta{ID: "nope"}}); !errors.Is(err, ErrOpsConnNotFound) {
		t.Fatalf("an unknown id: %v", err)
	}
	if n := len(d.GrafanaConns()); n != 2 {
		t.Fatalf("a refused put changed the list: %d connections", n)
	}

	// Replacing by id keeps the connection's place and may keep its own label.
	if _, err := d.PutGrafanaConn(GrafanaCreds{OpsConnMeta: OpsConnMeta{ID: stg.ID, Label: "stg"}, URL: "https://s2", Token: "c"}); err != nil {
		t.Fatal(err)
	}
	if got := d.GrafanaConns(); len(got) != 2 || got[0].ID != prod.ID || got[1].URL != "https://s2" {
		t.Fatalf("after replace: %+v", got)
	}

	if d.RemoveGrafanaConn("nope") {
		t.Fatal("removed an id nobody has")
	}
	if !d.RemoveGrafanaConn(prod.ID) {
		t.Fatal("did not remove the first connection")
	}
	if d.Grafana == nil || d.Grafana.ID != stg.ID || d.GrafanaMore != nil {
		t.Fatalf("the next connection must move up into the first field: %+v / %+v", d.Grafana, d.GrafanaMore)
	}
	if !d.RemoveGrafanaConn(stg.ID) || d.Grafana != nil || d.GrafanaMore != nil {
		t.Fatalf("after removing the last: %+v / %+v", d.Grafana, d.GrafanaMore)
	}
}

// The connection stored before #5778 answers to PrimaryOpsConnID until it has an id of its own,
// so a reference to it can replace and remove it.
func TestLegacyOpsConnAnswersToPrimaryID(t *testing.T) {
	d := &Data{CloudWatch: &CloudWatchConn{AWSProfileRef: AWSProfileRef{Profile: "prod"}}}
	if _, err := d.PutCloudWatchConn(CloudWatchConn{AWSProfileRef: AWSProfileRef{Profile: "stg"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PutCloudWatchConn(CloudWatchConn{OpsConnMeta: OpsConnMeta{ID: PrimaryOpsConnID}, AWSProfileRef: AWSProfileRef{Profile: "prod2"}}); err != nil {
		t.Fatal(err)
	}
	if got := d.CloudWatchConns(); len(got) != 2 || got[0].Profile != "prod2" || got[1].Profile != "stg" {
		t.Fatalf("after replace: %+v", got)
	}
	if !d.RemoveCloudWatchConn(PrimaryOpsConnID) || d.CloudWatch == nil || d.CloudWatch.Profile != "stg" {
		t.Fatalf("after remove: %+v / %+v", d.CloudWatch, d.CloudWatchMore)
	}
	a := &Data{AWS: &AWSConn{AWSProfileRef: AWSProfileRef{Profile: "prod"}}}
	if !a.RemoveAWSConn(PrimaryOpsConnID) || a.AWS != nil {
		t.Fatalf("aws after remove: %+v", a.AWS)
	}
}

// A store holding several connections still opens in an Agent that knows only one: it reads the
// first connection where it always did, and an array where it expects an object would fail the
// whole store.
func TestSeveralOpsConnsStayReadableByOneConnectionReleases(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	if err := Update(func(d *Data) error {
		for _, l := range []string{"prod", "stg"} {
			if _, err := d.PutGrafanaConn(GrafanaCreds{OpsConnMeta: OpsConnMeta{Label: l}, URL: "https://" + l, Token: l}); err != nil {
				return err
			}
			if _, err := d.PutCloudWatchConn(CloudWatchConn{OpsConnMeta: OpsConnMeta{Label: l}, AWSProfileRef: AWSProfileRef{Profile: l}}); err != nil {
				return err
			}
			if _, err := d.PutAWSConn(AWSConn{OpsConnMeta: OpsConnMeta{Label: l}, AWSProfileRef: AWSProfileRef{Profile: l}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(Path())
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Grafana *struct {
			URL   string `json:"url"`
			Token string `json:"token"`
		} `json:"grafana"`
		CloudWatch *struct {
			Profile string `json:"profile"`
		} `json:"cloudwatch"`
		AWS *struct {
			Profile string `json:"profile"`
		} `json:"aws"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatalf("a one-connection release cannot read the store: %v", err)
	}
	if old.Grafana == nil || old.Grafana.URL != "https://prod" || old.CloudWatch == nil || old.CloudWatch.Profile != "prod" ||
		old.AWS == nil || old.AWS.Profile != "prod" {
		t.Fatalf("a one-connection release reads %+v", old)
	}
	d, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for name, n := range map[string]int{"grafana": len(d.GrafanaConns()), "cloudwatch": len(d.CloudWatchConns()), "aws": len(d.AWSConns())} {
		if n != 2 {
			t.Errorf("%s: %d connections after a round trip, want 2", name, n)
		}
	}
	if g := d.GrafanaConns(); g[1].Label != "stg" || g[1].Token != "stg" {
		t.Errorf("second grafana after a round trip: %+v", g[1])
	}
}

func TestNormalizeOpsLabel(t *testing.T) {
	for in, want := range map[string]string{"": "", " Prod ": "prod", "eu-west-1": "eu-west-1", "a": "a"} {
		if got, err := NormalizeOpsLabel(in); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"-a", "a-", "a_b", "a.b", "prod/stg", "abcdefghijklmnopqrstuvwxy"} {
		if got, err := NormalizeOpsLabel(in); err == nil {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
}

// A replace that takes another connection's label is refused like an add, and removing a
// connection from the middle or the front of three keeps the others in order.
func TestOpsConnsReplaceLabelAndRemoveOfThree(t *testing.T) {
	d := &Data{}
	var ids []string
	for _, l := range []string{"prod", "stg", "dev"} {
		c, err := d.PutAWSConn(AWSConn{OpsConnMeta: OpsConnMeta{Label: l}, AWSProfileRef: AWSProfileRef{Profile: l}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
	}
	if _, err := d.PutAWSConn(AWSConn{OpsConnMeta: OpsConnMeta{ID: ids[1], Label: "PROD"}}); !errors.Is(err, ErrOpsLabelTaken) {
		t.Fatalf("replace onto another connection's label: %v", err)
	}
	if got := d.AWSConns(); got[1].Label != "stg" || got[1].Profile != "stg" {
		t.Fatalf("a refused replace changed the connection: %+v", got[1])
	}

	if !d.RemoveAWSConn(ids[1]) {
		t.Fatal("did not remove the middle connection")
	}
	if got := d.AWSConns(); len(got) != 2 || got[0].ID != ids[0] || got[1].ID != ids[2] || d.AWS.ID != ids[0] || len(d.AWSMore) != 1 {
		t.Fatalf("after removing the middle: %+v", got)
	}

	if _, err := d.PutAWSConn(AWSConn{OpsConnMeta: OpsConnMeta{Label: "qa"}, AWSProfileRef: AWSProfileRef{Profile: "qa"}}); err != nil {
		t.Fatal(err)
	}
	if !d.RemoveAWSConn(ids[0]) {
		t.Fatal("did not remove the first connection")
	}
	got := d.AWSConns()
	if len(got) != 2 || d.AWS.ID != ids[2] || len(d.AWSMore) != 1 || d.AWSMore[0].Label != "qa" || got[1].Label != "qa" {
		t.Fatalf("after removing the first of three: first=%+v more=%+v", d.AWS, d.AWSMore)
	}

	// The list is a copy: changing it changes nothing stored.
	got[0].Profile, got[1].Profile = "changed", "changed"
	if d.AWS.Profile != "dev" || d.AWSMore[0].Profile != "qa" {
		t.Fatalf("the listed copy aliases the store: %+v / %+v", d.AWS, d.AWSMore)
	}
}

func TestValidOpsConnID(t *testing.T) {
	for _, id := range []string{"default", "0a1b2c3d", "a-b", "a", strings.Repeat("a", 32)} {
		if !ValidOpsConnID(id) {
			t.Errorf("%q refused", id)
		}
	}
	for _, id := range []string{"", "-a", "A", "a/b", "../x", "a.b", strings.Repeat("a", 33)} {
		if ValidOpsConnID(id) {
			t.Errorf("%q accepted", id)
		}
	}
}
