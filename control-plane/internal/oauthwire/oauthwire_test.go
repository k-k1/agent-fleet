package oauthwire

import (
	"strings"
	"testing"
)

func TestCallbackHostIsOnlyAPlainHost(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("trusted-prefix.", 12) + "evil.example"
	for raw, want := range map[string]string{
		"javascript:alert(1)":                 "",
		"javascript://h.example/%0aalert(1)":  "h.example",
		"":                                    "",
		"https://u:p@h.example:8443/x?y=1#z":  "h.example:8443",
		"https://[::1]:3000/cb":               "[::1]:3000",
		"https://" + strings.Repeat("a", 300): "",
		"https://" + long:                     long, // never cut: the tail is the real domain
		"https://bad\x7f.example/":            "",
		"https://パスワードを入力してください。例.jp/cb":  "", // an instruction, not a host
		"https://xn--28j2a3ar1p.example/": "xn--28j2a3ar1p.example",
		"https://a b.example/":            "",
	} {
		if got := CallbackHost(raw); got != want {
			t.Errorf("CallbackHost(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestPKCESyntax(t *testing.T) {
	t.Parallel()
	c43 := strings.Repeat("a", 43)
	for _, c := range []struct {
		name, s             string
		challenge, verifier bool
	}{
		{"43 characters", c43, true, true},
		{"the whole alphabet", "ABCXYZabcxyz0189-_" + c43[:25], true, true},
		{"short", c43[:42], false, false},
		{"44 characters", c43 + "a", false, true},
		{"128 characters", strings.Repeat("a", 128), false, true},
		{"129 characters", strings.Repeat("a", 129), false, false},
		{"dot", c43[:42] + ".", false, true},
		{"tilde", c43[:42] + "~", false, true},
		{"plus", c43[:42] + "+", false, false},
		{"padding", c43[:42] + "=", false, false},
	} {
		if got := ValidPKCEChallenge(c.s); got != c.challenge {
			t.Errorf("%s: ValidPKCEChallenge = %v, want %v", c.name, got, c.challenge)
		}
		if got := ValidPKCEVerifier(c.s); got != c.verifier {
			t.Errorf("%s: ValidPKCEVerifier = %v, want %v", c.name, got, c.verifier)
		}
	}
	if v := Random(32); !ValidPKCEVerifier(v) || v == Random(32) {
		t.Errorf("Random(32) = %q: not a fresh verifier", v)
	}
}

func TestParseCanonicalRedirect(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{
		"https://h.example/cb": true, "http://127.0.0.1:3000/cb?a=1": true, "HTTPS://H.example/cb": true,
		"": false, "/cb": false, "mailto:a@h.example": false, "https://u@h.example/cb": false,
		"https://h.example/cb#f": false, "https://h.example\\@e.example/": false, "https://h.example/a b": false,
		"https://h.example/cb\n": false,
	} {
		if _, ok := ParseCanonicalRedirect(raw); ok != want {
			t.Errorf("ParseCanonicalRedirect(%q) = %v, want %v", raw, ok, want)
		}
	}
}
