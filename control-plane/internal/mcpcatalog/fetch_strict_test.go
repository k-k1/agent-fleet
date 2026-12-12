package mcpcatalog

import (
	"context"
	"errors"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/egressallow"
)

// TestFetcherRefusesSpecialUseAddresses: the catalog's fetcher (the Registry, mcporigin and its
// shortlist) dials through the strict public-only check, so a name that resolves into a
// documentation or translation range is refused at the dial, before any request is sent.
func TestFetcherRefusesSpecialUseAddresses(t *testing.T) {
	for _, base := range []string{"https://192.0.2.1", "https://[64:ff9b::a00:1]", "https://[2002:a00:1::1]"} {
		f, err := newFetcher(base)
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		err = f.get(context.Background(), nil, &v, "v0", "shortlist.json")
		if !errors.Is(err, egressallow.ErrRefusedAddr) {
			t.Errorf("%s: %v, want the dial refused", base, err)
		}
	}
}
