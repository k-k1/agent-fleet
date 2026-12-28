// Package githubapptest is the GitHub endpoint that tests probe an app's kind against.
package githubapptest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// DeviceCodes answers the way github.com was measured to answer a device code request carrying a
// scope that does not exist. It fails t when the scope is not wantScope.
func DeviceCodes(t *testing.T, wantScope string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("scope") != wantScope {
			t.Errorf("probe sent scope %q, want the nonexistent %q", r.Form.Get("scope"), wantScope)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("client_id") {
		case "oauth-app":
			_, _ = w.Write([]byte(`{"error":"invalid_scope","error_description":"The scopes requested are invalid"}`))
		case "github-app":
			_, _ = w.Write([]byte(`{"device_code":"dc","user_code":"UC","verification_uri":"https://github.com/login/device","expires_in":899,"interval":5}`))
		case "no-device-flow":
			_, _ = w.Write([]byte(`{"error":"device_flow_disabled"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"Not Found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}
