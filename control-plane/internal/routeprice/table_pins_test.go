package routeprice

import (
	"maps"
	"slices"
	"testing"
)

// Rows pinned where the AWS price list and a single-source reading differ, so a regeneration that
// moves one is seen in review.
func TestPinnedAWSRows(t *testing.T) {
	for id, want := range map[string]Rates{
		// A bare id takes the highest in-region rate of any Region: GovCloud's, which a
		// deployment source may be registered with.
		"anthropic.claude-opus-5-5": {Input: 4.8, Output: 24, CacheRead: 0.24, CacheWrite: 6, CacheWrite1h: 9.6},
		// eu-west-2 is the dearest Region for gpt-oss.
		"openai.gpt-oss-120b-1:0": {Input: 0.23, Output: 0.93},
		// A geography profile does not reach GovCloud.
		"us.anthropic.claude-opus-5-5": {Input: 4.4, Output: 22, CacheRead: 0.22, CacheWrite: 5.5, CacheWrite1h: 8.8},
	} {
		m, ok := Lookup(id)
		if !ok || m.Rates != want || m.RateSource != RateSourceAWS {
			t.Errorf("%s: %+v (%q) %v, want %+v from AWS", id, m.Rates, m.RateSource, ok, want)
		}
	}
	// The rows AWS does not price in their geography. A new name here means a mapping stopped
	// matching or AWS dropped a listing; look before accepting it.
	var fallback []string
	for _, m := range Models() {
		if m.RateSource != RateSourceAWS {
			fallback = append(fallback, m.ID)
		}
		if m.RateSource != RateSourceAWS && m.RateSource != RateSourceModelsDev {
			t.Errorf("%s: rate source %q", m.ID, m.RateSource)
		}
	}
	if want := slices.Sorted(maps.Keys(modelsDevRows)); !slices.Equal(fallback, want) {
		t.Errorf("rows not priced from AWS = %v, want %v", fallback, want)
	}
}

// GPT-5.4 and 5.5 bill the whole request at long-context rates once its input is more than
// 272,000 tokens: 272,000 exactly stays at the base rates.
func TestLongContextBoundary(t *testing.T) {
	for _, c := range []struct {
		id         string
		base, long Rates
	}{
		{"openai.gpt-5.4", Rates{Input: 2.75, Output: 16.5, CacheRead: 0.275}, Rates{Input: 5.5, Output: 24.75, CacheRead: 0.55}},
		{"us.openai.gpt-5.4", Rates{Input: 2.75, Output: 16.5, CacheRead: 0.275}, Rates{Input: 5.5, Output: 24.75, CacheRead: 0.55}},
		{"openai.gpt-5.5", Rates{Input: 5.5, Output: 33, CacheRead: 0.55}, Rates{Input: 11, Output: 49.5, CacheRead: 1.1}},
		{"us.openai.gpt-5.5", Rates{Input: 5.5, Output: 33, CacheRead: 0.55}, Rates{Input: 11, Output: 49.5, CacheRead: 1.1}},
	} {
		m, ok := Lookup(c.id)
		if !ok {
			t.Fatalf("%s: no row", c.id)
		}
		if m.Rates != c.base || len(m.Tiers) != 1 || m.Tiers[0].AboveInputTokens != 272_000 || m.Tiers[0].Rates != c.long {
			t.Errorf("%s: row %+v", c.id, m)
			continue
		}
		// Settlement: the input total (cache reads included) decides.
		const out = 1000
		at := m.PriceMicroUSD(Usage{In: 172_000, CacheRead: 100_000, Out: out})
		above := m.PriceMicroUSD(Usage{In: 172_001, CacheRead: 100_000, Out: out})
		if want := int64(172_000*c.base.Input + 100_000*c.base.CacheRead + out*c.base.Output + 0.999999); at != want {
			t.Errorf("%s: 272000 tokens settled at %d, want %d (base)", c.id, at, want)
		}
		if want := int64(172_001*c.long.Input + 100_000*c.long.CacheRead + out*c.long.Output + 0.999999); above != want {
			t.Errorf("%s: 272001 tokens settled at %d, want %d (long)", c.id, above, want)
		}
		// Reservation: it holds the whole window at the long rates, so it covers both sides.
		bound, err := m.UpperBoundMicroUSD(out)
		if err != nil {
			t.Fatal(err)
		}
		if want := int64(float64(m.ContextWindow)*c.long.Input*1.25 + out*c.long.Output); bound < want || bound < above {
			t.Errorf("%s: reservation %d, want at least %d", c.id, bound, want)
		}
	}
}
