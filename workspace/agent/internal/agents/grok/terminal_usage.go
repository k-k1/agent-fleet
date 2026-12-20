package grok

import (
	"context"
	"encoding/json"
	"log"
	"os/exec"
	"strconv"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// The transcript counts turns. Terminal tokens come from the CLI's saved usage, just as
// Managed tokens come from the ACP result, so a transcript fold must not count them again.
func (agentImpl) UsageMeasured() string { return usagex.MeasuredNone }

func recordTerminalUsage(m session.Meta, sid string, started, stopped time.Time) {
	if !usagex.Enabled() || started.IsZero() || !validID(sid) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin(), disableAutoUpdate, "usage", sid)
	cmd.Dir = m.Dir
	cmd.Env = cliEnv(Home())
	cmd.WaitDelay = time.Second
	raw, err := cmd.Output()
	if err != nil {
		log.Printf("grok: could not query Terminal turn usage: %v", err)
		return
	}
	row, ok := terminalUsageRow(m, sid, started, stopped, raw)
	if !ok {
		log.Print("grok: saved usage did not identify the completed Terminal turn")
		return
	}
	if err := usagex.AppendRows([]usagex.Record{row}); err != nil {
		log.Printf("grok: could not record Terminal turn usage: %v", err)
	}
}

func terminalUsageRow(m session.Meta, sid string, started, stopped time.Time, raw []byte) (usagex.Record, bool) {
	var report struct {
		SessionID string `json:"sessionId"`
		Turns     []struct {
			Number      int       `json:"turnNumber"`
			Ended       time.Time `json:"endedAt"`
			Model       string    `json:"primaryModelId"`
			Input       *int      `json:"inputTokens"`
			Output      *int      `json:"outputTokens"`
			CacheRead   int       `json:"cachedReadTokens"`
			CacheCreate int       `json:"cacheCreationTokens"`
		}
	}
	if json.Unmarshal(raw, &report) != nil || report.SessionID != sid {
		return usagex.Record{}, false
	}
	// The saved list contains earlier turns on either driver and has no hook prompt ID.
	// A single report inside the observed Terminal prompt interval proves which turn is ours.
	matching := -1
	for i, turn := range report.Turns {
		if turn.Ended.IsZero() || turn.Ended.Before(started) || turn.Ended.After(stopped) {
			continue
		}
		if matching >= 0 {
			return usagex.Record{}, false
		}
		matching = i
	}
	if matching < 0 {
		return usagex.Record{}, false
	}
	turn := report.Turns[matching]
	if turn.Number <= 0 || turn.Input == nil || turn.Output == nil || *turn.Input < 0 ||
		*turn.Output < 0 || turn.CacheRead < 0 || turn.CacheRead > *turn.Input || turn.CacheCreate < 0 {
		return usagex.Record{}, false
	}
	key := "grok-terminal:" + sid + ":" + strconv.Itoa(turn.Number)
	fresh := *turn.Input - turn.CacheRead
	row := usagex.Record{
		TS: turn.Ended.UTC().Format(time.RFC3339), Call: key, Key: key,
		Feature: usagex.FeatureSession, Kind: Kind, Ref: m.Name,
		Origin: session.OriginOf(m), OriginConv: m.OriginConv,
		ModelRaw: turn.Model, Model: turn.Model, ModelReq: modelID(m.Model), ModelSrc: usagex.ModelReported,
		In: fresh, Out: *turn.Output, CacheRead: turn.CacheRead, CacheCreate: turn.CacheCreate,
		Spend: usagex.Spend(fresh, turn.CacheCreate, *turn.Output), Measured: usagex.MeasuredPartial, OK: true,
		TokensOnly: true,
	}
	if turn.Model == "" {
		row.Model, row.ModelSrc = usagex.ModelFallback(row.ModelReq)
	}
	if m.LaunchRoute != nil {
		row.Route, row.Connection = m.LaunchRoute.Route, m.LaunchRoute.Binding
	}
	return row, true
}
