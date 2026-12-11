package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func zabbixMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /connections/zabbix", handlePutZabbixConn)
	mux.HandleFunc("DELETE /connections/zabbix", handleDeleteZabbixConn)
	mux.HandleFunc("POST /connections/zabbix/entries", zabbixEntries.handleAdd)
	mux.HandleFunc("PUT /connections/zabbix/entries/{id}", zabbixEntries.handlePut)
	mux.HandleFunc("DELETE /connections/zabbix/entries/{id}", zabbixEntries.handleDelete)
	return mux
}

// The card stores URL, user and password; the status names the URL and user and never the
// password.
func TestZabbixCardStoresAndNeverAnswersThePassword(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := zabbixMux()
	r := opsCall(t, mux, "PUT", "/connections/zabbix", `{"url":"https://z.example.test/zabbix/","user":" ro ","password":" p w "}`, 200)
	if r["connected"] != true || r["url"] != "https://z.example.test/zabbix/" || r["user"] != "ro" {
		t.Fatalf("status = %v", r)
	}
	s, _ := secrets.Load()
	if z := s.ZabbixConns(); len(z) != 1 || z[0].Password != " p w " {
		t.Fatalf("stored = %+v", z)
	}
	if b, _ := json.Marshal(zabbixStatus(s)); strings.Contains(string(b), "p w") {
		t.Fatal("the status carries the password")
	}
	opsCall(t, mux, "DELETE", "/connections/zabbix", "", 200)
	if s, _ := secrets.Load(); len(s.ZabbixConns()) != 0 {
		t.Fatalf("after disconnect = %+v", s.ZabbixConns())
	}
}

// The password goes only to an https URL, and every field is needed.
func TestZabbixCardRefusesPlainHTTPAndMissingFields(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := zabbixMux()
	for body, code := range map[string]string{
		`{"url":"http://z.example.test","user":"ro","password":"pw"}`:      errCodeConnZabbixHTTPS,
		`{"url":"https://u:p@z.example.test","user":"ro","password":"pw"}`: errCodeConnZabbixHTTPS,
		`{"url":"https://z.example.test","user":"ro","password":""}`:       errCodeConnZabbixFields,
		`{"url":"https://z.example.test","user":"","password":"pw"}`:       errCodeConnZabbixFields,
	} {
		if r := opsCall(t, mux, "PUT", "/connections/zabbix", body, 400); opsErrCode(r) != code {
			t.Errorf("%s = %v, want %s", body, r, code)
		}
		if r := opsCall(t, mux, "POST", "/connections/zabbix/entries", body, 400); opsErrCode(r) != code {
			t.Errorf("entries %s = %v, want %s", body, r, code)
		}
	}
	if s, _ := secrets.Load(); len(s.ZabbixConns()) != 0 {
		t.Fatalf("a refused write was stored: %+v", s.ZabbixConns())
	}
}

// A relabel keeps the stored URL, user and password; a new URL without a password is refused
// rather than handed the stored one.
func TestZabbixEntryRelabelKeepsThePasswordOnlyForItsServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := zabbixMux()
	r := opsCall(t, mux, "POST", "/connections/zabbix/entries", `{"url":"https://z.example.test","user":"ro","password":"pw"}`, 200)
	id, _ := r["id"].(string)
	opsCall(t, mux, "PUT", "/connections/zabbix/entries/"+id, `{"label":"prod"}`, 200)
	s, _ := secrets.Load()
	if z := s.ZabbixConns(); len(z) != 1 || z[0].Label != "prod" || z[0].Password != "pw" || z[0].URL != "https://z.example.test/" {
		t.Fatalf("after relabel = %+v", z)
	}
	r = opsCall(t, mux, "PUT", "/connections/zabbix/entries/"+id, `{"label":"prod","url":"https://other.example.test"}`, 400)
	if opsErrCode(r) != errCodeConnZabbixFields {
		t.Fatalf("new URL without a password = %v", r)
	}
	r = opsCall(t, mux, "PUT", "/connections/zabbix/entries/"+id, `{"label":"prod","user":"admin"}`, 400)
	if opsErrCode(r) != errCodeConnZabbixFields {
		t.Fatalf("new user without a password = %v", r)
	}
	r = opsCall(t, mux, "POST", "/connections/zabbix/entries", `{"label":"stg","url":"https://z2.example.test","user":"ro","password":"pw2"}`, 200)
	if conns, _ := r["connections"].([]any); len(conns) != 2 {
		t.Fatalf("after the second add = %v", r)
	}
}

// A page URL pasted from the browser is stored as the frontend's base, without the page, the
// query or the fragment.
func TestZabbixCardStoresThePageURLsBase(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := zabbixMux()
	r := opsCall(t, mux, "PUT", "/connections/zabbix", `{"url":"https://z.example.test/zabbix/zabbix.php?action=problem.view&sid=abc#top","user":"ro","password":"pw"}`, 200)
	if r["url"] != "https://z.example.test/zabbix/" {
		t.Fatalf("status url = %v", r["url"])
	}
	if s, _ := secrets.Load(); s.ZabbixConns()[0].URL != "https://z.example.test/zabbix/" {
		t.Fatalf("stored = %+v", s.ZabbixConns())
	}
}
