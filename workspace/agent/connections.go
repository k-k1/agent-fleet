package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memberorigin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/svnx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/teamsx"
	"log"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/jirax"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/opencode"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/kinds"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routepolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/zabbixmcp"
)

// Connections hold the per-user provider credentials the Workspace consumes:
// git provider tokens (HTTPS) and the Claude OAuth token. They live in the
// user's home — the container's isolation boundary — inside the encrypted store
// (internal/secrets). The Control Plane delegates here and never holds secrets itself.
// See plan / docs/06 §6.7-6.8, docs/07 §7.3.

// gitHosts maps a supported provider host to its default git username. GitHub
// accepts any non-empty username with a token, so we use the conventional
// "x-access-token"; Bitbucket requires the user's Atlassian email, so there is
// no default and the caller must supply one.
var gitHosts = map[string]string{
	"github.com":    "x-access-token",
	"bitbucket.org": "",
}

// handleConnectionsGet reports connection status per provider, never secrets.
func handleConnectionsGet(w http.ResponseWriter, r *http.Request) {
	s, err := secrets.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	jirax.BackfillForStatus(s)
	teamsx.DropExpiredPending(s)
	github := gitConnStatus(s, "github.com")
	ghConnected, _ := github["connected"].(bool)
	out := map[string]any{
		"github":     github,
		"bitbucket":  bitbucketStatus(s),
		"internal":   internalGitStatus(s),
		"forges":     gitx.ForgeStatuses(s), // GitLab and Gitea / Forgejo, one entry per connected host
		"jira":       jiraStatus(s),         // where work items are fetched from (docs/log/80 P1)
		"pagerduty":  pagerdutyStatus(s),
		"grafana":    grafanaStatus(s),
		"cloudwatch": cloudwatchStatus(s),
		"aws":        awsMCPStatus(s),
		"zabbix":     zabbixStatus(s),
		"discord":    discordStatus(s),
		"slack":      slackStatus(s),
		"teams":      teamsx.StatusOf(s),
		"svn":        svnx.ConnStatus(s), // saved SVN servers (urlPrefix + username; docs/log/41)
	}
	// One entry per agent kind, under its kind name (agents.ConnectionStatuser). copilot rides on
	// the GitHub connection (docs/log/36 contract): no flow of its own.
	// A kind the credential policy forbids altogether has no entry (ADR 0138 D10a): its card, its
	// login and its install controls are not offered. The GitHub entry above is never hidden: git
	// is not a model route, and only copilot's own entry speaks for copilot-login.
	// A kind the member switched off with agentEnabled is left out the same way (the member layer);
	// the Console's reset line is what turns it back on. lcpp's older lcppEnabled is not applied here
	// yet: its entry carries the switch the lcpp card turns it back on with, until that switch moves
	// to the reset line (#4169, P5/P6).
	hide, hiding := routepolicy.Hiding()
	out["provider_keys"] = providerKeysStatus(s, hide, hiding)
	for k, st := range agentConnectionStatuses(agents.StatusInputs{Secrets: s, GithubConnected: ghConnected}) {
		// A harness whose per-connection route the policy allows on an approved host keeps its entry,
		// so the member can add a connection there (AddableOnEndpoint names no host).
		if hiding && hide.HidesKind(kindRoutesOf(k)) && !slices.ContainsFunc(kindRoutesOf(k), hide.AddableOnEndpoint) ||
			len(kindRoutesOf(k)) > 0 && !uiprefs.AgentEnabled(k) {
			continue
		}
		// The member's endpoint on a host the policy does not approve is kept but not shown
		// (D14a): its entry says only that nothing usable is connected, never the URL or the model
		// it found, so the page can offer the entry on an approved host.
		if hiding && slices.Contains(kindRoutesOf(k), routes.RouteMemberLlamacpp) && !hide.Allows(routes.RouteMemberLlamacpp) {
			st = map[string]any{"enabled": uiprefs.LcppEnabled(), "connected": false}
		}
		// The key names opencode's entry lists follow the same rule as provider_keys: one whose
		// every route the policy forbids is kept but not listed (D14a).
		if m, ok := st.(map[string]any); ok && hiding {
			if envs, ok := m["envs"].([]string); ok {
				shown := make([]string, 0, len(envs))
				for _, env := range envs {
					if opencode.KeyListed(hide, env) {
						shown = append(shown, env)
					}
				}
				m = maps.Clone(m)
				m["envs"] = shown
				st = m
			}
		}
		out[k] = st
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// providerKeysStatus is GET /connections' provider_keys entry: the names (never the keys) of the
// provider API keys in the store opencode serves from, which claude's anthropic-api route reads
// too (ADR 0138 D16, decision 3a: the Anthropic key is shown under Anthropic on the same slot).
// It is not a harness's entry, so a harness the policy forbids or the member switched off does not
// take it away from the other harness that uses the key. A key whose every route the policy
// forbids is kept but not listed (D14a), and the opencode.ai key stays on opencode's own entry.
func providerKeysStatus(s *secrets.Data, hide routepolicy.Policy, hiding bool) map[string]any {
	envs := []string{}
	for env := range s.Opencode {
		if env == opencode.KeyEnvOpencode {
			continue
		}
		if hiding && !opencode.KeyListed(hide, env) {
			continue
		}
		envs = append(envs, env)
	}
	slices.Sort(envs)
	return map[string]any{"envs": envs}
}

// agentConnectionStatuses is every registered kind's GET /connections entry, keyed by kind.
// A kind without agents.ConnectionStatuser, or whose status is nil, has no entry.
func agentConnectionStatuses(in agents.StatusInputs) map[string]any {
	return collectStatuses(kinds.All(), func(k string) (agents.ConnectionStatuser, bool) {
		a, ok := agentreg.Lookup(k)
		if !ok {
			return nil, false
		}
		c, ok := a.(agents.ConnectionStatuser)
		return c, ok
	}, in)
}

// collectStatuses asks every kind at the same time, so the request costs the slowest kind
// rather than the sum of the CLI-backed ones. Each kind writes its own slot; the map is
// built after the join.
func collectStatuses(ks []string, lookup func(string) (agents.ConnectionStatuser, bool), in agents.StatusInputs) map[string]any {
	res := make([]any, len(ks))
	var wg sync.WaitGroup
	for i, k := range ks {
		c, ok := lookup(k)
		if !ok {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A worker goroutine is outside net/http's per-request recover: a panic here would
			// end the whole Agent. Drop that kind's entry, as a failed request would have.
			defer func() {
				if r := recover(); r != nil {
					log.Printf("connections: %s status panicked: %v", k, r)
				}
			}()
			if st := c.ConnectionStatus(in); st != nil {
				res[i] = st
			}
		}()
	}
	wg.Wait()
	out := map[string]any{}
	for i, k := range ks {
		if res[i] != nil {
			out[k] = res[i]
		}
	}
	return out
}

// warmAgentStatuses starts every kind's slow status probe in the background at Agent start.
func warmAgentStatuses() {
	for _, k := range kinds.All() {
		if a, ok := agentreg.Lookup(k); ok {
			if w, ok := a.(agents.StatusWarmer); ok {
				w.WarmStatus()
			}
		}
	}
}

// discordStatus reports the chat-bridge Discord connection (docs/log/37 P1) — never
// the token. Echoes the destination mode (channel/dm), the cached bot name, and
// the enabled event groups so the card can render the current selection.
func discordStatus(s *secrets.Data) map[string]any {
	d := s.Discord
	if d == nil || d.Token == "" {
		return map[string]any{"connected": false}
	}
	m := map[string]any{"connected": true}
	m["notify"] = !d.NotifyOff // master mute state (default on) for the notification toggle
	if d.BotName != "" {
		m["botName"] = d.BotName
	}
	if d.ChannelID != "" {
		m["mode"] = "channel"
		m["channelId"] = d.ChannelID // for the card's edit form to prefill (not a secret to its owner)
	} else {
		m["mode"] = "dm"
	}
	if d.Threads {
		m["threads"] = true
		// Console-input mirror (docs/log/37 Fix ②): default-on, so echo the resolved state
		// (not just when off) for the card's edit-form prefill.
		m["mirrorInput"] = !d.MirrorInputOff
	}
	if d.MentionUserID != "" {
		m["mention"] = true
		m["mentionUserId"] = d.MentionUserID // edit-form prefill
	}
	if d.Receive {
		m["receive"] = true
	}
	if d.FullText {
		m["fullText"] = true
	}
	// docs/log/37 P3, brought forward: signal that the standing fleet-operator thread is provisioned so
	// the card can show an "operator" pill (present only once the thread was actually opened).
	if ref, ok := bridge.OperatorState(); ok && ref.Thread != "" {
		m["operator"] = true
	}
	events := d.Events
	if len(events) == 0 {
		events = bridge.EventKeys
	}
	m["events"] = events
	return m
}

// handleDiscordInspect (POST /connections/discord/inspect {token}) is step 1 of
// the card's setup wizard: validate the pasted bot token and hand back the bot
// name plus a ready-made invite URL (application id resolved from the token),
// so the user never touches the OAuth2 URL Generator. Nothing is stored yet.
func handleDiscordInspect(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnDiscordTokenRequired, "enter a bot token")
		return
	}
	botName, err := bridge.DiscordBotName(token)
	if errors.Is(err, bridge.ErrUnauthorized) {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnDiscordTokenInvalid, "Discord rejected the bot token")
		return
	}
	if err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "discord_unreachable", err.Error())
		return
	}
	app, err := bridge.DiscordAppInfo(token)
	if err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "discord_unreachable", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"botName": botName, "applicationId": app.ID, "inviteUrl": bridge.DiscordInviteURL(app.ID),
	})
}

// handleDiscordGuilds (POST /connections/discord/guilds {token}) is step 2: the
// card polls it after showing the invite link and renders a channel picker the
// moment the bot lands in a guild. Text channels only; no privileged intents.
func handleDiscordGuilds(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnDiscordTokenRequired, "enter a bot token")
		return
	}
	gs, err := bridge.DiscordGuilds(token)
	if err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "discord_unreachable", err.Error())
		return
	}
	out := []map[string]any{}
	for _, g := range gs {
		chs, err := bridge.DiscordGuildChannels(token, g.ID)
		if err != nil {
			continue // e.g. missing view permission in this guild — skip, keep the rest
		}
		var cl []map[string]string
		for _, c := range chs {
			cl = append(cl, map[string]string{"id": c.ID, "name": c.Name})
		}
		entry := map[string]any{"id": g.ID, "name": g.Name, "channels": cl}
		// Owner = the user's own id in the recommended "your private server"
		// setup (docs/log/37 P1.5) — the card auto-fills the mention target from it,
		// so no Developer Mode / Copy-ID is ever needed. Best-effort.
		if owner, err := bridge.DiscordGuildOwner(token, g.ID); err == nil && owner != "" {
			entry["ownerId"] = owner
			if name, err := bridge.DiscordUserName(token, owner); err == nil {
				entry["ownerName"] = name
			}
		}
		out = append(out, entry)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"guilds": out})
}

type discordConnReq struct {
	Token         string   `json:"token"`
	ChannelID     string   `json:"channelId"`
	UserID        string   `json:"userId"`
	Events        []string `json:"events"`
	Threads       bool     `json:"threads"`       // thread-per-session (channel mode)
	MentionUserID string   `json:"mentionUserId"` // @mentioned per notification (channel mode)
	Lang          string   `json:"lang"`          // Console locale at connect time ("ja"/"en")
	Receive       bool     `json:"receive"`       // inbound: route thread replies back (docs/log/37 P2a)
	FullText      bool     `json:"fullText"`      // post the answer-ready turn body (docs/log/37 full-text bridge)
	// MirrorInput echoes Console-typed prompts into the session thread (docs/log/37 Fix ②).
	// A pointer so an omitted field means "default" (on) rather than false — the card
	// always sends it, but an older/edit request that leaves it out keeps the default.
	MirrorInput *bool `json:"mirrorInput"`
	// NotifyOff is the master mute (personal settings > notifications, and the card). A pointer so
	// an omitted field preserves the stored value on an edit; the toggle sends it explicitly.
	NotifyOff *bool `json:"notifyOff"`
}

// discordSnowflakeRe matches a Discord snowflake id — catches names/mentions
// pasted where an id belongs (both destinations are numeric ids).
var discordSnowflakeRe = regexp.MustCompile(`^[0-9]{5,25}$`)

// handlePutDiscordConn stores the user's Discord bot token + destination in the
// encrypted store (docs/log/37 P1; the same three pieces as the PagerDuty card). Exactly one
// destination: a guild channel id, or the user's own Discord user id for DMs
// (the identity binding of docs/log/37 contract 5). The token is validated against the
// Discord API when reachable — a network failure saves anyway (outbound may be
// restricted; sends will surface in the daemon log), but a 401/403 rejects.
//
// Edit-after-connect: when the token is OMITTED and a connection already exists,
// this patches the existing one — the stored token (and destination, if the
// request also omits it) is reused, so the card can change notification settings /
// toggles without re-pasting the token or re-picking the channel.
func handlePutDiscordConn(w http.ResponseWriter, r *http.Request) {
	var req discordConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	s, err := secrets.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	token := strings.TrimSpace(req.Token)
	channelID := strings.TrimSpace(req.ChannelID)
	userID := strings.TrimSpace(req.UserID)
	// Patch mode: no token in the request → reuse the stored connection's token, and
	// reuse its destination too when the request left that blank (an events/toggles edit).
	editing := token == "" && s.Discord != nil && s.Discord.Token != ""
	if token == "" {
		if !editing {
			httpx.WriteErr(w, http.StatusBadRequest, errCodeConnDiscordTokenRequired, "enter a bot token")
			return
		}
		token = s.Discord.Token
		if channelID == "" && userID == "" {
			channelID, userID = s.Discord.ChannelID, s.Discord.UserID
		}
	}
	if (channelID == "") == (userID == "") {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnDiscordDestRequired, "set exactly one of channel id / user id")
		return
	}
	if id := firstNonEmpty(channelID, userID); !discordSnowflakeRe.MatchString(id) {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnDiscordDestInvalid, "destination must be a numeric Discord id")
		return
	}
	var events []string
	for _, ev := range req.Events {
		if bridge.EventEnabled(bridge.EventKeys, ev) { // known key?
			events = append(events, ev)
		}
	}
	if len(events) == len(bridge.EventKeys) {
		events = nil // all on — store the compact "everything" default
	}
	mention := strings.TrimSpace(req.MentionUserID)
	if mention != "" && !discordSnowflakeRe.MatchString(mention) {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnDiscordDestInvalid, "mention target must be a numeric Discord id")
		return
	}
	// Reuse the cached bot name on an edit (token unchanged); only a fresh token needs
	// the /users/@me round-trip to validate + name it.
	botName := ""
	if editing {
		botName = s.Discord.BotName
	} else {
		n, err := bridge.DiscordBotName(token)
		if errors.Is(err, bridge.ErrUnauthorized) {
			httpx.WriteErr(w, http.StatusBadRequest, errCodeConnDiscordTokenInvalid, "Discord rejected the bot token")
			return
		}
		botName = n
	}
	// Notification language rides the Console's active locale; anything but "en"
	// renders Japanese (pre-lang connections included — this deployment's default).
	lang := ""
	if req.Lang == "en" {
		lang = "en"
	}
	// Console-input mirror (docs/log/37 Fix ②): ON by default in channel+thread mode.
	// Preserve the stored value on an edit that omits the field; an explicit value wins.
	mirrorOff := editing && s.Discord != nil && s.Discord.MirrorInputOff
	if req.MirrorInput != nil {
		mirrorOff = !*req.MirrorInput
	}
	// Master mute (notifications on/off). Preserve the stored value on an edit that omits it.
	notifyOff := editing && s.Discord != nil && s.Discord.NotifyOff
	if req.NotifyOff != nil {
		notifyOff = *req.NotifyOff
	}
	creds := &secrets.DiscordCreds{Token: token, ChannelID: channelID, UserID: userID,
		BotName: botName, Events: events, Lang: lang,
		// Channel-mode extras (docs/log/37 P1.5 / P2a); meaningless for DM, so not stored there.
		// Receive (P2a inbound) rides thread mode — replies arrive in session threads.
		Threads: channelID != "" && req.Threads, MentionUserID: mention,
		Receive: channelID != "" && req.Receive,
		// Full-text mode (docs/log/37 full-text bridge) works in either destination mode —
		// the body posts to the channel/thread or the DM alike.
		FullText:  req.FullText,
		NotifyOff: notifyOff,
		// Mirror opt-out is meaningful only alongside thread mode.
		MirrorInputOff: channelID != "" && req.Threads && mirrorOff}
	if channelID == "" {
		creds.MentionUserID = ""
	}
	// Resolve the DM channel eagerly so the first notification doesn't pay the
	// round-trip; reuse the cached one on an edit, else a failure is tolerated.
	if userID != "" {
		if editing && s.Discord.DMChannelID != "" && s.Discord.UserID == userID {
			creds.DMChannelID = s.Discord.DMChannelID
		} else if ch, err := bridge.DiscordResolveDM(token, userID); err == nil {
			creds.DMChannelID = ch
		}
	}
	s.Discord = creds
	if err := s.Save(); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	res := discordStatus(s)
	// Fire one synchronous test notification on a FRESH connect so "did it arrive?" is
	// answered on the spot — but NOT on a settings edit (the card auto-saves each toggle,
	// so a test per change would spam the channel). Saved either way; a failed test (e.g.
	// missing channel permission) is surfaced to the card, not treated as a bad config.
	if !editing {
		// Pick the Discord provider by name — positional ps[0] would hit Slack when
		// Discord is excluded (e.g. NotifyOff) and falsely report the test as sent.
		for _, p := range bridge.Providers(s, nil, nil) {
			if p.Name() != "discord" {
				continue
			}
			if err := p.Send(bridge.Message{Kind: "bridge-test"}); err != nil {
				res["testError"] = err.Error()
			} else {
				res["test"] = "sent"
			}
			break
		}
	}
	// docs/log/37 P3, brought forward: with receive + channel mode, stand up (or reuse) the dedicated
	// fleet-operator thread + conversation so @mentions route to the operator assistant.
	// Async + best-effort — it does its own Discord round-trips, so it must not slow the
	// PUT or fail the connect (reuse across reconnects avoids duplicate threads).
	if creds.Receive && creds.ChannelID != "" {
		go provisionDiscordOperator(creds.Token, creds.ChannelID, creds.Lang)
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func handleDeleteDiscordConn(w http.ResponseWriter, r *http.Request) {
	s, err := secrets.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	s.Discord = nil
	if err := s.Save(); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	bridge.ResetThreads()        // stale session↔thread mappings die with the connection
	bridge.ResetOperatorThread() // drop the operator thread coordinates (the conv is kept)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "discord"})
}

// pagerdutyStatus reports whether a PagerDuty API key is stored (never the key
// itself), plus the non-secret host override so the UI can show EU vs global.
func pagerdutyStatus(s *secrets.Data) map[string]any {
	if s.PagerDuty == nil || s.PagerDuty.APIKey == "" {
		return map[string]any{"connected": false}
	}
	m := map[string]any{"connected": true}
	if s.PagerDuty.Host != "" {
		m["host"] = s.PagerDuty.Host
	}
	return m
}

type pagerdutyConnReq struct {
	APIKey string `json:"apiKey"`
	Host   string `json:"host"`
}

// handlePutPagerDutyConn stores the user's PagerDuty API key in the encrypted
// store (docs/log/25 Phase 1). The key is consumed only by `mcp-run pagerduty`,
// which injects it as env into `uvx pagerduty-mcp` at spawn — it never lands in
// any MCP config file. A read-only PagerDuty key is recommended (see guide).
func handlePutPagerDutyConn(w http.ResponseWriter, r *http.Request) {
	var req pagerdutyConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	key := strings.TrimSpace(req.APIKey)
	if key == "" {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnAPIKeyRequired, "enter an API key")
		return
	}
	s, err := secrets.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	s.PagerDuty = &secrets.PagerDutyCreds{APIKey: key, Host: strings.TrimSpace(req.Host)}
	if err := s.Save(); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, pagerdutyStatus(s))
}

func handleDeletePagerDutyConn(w http.ResponseWriter, r *http.Request) {
	s, err := secrets.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	s.PagerDuty = nil
	if err := s.Save(); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "pagerduty"})
}

// grafanaStatus reports whether a Grafana connection is stored, plus the
// non-secret instance URL so the UI can show which Grafana it points at
// (self-hosted / Cloud / AMG workspace endpoint). Never the token.
//
// The top-level fields describe the first connection, the one the card edits; connections lists
// every stored one with its id and label (#5778), the first one first, also when the first is
// not usable.
func grafanaStatus(s *secrets.Data) map[string]any {
	conns := []map[string]any{}
	for _, c := range s.GrafanaConns() {
		conns = append(conns, opsConnEntry(c.OpsConnMeta, map[string]any{"url": c.URL}))
	}
	if s.Grafana == nil || s.Grafana.URL == "" || s.Grafana.Token == "" {
		return map[string]any{"connected": false, "connections": conns}
	}
	return map[string]any{"connected": true, "url": s.Grafana.URL, "connections": conns}
}

// opsConnEntry is one element of a status's connections list: the connection's own fields
// plus its id and label. Never a secret.
func opsConnEntry(m secrets.OpsConnMeta, fields map[string]any) map[string]any {
	delete(fields, "connected")
	fields["id"] = m.ID
	fields["label"] = m.Label
	return fields
}

type grafanaConnReq struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// handlePutGrafanaConn stores the user's Grafana URL + service-account token in
// the encrypted store (docs/log/25). The token is consumed only by `mcp-run grafana`,
// which injects it as env into mcp-grafana at spawn (read-only flags enforced
// there). A Viewer-permission service account is recommended; for Amazon Managed
// Grafana the token expires after at most 30 days and must be re-pasted.
func handlePutGrafanaConn(w http.ResponseWriter, r *http.Request) {
	var req grafanaConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	url := strings.TrimRight(strings.TrimSpace(req.URL), "/")
	token := strings.TrimSpace(req.Token)
	if url == "" || token == "" {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnGrafanaFields, "enter the Grafana URL and service account token")
		return
	}
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnURLScheme, "URL must start with http(s)://")
		return
	}
	var status map[string]any
	if err := secrets.Update(func(s *secrets.Data) error {
		c := secrets.GrafanaCreds{URL: url, Token: token}
		// The card edits the first connection: keep its id and label, which a launcher
		// reference may name (#5778). A new one gets an id of its own, so a reference to a
		// removed connection that answered to PrimaryOpsConnID cannot reach it.
		if s.Grafana != nil {
			c.OpsConnMeta = s.Grafana.OpsConnMeta
			s.Grafana = &c
		} else if _, err := s.PutGrafanaConn(c); err != nil {
			return err
		}
		status = grafanaStatus(s)
		return nil
	}); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

// handleDeleteGrafanaConn disconnects Grafana as the card shows it: every stored connection,
// not only the first one the card edits (#5778).
func handleDeleteGrafanaConn(w http.ResponseWriter, r *http.Request) {
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Grafana, s.GrafanaMore = nil, nil
		return nil
	}); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "grafana"})
}

// --- Zabbix (#6132) ----------------------------------------------------------------------

// zabbixStatus is grafanaStatus for Zabbix: the frontend URL and the Zabbix user of each
// connection, never the password.
func zabbixStatus(s *secrets.Data) map[string]any {
	conns := []map[string]any{}
	for _, c := range s.ZabbixConns() {
		conns = append(conns, opsConnEntry(c.OpsConnMeta, map[string]any{"url": c.URL, "user": c.User}))
	}
	if s.Zabbix == nil || s.Zabbix.URL == "" || s.Zabbix.User == "" || s.Zabbix.Password == "" {
		return map[string]any{"connected": false, "connections": conns}
	}
	return map[string]any{"connected": true, "url": s.Zabbix.URL, "user": s.Zabbix.User, "connections": conns}
}

type zabbixConnReq struct {
	URL      string `json:"url"`
	User     string `json:"user"`
	Password string `json:"password"`
}

// zabbixConnOf checks a request's fields. An empty URL is left as it is (an edit of a labelled
// connection keeps the stored one); anything else has to be an https URL with a host, since the
// password goes to it. ok=false means the error response is written.
func zabbixConnOf(w http.ResponseWriter, req zabbixConnReq) (secrets.ZabbixConn, bool) {
	raw := strings.TrimSpace(req.URL)
	var u string
	if raw != "" {
		// Stored as the frontend's base: a page URL pasted from the browser keeps neither
		// its page (the API path is built on it) nor its query and fragment (which may hold
		// a token and are shown back in GET /connections).
		norm, err := zabbixmcp.ZabbixFrontendURL(raw)
		p, perr := url.Parse(norm)
		if err != nil || perr != nil || p.Scheme != "https" || p.Hostname() == "" || p.User != nil {
			httpx.WriteErr(w, http.StatusBadRequest, errCodeConnZabbixHTTPS, "the Zabbix URL must start with https:// and name a host")
			return secrets.ZabbixConn{}, false
		}
		u = norm
	}
	// The password is kept as typed: a password may begin or end with a space.
	return secrets.ZabbixConn{URL: u, User: strings.TrimSpace(req.User), Password: req.Password}, true
}

// handlePutZabbixConn stores the first Zabbix connection, as handlePutGrafanaConn does for
// Grafana. The password is read only by `mcp-run zabbix`, which logs in with it.
func handlePutZabbixConn(w http.ResponseWriter, r *http.Request) {
	var req zabbixConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	c, ok := zabbixConnOf(w, req)
	if !ok {
		return
	}
	if c.URL == "" || c.User == "" || c.Password == "" {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnZabbixFields, "enter the Zabbix URL, user and password")
		return
	}
	var status map[string]any
	if err := secrets.Update(func(s *secrets.Data) error {
		if s.Zabbix != nil {
			c.OpsConnMeta = s.Zabbix.OpsConnMeta
			s.Zabbix = &c
		} else if _, err := s.PutZabbixConn(c); err != nil {
			return err
		}
		status = zabbixStatus(s)
		return nil
	}); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

// handleDeleteZabbixConn removes every Zabbix connection, as the card's Disconnect means.
func handleDeleteZabbixConn(w http.ResponseWriter, r *http.Request) {
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Zabbix, s.ZabbixMore = nil, nil
		return nil
	}); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "zabbix"})
}

// --- llama.cpp: the member's own LAN connection (docs/log/107) ------------------------
//
// Unlike every other card in this file, lcpp has no service to authenticate against on
// save — the URL is validated for SHAPE only (http(s):// + a host), never dialed here.
// Whether it actually answers is a separate, explicit action (handleCheckLcppConn below),
// the same split Muse's "check for update" affordance makes between "save the setting" and
// "ask the thing about itself".

// lcppStatus reports the member's llama.cpp connection: the existing display setting
// (enabled, docs/log/105 §106.2, unrelated to whether a connection is configured) plus,
// when one is stored, connected=true and the URL. NEVER the API key — GET /connections
// must not leak a secret, which TestConnectionsGetNeverLeaksLcppAPIKey pins.
func lcppStatus(s *secrets.Data) map[string]any {
	out := map[string]any{"enabled": uiprefs.LcppEnabled(), "connected": false}
	if s.Lcpp != nil && s.Lcpp.URL != "" {
		out["connected"] = true
		out["url"] = s.Lcpp.URL
		// binding: the endpoint's non-secret binding (ADR 0138 D5b, a MAC of the URL and key), the
		// connection reference a default route on member-llamacpp is saved with. The Agent holds a
		// launch on that default to this very endpoint (checkDefaultFixed), so the Console needs it
		// to save one.
		out["binding"] = credbind.Endpoint(routes.RouteMemberLlamacpp, s.Lcpp.URL, s.Lcpp.APIKey)
		// reachable: the last OBSERVED outcome, never a fresh dial — this handler is on a hot
		// path (see the doc comment above) and must not itself pay a LAN round trip.
		// lcppMemberObservedReachable (engines.go) reads a fact this process already learned,
		// from the launch-menu's lcppMemberFetchModelsCached or an explicit POST
		// /connections/lcpp/check. Omitted entirely when nothing has observed it yet — "unknown"
		// and "unreachable" must not collapse into the same false, or the card/pill would read
		// red for every member the moment their workspace starts.
		if ok, known := lcppMemberObservedReachable(); known {
			out["reachable"] = ok
		}
		// model/model_count: the model the last real /v1/models read actually found — see
		// lcppMemberReachable's doc comment (engines.go) for why this exists: a member can swap
		// the LAN box under the same URL, and a single-model llama-server does not read the
		// request's own `model` field, so nothing else would ever surface the change. Omitted
		// entirely when no model is known, same "absence, not a lie" rule as reachable above.
		if model, count, ok := lcppMemberObservedModel(); ok {
			out["model"] = model
			if count > 1 {
				out["model_count"] = count
			}
		}
	}
	return out
}

// lcppConnReq is the wire shape of PUT /connections/lcpp. APIKey is optional — an
// unauthenticated llama-server on a LAN is a real, common setup — but URL is required:
// clearing the connection is DELETE /connections/lcpp, not an empty PUT, so an empty PUT
// never has to be read as either "no change" or "disable".
type lcppConnReq struct {
	URL    string `json:"url"`
	APIKey string `json:"apiKey"`
}

// normalizeLcppURL validates and normalizes the member's llama-server URL: http(s) scheme,
// a host, and stored WITHOUT a trailing "/v1" — engines.go's harnessEngineToken appends /v1
// itself for the chat mount, and the window/check probes need the bare base for /props. A
// URL pasted WITH a trailing /v1 (the shape most OpenAI-compatible client configs use) is
// still accepted; only the stored form is normalized.
func normalizeLcppURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	trimmed = strings.TrimSuffix(trimmed, "/v1")
	trimmed = strings.TrimRight(trimmed, "/")
	if trimmed == "" {
		return "", errors.New("enter the connection URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("URL must start with http(s)://")
	}
	return trimmed, nil
}

func handlePutLcppConn(w http.ResponseWriter, r *http.Request) {
	var req lcppConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	normalized, err := normalizeLcppURL(req.URL)
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnLcppURLRequired, err.Error())
		return
	}
	// A member's own endpoint is the member-llamacpp route (ADR 0138 D12, credential entry): it
	// is not added while the policy forbids it, which under a restriction is unless its host is
	// an approved self-hosted endpoint (§2).
	if ref := agents.CredentialEntryRefusalAt(routepolicy.HostOf(normalized), routes.RouteMemberLlamacpp); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	conn := &secrets.LcppConn{URL: normalized, APIKey: strings.TrimSpace(req.APIKey)}
	var status map[string]any
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Lcpp = conn
		status = lcppStatus(s)
		return nil
	}); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	lcppMemberCacheReset()
	httpx.WriteJSON(w, http.StatusOK, status)
}

func handleDeleteLcppConn(w http.ResponseWriter, r *http.Request) {
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Lcpp = nil
		return nil
	}); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	lcppMemberCacheReset()
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "lcpp"})
}

// lcppCheckTimeout bounds POST /connections/lcpp/check — a synchronous button click against
// a LAN box that may simply be off, so it must fail fast (same reasoning as
// lcppMemberClient's own 3s, engines.go).
const lcppCheckTimeout = 5 * time.Second

// handleCheckLcppConn (POST /connections/lcpp/check) dials the STORED connection directly —
// never a connection typed but not yet saved, so there is no masked-API-key ambiguity to
// resolve (GET /connections never echoes the key back, so a re-typed request body could not
// reliably carry it). Reports build_info and the real window the same way lcppMemberWindow
// does (engines.go) plus the model id list, and — unlike lcppModels' cached path — always
// asks live: this is an explicit "check now" action, not the launch menu.
func handleCheckLcppConn(w http.ResponseWriter, r *http.Request) {
	s, err := secrets.Load()
	if err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	if s.Lcpp == nil || s.Lcpp.URL == "" {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnLcppURLRequired, "no connection configured")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lcppCheckTimeout)
	defer cancel()
	conn := *s.Lcpp
	props, propsOK := lcppMemberProbeProps(ctx, conn)
	models, modelsOK := lcppMemberFetchModels(ctx, conn)
	// This is itself an observation (an explicit "check now" dial) — record it the same way
	// lcppMemberFetchModelsCached's own real fetch does, so a card/pill that has never seen the
	// launch-menu path yet still learns the answer the moment somebody presses this button.
	reachable := propsOK || modelsOK
	lcppMemberRecordReachable(reachable)
	lcppMemberRecordModel(models)
	if !reachable {
		httpx.WriteErr(w, http.StatusBadGateway, "lcpp_check_failed", "the connection did not answer /props or /v1/models")
		return
	}
	nctx := props.DefaultGenerationSettings.NCtx
	if nctx <= 0 {
		for _, m := range models {
			if m.NCtx > 0 {
				nctx = m.NCtx
				break
			}
		}
	}
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"build_info": props.BuildInfo,
		"n_ctx":      nctx,
		"models":     ids,
	})
}

// cloudwatchStatus reports the stored CloudWatch settings (all non-secret — see
// awsProfileStatus).
func cloudwatchStatus(s *secrets.Data) map[string]any {
	conns := []map[string]any{}
	for _, c := range s.CloudWatchConns() {
		conns = append(conns, opsConnEntry(c.OpsConnMeta, awsProfileStatus(c.AWSProfileRef)))
	}
	if s.CloudWatch == nil || s.CloudWatch.Profile == "" {
		return map[string]any{"connected": false, "connections": conns}
	}
	m := awsProfileStatus(s.CloudWatch.AWSProfileRef)
	m["connections"] = conns
	return m
}

// awsProfileConnReq is the wire shape shared by the AWS-profile-backed ops
// integrations (CloudWatch / AWS MCP): the Console's SSM profile picker sends the
// picked profile's non-secret SSO meta, or just a profile name for a manual entry.
type awsProfileConnReq struct {
	Profile   string `json:"profile"`
	Region    string `json:"region"`
	StartURL  string `json:"startUrl"`
	SSORegion string `json:"ssoRegion"`
	AccountID string `json:"accountId"`
	RoleName  string `json:"roleName"`
}

// awsProfileRef validates and normalizes the request into the stored form. It
// writes the error response itself and reports ok=false, so a handler is just
// "decode → this → store". Two rejections, both of which would otherwise fail much
// later and much less legibly: an empty profile, and SSO meta without its region
// (the generated aws config would be unusable).
func (req awsProfileConnReq) awsProfileRef(w http.ResponseWriter) (secrets.AWSProfileRef, bool) {
	profile := awsProfileRe.ReplaceAllString(strings.TrimSpace(req.Profile), "-")
	if profile == "" || profile == "-" {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnAWSProfileRequired, "specify an AWS profile")
		return secrets.AWSProfileRef{}, false
	}
	startURL := strings.TrimSpace(req.StartURL)
	if startURL != "" && strings.TrimSpace(req.SSORegion) == "" {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnSSORegionMissing, "no SSO region (check the SSM profile configuration)")
		return secrets.AWSProfileRef{}, false
	}
	return secrets.AWSProfileRef{
		Profile:   profile,
		Region:    strings.TrimSpace(req.Region),
		StartURL:  startURL,
		SSORegion: strings.TrimSpace(req.SSORegion),
		AccountID: strings.TrimSpace(req.AccountID),
		RoleName:  strings.TrimSpace(req.RoleName),
	}, true
}

// awsProfileStatus is the non-secret echo shared by those cards: profile / region
// (they select the credential chain, they don't hold it) and sso=true for an
// SSM-linked profile (the ops aws config is generated from the stored SSO meta).
func awsProfileStatus(p secrets.AWSProfileRef) map[string]any {
	m := map[string]any{"connected": true, "profile": p.Profile}
	if p.Region != "" {
		m["region"] = p.Region
	}
	if p.StartURL != "" {
		m["sso"] = true
	}
	return m
}

// awsProfileRe strips characters unsafe for an ~/.aws/config profile
// header — the same sanitization as the CP's ssmProfileName (control-plane/
// ssm.go), so an SSM profile label yields the same profile name here as in an
// SSM session's config.
var awsProfileRe = regexp.MustCompile(`[^A-Za-z0-9._@-]+`)

// handlePutCloudWatchConn stores the AWS profile the CloudWatch MCP should use
// (docs/log/25). No secret is stored: auth is the AWS credential chain (the user's
// `aws sso login`, same as ssm sessions). Two shapes:
//   - SSO meta present (startUrl and friends, via the Console's SSM profile picker):
//     a durable ops aws config is generated from the meta (SSM profiles live in
//     per-session isolated configs, invisible to a bare AWS_PROFILE), here at
//     connect time and again at every mcp-run spawn.
//   - Profile name only: assumed to exist in the member's own ~/.aws.
func handlePutCloudWatchConn(w http.ResponseWriter, r *http.Request) {
	var req awsProfileConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ref, ok := req.awsProfileRef(w)
	if !ok {
		return
	}
	// Update, not Load then Save: a snapshot taken before another writer added or removed a
	// connection would put the old list back (#5778). The ops config is materialized inside it
	// (mcp-run also regenerates it per spawn) so the user can `aws sso login` against it before
	// the first chat turn.
	var status map[string]any
	synced := false
	err := secrets.Update(func(s *secrets.Data) error {
		c := secrets.CloudWatchConn{AWSProfileRef: ref}
		if s.CloudWatch != nil {
			c.OpsConnMeta = s.CloudWatch.OpsConnMeta
			s.CloudWatch = &c
		} else if _, err := s.PutCloudWatchConn(c); err != nil {
			return err
		}
		synced = true
		if err := syncOpsAWS("cloudwatch", cloudwatchAWSConns, s, opsSSOFirstID(ref, cloudwatchAWSConns(s))); err != nil {
			return err
		}
		status = cloudwatchStatus(s)
		return nil
	})
	if err != nil && synced {
		resyncOpsAWS("cloudwatch", cloudwatchAWSConns)
	}
	if writeOpsErr(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

// handleDeleteCloudWatchConn removes every CloudWatch connection, as handleDeleteGrafanaConn does.
func handleDeleteCloudWatchConn(w http.ResponseWriter, r *http.Request) {
	synced := false
	if err := secrets.Update(func(s *secrets.Data) error {
		synced = true
		s.CloudWatch, s.CloudWatchMore = nil, nil
		return syncOpsAWS("cloudwatch", cloudwatchAWSConns, s, "")
	}); err != nil {
		if synced {
			resyncOpsAWS("cloudwatch", cloudwatchAWSConns)
		}
		writeOpsErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "cloudwatch"})
}

// opsSSOFirstID is the id of the first connection, the one a card saves, when the card saved it
// SSO-linked and so needs its login file; "" otherwise.
func opsSSOFirstID(ref secrets.AWSProfileRef, conns []mcpx.OpsAWSConn) string {
	if ref.StartURL == "" || len(conns) == 0 {
		return ""
	}
	return conns[0].ID
}

// awsMCPStatus reports the stored Agent Toolkit for AWS settings. Same non-secret
// echo as CloudWatch plus the two knobs the card renders: the MCP service endpoint
// region and whether the mutating tools were opted into.
func awsMCPStatus(s *secrets.Data) map[string]any {
	conns := []map[string]any{}
	for _, c := range s.AWSConns() {
		conns = append(conns, opsConnEntry(c.OpsConnMeta, awsConnFields(c)))
	}
	if s.AWS == nil || s.AWS.Profile == "" {
		return map[string]any{"connected": false, "connections": conns}
	}
	m := awsConnFields(*s.AWS)
	m["connections"] = conns
	return m
}

func awsConnFields(c secrets.AWSConn) map[string]any {
	m := awsProfileStatus(c.AWSProfileRef)
	m["endpoint"] = awsMCPEndpoint(c.Endpoint)
	m["write"] = c.Write
	return m
}

type awsMCPConnReq struct {
	awsProfileConnReq
	Endpoint string `json:"endpoint"`
	Write    bool   `json:"write"`
}

// awsMCPEndpoints are the regions AWS publishes the MCP Server in. Constrained to a
// list rather than free text: the value goes into a hostname AND into the SigV4
// signing region, so a typo would fail as a connection error with no hint of why.
var awsMCPEndpoints = []string{"us-east-1", "eu-central-1"}

// awsMCPEndpoint normalizes a requested endpoint region, falling back to the default
// for empty or unknown input.
func awsMCPEndpoint(region string) string {
	for _, r := range awsMCPEndpoints {
		if strings.TrimSpace(region) == r {
			return r
		}
	}
	return mcpx.AWSMCPDefaultEndpoint
}

// handlePutAWSMCPConn stores the AWS profile + endpoint the AWS MCP proxy should use
// (docs/log/25 §AWS MCP). Profile handling is identical to CloudWatch — no secret, SSO
// meta materialized into a durable ops config. `write` is the one addition: it opts
// into the mutating tools (call_aws / run_script), so it is stored explicitly and
// echoed back for the card to show.
func handlePutAWSMCPConn(w http.ResponseWriter, r *http.Request) {
	var req awsMCPConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ref, ok := req.awsProfileRef(w)
	if !ok {
		return
	}
	var status map[string]any
	synced := false
	err := secrets.Update(func(s *secrets.Data) error {
		c := secrets.AWSConn{
			AWSProfileRef: ref,
			Endpoint:      awsMCPEndpoint(req.Endpoint),
			Write:         req.Write,
		}
		if s.AWS != nil {
			c.OpsConnMeta = s.AWS.OpsConnMeta
			s.AWS = &c
		} else if _, err := s.PutAWSConn(c); err != nil {
			return err
		}
		synced = true
		if err := syncOpsAWS("aws", awsAWSConns, s, opsSSOFirstID(ref, awsAWSConns(s))); err != nil {
			return err
		}
		status = awsMCPStatus(s)
		return nil
	})
	if err != nil && synced {
		resyncOpsAWS("aws", awsAWSConns)
	}
	if writeOpsErr(w, err) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

// handleDeleteAWSMCPConn removes every AWS connection, as handleDeleteGrafanaConn does.
func handleDeleteAWSMCPConn(w http.ResponseWriter, r *http.Request) {
	synced := false
	if err := secrets.Update(func(s *secrets.Data) error {
		synced = true
		s.AWS, s.AWSMore = nil, nil
		return syncOpsAWS("aws", awsAWSConns, s, "")
	}); err != nil {
		if synced {
			resyncOpsAWS("aws", awsAWSConns)
		}
		writeOpsErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": "aws"})
}

// internalGitStatus reports the tenant's self-hosted git provider (docs/reference/
// internal-git-provider). It is CP-managed (the token is injected, not user-set),
// so it reports connected whenever the CP seeded a credential for the internal
// host. Absent AF_INTERNAL_GIT_HOST (internal git disabled) it is not connected.
func internalGitStatus(s *secrets.Data) map[string]any {
	host := internalGitHost()
	if host == "" {
		return map[string]any{"connected": false}
	}
	e, ok := s.Git[host]
	if !ok {
		return map[string]any{"connected": false, "host": host}
	}
	return map[string]any{"connected": true, "host": host, "username": firstNonEmpty(e.User, "x-access-token")}
}

// bitbucketStatus reports connected for either path: a pasted token (Git entry)
// or stored OAuth refresh creds (used via the cred helper). It surfaces the real
// Bitbucket account, resolved once from the API and cached in the store (so the
// polled endpoint doesn't re-fetch); on resolve failure it falls back to the
// stored email (token paste) or a placeholder (OAuth).
func bitbucketStatus(s *secrets.Data) map[string]any {
	if e, ok := s.Git["bitbucket.org"]; ok {
		m := map[string]any{"connected": true}
		if (e.Login == "" || e.Email == "") && e.Token != "" {
			if auth, err := gitx.BitbucketAuthHeader(s); err == nil {
				if h, email, err := gitx.BitbucketAccount(auth); err == nil && h != "" {
					e.Login, e.Email = h, email
					s.Git["bitbucket.org"] = e
					_ = s.Save()
				}
			}
		}
		if name := firstNonEmpty(e.Login, e.User); name != "" {
			m["username"] = name
		}
		if e.Email != "" {
			m["email"] = e.Email
		}
		id := s.GitIdentity["bitbucket.org"]
		m["commitName"] = firstNonEmpty(id.Name, e.Login)
		m["commitEmail"] = firstNonEmpty(id.Email, e.Email)
		return m
	}
	if s.Bitbucket != nil {
		m := map[string]any{"connected": true}
		if s.Bitbucket.Account == "" || s.Bitbucket.Email == "" {
			if auth, err := gitx.BitbucketAuthHeader(s); err == nil {
				if h, email, err := gitx.BitbucketAccount(auth); err == nil && h != "" {
					s.Bitbucket.Account, s.Bitbucket.Email = h, email
					_ = s.Save()
				}
			}
		}
		m["username"] = firstNonEmpty(s.Bitbucket.Account, "x-token-auth (oauth)")
		if s.Bitbucket.Email != "" {
			m["email"] = s.Bitbucket.Email
		}
		id := s.GitIdentity["bitbucket.org"]
		m["commitName"] = firstNonEmpty(id.Name, s.Bitbucket.Account)
		m["commitEmail"] = firstNonEmpty(id.Email, s.Bitbucket.Email)
		return m
	}
	return map[string]any{"connected": false}
}

// gitConnStatus reports a git provider's connection + the real account (handle +
// email), resolved once from the provider API and cached in the store
// (write-through), so the polled endpoint doesn't re-fetch. Falls back to the
// git-username placeholder; email is omitted when unavailable.
func gitConnStatus(s *secrets.Data, host string) map[string]any {
	e, ok := s.Git[host]
	m := map[string]any{"connected": ok}
	if !ok {
		return m
	}
	if host == "github.com" && gitx.GitHubReconnectNeeded(e) {
		// An expiring app token that can no longer be renewed: the Console shows
		// "reconnect needed" instead of a connection that fails on every use.
		m["reconnect_needed"] = true
	}
	if host == "github.com" && (e.Login == "" || e.Email == "") && e.Token != "" && !gitx.GitHubReconnectNeeded(e) {
		if login, email, err := gitx.GithubAccount(e.Token); err == nil && login != "" {
			e.Login, e.Email = login, email
			s.Git[host] = e
			_ = s.Save()
		}
	}
	if name := firstNonEmpty(e.Login, e.User); name != "" {
		m["username"] = name
	}
	if e.Email != "" {
		m["email"] = e.Email
	}
	id := s.GitIdentity[host]
	m["commitName"] = firstNonEmpty(id.Name, e.Login)
	m["commitEmail"] = firstNonEmpty(id.Email, e.Email)
	return m
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

type gitConnReq struct {
	Username string `json:"username"`
	Token    string `json:"token"`
	Name     string `json:"name"`  // optional git author name (for commits)
	Email    string `json:"email"` // optional git author email

	// Renewal data of an expiring GitHub App user token (device flow), github.com only.
	// Sent by the Control Plane next to the access token; a pasted token carries none.
	RefreshToken     string `json:"refresh_token"`
	ExpiresIn        int64  `json:"expires_in"`
	RefreshExpiresIn int64  `json:"refresh_token_expires_in"`
	ClientID         string `json:"client_id"`

	// A GitLab or Gitea / Forgejo connection: Kind names it, BaseURL is where it lives, CAPEM is
	// the certificate the member chose to trust (none: the system roots only).
	Kind    string `json:"kind"`
	BaseURL string `json:"base_url"`
	CAPEM   string `json:"ca_pem"`
}

// handlePutGitConn stores an HTTPS credential for a provider in the encrypted store,
// where the `workspace-agent cred` helper answers git's clone/fetch/push prompts. The
// token→git binding mirrors CodeLeaf (GitHub user "x-access-token"; Bitbucket user =
// email).
func handlePutGitConn(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	var req gitConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Kind != "" {
		gitx.PutForgeConn(w, host, gitx.ForgeConnReq{Kind: req.Kind, BaseURL: req.BaseURL, Token: req.Token, CAPEM: req.CAPEM})
		return
	}
	defUser, ok := gitHosts[host]
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_host", "unsupported host: "+host)
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_token", "token is required")
		return
	}
	user := strings.TrimSpace(req.Username)
	if user == "" {
		user = defUser
	}
	if user == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_username", "username (Atlassian email) is required for "+host)
		return
	}

	// Verify a pasted Bitbucket credential at connect time so a scopeless token / wrong
	// email / missing scope is reported on the spot, not as a later opaque list/clone
	// failure. Hard failures block the save; a missing push scope connects with a warning.
	var warn, scopes string
	if host == "bitbucket.org" {
		w2, sc, verr := gitx.BitbucketConnectCheck(user, token)
		if verr != nil {
			code := "bb_verify_failed"
			switch {
			case errors.Is(verr, gitx.ErrBBScopeless):
				code = "bb_scopeless"
			case errors.Is(verr, gitx.ErrBBNoRepoRead):
				code = "bb_no_repo_read"
			}
			httpx.WriteErr(w, http.StatusBadRequest, code, verr.Error())
			return
		}
		warn, scopes = w2, sc
	}

	entry := secrets.GitEntry{User: user, Token: token, Scopes: scopes}
	if rt := strings.TrimSpace(req.RefreshToken); rt != "" && host == "github.com" {
		// Without the OAuth app's client id the refresh grant cannot be asked for, so a
		// pair without one is stored as a plain token rather than half-renewable.
		if cid := strings.TrimSpace(req.ClientID); cid != "" {
			now := time.Now().Unix()
			entry.RefreshToken, entry.ClientID = rt, cid
			if req.ExpiresIn > 0 {
				entry.Expiry = now + req.ExpiresIn
			}
			if req.RefreshExpiresIn > 0 {
				entry.RefreshExpiry = now + req.RefreshExpiresIn
			}
		}
	}
	if err := storeGitCredential(host, entry); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	// Commit identity is set separately (per provider) via /identity — not clobbered
	// into the global config at connect time.
	resp := map[string]any{"connected": true, "host": host, "username": user}
	if entry.RefreshToken != "" {
		resp["renewable"] = true // the CP drops its "this token will expire" warning on this
	}
	if warn != "" {
		resp["warn"] = warn
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

func handleDeleteGitConn(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	if gitx.ForgeConnected(host) {
		gitx.DeleteForgeConn(w, host)
		return
	}
	if _, ok := gitHosts[host]; !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_host", "unsupported host: "+host)
		return
	}
	if err := removeGitCredential(host); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	if host == "bitbucket.org" {
		gitx.RemoveBitbucketOAuth() // also clear OAuth tokens + the refresh helper
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"disconnected": host})
}

// storeGitCredential stores an HTTPS credential for host in the encrypted store and ensures
// the cred helper is the active git credential source. The entry may carry the renewal data of
// an expiring GitHub token.
func storeGitCredential(host string, e secrets.GitEntry) error {
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git[host] = e
		return nil
	}); err != nil {
		return err
	}
	return ensureCredHelper()
}

func removeGitCredential(host string) error {
	return secrets.Update(func(s *secrets.Data) error {
		delete(s.Git, host)
		return nil
	})
}

func gitConfigGlobal(key, val string) error {
	if out, err := gitx.Combined("", "config", "--global", key, val); err != nil {
		return fmt.Errorf("git config %s: %v: %s", key, err, out)
	}
	return nil
}

// Stored credentials the policy forbids (ADR 0138 D14a). A credential whose every route the held
// policy forbids is kept, unusable and hidden; the member's screens show one line, "Some stored
// credentials cannot be used under your organisation's policy", with one action that removes
// them after a confirmation. The line names none of them (D10a): GET answers only a count and an
// opaque token, and the token stands for the exact credentials counted, by their bindings, so the
// removal re-checks each one and removes only what is still present, unchanged and forbidden.

// unusableOfferTTL bounds how long a counted set can be confirmed: past it the Console asks again.
const unusableOfferTTL = 10 * time.Minute

// unusableListBudget bounds how long one kind's StoredCredentials is waited for: some ask a CLI
// (cursor, kiro) or opencode serve. A kind past it is left out of the count, never guessed.
var unusableListBudget = 10 * time.Second

// credentialSource is one owner of stored model credentials: a kind's agents.CredentialStore, or
// the member's llama.cpp endpoint, which package main stores.
type credentialSource struct {
	owner string
	store agents.CredentialStore
}

// unusableCred is one counted credential: who owns it, its id there, and the binding it had.
type unusableCred struct{ owner, id, binding string }

type unusableOffer struct {
	creds   []unusableCred
	expires time.Time
}

var (
	unusableMu     sync.Mutex
	unusableOffers = map[string]unusableOffer{}
)

// credentialSources is every source of member-owned, model-only credentials. Its seam lets tests
// stand in stores without touching real CLIs.
var credentialSources = func() []credentialSource {
	var out []credentialSource
	for _, k := range kinds.All() {
		a, ok := agentreg.Lookup(k)
		if !ok {
			continue
		}
		if cs, ok := a.(agents.CredentialStore); ok {
			out = append(out, credentialSource{owner: k, store: cs})
		}
	}
	return append(out, credentialSource{owner: "lcpp", store: lcppEndpointStore{}})
}

// lcppEndpointStore is the member's llama.cpp endpoint as an agents.CredentialStore.
type lcppEndpointStore struct{}

func (lcppEndpointStore) StoredCredentials(context.Context) []agents.StoredCredential {
	s, err := secrets.Load()
	if err != nil || s.Lcpp == nil || strings.TrimSpace(s.Lcpp.URL) == "" {
		return nil
	}
	return []agents.StoredCredential{{ID: "endpoint", Routes: []string{routes.RouteMemberLlamacpp},
		Binding: credbind.Endpoint(routes.RouteMemberLlamacpp, s.Lcpp.URL, s.Lcpp.APIKey)}}
}

// RemoveCredential deletes the endpoint only if, inside the store's lock that its writer
// (handlePutLcppConn) takes too, it is still the confirmed endpoint and still forbidden. The
// policy is judged on the host of the endpoint this transaction holds: the endpoint callback the
// policy registers for member-llamacpp would load the store again and wait on this very lock.
func (lcppEndpointStore) RemoveCredential(_ context.Context, id, binding string, forbidden agents.Forbidden) error {
	if id != "endpoint" {
		return agents.ErrUnknownCredential
	}
	if err := secrets.Update(func(s *secrets.Data) error {
		if s.Lcpp == nil || strings.TrimSpace(s.Lcpp.URL) == "" ||
			credbind.Endpoint(routes.RouteMemberLlamacpp, s.Lcpp.URL, s.Lcpp.APIKey) != binding ||
			!forbidden([]string{routes.RouteMemberLlamacpp}, routepolicy.HostOf(s.Lcpp.URL)) {
			return agents.ErrCredentialChanged
		}
		s.Lcpp = nil
		return nil
	}); err != nil {
		return err
	}
	lcppMemberCacheReset()
	return nil
}

// unusableCredentials is every stored credential the held policy forbids on all its routes, in a
// stable order. ok is false when nothing is restricted or the policy cannot be confirmed: then
// nothing is unusable by this rule. A credential whose binding cannot be told is left out, since
// a confirmation could never be checked against it.
func unusableCredentials(ctx context.Context) ([]unusableCred, bool) {
	if routepolicy.Active().Gate() != nil {
		return nil, false
	}
	p, hiding := routepolicy.Hiding()
	if !hiding {
		return nil, false
	}
	srcs := credentialSources()
	lists := make([][]agents.StoredCredential, len(srcs))
	var wg sync.WaitGroup
	for i, src := range srcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch := make(chan []agents.StoredCredential, 1)
			go func() { ch <- src.store.StoredCredentials(ctx) }()
			select {
			case lists[i] = <-ch:
			case <-time.After(unusableListBudget):
				log.Printf("unusable credentials: %s did not list its credentials within %v", src.owner, unusableListBudget)
			case <-ctx.Done():
			}
		}()
	}
	wg.Wait()
	var out []unusableCred
	for i, src := range srcs {
		for _, c := range lists[i] {
			if c.Binding == "" || len(c.Routes) == 0 || slices.ContainsFunc(c.Routes, p.Allows) {
				continue
			}
			out = append(out, unusableCred{owner: src.owner, id: c.ID, binding: c.Binding})
		}
	}
	return out, true
}

// stillForbidden is the policy's answer at the moment of a removal (agents.Forbidden): true only
// while a confirmed, restricting policy allows none of routes on host. It uses AllowsAt, never
// Allows, whose per-connection routes read their connection through a registered callback that
// a store holding its own lock must not reach.
func stillForbidden(routes []string, host string) bool {
	if routepolicy.Active().Gate() != nil {
		return false
	}
	p, hiding := routepolicy.Hiding()
	return hiding && len(routes) > 0 && !slices.ContainsFunc(routes, func(r string) bool { return p.AllowsAt(r, host) })
}

// beforeUnusableRemoval runs between the snapshot's check of a credential and its store's
// conditional removal. A seam for tests that change the credential or the policy there.
var beforeUnusableRemoval = func(unusableCred) {}

// offerUnusable records creds under a fresh token and returns it; "" for none.
func offerUnusable(creds []unusableCred) string {
	if len(creds) == 0 {
		return ""
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	tok := hex.EncodeToString(b[:])
	now := time.Now()
	unusableMu.Lock()
	defer unusableMu.Unlock()
	for k, o := range unusableOffers {
		if now.After(o.expires) {
			delete(unusableOffers, k)
		}
	}
	unusableOffers[tok] = unusableOffer{creds: creds, expires: now.Add(unusableOfferTTL)}
	return tok
}

// takeUnusableOffer returns and forgets the offer behind tok; a token is confirmed once.
func takeUnusableOffer(tok string) ([]unusableCred, bool) {
	unusableMu.Lock()
	defer unusableMu.Unlock()
	o, ok := unusableOffers[tok]
	delete(unusableOffers, tok)
	if !ok || time.Now().After(o.expires) {
		return nil, false
	}
	return o.creds, true
}

// unusableWire is GET /connections/unusable: how many stored credentials the policy leaves
// unusable, and the token that confirms removing exactly those. Nothing else, on purpose.
type unusableWire struct {
	Count int    `json:"count"`
	Token string `json:"token,omitempty"`
}

func handleUnusableGet(w http.ResponseWriter, r *http.Request) {
	creds, _ := unusableCredentials(r.Context())
	httpx.WriteJSON(w, http.StatusOK, unusableWire{Count: len(creds), Token: offerUnusable(creds)})
}

// unusableRemoveMaxRequest bounds POST /connections/unusable/remove's body: a token.
const unusableRemoveMaxRequest = 1024

// unusableRemoveWire answers a removal: what was removed, skipped because it changed (replaced,
// gone, or no longer forbidden) and failed, then the line recomputed.
type unusableRemoveWire struct {
	Removed int `json:"removed"`
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`
	unusableWire
}

// handleUnusableRemove is POST /connections/unusable/remove {token}: the member's own act, so it
// needs the member-origin mark (a session's shell holds the Agent's token too). Each counted
// credential is removed only if it is still listed by its owner with the same binding and still
// forbidden on every route; anything else is skipped. Nothing outside the counted set is touched.
func handleUnusableRemove(w http.ResponseWriter, r *http.Request) {
	if _, ok := memberorigin.FromContext(r.Context()); !ok {
		httpx.WriteErr(w, http.StatusForbidden, "member_origin_required", "removing credentials needs the member's own request")
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Token == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "a token is required")
		return
	}
	offered, ok := takeUnusableOffer(req.Token)
	if !ok {
		httpx.WriteErr(w, http.StatusConflict, "unusable_offer_expired", "the confirmation has expired; ask again")
		return
	}
	if err := routepolicy.Active().Gate(); err != nil {
		httpx.WriteErr(w, http.StatusServiceUnavailable, routes.CodePolicyUnconfirmed, err.Error())
		return
	}
	current, _ := unusableCredentials(r.Context())
	stores := map[string]agents.CredentialStore{}
	for _, s := range credentialSources() {
		stores[s.owner] = s.store
	}
	var out unusableRemoveWire
	for _, c := range offered {
		if !slices.Contains(current, c) || stores[c.owner] == nil {
			out.Skipped++
			continue
		}
		// The snapshot above is only a first pass: a credential can be replaced, or the policy
		// loosened, after it. The store checks the binding again, and the policy through
		// stillForbidden, under the lock its own writers take, at the moment it removes.
		beforeUnusableRemoval(c)
		switch err := stores[c.owner].RemoveCredential(r.Context(), c.id, c.binding, stillForbidden); {
		case errors.Is(err, agents.ErrCredentialChanged):
			out.Skipped++
		case err != nil:
			log.Printf("unusable credentials: removing %s/%s failed: %v", c.owner, c.id, err)
			out.Failed++
		default:
			out.Removed++
		}
	}
	left, _ := unusableCredentials(r.Context())
	out.Count, out.Token = len(left), offerUnusable(left)
	httpx.WriteJSON(w, http.StatusOK, out)
}

// The member's custom opencode provider endpoint (route custom-api). The URL stored here is what
// the route policy judges and what the Agent pins in opencode's inline configuration, so it is
// the only place a member sets it; under a restriction it is Managed-only (ADR 0138 §2).

type customAPIConnReq struct {
	Provider string `json:"provider"`
	URL      string `json:"url"`
	APIKey   string `json:"apiKey"`
}

// customProviderID is the shape of an opencode provider id: it becomes a key in the configuration
// and the prefix of a model id ("<provider>/<model>"), so it carries no "/" or whitespace.
var customProviderID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// normalizeCustomAPIURL validates the endpoint's base URL: http(s) with a host, no credentials,
// query or fragment. A trailing "/" is dropped; a "/v1" mount is kept, since it is part of the
// base URL opencode is given.
func normalizeCustomAPIURL(raw string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", errors.New("enter the endpoint URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("URL must start with http(s)://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.ContainsAny(trimmed, "?#") {
		return "", errors.New("URL must not carry credentials, a query or a fragment")
	}
	// The host judged here must be the host opencode reads: a port outside 1-65535 or a bracketed
	// name that is not an IP literal parses in Go but not in a WHATWG URL parser.
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return "", errors.New("URL port must be 1-65535")
		}
	}
	if strings.HasPrefix(u.Host, "[") {
		if a, err := netip.ParseAddr(u.Hostname()); err != nil || !a.Is6() || a.Zone() != "" {
			return "", errors.New("URL host in brackets must be an IPv6 address without a zone")
		}
	}
	return trimmed, nil
}

// customAPIStatus is the connection as the Console may see it: never the API key.
func customAPIStatus(s *secrets.Data) customAPIStatusWire {
	if c := s.CustomAPI; c != nil && c.URL != "" {
		return customAPIStatusWire{Connected: true, Provider: c.Provider, URL: c.URL}
	}
	return customAPIStatusWire{}
}

// customAPIStatusWire is the PUT response; it never carries the API key.
type customAPIStatusWire struct {
	Connected bool   `json:"connected"`
	Provider  string `json:"provider,omitempty"`
	URL       string `json:"url,omitempty"`
}

func handlePutCustomAPIConn(w http.ResponseWriter, r *http.Request) {
	var req customAPIConnReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	provider := strings.TrimSpace(req.Provider)
	if !customProviderID.MatchString(provider) {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnCustomAPIFields, "enter the provider id (letters, digits, '.', '_' or '-')")
		return
	}
	normalized, err := normalizeCustomAPIURL(req.URL)
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnURLScheme, err.Error())
		return
	}
	conn := &secrets.CustomAPIConn{Provider: provider, URL: normalized, APIKey: strings.TrimSpace(req.APIKey)}
	if !opencode.CustomConnUsable(conn) {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeConnCustomAPIFields, "that provider id belongs to a built-in route; choose another")
		return
	}
	// Not added while the policy forbids the route: under a restriction, unless the host is an
	// approved self-hosted endpoint.
	if ref := agents.CredentialEntryRefusalAt(routepolicy.HostOf(normalized), routes.RouteCustomAPI); ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	var status customAPIStatusWire
	var refused *agents.RouteRefusal
	if err := secrets.Update(func(s *secrets.Data) error {
		// Judged again under the store's lock: the first check can be stale by the time the lock
		// is won, and a policy that moved on must not have a connection stored under it.
		if refused = agents.CredentialEntryRefusalAt(routepolicy.HostOf(normalized), routes.RouteCustomAPI); refused != nil {
			return errors.New("refused")
		}
		s.CustomAPI = conn
		status = customAPIStatus(s)
		return nil
	}); err != nil {
		if refused != nil {
			httpx.WriteErr(w, refused.Status, refused.Code, refused.Message)
			return
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

func handleDeleteCustomAPIConn(w http.ResponseWriter, r *http.Request) {
	if err := secrets.Update(func(s *secrets.Data) error {
		s.CustomAPI = nil
		return nil
	}); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		Disconnected string `json:"disconnected"`
	}{"custom-api"})
}

// syncForgeCAAtStart rewrites the certificates pinned for GitLab and Gitea / Forgejo servers
// from the store (gitx.SyncForgeCAFiles): a state directory emptied by a moved volume would
// otherwise break every fetch from a forge behind a private CA.
func syncForgeCAAtStart() { gitx.SyncForgeCAFiles() }
