package main

import (
	"net/http/httptest"
	"testing"
)

// On a preview host the app has cookies of its own, so the relay drops by name: the default
// names of common gateways and whatever the operator adds, chunks included.
func TestPreviewHostDropsGatewayLoginCookies(t *testing.T) {
	old := extraGatewayCookies
	extraGatewayCookies = parseCookieNames(" corp_sso , , *, legacy_*")
	defer func() { extraGatewayCookies = old }()

	in := httptest.NewRequest("GET", "http://x-3000.pv.example.com/", nil)
	in.Header.Set("Cookie", "_oauth2_proxy=1; _oauth2_proxy_0=1; __Host-_oauth2_proxy=1; AWSELBAuthSessionCookie-0=1; "+
		"CF_Authorization=1; CF_AppSession=1; __Host-GCP_IAP_AUTH_TOKEN_ab=1; mod_auth_openidc_session_0=1; authelia_session=1; "+
		"corp_sso=1; legacy_a=1; "+previewAuthCookie+"=1; corp_sso2=keep; Corp_SSO=keep; session=keep")
	out := in.Clone(in.Context())
	stripConsoleCredentials(out, in, "")
	if got, want := out.Header.Get("Cookie"), "corp_sso2=keep; Corp_SSO=keep; session=keep"; got != want {
		t.Fatalf("Cookie = %q, want %q", got, want)
	}
}
