package mcpcatalogsrv

import (
	"context"
	"testing"
	"time"
)

// TestFeaturedOffFetchesNothing: with the catalog off (AF_MCP_CATALOG=off makes FromEnv nil),
// main's Featured is nil and its Run returns at once, so the switch also stops the daily fetch.
func TestFeaturedOffFetchesNothing(t *testing.T) {
	t.Setenv(envSwitch, "off")
	f := NewFeatured(nil, FromEnv())
	if f != nil {
		t.Fatalf("NewFeatured with the catalog off = %v, want nil", f)
	}
	done := make(chan struct{})
	go func() {
		f.Run(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run of a nil Featured did not return")
	}
}
