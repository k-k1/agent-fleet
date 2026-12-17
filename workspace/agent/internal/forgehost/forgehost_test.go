package forgehost

import (
	"regexp"
	"testing"
)

// The expected spellings are what a browser's `new URL("https://" + host).host` answers; the
// Console's pageUrl.test.ts checks the same table against the browser's own parser.
func TestCanon(t *testing.T) {
	for in, want := range map[string]string{
		"Git.Example":               "git.example",
		"git.example:443":           "git.example",
		"git.example:0443":          "git.example",
		"git.example:":              "git.example",
		"git.example:08443":         "git.example:8443",
		"git.example:00008443":      "git.example:8443",
		"git.example:8443":          "git.example:8443",
		"[2001:DB8:0:0::1]:08443":   "[2001:db8::1]:8443",
		"[2001:db8:0:1:0:0:0:1]":    "[2001:db8:0:1::1]",
		"[2001:db8:0:1:1:1:1:1]":    "[2001:db8:0:1:1:1:1:1]",
		"[::1]:443":                 "[::1]",
		"[::ffff:192.0.2.1]":        "[::ffff:c000:201]",
		"[::ffff:c000:0201]":        "[::ffff:c000:201]",
		"[0:0:0:0:0:ffff:0:0]:8443": "[::ffff:0:0]:8443",
		// Not a host and a port: as given, in lower case.
		"git.example:0":         "git.example:0",
		"git.example:00":        "git.example:00",
		"[2001:DB8:0::1]:0":     "[2001:db8:0::1]:0",
		"[::1]?":                "[::1]?",
		"[::1]:443#":            "[::1]:443#",
		"[::1]/":                "[::1]/",
		"u@git.example":         "u@git.example",
		"git.example:65536":     "git.example:65536",
		"git.example:8x":        "git.example:8x",
		"a:b:1":                 "a:b:1",
		"[fe80::1%eth0]:08443":  "[fe80::1%eth0]:08443",
		"[192.0.2.1]":           "[192.0.2.1]",
		"[2001:db8::1]x":        "[2001:db8::1]x",
		"[2001:db8::1":          "[2001:db8::1",
		"":                      "",
		"git.example:999999999": "git.example:999999999",
	} {
		got := Canon(in)
		if got != want {
			t.Errorf("Canon(%q) = %q, want %q", in, got, want)
		}
		if again := Canon(got); again != got {
			t.Errorf("Canon(%q) = %q, spelled again %q", in, got, again)
		}
	}
	if !Same("h:08443", "H:8443") || Same("h:8443", "h:8444") || Same("h", "h:8443") {
		t.Error("Same does not compare servers")
	}
}

func TestPatternAndValid(t *testing.T) {
	re := regexp.MustCompile(`^` + Pattern + `$`)
	for host, want := range map[string]bool{
		"git.example": true, "git.example:8443": true, "[2001:db8::1]": true, "[2001:db8::1]:8443": true,
		"[fe80::1%eth0]": false, "[::::]": false, "[192.0.2.1]": false, "2001:db8::1": false, "[]": false, "[::1]:": false,
	} {
		if got := re.MatchString(host) && Valid(host); got != want {
			t.Errorf("%q accepted: %v, want %v", host, got, want)
		}
	}
}

func TestFind(t *testing.T) {
	all := func(string) bool { return true }
	both := map[string]string{"h:08443": "old", "h:8443": "new"}
	for host, want := range map[string]string{"h:08443": "h:08443", "H:08443": "h:08443", "h:8443": "h:8443", "h:008443": "h:8443"} {
		if got, ok := Find(both, host, all); !ok || got != want {
			t.Errorf("Find(both, %q) = %q %v, want %q", host, got, ok, want)
		}
	}
	old := map[string]string{"h:08443": "old", "h:008443": "older", "other": "x"}
	if got, ok := Find(old, "h:8443", all); !ok || got != "h:008443" {
		t.Errorf("Find(old) = %q %v", got, ok)
	}
	if got, ok := Find(old, "h:8443", func(v string) bool { return v == "old" }); !ok || got != "h:08443" {
		t.Errorf("Find skipping an entry = %q %v", got, ok)
	}
	if got, ok := Find(old, "h", all); ok {
		t.Errorf("Find(h) = %q, want nothing", got)
	}
}
