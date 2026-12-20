package grok

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func TestTerminalUsageSelectsOnlyTheObservedPrompt(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)
	stop := start.Add(10 * time.Second)
	m := session.Meta{Name: "s-grok-usage", Model: "requested", LaunchRoute: &routes.Launch{
		Route: routes.RouteCursorLogin, Binding: "grok-login@fixture",
	}}
	turn := func(number int, at time.Time) string {
		return fmt.Sprintf(`{"turnNumber":%d,"endedAt":%q,"primaryModelId":"actual","inputTokens":12,"outputTokens":3,"cachedReadTokens":2,"cacheCreationTokens":1}`,
			number, at.Format(time.RFC3339Nano))
	}
	report := func(sid string, turns ...string) []byte {
		return []byte(fmt.Sprintf(`{"sessionId":%q,"turns":[%s]}`, sid, strings.Join(turns, ",")))
	}
	old := turn(8, start.Add(-time.Second))
	current := turn(9, start.Add(time.Second))
	future := turn(10, stop.Add(time.Second))
	row, ok := terminalUsageRow(m, testSID, start, stop, report(testSID, old, current, future))
	if !ok || row.Key != "grok-terminal:"+testSID+":9" || row.Ref != m.Name ||
		row.Model != "actual" || row.ModelReq != m.Model || row.In != 10 || row.Out != 3 ||
		row.CacheRead != 2 || row.CacheCreate != 1 || row.Spend != 14 || row.Route != m.LaunchRoute.Route ||
		row.Connection != m.LaunchRoute.Binding || !row.TokensOnly || row.Measured != usagex.MeasuredPartial {
		t.Fatalf("unexpected usage row: %+v, ok = %v", row, ok)
	}
	for name, raw := range map[string][]byte{
		"invalid JSON":          []byte(`{"sessionId":`),
		"older or newer prompt": report(testSID, old, future),
		"wrong conversation":    report(nestedSID, current),
		"ambiguous":             report(testSID, current, turn(10, start.Add(2*time.Second))),
		"missing end time":      report(testSID, strings.Replace(current, `"endedAt":"`+start.Add(time.Second).Format(time.RFC3339Nano)+`",`, "", 1)),
		"missing input":         report(testSID, strings.Replace(current, `"inputTokens":12,`, "", 1)),
		"missing output":        report(testSID, strings.Replace(current, `"outputTokens":3,`, "", 1)),
		"negative output":       report(testSID, strings.Replace(current, `"outputTokens":3`, `"outputTokens":-3`, 1)),
		"no turn number":        report(testSID, turn(0, start.Add(time.Second))),
		"excess cache read":     report(testSID, strings.Replace(current, `"cachedReadTokens":2`, `"cachedReadTokens":13`, 1)),
		"negative cache create": report(testSID, strings.Replace(current, `"cacheCreationTokens":1`, `"cacheCreationTokens":-1`, 1)),
	} {
		t.Run(name, func(t *testing.T) {
			if row, ok := terminalUsageRow(m, testSID, start, stop, raw); ok {
				t.Fatalf("accepted unattributed or incomplete usage: %+v", row)
			}
		})
	}
}
