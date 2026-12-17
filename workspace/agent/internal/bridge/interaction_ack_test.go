package bridge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A click queued behind a slow reply is ACKed at once, inside Discord's 3s window.
func TestInteractionIsAckedAheadOfTheQueue(t *testing.T) {
	acked := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/callback") {
			acked <- struct{}{}
		}
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	old := discordAPIBase
	discordAPIBase = srv.URL
	t.Cleanup(func() { discordAPIBase = old })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dispatch := serialDispatcher(ctx, 4)
	held := make(chan struct{})
	dispatch(func() { <-held })

	applied := make(chan struct{}, 1)
	deps := ReceiverDeps{Answer: func(ParsedInteraction) (string, error) {
		applied <- struct{}{}
		return "", nil
	}}
	gi := gatewayInteraction{ID: "1", Token: "t"}
	gi.User.ID = "me"
	gi.Data.CustomID = customID("pl", "approve", "s1")
	routeInteraction(gi, "tok", "me", deps, dispatch)

	select {
	case <-acked:
	case <-time.After(30 * time.Second):
		t.Fatal("no ACK while the worker was held")
	}
	select {
	case <-applied:
		t.Fatal("applied ahead of the job queued before it")
	default:
	}
	close(held)
	select {
	case <-applied:
	case <-time.After(30 * time.Second):
		t.Fatal("never applied")
	}
}
