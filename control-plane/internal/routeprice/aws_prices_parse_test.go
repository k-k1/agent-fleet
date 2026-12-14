package routeprice

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// fmRow is one synthetic product of `aws pricing get-products`. usage is what follows the region
// prefix; the inferenceType and feature default to the ones the usagetype implies.
type fmRow struct {
	model, region, usage string
	price                string
	unit, inference      string
}

func awsFile(code string, rows ...fmRow) []byte {
	var list []string
	for _, r := range rows {
		unit, inf, feature := r.unit, r.inference, "On-demand Inference"
		usage := "USE1-MP:USE1_" + r.usage
		if code == awsBedrock {
			usage = "USE1-" + r.usage
		}
		if unit == "" {
			unit = map[string]string{awsFoundation: "1M tokens", awsBedrock: "1K tokens"}[code]
		}
		if inf == "" {
			switch u := strings.ToLower(r.usage); {
			case strings.Contains(u, "cacheread") || strings.Contains(u, "cache_read") || strings.Contains(u, "cached_input"):
				inf = dimInferenceType[dimCacheRead]
			case strings.Contains(u, "cachewrite") || strings.Contains(u, "cache_write"):
				inf = dimInferenceType[dimCacheWrite]
			case strings.Contains(u, "output"):
				inf = dimInferenceType[dimOutput]
			default:
				inf = dimInferenceType[dimInput]
			}
		}
		if strings.Contains(r.usage, "atch") {
			feature = "Batch Inference"
		}
		b, _ := json.Marshal(map[string]any{
			"serviceCode": code, "publicationDate": "2026-01-02T00:00:00Z",
			"product": map[string]any{"attributes": map[string]string{"model": r.model, "regionCode": r.region,
				"usagetype": usage, "inferenceType": inf, "feature": feature, "provider": "OpenAI"}},
			"terms": map[string]any{"OnDemand": map[string]any{"t": map[string]any{"priceDimensions": map[string]any{
				"d": map[string]any{"unit": unit, "beginRange": "0", "endRange": "Inf",
					"pricePerUnit": map[string]string{"USD": r.price}}}}}},
		})
		list = append(list, string(b))
	}
	b, _ := json.Marshal(map[string]any{"PriceList": list})
	return b
}

// filler keeps each file non-empty for a test that only cares about the other.
var (
	fillerFM  = fmRow{model: "Claude Opus 5", region: "us-east-1", usage: "InputTokenCount-Units", price: "1"}
	fillerOSS = fmRow{model: "gpt-oss-20b", region: "us-east-1", usage: "gpt-oss-20b-input-tokens", price: "1"}
)

func parse(t failer, fm, oss []fmRow) awsPrices {
	t.Helper()
	return parseAWSPrices(t, map[string][]byte{
		awsFoundation: awsFile(awsFoundation, append(fm, fillerFM)...),
		awsBedrock:    awsFile(awsBedrock, append(oss, fillerOSS)...),
	})
}

// opusRows prices "Claude Opus 5.5" at in/out/cr/cw/cw1h in one region, scope "" or "_Global".
func opusRows(region, scope string, in, out, cr, cw, cw1h string) []fmRow {
	var rows []fmRow
	for usage, p := range map[string]string{"InputTokenCount": in, "OutputTokenCount": out, "CacheReadInputTokenCount": cr,
		"CacheWriteInputTokenCount": cw, "CacheWrite1hInputTokenCount": cw1h} {
		rows = append(rows, fmRow{model: "Claude Opus 5.5", region: region, usage: usage + scope + "-Units", price: p})
	}
	return rows
}

func catalogueOf(id string, cost string) []byte {
	return []byte(fmt.Sprintf(`{"amazon-bedrock":{"models":{%q:{"cost":%s,"limit":{"context":1000000,"output":128000}}}}}`, id, cost))
}

const opusCost = `{"input":4,"output":20,"cache_read":0.2,"cache_write":5}`

func TestAWSRatesByScope(t *testing.T) {
	var fm []fmRow
	fm = append(fm, opusRows("us-east-1", "", "4", "20", "0.2", "5", "8")...)
	fm = append(fm, opusRows("us-gov-west-1", "", "4.8", "24", "0.24", "6", "9.6")...)
	fm = append(fm, opusRows("ap-northeast-1", "", "4.4", "22", "0.22", "5.5", "8.8")...)
	fm = append(fm, opusRows("us-east-1", "_Global", "3", "15", "0.15", "3.75", "6")...)
	// A dearer batch or ultrafast rate is never read.
	fm = append(fm,
		fmRow{model: "Claude Opus 5.5", region: "us-east-1", usage: "InputTokenCount_Batch-Units", price: "100"},
		fmRow{model: "Claude Opus 5.5", region: "us-east-1", usage: "input_tokens_ultrafast-Units", price: "100"},
		fmRow{model: "Claude Opus 5.5", region: "us-east-1", usage: "Reserved_1Month_InputTPM_Geo-Units", price: "100", unit: "1M TPM Hour"})
	aws := parse(t, fm, nil)
	for id, c := range map[string]struct {
		cost string
		want float64
	}{
		"anthropic.claude-opus-5-5":        {opusCost, 4.8},
		"us.anthropic.claude-opus-5-5":     {opusCost, 4},
		"jp.anthropic.claude-opus-5-5":     {`{"input":4.4,"output":22,"cache_read":0.22,"cache_write":5.5}`, 4.4},
		"global.anthropic.claude-opus-5-5": {`{"input":3,"output":15,"cache_read":0.15,"cache_write":3.75}`, 3},
	} {
		tb := buildTable(t, catalogueOf(id, c.cost), aws)
		if len(tb.Models) != 1 || tb.Models[0].Input != c.want || tb.Models[0].RateSource != RateSourceAWS {
			t.Errorf("%s: %+v, want input %v from AWS", id, tb.Models, c.want)
		}
	}
}

func TestAWSOssRatesAreConvertedPerMillion(t *testing.T) {
	oss := []fmRow{
		{model: "gpt-oss-120b", region: "us-east-1", usage: "gpt-oss-120b-input-tokens", price: "0.00015"},
		{model: "gpt-oss-120b", region: "eu-west-2", usage: "gpt-oss-120b-input-tokens", price: "0.00023"},
		{model: "gpt-oss-120b", region: "us-east-1", usage: "gpt-oss-120b-output-tokens", price: "0.0006"},
		// Mantle and service tiers are other endpoints and requests.
		{model: "gpt-oss-120b", region: "us-east-1", usage: "openai.gpt-oss-120b-mantle-input-tokens-standard", price: "9"},
		{model: "gpt-oss-120b", region: "us-east-1", usage: "gpt-oss-120b-input-tokens-priority", price: "9"},
	}
	tb := buildTable(t, catalogueOf("openai.gpt-oss-120b-1:0", `{"input":0.15,"output":0.6}`), parse(t, nil, oss))
	if m := tb.Models[0]; m.Input != 0.23 || m.Output != 0.6 {
		t.Errorf("rates = %+v, want 0.23/0.6 per million", m.Rates)
	}
}

func TestAWSFallbackToModelsDev(t *testing.T) {
	tb := buildTable(t, catalogueOf("jp.anthropic.claude-sonnet-5-5", `{"input":2.2,"output":11}`),
		parse(t, opusRows("us-east-1", "", "4", "20", "0.2", "5", "8"), nil))
	if m := tb.Models[0]; m.RateSource != RateSourceModelsDev || m.Input != 2.2 || m.CacheWrite1h != 4.4 {
		t.Errorf("row = %+v, want models.dev rates and source", m)
	}
}

func TestGeneratorRefuses(t *testing.T) {
	aws := func(t failer, extra ...fmRow) awsPrices {
		return parse(t, append(opusRows("us-east-1", "", "4", "20", "0.2", "5", "8"), extra...), nil)
	}
	build := func(id, cost string, extra ...fmRow) func(t failer) {
		return func(t failer) { buildTable(t, catalogueOf(id, cost), aws(t, extra...)) }
	}
	long := fmRow{model: "Claude Opus 5.5", region: "us-east-1", usage: "input_tokens_long_ctx_standard-Units", price: "8"}
	const us = "us.anthropic.claude-opus-5-5"
	for name, c := range map[string]struct {
		f    func(t failer)
		want string
	}{
		"rates disagree": {build(us, `{"input":4,"output":99}`), "models.dev says"},
		"rate AWS lacks": {func(t failer) {
			rows := []fmRow{{model: "Claude Opus 5.5", region: "us-east-1", usage: "InputTokenCount-Units", price: "4"},
				{model: "Claude Opus 5.5", region: "us-east-1", usage: "OutputTokenCount-Units", price: "20"}}
			buildTable(t, catalogueOf(us, opusCost), parse(t, rows, nil))
		}, "models.dev says"},
		"unmapped id":           {build("us.anthropic.claude-nova-9", opusCost), "no AWS model name"},
		"unknown geography":     {build("apac.anthropic.claude-opus-5-5", opusCost), "geography"},
		"long ctx no threshold": {build(us, opusCost, long), "no threshold"},
		"tier AWS lacks":        {build(us, `{"input":4,"output":20,"tiers":[{"input":8,"output":30,"tier":{"type":"context","size":5}}]}`), "no long-context rate"},
		"unknown usagetype": {build(us, opusCost, fmRow{model: "Claude Opus 5.5", region: "us-east-1",
			usage: "input_tokens_standard_v2-Units", price: "1"}), "not understood"},
		"wrong unit": {build(us, opusCost, fmRow{model: "Claude Opus 5.5", region: "us-west-2",
			usage: "InputTokenCount-Units", price: "1", unit: "1K tokens"}), "want a flat price"},
		"inference type mismatch": {build(us, opusCost, fmRow{model: "Claude Opus 5.5", region: "us-west-2",
			usage: "InputTokenCount-Units", price: "1", inference: "Output tokens"}), "do not match"},
		"two rates for one key": {build(us, opusCost, fmRow{model: "Claude Opus 5.5", region: "us-east-1",
			usage: "input_tokens_standard-Units", price: "9"}), "two rates"},
		"truncated download": {func(t failer) {
			parseAWSPrices(t, map[string][]byte{
				awsFoundation: []byte(`{"PriceList":[],"NextToken":"x"}`), awsBedrock: awsFile(awsBedrock, fillerOSS)})
		}, "page boundary"},
		"wrong file": {func(t failer) {
			parseAWSPrices(t, map[string][]byte{
				awsFoundation: awsFile(awsBedrock, fillerOSS), awsBedrock: awsFile(awsBedrock, fillerOSS)})
		}, "holds a product of service"},
	} {
		msg := fatalMessage(c.f)
		if !strings.Contains(msg, c.want) {
			t.Errorf("%s: fatal %q, want %q", name, msg, c.want)
		}
	}
}
