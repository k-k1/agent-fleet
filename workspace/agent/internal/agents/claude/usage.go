package claude

import (
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitepoch"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitwire"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagewin"
)

// Claude subscription usage (the 5-hour + weekly bars claude shows in its /usage view)
// surfaced for the Console's WsBar chip. Source: the rate_limits block claude passes to
// its statusLine command on every render, captured locally by `workspace-agent
// statusline` (see statusline.go). There is NO network call — the previous approach hit
// the unofficial /api/oauth/usage endpoint, which is aggressively IP-rate-limited (429)
// and hid the chip. This local read mirrors how codex reads its rate_limits.

// usageWindow is one limit window: percent used (0–100) and the ISO reset instant
// (the Console formats it as a relative "N hours/N days left" + an absolute date-time).
// Stale marks a window whose capture is older than the window itself: the percent is
// then a guess, not a reading (see adjustWindow), and the Console shows it as unknown.
type usageWindow struct {
	Pct      float64 `json:"pct"`
	ResetsAt string  `json:"resetsAt"`
	Stale    bool    `json:"stale,omitempty"`
}

// HandleUsage serves GET /claude/usage for the Console's WsBar chip. It converts the
// last captured rate_limits into the chip's window shape; `authed` reflects whether a
// subscription token is present, so the Console keeps the chip visible (degraded) even
// before the first capture (a fresh session that hasn't made an API call yet).
func HandleUsage(w http.ResponseWriter, r *http.Request) {
	authed := oauthToken() != ""
	cap, at := currentCapture()
	// The account is read and recorded once for this response: the legacy epoch stamp and the
	// `limits` envelope below describe the same login.
	captured, haveLimits := limitwire.Capture("claude", LimitReading, time.Now())

	out := map[string]any{"ok": false, "authed": authed}
	// Plan (subscription tier) + account for the chip's popover — the rate_limits capture
	// has neither, so read them from `claude auth status` (cached). Only when signed in.
	if authed {
		if p := Plan(); p != "" {
			out["plan"] = p
		}
		if u := Account(); u != "" {
			out["user"] = u
		}
	}
	if cap != nil {
		now := time.Now().UTC()
		var fh, sd *usageWindow
		if cap.FiveHour != nil && cap.FiveHour.ResetsAt > 0 {
			fh = adjustWindow(cap.FiveHour.UsedPercent, 5*60, cap.FiveHour.ResetsAt, now)
		}
		if cap.SevenDay != nil && cap.SevenDay.ResetsAt > 0 {
			sd = adjustWindow(cap.SevenDay.UsedPercent, 7*24*60, cap.SevenDay.ResetsAt, now)
		}
		out["fiveHour"], out["sevenDay"] = fh, sd
		if fh != nil || sd != nil {
			out["ok"] = true
			if !at.IsZero() {
				out["ageSec"] = int(time.Since(at).Seconds())
			}
			if haveLimits {
				limitepoch.AnnotateFrom(out, captured.Stamp, cap.observedAt())
			}
		}
	}
	// The per-window envelope (ADR 0148 decision 1), whether or not there is a reading: an
	// epoch alone is what clears the previous account's values after a re-login.
	if haveLimits {
		out["limits"] = captured.Snapshot("claude")
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// adjustWindow maps one captured rate-limit window onto a usageWindow, correcting for
// staleness. A capture is a snapshot from the last statusLine render; if its window has
// since reset (resetEpoch is at/before now), the recorded % no longer applies — so we
// zero it and roll the reset forward by whole windows to the next boundary. A window
// still in the future passes through unchanged. (Same semantics as codex's adjustWindow.)
//
// The rolled-forward window is also flagged Stale, because 0% is an ASSUMPTION, not a
// reading: it holds only if nothing was spent since the capture, and the quota is shared
// with everything else on the account (claude.ai, another machine). Worse, capture stops
// entirely when the statusLine command breaks — and then this same rollforward produced a
// confident "0%, resets at 20:50" while the account was actually at 14%. Percent and
// reset instant alone can't distinguish "genuinely idle" from "we stopped looking", so
// say which one it is instead of dressing a guess up as a measurement.
func adjustWindow(pct float64, windowMin int, resetEpoch int64, now time.Time) *usageWindow {
	pct, reset, stale := usagewin.Adjust(pct, windowMin, time.Unix(resetEpoch, 0).UTC(), now)
	return &usageWindow{Pct: pct, ResetsAt: reset.Format(time.RFC3339), Stale: stale}
}

// oauthToken reads the subscription OAuth access token from the credentials file claude
// maintains under its config dir. "" when absent. Used only as the "signed in" signal
// for the chip — we no longer call any usage endpoint with it. The file itself is read
// (and stat-cached) by authexpiry.go, which owns the one parse of it.
func oauthToken() string {
	c, ok := readCreds()
	if !ok {
		return ""
	}
	return c.ClaudeAiOauth.AccessToken
}
