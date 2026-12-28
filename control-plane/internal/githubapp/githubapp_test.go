package githubapp

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp/githubapptest"
)

// fakeDeviceCodeEndpoint points the probe at githubapptest.DeviceCodes.
func fakeDeviceCodeEndpoint(t *testing.T) {
	t.Helper()
	srv := githubapptest.DeviceCodes(t, probeScope)
	prev := DeviceCodeURL
	DeviceCodeURL = srv.URL
	t.Cleanup(func() { DeviceCodeURL = prev })
}

func TestGitHubProbeTellsTheAppKindApart(t *testing.T) {
	fakeDeviceCodeEndpoint(t)
	for _, tc := range []struct {
		id, wantType, wantBy, wantErr string
	}{
		{"oauth-app", TypeOAuthApp, TypeByProbe, ""},
		{"github-app", TypeGitHubApp, TypeByProbe, ""},
		{"no-device-flow", "", "", "device_flow_disabled"},
		{"nobody", "", "", "github_client_not_found"},
	} {
		typ, by, perr := ProbeType(tc.id)
		gotErr := ""
		if perr != nil {
			gotErr = perr.Code
		}
		if typ != tc.wantType || by != tc.wantBy || gotErr != tc.wantErr {
			t.Errorf("%s: got (%q,%q,%q), want (%q,%q,%q)", tc.id, typ, by, gotErr, tc.wantType, tc.wantBy, tc.wantErr)
		}
	}
}

// A CP whose outbound traffic is restricted must still be able to save; it falls back to
// the client_id's shape and says the answer is a guess.
func TestGitHubProbeFallsBackToTheClientIDShapeWhenGitHubIsUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close() // nothing listens any more
	prev := DeviceCodeURL
	DeviceCodeURL = srv.URL
	t.Cleanup(func() { DeviceCodeURL = prev })
	for id, want := range map[string]string{
		"Iv23liAbc":            TypeGitHubApp,
		"Iv1.0123456789abcdef": TypeGitHubApp,
		"Ov23liAbc":            TypeOAuthApp,
		"178c6fc778ccc68e1d6a": TypeOAuthApp,
		"something-else":       "",
	} {
		typ, by, perr := ProbeType(id)
		if perr != nil || typ != want || (want != "" && by != TypeByPrefix) {
			t.Errorf("%s: got (%q,%q,%v), want %q by prefix", id, typ, by, perr, want)
		}
	}
}

func TestGitHubHelpers(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/apps/acme-af":                    "https://github.com/apps/acme-af",
		"https://github.com/apps/acme-af/":                   "https://github.com/apps/acme-af",
		" https://github.com/apps/acme-af/installations/new": "https://github.com/apps/acme-af",
		"http://github.com/apps/acme":                        "",
		"https://github.com/apps/acme/settings":              "",
		"https://github.com.evil.example/apps/acme":          "",
		"javascript:alert(1)":                                "",
	} {
		got, _ := NormalizeURL(in)
		if got != want {
			t.Errorf("NormalizeURL(%q) = %q, want %q", in, got, want)
		}
	}
	for tok, want := range map[string]string{"gho_x": TypeOAuthApp, "ghu_x": TypeGitHubApp, "ghp_x": "", "": ""} {
		if got := TypeFromToken(tok); got != want {
			t.Errorf("TypeFromToken(%q) = %q, want %q", tok, got, want)
		}
	}
	for v, want := range map[string]bool{"off": true, "OFF": true, "false": true, "0": true, "": false, "on": false, "offf": false} {
		if got := BuiltinOff(v); got != want {
			t.Errorf("BuiltinOff(%q) = %v, want %v", v, got, want)
		}
	}
}
