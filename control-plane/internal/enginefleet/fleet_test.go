package enginefleet

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
)

// --- ADR 0077 done item 2: the failure-code table -----------------------------------------

// The table itself, as a pure function: three answers, and an unrecognised code moves to the next
// row rather than giving up (EC2 may reword one at any time, and a table that fell through to
// "give up" would turn that into an engine that walks its whole list in a second and cools down
// for four hours).
func TestEngineFleetVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code, action, result string
		known                bool
	}{
		{"InsufficientInstanceCapacity", nextRow, engine.OfferInsufficient, true},
		{"SpotMaxPriceTooLow", nextRow, engine.OfferUnfulfillable, true},
		{"MaxSpotInstanceCountExceeded", skipBuy, engine.OfferQuota, true},
		{"VcpuLimitExceeded", skipBuy, engine.OfferQuota, true},
		{"InvalidFleetConfiguration", unusableRow, engine.OfferUnusable, true},
		{"UnauthorizedOperation", Refused, engine.OfferUnusable, true},
		// Wrapped, the way ECS wrapped the Spot quota inside a ResourceInitializationError
		// (measured, ADR 0075).
		{"ResourceInitializationError: MaxSpotInstanceCountExceeded", skipBuy, engine.OfferQuota, true},
		{"SomethingAwsRenamedYesterday", nextRow, engine.OfferUnfulfillable, false},
	} {
		got, known := verdictOf(tc.code)
		if got.Action != tc.action || got.Result != tc.result || known != tc.known {
			t.Errorf("%s = %+v/%v, want %s/%s/%v", tc.code, got, known, tc.action, tc.result, tc.known)
		}
	}
}

// 🔴 `Errors[]` carries one entry PER OVERRIDE (measured, ADR 0077 P0), so a three-type row can
// answer three different things at once. What the fold does with that is the part a reader cannot
// check from the table alone.
func TestEngineFleetResponseVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		codes          []string
		action, result string
	}{
		{"every override refused the configuration", []string{"InvalidFleetConfiguration", "InvalidFleetConfiguration"},
			unusableRow, engine.OfferUnusable},
		// One override refused and the others had no stock: `InvalidFleetConfiguration` is one
		// word for "misspelt" AND for "not offered in that AZ" (P0 could not tell them apart),
		// so a minority of them must not condemn the row.
		{"only some overrides refused it", []string{"InvalidFleetConfiguration", "InsufficientInstanceCapacity"},
			nextRow, engine.OfferInsufficient},
		{"a quota anywhere in the list wins", []string{"InsufficientInstanceCapacity", "MaxSpotInstanceCountExceeded"},
			skipBuy, engine.OfferQuota},
		// 🔴 The one that must never read as "no stock": it is in the same list, in the same
		// shape, and it means the deployment cannot launch anything at all.
		{"a missing grant stops the walk", []string{"InsufficientInstanceCapacity", "UnauthorizedOperation"},
			Refused, engine.OfferUnusable},
		{"nothing recognised", []string{"WhoKnows"}, nextRow, engine.OfferUnfulfillable},
		{"no errors at all", nil, nextRow, engine.OfferUnfulfillable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := responseVerdict(tc.codes)
			if got.Action != tc.action || got.Result != tc.result {
				t.Errorf("%v = %+v, want %s/%s", tc.codes, got, tc.action, tc.result)
			}
		})
	}
}
