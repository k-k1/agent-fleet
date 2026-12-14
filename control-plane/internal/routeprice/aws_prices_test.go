package routeprice

// The AWS half of the generator: reading `aws pricing get-products` output. Every row the table
// prices is matched by an explicit display name and an explicitly understood usagetype; anything
// else on a mapped model stops the generation, because a row read as the wrong kind of rate holds
// back the wrong amount of money.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The service codes the generator reads. Claude and GPT are billed through Marketplace
// (per 1M tokens); gpt-oss is billed by Bedrock itself (per 1K tokens). AmazonBedrockService
// only carries bedrock-mantle and reserved rates for the families here, and the gateway calls
// bedrock-runtime.
const (
	awsFoundation = "AmazonBedrockFoundationModels"
	awsBedrock    = "AmazonBedrock"
)

// awsNames maps an id without its geography prefix to the model name the price list uses. A row
// carries no model id, so this is written by hand: a new id stops the generation until it is here,
// whether or not AWS lists the model yet.
var awsNames = map[string]string{
	"anthropic.claude-fable-5":                  "Claude Fable 5",
	"anthropic.claude-fable-5-1":                "Claude Fable 5.1",
	"anthropic.claude-fable-5-2":                "Claude Fable 5.2",
	"anthropic.claude-haiku-4-5-20251001-v1:0":  "Claude Haiku 4.5",
	"anthropic.claude-haiku-5-5":                "Claude Haiku 5.5",
	"anthropic.claude-opus-4-1-20250805-v1:0":   "Claude Opus 4.1",
	"anthropic.claude-opus-4-5-20251101-v1:0":   "Claude Opus 4.5",
	"anthropic.claude-opus-4-6-v1":              "Claude Opus 4.6",
	"anthropic.claude-opus-4-7":                 "Claude Opus 4.7",
	"anthropic.claude-opus-4-8":                 "Claude Opus 4.8",
	"anthropic.claude-opus-5":                   "Claude Opus 5",
	"anthropic.claude-opus-5-5":                 "Claude Opus 5.5",
	"anthropic.claude-sonnet-4-5-20250929-v1:0": "Claude Sonnet 4.5",
	"anthropic.claude-sonnet-4-6":               "Claude Sonnet 4.6",
	"anthropic.claude-sonnet-5":                 "Claude Sonnet 5",
	"anthropic.claude-sonnet-5-5":               "Claude Sonnet 5.5",
	"openai.gpt-5.4":                            "OpenAI GPT-5.4",
	"openai.gpt-5.5":                            "OpenAI GPT-5.5",
	"openai.gpt-5.6-luna":                       "OpenAI GPT-5.6 Luna",
	"openai.gpt-5.6-sol":                        "OpenAI GPT-5.6 Sol",
	"openai.gpt-5.6-terra":                      "OpenAI GPT-5.6 Terra",
	"openai.gpt-6-astra":                        "OpenAI GPT-6 Astra",
	"openai.gpt-6-luna":                         "OpenAI GPT-6 Luna",
	"openai.gpt-6-sol":                          "OpenAI GPT-6 Sol",
	"openai.gpt-6.1-sol":                        "OpenAI GPT-6.1 Sol",
	"openai.gpt-6.1-terra":                      "OpenAI GPT-6.1 Terra",
	"openai.gpt-6.2-astra":                      "OpenAI GPT-6.2 Astra",
	"openai.gpt-6.2-sol":                        "OpenAI GPT-6.2 Sol",
	"openai.gpt-6.3-astra":                      "OpenAI GPT-6.3 Astra",
	"openai.gpt-oss-120b":                       "gpt-oss-120b",
	"openai.gpt-oss-120b-1:0":                   "gpt-oss-120b",
	"openai.gpt-oss-20b":                        "gpt-oss-20b",
	"openai.gpt-oss-20b-1:0":                    "gpt-oss-20b",
	"openai.gpt-oss-safeguard-120b":             "GPT OSS Safeguard 120B",
	"openai.gpt-oss-safeguard-20b":              "GPT OSS Safeguard 20B",
}

// modelsDevRows are the ids reviewed as not listed by AWS in their geography, so priced from
// models.dev. Any other id without an AWS row stops the generation: a renamed display name looks
// the same as an unlisted model, and would quietly drop to the catalogue's rates.
var modelsDevRows = map[string]bool{
	"jp.anthropic.claude-sonnet-5-5": true, // no Sonnet 5.5 row in ap-northeast-1 or -3
}

type regionScope struct {
	model, region string
	global        bool
}

// partialRows are the Regions AWS itself publishes without some of the rates the model has
// elsewhere, checked by hand in the files published 2026-12-12. Any other gap stops the
// generation: a dear Region missing one SKU would lower the maximum without a trace.
var partialRows = map[regionScope][]rateDim{
	{"Claude Opus 4.5", "eu-central-2", false}: {dimInput, dimOutput, dimCacheRead, dimCacheWrite},
	{"Claude Opus 4.5", "eu-west-2", false}:    {dimInput, dimOutput, dimCacheRead, dimCacheWrite},
	{"Claude Opus 4.5", "eu-central-2", true}:  {dimInput, dimOutput, dimCacheRead, dimCacheWrite},
	{"Claude Sonnet 4.5", "ca-west-1", true}:   {dimInput, dimOutput, dimCacheRead, dimCacheWrite},
	{"OpenAI GPT-5.4", "ca-central-1", false}:  {dimCacheRead},
	{"OpenAI GPT-5.4", "ca-west-1", false}:     {dimCacheRead},
}

// longContextThreshold is the only hand-written figure. The price list bills long-context rates
// for these ids but states no threshold, and models.dev states no tier for them. AWS's model cards
// (docs.aws.amazon.com/bedrock/latest/userguide/model-card-openai-gpt-54.html and -55.html) say
// "more than 272K input tokens", applied to the whole request.
var longContextThreshold = map[string]int64{
	"openai.gpt-5.4":    272_000,
	"openai.gpt-5.5":    272_000,
	"us.openai.gpt-5.4": 272_000,
	"us.openai.gpt-5.5": 272_000,
}

// geoRegions is the source Regions (by prefix) whose regional rate a system inference profile of
// that geography bills. A bare id is not here: it takes every Region, GovCloud included, since a
// deployment source can be registered with a us-gov Region.
var geoRegions = map[string][]string{
	"us":     {"us-east-", "us-west-", "ca-"},
	"us-gov": {"us-gov-"},
	"eu":     {"eu-"},
	"au":     {"ap-southeast-2", "ap-southeast-4", "ap-southeast-6"},
	"jp":     {"ap-northeast-1", "ap-northeast-3"},
	"in":     {"ap-south-"},
	"ca":     {"ca-"},
}

var idGeography = regexp.MustCompile(`^([a-z][a-z-]*)\.((?:anthropic|openai)\..*)$`)

// splitID splits a profile id into its geography ("" for a bare id, "global") and the model id.
func splitID(id string) (geo, model string) {
	if m := idGeography.FindStringSubmatch(id); m != nil {
		return m[1], m[2]
	}
	return "", id
}

type rateDim int

const (
	dimInput rateDim = iota
	dimOutput
	dimCacheRead
	dimCacheWrite
	dimCacheWrite1h
	dimCount
)

var dimNames = [dimCount]string{"input", "output", "cache_read", "cache_write", "cache_write_1h"}

// dimInferenceType is the price list's own description of each rate, checked against what the
// usagetype was read as.
var dimInferenceType = [dimCount]string{"Input tokens", "Output tokens", "Prompt cache read input tokens",
	"Prompt cache write input tokens", "Prompt cache write input tokens"}

type awsKey struct {
	model, region string
	global, long  bool
	dim           rateDim
}

// failer is the part of testing.T the generator needs, so a test can read which refusal it got.
type failer interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

// awsPrices holds USD per million tokens of the standard on-demand tier.
type awsPrices struct {
	m         map[awsKey]float64
	published string // newest publicationDate among the rows read
}

// Claude and GPT usagetypes, after the "<REGION>-MP:<REGION>_" prefix, come in two spellings.
var (
	fmPrefix = regexp.MustCompile(`^[A-Z0-9]+-MP:[A-Z0-9]+_`)
	fmCamel  = regexp.MustCompile(`^(InputTokenCount|OutputTokenCount|CacheReadInputTokenCount|CacheWriteInputTokenCount|CacheWrite1hInputTokenCount)(_Global)?-Units$`)
	fmSnake  = regexp.MustCompile(`^(input_tokens|output_tokens|cache_read_tokens|cached_input_tokens|cache_write_tokens|cache_write_tokens_1h|cache_write_tokens_30m)(_long_ctx)?(_global)?_standard-Units$`)
	// fmSkip is what is billed only for requests a provided route does not send: batch, a service
	// tier or latency option (the gateway refuses service_tier), and reserved capacity.
	fmSkip = regexp.MustCompile(`(?i)^(Reserved_|ProvisionedThroughput_)|_(batch|ultrafast|latencyoptimized)-Units$`)
	fmDims = map[string]rateDim{
		"InputTokenCount": dimInput, "input_tokens": dimInput,
		"OutputTokenCount": dimOutput, "output_tokens": dimOutput,
		"CacheReadInputTokenCount": dimCacheRead, "cache_read_tokens": dimCacheRead, "cached_input_tokens": dimCacheRead,
		"CacheWriteInputTokenCount": dimCacheWrite, "cache_write_tokens": dimCacheWrite, "cache_write_tokens_30m": dimCacheWrite,
		"CacheWrite1hInputTokenCount": dimCacheWrite1h, "cache_write_tokens_1h": dimCacheWrite1h,
	}
	ossPrefix = regexp.MustCompile(`^[A-Z0-9]+-`)
	ossUsage  = regexp.MustCompile(`(?i)^(gpt-oss-(?:safeguard-)?[0-9]+b)-(input|output)-tokens$`)
	ossSkip   = regexp.MustCompile(`(?i)-mantle-|-(batch|flex|priority)$`)
)

type awsProduct struct {
	ServiceCode     string `json:"serviceCode"`
	PublicationDate string `json:"publicationDate"`
	Product         struct {
		SKU        string            `json:"sku"`
		Attributes map[string]string `json:"attributes"`
	} `json:"product"`
	Terms map[string]map[string]struct {
		PriceDimensions map[string]struct {
			Unit         string            `json:"unit"`
			BeginRange   string            `json:"beginRange"`
			EndRange     string            `json:"endRange"`
			PricePerUnit map[string]string `json:"pricePerUnit"`
		} `json:"priceDimensions"`
	} `json:"terms"`
}

// readAWSPrices reads <serviceCode>.json files (the output of `aws pricing get-products
// --service-code <code> --output json`, every page) from dir.
func readAWSPrices(t failer, dir string) awsPrices {
	t.Helper()
	files := map[string][]byte{}
	for _, code := range []string{awsFoundation, awsBedrock} {
		b, err := os.ReadFile(filepath.Join(dir, code+".json"))
		if err != nil {
			t.Fatal(err)
		}
		files[code] = b
	}
	return parseAWSPrices(t, files)
}

func parseAWSPrices(t failer, files map[string][]byte) awsPrices {
	t.Helper()
	names := map[string]bool{}
	for _, n := range awsNames {
		names[n] = true
	}
	out := awsPrices{m: map[awsKey]float64{}}
	skus := map[string]bool{}
	spellings := map[awsKey][]string{}
	for _, code := range []string{awsFoundation, awsBedrock} {
		var doc struct {
			PriceList []json.RawMessage `json:"PriceList"`
			NextToken string            `json:"NextToken"`
		}
		if err := json.Unmarshal(files[code], &doc); err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		if doc.NextToken != "" {
			t.Fatalf("%s: the download stops at a page boundary (NextToken); fetch every page", code)
		}
		read := 0
		for _, raw := range doc.PriceList {
			// The CLI writes each product as a JSON string.
			var s string
			if json.Unmarshal(raw, &s) == nil {
				raw = json.RawMessage(s)
			}
			var p awsProduct
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatalf("%s: %v", code, err)
			}
			if p.ServiceCode != code {
				t.Fatalf("%s.json holds a product of service %q", code, p.ServiceCode)
			}
			// A SKU read twice means a page was joined twice, so the file cannot be trusted.
			if p.Product.SKU == "" || skus[p.Product.SKU] {
				t.Fatalf("%s: SKU %q is missing or appears twice", code, p.Product.SKU)
			}
			skus[p.Product.SKU] = true
			a := p.Product.Attributes
			name := a["model"]
			if !names[name] {
				continue
			}
			var (
				k    awsKey
				unit string
				mult float64
			)
			switch code {
			case awsFoundation:
				prefix := fmPrefix.FindString(a["usagetype"])
				if prefix == "" {
					t.Fatalf("%s: usagetype %q is not understood", name, a["usagetype"])
				}
				u := a["usagetype"][len(prefix):]
				if fmSkip.MatchString(u) {
					continue
				}
				if m := fmCamel.FindStringSubmatch(u); m != nil {
					k = awsKey{dim: fmDims[m[1]], global: m[2] != ""}
				} else if m := fmSnake.FindStringSubmatch(u); m != nil {
					k = awsKey{dim: fmDims[m[1]], long: m[2] != "", global: m[3] != ""}
				} else {
					t.Fatalf("%s: usagetype %q is not understood; extend the generator", name, a["usagetype"])
				}
				unit, mult = "1M tokens", 1
			case awsBedrock:
				u := ossPrefix.ReplaceAllString(a["usagetype"], "")
				if ossSkip.MatchString(u) {
					continue
				}
				m := ossUsage.FindStringSubmatch(u)
				if m == nil || !strings.EqualFold(m[1], strings.ReplaceAll(name, " ", "-")) || a["provider"] != "OpenAI" {
					t.Fatalf("%s: usagetype %q is not understood; extend the generator", name, a["usagetype"])
				}
				k = awsKey{dim: dimInput}
				if strings.EqualFold(m[2], "output") {
					k.dim = dimOutput
				}
				unit, mult = "1K tokens", 1000
			}
			k.model, k.region = name, a["regionCode"]
			if k.region == "" || a["inferenceType"] != dimInferenceType[k.dim] || a["feature"] != "On-demand Inference" {
				t.Fatalf("%s: %s: region %q, inferenceType %q, feature %q do not match the usagetype",
					name, a["usagetype"], k.region, a["inferenceType"], a["feature"])
			}
			price, err := onDemandPrice(p, unit)
			if err != nil {
				t.Fatalf("%s: %s: %v", name, a["usagetype"], err)
			}
			price = r6(price * mult)
			// Two SKUs for one rate are accepted only as the two spellings of its usagetype at one
			// price (Claude Haiku 4.5 in ap-south-1 and -2 is listed both ways).
			if old, ok := out.m[k]; ok {
				if old != price {
					t.Fatalf("%s: %s: two rates, %v and %v", name, a["usagetype"], old, price)
				}
				if slices.Contains(spellings[k], a["usagetype"]) {
					t.Fatalf("%s: %s: listed twice", name, a["usagetype"])
				}
			}
			spellings[k] = append(spellings[k], a["usagetype"])
			out.m[k] = price
			out.published = max(out.published, p.PublicationDate)
			read++
		}
		if read == 0 {
			t.Fatalf("%s.json has no rate for any mapped model: wrong or empty download", code)
		}
	}
	checkRegionsComplete(t, out)
	return out
}

// checkRegionsComplete requires every Region that prices a model (per global or regional scope) to
// price every rate any other Region does, long-context ones included.
func checkRegionsComplete(t failer, p awsPrices) {
	t.Helper()
	type rate struct {
		dim  rateDim
		long bool
	}
	all := map[regionScope]map[rate]bool{} // keyed with an empty region
	byRegion := map[regionScope]map[rate]bool{}
	for k := range p.m {
		for sc, m := range map[regionScope]map[regionScope]map[rate]bool{
			{model: k.model, global: k.global}:                   all,
			{model: k.model, region: k.region, global: k.global}: byRegion,
		} {
			if m[sc] == nil {
				m[sc] = map[rate]bool{}
			}
			m[sc][rate{k.dim, k.long}] = true
		}
	}
	var gaps []string
	for sc, have := range byRegion {
		for r := range all[regionScope{model: sc.model, global: sc.global}] {
			if !have[r] && !slices.Contains(partialRows[sc], r.dim) {
				gaps = append(gaps, fmt.Sprintf("%s in %s (global %v): no %s rate (long context %v)",
					sc.model, sc.region, sc.global, dimNames[r.dim], r.long))
			}
		}
	}
	if len(gaps) > 0 {
		slices.Sort(gaps)
		t.Fatalf("Regions missing rates that other Regions have; download again, or add a checked gap to partialRows:\n%s",
			strings.Join(gaps, "\n"))
	}
}

// onDemandPrice is the single flat on-demand price of a product, in unit.
func onDemandPrice(p awsProduct, unit string) (float64, error) {
	terms := p.Terms["OnDemand"]
	if len(p.Terms) != 1 || len(terms) != 1 {
		return 0, fmt.Errorf("want one on-demand term, got %d term kinds and %d on-demand terms", len(p.Terms), len(terms))
	}
	for _, term := range terms {
		if len(term.PriceDimensions) != 1 {
			return 0, fmt.Errorf("want one price dimension, got %d", len(term.PriceDimensions))
		}
		for _, d := range term.PriceDimensions {
			if d.Unit != unit || d.BeginRange != "0" || d.EndRange != "Inf" {
				return 0, fmt.Errorf("unit %q range %s..%s, want a flat price per %s", d.Unit, d.BeginRange, d.EndRange, unit)
			}
			v, err := strconv.ParseFloat(d.PricePerUnit["USD"], 64)
			if err != nil || !(v > 0) || math.IsInf(v, 1) {
				return 0, fmt.Errorf("no positive USD price: %v", d.PricePerUnit)
			}
			return v, nil
		}
	}
	return 0, fmt.Errorf("unreachable")
}

// rateSet is the distinct rates AWS states for one dimension across the source Regions of an id.
type rateSet [dimCount]map[float64][]string

// scope collects the rates id can be billed at, split into base and long-context. listed is false
// when AWS has no standard on-demand row at all for the model in the id's geography.
func (p awsPrices) scope(t failer, id string) (base, long rateSet, listed, hasLong bool) {
	t.Helper()
	geo, model := splitID(id)
	name, ok := awsNames[model]
	if !ok {
		t.Fatalf("%s: no AWS model name; add %q to awsNames", id, model)
	}
	prefixes, known := geoRegions[geo]
	if geo != "" && geo != "global" && !known {
		t.Fatalf("%s: geography %q is not understood; add its source Regions to geoRegions", id, geo)
	}
	for k, v := range p.m {
		if k.model != name || k.global != (geo == "global") {
			continue
		}
		if known && !slicesHasPrefix(prefixes, k.region) {
			continue
		}
		s := &base
		if k.long {
			s, hasLong = &long, true
		}
		if s[k.dim] == nil {
			s[k.dim] = map[float64][]string{}
		}
		s[k.dim][v] = append(s[k.dim][v], k.region)
		listed = true
	}
	return base, long, listed, hasLong
}

func slicesHasPrefix(prefixes []string, region string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(region, p) {
			return true
		}
	}
	return false
}
