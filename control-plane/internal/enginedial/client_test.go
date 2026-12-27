package enginedial

import (
	"net/url"
	"testing"
)

func TestEngineSameOrigin(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"http://h:8188/x", "http://h:8188/y", true},
		{"http://h/x", "http://H:80/y", true},
		{"https://h/x", "https://h:443/y", true},
		{"http://h:8188/x", "http://h:8189/x", false},
		{"https://h/x", "http://h/x", false},
		{"http://h/x", "http://a.h/x", false},
	} {
		a, _ := url.Parse(tc.a)
		b, _ := url.Parse(tc.b)
		if got := sameOrigin(a, b); got != tc.same {
			t.Errorf("sameOrigin(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}
