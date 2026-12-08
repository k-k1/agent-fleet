package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// seedTwoOpsConns stores two connections for each of Grafana, CloudWatch and AWS, the way a
// later release with several connections per tool (#5778) leaves the store.
func seedTwoOpsConns(t *testing.T) {
	t.Helper()
	if err := secrets.Update(func(d *secrets.Data) error {
		for _, l := range []string{"prod", "stg"} {
			if _, err := d.PutGrafanaConn(secrets.GrafanaCreds{OpsConnMeta: secrets.OpsConnMeta{Label: l}, URL: "https://" + l, Token: l}); err != nil {
				return err
			}
			if _, err := d.PutCloudWatchConn(secrets.CloudWatchConn{OpsConnMeta: secrets.OpsConnMeta{Label: l}, AWSProfileRef: secrets.AWSProfileRef{Profile: l}}); err != nil {
				return err
			}
			if _, err := d.PutAWSConn(secrets.AWSConn{OpsConnMeta: secrets.OpsConnMeta{Label: l}, AWSProfileRef: secrets.AWSProfileRef{Profile: l}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func serveConn(t *testing.T, h http.HandlerFunc, method, path, body string) {
	t.Helper()
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
}

// The one-connection cards edit the first connection: its id and label stay (a launcher
// reference may name them) and the other connections are left alone.
func TestOpsCardPutKeepsTheOtherConnections(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedTwoOpsConns(t)
	before, _ := secrets.Load()
	serveConn(t, handlePutGrafanaConn, "PUT", "/connections/grafana", `{"url":"https://new","token":"n"}`)
	serveConn(t, handlePutCloudWatchConn, "PUT", "/connections/cloudwatch", `{"profile":"new"}`)
	serveConn(t, handlePutAWSMCPConn, "PUT", "/connections/aws", `{"profile":"new"}`)
	s, _ := secrets.Load()

	g := s.GrafanaConns()
	if len(g) != 2 || g[0].OpsConnMeta != before.Grafana.OpsConnMeta || g[0].URL != "https://new" || g[1] != before.GrafanaMore[0] {
		t.Fatalf("grafana after PUT: %+v", g)
	}
	cw := s.CloudWatchConns()
	if len(cw) != 2 || cw[0].OpsConnMeta != before.CloudWatch.OpsConnMeta || cw[0].Profile != "new" || cw[1] != before.CloudWatchMore[0] {
		t.Fatalf("cloudwatch after PUT: %+v", cw)
	}
	a := s.AWSConns()
	if len(a) != 2 || a[0].OpsConnMeta != before.AWS.OpsConnMeta || a[0].Profile != "new" || a[1] != before.AWSMore[0] {
		t.Fatalf("aws after PUT: %+v", a)
	}
}

// Disconnect on a one-connection card means the tool is gone: a second connection left behind
// would keep a server running that no card shows.
func TestOpsCardDeleteRemovesEveryConnection(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedTwoOpsConns(t)
	serveConn(t, handleDeleteGrafanaConn, "DELETE", "/connections/grafana", "")
	serveConn(t, handleDeleteCloudWatchConn, "DELETE", "/connections/cloudwatch", "")
	serveConn(t, handleDeleteAWSMCPConn, "DELETE", "/connections/aws", "")
	s, _ := secrets.Load()
	if n := len(s.GrafanaConns()) + len(s.CloudWatchConns()) + len(s.AWSConns()); n != 0 {
		t.Fatalf("%d connections left: %+v %+v %+v", n, s.GrafanaConns(), s.CloudWatchConns(), s.AWSConns())
	}
}
