package routegw

import (
	"net/http"
	"testing"
	"time"
)

// A call forwarded to the CP waits for headers longer than the CP's default 15-minute upstream
// deadline; the member's own Bedrock call keeps its shorter limit.
func TestCPClientWaitsLongerThanTheCPDeadline(t *testing.T) {
	wait := func(c *http.Client) time.Duration { return c.Transport.(*http.Transport).ResponseHeaderTimeout }
	if got := wait(cpClient()); got <= 15*time.Minute {
		t.Errorf("cpClient header wait = %v, want above the CP's 15-minute deadline", got)
	}
	if got := wait(upstreamClient()); got != 10*time.Minute {
		t.Errorf("upstreamClient header wait = %v, want 10m", got)
	}
	g := New(Deps{})
	if g.d.CPClient == nil || g.d.CPClient == g.d.Client {
		t.Error("the gateway must forward provided calls on its own client")
	}
}
