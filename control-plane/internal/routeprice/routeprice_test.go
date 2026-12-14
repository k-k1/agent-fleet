package routeprice

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

var (
	updateFrom = flag.String("update-bedrock-prices", "",
		"rewrite bedrock.json: the models.dev catalogue file (its amazon-bedrock provider) for ids and limits")
	awsPricesFrom = flag.String("aws-bedrock-prices", "",
		"with -update-bedrock-prices, the directory of downloaded AWS Price List files for the rates")
	acceptLower = flag.String("accept-lower-bedrock-rows", "",
		"with -update-bedrock-prices, comma-separated ids whose row was reviewed and may disappear or hold less")
)

// familyID is the ids the table carries: Anthropic and OpenAI models on Bedrock, bare or behind a
// system inference profile prefix (us., eu., global., …). These are the families a harness can
// speak to on a provided route (ADR 0129 H).
var familyID = regexp.MustCompile(`^([a-z][a-z-]*\.)?(anthropic|openai)\.[a-z0-9][a-z0-9.:-]*$`)

// TestTable checks every row of the embedded table, or regenerates it with -update-bedrock-prices.
func TestTable(t *testing.T) {
	if *updateFrom != "" {
		regenerate(t, *updateFrom, *awsPricesFrom)
		return
	}
	ms := Models()
	for _, p := range tableProblems(ms) {
		t.Error(p)
	}
	for _, m := range ms {
		if got, ok := Lookup(m.ID); !ok || got.ID != m.ID {
			t.Errorf("Lookup(%q) = %+v %v", m.ID, got, ok)
		}
	}
	if v := Version(); !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(v) {
		t.Errorf("Version() = %q", v)
	}
	for _, id := range []string{"", "claude-opus-5-5", "US.anthropic.claude-opus-5-5",
		"arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc"} {
		if _, ok := Lookup(id); ok {
			t.Errorf("Lookup(%q) found a row; matching must be verbatim", id)
		}
	}
}

// The bound counts the whole context window at the dearest input-side rate (tier, cache writes)
// and the cap at the dearest output rate, rounded up, and refuses what it cannot bound.
func TestUpperBound(t *testing.T) {
	m := Model{ID: "x.anthropic.test", Rates: Rates{Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125, CacheWrite1h: 0.2},
		Tiers:         []Tier{{AboveInputTokens: 100_000, Rates: Rates{Input: 0.5, Output: 2.5, CacheWrite: 0.625, CacheWrite1h: 1}}},
		ContextWindow: 1_000_000, MaxOutput: 128_000}
	if r := m.MaxInputRate(); r != 1 {
		t.Errorf("MaxInputRate = %v, want the tier's one-hour write 1", r)
	}
	if r := m.MaxOutputRate(); r != 2.5 {
		t.Errorf("MaxOutputRate = %v, want the tier's 2.5", r)
	}
	got, err := m.UpperBoundMicroUSD(1000)
	if err != nil || got != 1_000_000*1+1000*2.5 {
		t.Errorf("UpperBoundMicroUSD(1000) = %d %v", got, err)
	}
	for _, c := range []int64{0, -1, 128_001} {
		if _, err := m.UpperBoundMicroUSD(c); err == nil {
			t.Errorf("cap %d was bounded", c)
		}
	}
	// A write rate the source leaves empty is 1.25x input, never zero.
	n := Model{ID: "openai.x", Rates: Rates{Input: 2, Output: 10}, ContextWindow: 10, MaxOutput: 5}
	if r := n.MaxInputRate(); r != 2.5 {
		t.Errorf("empty cache write: MaxInputRate = %v, want 2.5", r)
	}
	if got, _ := (Model{ID: "y", Rates: Rates{Input: 0.3, Output: 0.3}, ContextWindow: 1, MaxOutput: 1}).UpperBoundMicroUSD(1); got != 1 {
		t.Errorf("a fraction of a micro-dollar must round up: %d", got)
	}
	if _, err := (Model{ID: "z", MaxOutput: 5}).UpperBoundMicroUSD(1); err == nil {
		t.Error("a row with no prices was bounded")
	}
	// Every real row is boundable at its own maximum output.
	for _, m := range Models() {
		if b, err := m.UpperBoundMicroUSD(m.MaxOutput); err != nil || b <= 0 {
			t.Errorf("%s: %d %v", m.ID, b, err)
		}
	}
}

// A known row, pinned so a regeneration that moves it is seen in review.
func TestKnownRow(t *testing.T) {
	m, ok := Lookup("us.anthropic.claude-opus-5-5")
	if !ok {
		t.Fatal("us.anthropic.claude-opus-5-5 is not in the table")
	}
	if m.Input != 4.4 || m.Output != 22 || m.CacheWrite != 5.5 || m.CacheWrite1h != 8.8 || m.ContextWindow != 1_000_000 || m.MaxOutput != 128_000 {
		t.Errorf("row = %+v", m)
	}
}

type mdCost struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  float64  `json:"cache_read"`
	CacheWrite float64  `json:"cache_write"`
	Tiers      []struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cache_read"`
		CacheWrite float64 `json:"cache_write"`
		Tier       struct {
			Type string `json:"type"`
			Size int64  `json:"size"`
		} `json:"tier"`
	} `json:"tiers"`
	Over200k *struct {
		Input      float64 `json:"input"`
		Output     float64 `json:"output"`
		CacheRead  float64 `json:"cache_read"`
		CacheWrite float64 `json:"cache_write"`
	} `json:"context_over_200k"`
}

func regenerate(t *testing.T, path, awsDir string) {
	if awsDir == "" {
		t.Fatal("-aws-bedrock-prices is required: rates come from the AWS Price List (see the package comment)")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	out := buildTable(t, b, readAWSPrices(t, awsDir))
	out.Fetched = fi.ModTime().UTC().Format("2006-01-02")
	checkGenerated(t, loaded.Models, out.Models, strings.Split(*acceptLower, ","))
	enc, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("bedrock.json", append(enc, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, m := range out.Models {
		if m.RateSource != RateSourceAWS {
			t.Logf("%s: not listed by AWS, rates from models.dev", m.ID)
		}
	}
	t.Logf("wrote %d models (AWS prices published %s)", len(out.Models), out.AWSPublished)
}

func r6(x float64) float64 { return math.Round(x*1e6) / 1e6 }

// buildTable joins the models.dev catalogue (which ids exist, their limits and long-context
// thresholds) with AWS's rates. A rate both state must agree with one AWS states for some source
// Region, and the table takes the highest of them.
func buildTable(t failer, b []byte, aws awsPrices) table {
	t.Helper()
	var cat map[string]struct {
		Models map[string]struct {
			Cost  *mdCost `json:"cost"`
			Limit struct {
				Context int64 `json:"context"`
				Output  int64 `json:"output"`
			} `json:"limit"`
		} `json:"models"`
	}
	if err := json.Unmarshal(b, &cat); err != nil {
		t.Fatal(err)
	}
	unknownCostFields(t, b)
	out := table{Source: "rates: AWS Price List API (AmazonBedrockFoundationModels, AmazonBedrock), models.dev where AWS lists none; " +
		"limits and tier thresholds: models.dev amazon-bedrock", AWSPublished: aws.published}
	for id, row := range cat["amazon-bedrock"].Models {
		c := row.Cost
		if !familyID.MatchString(id) || c == nil || c.Input == nil || c.Output == nil || *c.Input <= 0 || *c.Output <= 0 ||
			row.Limit.Context <= 0 || row.Limit.Output <= 0 {
			continue // unpriced or unbounded: no row, so a provided route refuses it
		}
		m := Model{ID: id, ContextWindow: row.Limit.Context, MaxOutput: min(row.Limit.Output, row.Limit.Context)}
		var md []Tier
		for _, tr := range c.Tiers {
			if tr.Tier.Type != "context" {
				t.Fatalf("%s: tier type %q is not understood; extend the generator before using this catalogue", id, tr.Tier.Type)
			}
			md = append(md, Tier{AboveInputTokens: tr.Tier.Size,
				Rates: Rates{Input: tr.Input, Output: tr.Output, CacheRead: tr.CacheRead, CacheWrite: tr.CacheWrite}})
		}
		if len(md) == 0 && c.Over200k != nil {
			o := c.Over200k
			md = []Tier{{AboveInputTokens: 200_000,
				Rates: Rates{Input: o.Input, Output: o.Output, CacheRead: o.CacheRead, CacheWrite: o.CacheWrite}}}
		}
		if len(md) > 1 {
			t.Fatalf("%s: %d tiers, and AWS has one long-context rate; extend the generator", id, len(md))
		}
		mdBase := Rates{Input: *c.Input, Output: *c.Output, CacheRead: c.CacheRead, CacheWrite: c.CacheWrite}
		anthropic := strings.Contains(id, "anthropic.")
		base, long, listed, hasLong := aws.scope(t, id)
		threshold, override := longContextThreshold[id]
		if !listed {
			if !modelsDevRows[id] {
				t.Fatalf("%s: AWS lists no rate for %q in its geography; check awsNames against the price file, "+
					"or add the id to modelsDevRows", id, awsNames[modelOf(id)])
			}
			if override {
				t.Fatalf("%s: longContextThreshold names it, but AWS lists no rate", id)
			}
			m.RateSource = RateSourceModelsDev
			m.Rates = catalogueRates(mdBase, anthropic)
			for _, tr := range md {
				m.Tiers = append(m.Tiers, Tier{AboveInputTokens: tr.AboveInputTokens, Rates: catalogueRates(tr.Rates, anthropic)})
			}
			out.Models = append(out.Models, m)
			continue
		}
		m.RateSource = RateSourceAWS
		m.Rates = awsRates(t, id, base, &mdBase, anthropic)
		switch {
		case hasLong && len(md) == 0 && !override:
			t.Fatalf("%s: AWS bills long-context rates and models.dev states no threshold", id)
		case !hasLong && (len(md) > 0 || override):
			t.Fatalf("%s: a long-context tier is stated and AWS lists no long-context rate", id)
		case override && len(md) > 0 && md[0].AboveInputTokens != threshold:
			t.Fatalf("%s: models.dev says the tier starts above %d, longContextThreshold %d", id, md[0].AboveInputTokens, threshold)
		}
		if hasLong {
			var mdLong *Rates
			if len(md) > 0 {
				threshold, mdLong = md[0].AboveInputTokens, &md[0].Rates
			}
			r := awsRates(t, id+" long context", long, mdLong, anthropic)
			// A rate the tier lacks would settle those tokens at zero.
			if (m.CacheRead > 0 && r.CacheRead == 0) || (m.CacheWrite > 0 && r.CacheWrite == 0) {
				t.Fatalf("%s: AWS lists no long-context cache rate for one the base price has", id)
			}
			m.Tiers = []Tier{{AboveInputTokens: threshold, Rates: r}}
		}
		out.Models = append(out.Models, m)
	}
	slices.SortFunc(out.Models, func(a, b Model) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func modelOf(id string) string {
	_, model := splitID(id)
	return model
}

// checkGenerated stops a regeneration before it writes: the new rows must be a valid table, and no
// row of the old one may disappear or come to hold back less without being named in accepted.
// A dear Region dropped from a stale or filtered download shows up only this way.
func checkGenerated(t failer, old, rows []Model, accepted []string) {
	t.Helper()
	if problems := tableProblems(rows); len(problems) > 0 {
		t.Fatalf("the generated table is not valid:\n%s", strings.Join(problems, "\n"))
	}
	byID := map[string]Model{}
	for _, m := range rows {
		byID[m.ID] = m
	}
	var lower []string
	for _, o := range old {
		if slices.Contains(accepted, o.ID) {
			continue
		}
		n, ok := byID[o.ID]
		if !ok {
			lower = append(lower, o.ID+": the row is gone")
			continue
		}
		for _, why := range holdsLess(o, n) {
			lower = append(lower, o.ID+": "+why)
		}
	}
	if len(lower) > 0 {
		t.Fatalf("rows would hold back less than the current table; review them, then name the ids in "+
			"-accept-lower-bedrock-rows:\n%s", strings.Join(lower, "\n"))
	}
}

// holdsLess says how n would reserve or settle less than o.
func holdsLess(o, n Model) []string {
	var why []string
	rates := func(label string, a, b Rates) {
		for _, c := range []struct {
			name     string
			old, new float64
		}{
			{"input", a.Input, b.Input}, {"output", a.Output, b.Output}, {"cache_read", a.CacheRead, b.CacheRead},
			{"cache_write", a.cacheWriteRate(), b.cacheWriteRate()}, {"cache_write_1h", a.CacheWrite1h, b.CacheWrite1h},
		} {
			if c.new < c.old {
				why = append(why, fmt.Sprintf("%s%s %v -> %v", label, c.name, c.old, c.new))
			}
		}
	}
	rates("", o.Rates, n.Rates)
	for _, ot := range o.Tiers {
		i := slices.IndexFunc(n.Tiers, func(nt Tier) bool { return nt.AboveInputTokens <= ot.AboveInputTokens })
		if i < 0 {
			why = append(why, fmt.Sprintf("the tier above %d is gone or starts later", ot.AboveInputTokens))
			continue
		}
		rates("long context ", ot.Rates, n.Tiers[i].Rates)
	}
	if n.ContextWindow < o.ContextWindow {
		why = append(why, fmt.Sprintf("context window %d -> %d", o.ContextWindow, n.ContextWindow))
	}
	if o.RateSource == RateSourceAWS && n.RateSource != RateSourceAWS {
		why = append(why, "rates no longer come from AWS")
	}
	return why
}

// tableProblems is the shape every table must have, checked on the embedded one and on a new one
// before it is written.
func tableProblems(ms []Model) []string {
	if len(ms) == 0 {
		return []string{"the table is empty"}
	}
	var out []string
	bad := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	ids := make([]string, len(ms))
	for i, m := range ms {
		ids[i] = m.ID
		if !familyID.MatchString(m.ID) || strings.HasPrefix(m.ID, "arn:") {
			bad("%q is not a foundation-model or system inference profile id", m.ID)
		}
		if m.Input <= 0 || m.Output <= 0 || m.ContextWindow <= 0 || m.MaxOutput <= 0 || m.MaxOutput > m.ContextWindow {
			bad("%s: incomplete row %+v", m.ID, m)
		}
		last := int64(0)
		for _, tr := range m.Tiers {
			if tr.AboveInputTokens <= last || tr.AboveInputTokens >= m.ContextWindow || tr.Input <= 0 || tr.Output <= 0 {
				bad("%s: tier %+v out of order or incomplete", m.ID, tr)
			}
			last = tr.AboveInputTokens
		}
		if strings.Contains(m.ID, "anthropic.") && m.CacheWrite1h != 2*m.Input {
			bad("%s: one-hour cache write %v, want 2x input", m.ID, m.CacheWrite1h)
		}
	}
	if !slices.IsSorted(ids) || len(slices.Compact(slices.Clone(ids))) != len(ids) {
		bad("ids must be sorted and unique (Lookup searches them)")
	}
	return out
}

// catalogueRates is a models.dev price as a row's rates.
func catalogueRates(c Rates, anthropic bool) Rates {
	r := Rates{Input: r6(c.Input), Output: r6(c.Output), CacheRead: r6(c.CacheRead), CacheWrite: r6(c.CacheWrite)}
	if anthropic {
		r.CacheWrite1h = r6(2 * c.Input)
	}
	return r
}

// awsRates takes the highest rate AWS states per dimension. md, when the catalogue prices the same
// rates, must agree with one of them; a rate it states and AWS does not list is refused.
func awsRates(t failer, id string, set rateSet, md *Rates, anthropic bool) Rates {
	t.Helper()
	var got [dimCount]float64
	for d, vals := range set {
		for v := range vals {
			got[d] = max(got[d], v)
		}
	}
	if md != nil {
		for d, v := range [dimCount]float64{dimInput: md.Input, dimOutput: md.Output, dimCacheRead: md.CacheRead, dimCacheWrite: md.CacheWrite} {
			if v == 0 {
				continue
			}
			if _, ok := set[d][r6(v)]; !ok {
				t.Fatalf("%s: %s: models.dev says %v, AWS %v; settle which is right before generating", id, dimNames[d], v, set[d])
			}
		}
	}
	if got[dimInput] == 0 || got[dimOutput] == 0 {
		t.Fatalf("%s: AWS lists the model without an input and an output rate", id)
	}
	r := Rates{Input: got[dimInput], Output: got[dimOutput], CacheRead: got[dimCacheRead], CacheWrite: got[dimCacheWrite],
		CacheWrite1h: got[dimCacheWrite1h]}
	// Anthropic's published multiplier where AWS lists no one-hour write: a request can ask for it.
	if anthropic && r.CacheWrite1h == 0 {
		r.CacheWrite1h = r6(2 * r.Input)
	}
	return r
}

// knownCostFields are the cost keys the generator reads. Anything else in a row it would keep
// (a published one-hour cache write, a service tier, a new kind of tier) could be a rate above
// what the table bounds, so the generator stops until it is taught the field.
var knownCostFields = map[string]bool{"input": true, "output": true, "cache_read": true, "cache_write": true,
	"tiers": true, "context_over_200k": true}

var knownTierFields = map[string]bool{"input": true, "output": true, "cache_read": true, "cache_write": true, "tier": true}

func unknownCostFields(t failer, b []byte) {
	t.Helper()
	var cat map[string]struct {
		Models map[string]struct {
			Cost map[string]json.RawMessage `json:"cost"`
		} `json:"models"`
	}
	if err := json.Unmarshal(b, &cat); err != nil {
		t.Fatal(err)
	}
	for id, row := range cat["amazon-bedrock"].Models {
		if !familyID.MatchString(id) {
			continue
		}
		for k, v := range row.Cost {
			if !knownCostFields[k] {
				t.Fatalf("%s: cost field %q is not understood; extend the generator before using this catalogue", id, k)
			}
			if k != "tiers" {
				continue
			}
			var tiers []map[string]json.RawMessage
			if err := json.Unmarshal(v, &tiers); err != nil {
				t.Fatalf("%s: tiers: %v", id, err)
			}
			for _, tr := range tiers {
				for tk := range tr {
					if !knownTierFields[tk] {
						t.Fatalf("%s: tier field %q is not understood; extend the generator before using this catalogue", id, tk)
					}
				}
			}
		}
	}
}

// The generator refuses a catalogue carrying a cost field it does not read.
func TestGeneratorRefusesUnknownCostFields(t *testing.T) {
	ok := []byte(`{"amazon-bedrock":{"models":{"us.anthropic.x":{"cost":{"input":1,"output":2,"tiers":[{"input":2,"tier":{"type":"context","size":5}}]}}}}}`)
	for name, cat := range map[string]string{
		"one-hour write": `{"amazon-bedrock":{"models":{"us.anthropic.x":{"cost":{"input":1,"output":2,"cache_write_1h":9}}}}}`,
		"tier field":     `{"amazon-bedrock":{"models":{"us.anthropic.x":{"cost":{"input":1,"output":2,"tiers":[{"input":2,"priority":3}]}}}}}`,
	} {
		if fatalMessage(func(t failer) { unknownCostFields(t, []byte(cat)) }) == "" {
			t.Errorf("%s: accepted", name)
		}
	}
	if fatalMessage(func(t failer) { unknownCostFields(t, ok) }) != "" {
		t.Error("a known catalogue was refused")
	}
}

// recorder is a failer that keeps the refusal and ends the goroutine, as Fatal does.
type recorder struct{ msg string }

func (r *recorder) Helper() {}

func (r *recorder) Fatal(args ...any) {
	r.msg = fmt.Sprint(args...)
	runtime.Goexit()
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// fatalMessage runs f and returns what it passed to Fatal, "" when it ran to the end.
func fatalMessage(f func(t failer)) string {
	r := &recorder{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(r)
	}()
	<-done
	return r.msg
}

// A settlement prices complete totals at list price: the tier switches on the whole input, cache
// reads and writes included, and a cache write of unknown TTL is priced at the dearer rate.
func TestPriceMicroUSD(t *testing.T) {
	m := Model{ID: "x", Rates: Rates{Input: 1, Output: 5, CacheRead: 0.1, CacheWrite: 1.25, CacheWrite1h: 2},
		Tiers:         []Tier{{AboveInputTokens: 1000, Rates: Rates{Input: 2, Output: 10, CacheRead: 0.2, CacheWrite: 2.5}}},
		ContextWindow: 10_000, MaxOutput: 100}
	if got := m.PriceMicroUSD(Usage{In: 100, Out: 10, CacheRead: 100, CacheWrite: 100}); got != 100+50+10+200 {
		t.Fatalf("base price = %d", got)
	}
	// 600 + 300 + 200 = 1100 input tokens > 1000: the tier's rates, whose write states no 1h rate.
	if got := m.PriceMicroUSD(Usage{In: 600, Out: 10, CacheRead: 300, CacheWrite: 200}); got != 1200+100+60+500 {
		t.Fatalf("tier price = %d", got)
	}
	// Rounded up, never down: a fraction of a micro-USD is still spent.
	if got := (Model{Rates: Rates{Input: 0.1}}).PriceMicroUSD(Usage{In: 1}); got != 1 {
		t.Fatalf("rounding = %d", got)
	}
	// Never above the reservation for a call inside its own bounds.
	opus, ok := Lookup("us.anthropic.claude-opus-5-5")
	if !ok {
		t.Fatal("no opus row")
	}
	bound, err := opus.UpperBoundMicroUSD(1000)
	if err != nil {
		t.Fatal(err)
	}
	if p := opus.PriceMicroUSD(Usage{In: opus.ContextWindow, Out: 1000}); p > bound {
		t.Fatalf("price %d above the bound %d", p, bound)
	}
}
