package main

// The subscription limit history routes (ADR 0148 decision 2). They are the member's own: the
// membership the session resolves, with the tenant's board switch on, and never part of the
// board, a share or an export. Every answer is Cache-Control: no-store.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/control-plane/internal/limitforecast"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// limitHistoryKinds are the kinds the history charts (phase 1). copilot's pools are stored but not drawn.
var limitHistoryKinds = map[string]bool{"claude": true, "codex": true, "muse": true, "agy": true}

const (
	limitHistoryDefaultSpan = 28 * 24 * time.Hour
	limitNicknameMaxRunes   = 40
	limitNicknamesPerKind   = 64
	limitLabelBodyMax       = 4 << 10
	limitAccountLabelsMax   = 64 << 10
	limitMaskedLabelMax     = 100
)

type limitHistoryAPI struct {
	memberAuth
	store store.Store
	now   func() time.Time
}

func newLimitHistoryAPI(m *manager) limitHistoryAPI {
	return limitHistoryAPI{memberAuth: memberAuth{m}, store: m.store, now: time.Now}
}

func registerLimitHistoryRoutes(mux *http.ServeMux, cfg config) {
	a := newLimitHistoryAPI(cfg.mgr)
	mux.HandleFunc("GET /api/limit-history", limitNoStore(a.withMembership(a.history)))
	mux.HandleFunc("PUT /api/limit-history/labels", limitNoStore(a.withMembership(a.putLabel)))
	mux.HandleFunc("DELETE /api/limit-history/labels", limitNoStore(a.withMembership(a.deleteLabel)))
	mux.HandleFunc("GET /api/usage/account-labels", limitNoStore(a.withResolved(a.accountLabels)))
}

// limitNoStore sets Cache-Control: no-store before the authentication wrapper runs, so the 401 of
// an unauthenticated caller and the 403 of a removed member are never cached either.
func limitNoStore(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		h(w, r)
	}
}

// limitHistoryRun is one run on the wire: a level from First to Last observation.
type limitHistoryRun struct {
	WindowID    string  `json:"windowId"`
	WindowReset string  `json:"windowReset"`
	ResetApprox bool    `json:"resetApprox"`
	WindowMins  int     `json:"windowMins"`
	UsedPct     float64 `json:"usedPct"`
	First       string  `json:"first"`
	Last        string  `json:"last"`
	Period      int     `json:"period"`
}

// limitHistoryAccount is one account's line: the key joins labels and runs, the epoch never leaves
// the CP. Ordinal counts the accounts of the answer from the earliest sign-in.
type limitHistoryAccount struct {
	Key      string `json:"key"`
	Current  bool   `json:"current"`
	Ordinal  int    `json:"ordinal"`
	Nickname string `json:"nickname,omitempty"`
}

type limitHistorySeries struct {
	Key  string            `json:"key"`
	Runs []limitHistoryRun `json:"runs"`
}

type limitHistoryUnit struct {
	Unit     string                 `json:"unit"`
	Series   []limitHistorySeries   `json:"series"`
	Forecast limitforecast.Forecast `json:"forecast"`
}

// limitHistoryAnswer is GET /api/limit-history. Enabled is always true here: a board that is off
// answers 403 and nothing else.
type limitHistoryAnswer struct {
	Enabled bool `json:"enabled"`
	// Member is an opaque fingerprint of the caller's membership, never its id. The Console keys
	// its cache of masked account names with it, so a cache is never shared across memberships.
	Member    string                `json:"member"`
	Kind      string                `json:"kind"`
	Now       string                `json:"now"`
	From      string                `json:"from"`
	To        string                `json:"to"`
	Accounts  []limitHistoryAccount `json:"accounts"`
	Units     []limitHistoryUnit    `json:"units"`
	Truncated bool                  `json:"truncated"`
}

func (a limitHistoryAPI) requireBoardOn(w http.ResponseWriter, ctx context.Context, tenantID string) bool {
	on, err := a.store.LimitBoardEnabled(ctx, tenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return false
	}
	if !on {
		writeAPIErr(w, &apiError{http.StatusForbidden, "limit_board_off", "the limit board is off for this tenant"})
		return false
	}
	return true
}

// stillEntitled re-reads, immediately before an answer is sent, that the membership is active and
// the board is on: what was read in between may belong to a member removed or a board switched off
// while the answer was built, and none of it is sent then.
func (a limitHistoryAPI) stillEntitled(w http.ResponseWriter, ctx context.Context, mv store.MembershipView) bool {
	active, aerr := a.mgr.membershipActive(ctx, mv.MembershipID)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return false
	}
	if !active {
		writeAPIErr(w, &apiError{http.StatusForbidden, "membership_removed", "membership was removed"})
		return false
	}
	return a.requireBoardOn(w, ctx, mv.TenantID)
}

func (a limitHistoryAPI) history(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	ctx := r.Context()
	kind := r.URL.Query().Get("kind")
	if !limitHistoryKinds[kind] {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "kind must be claude, codex, muse or agy"})
		return
	}
	now := a.now().UTC()
	to, from := now, now.Add(-limitHistoryDefaultSpan)
	if v := r.URL.Query().Get("to"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "to must be RFC3339"})
			return
		}
		to = t.UTC()
		from = to.Add(-limitHistoryDefaultSpan)
	}
	if v := r.URL.Query().Get("from"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "from must be RFC3339"})
			return
		}
		from = t.UTC()
	}
	if !a.requireBoardOn(w, ctx, mv.TenantID) {
		return
	}
	h, err := a.store.ListLimitHistory(ctx, store.LimitHistoryQuery{
		MembershipID: mv.MembershipID, Kind: kind, From: from.Format(time.RFC3339Nano), To: to.Format(time.RFC3339Nano)})
	if err != nil {
		if err == store.ErrLimitHistorySpan {
			writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_span", "the span must be positive and at most 90 days"})
			return
		}
		writeAPIErr(w, internalErr(err))
		return
	}
	curEpoch, curSince, haveEpoch, err := a.store.GetLimitEpoch(ctx, mv.MembershipID, kind)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	period, err := a.store.LimitPeriod(ctx, mv.TenantID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	nick, err := a.store.ListLimitSeriesLabels(ctx, mv.MembershipID, kind)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	// A board that went off, or a member removed, while the answer was built wins: nothing of it is sent.
	if !a.stillEntitled(w, ctx, mv) {
		return
	}
	ans := buildLimitHistory(kind, now, from, to, h, curEpoch, curSince, haveEpoch, period, nick)
	ans.Member = limitMemberKey(mv.MembershipID)
	httpWriteJSONNoStore(w, ans)
}

// limitMemberKey is hex(sha256("af-limit-member:"+membership id))[:12].
func limitMemberKey(membershipID string) string {
	sum := sha256.Sum256([]byte("af-limit-member:" + membershipID))
	return hex.EncodeToString(sum[:])[:12]
}

func httpWriteJSONNoStore(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(v)
}

// buildLimitHistory is the pure shaping of one answer: accounts ordered by first sign-in, one
// series per (unit, account), and the forecast of the current account's open window per unit.
func buildLimitHistory(kind string, now, from, to time.Time, h store.LimitHistory, curEpoch, curSince string, haveEpoch bool,
	period int, nick map[string]string) limitHistoryAnswer {
	out := limitHistoryAnswer{Enabled: true, Kind: kind, Now: now.Format(time.RFC3339),
		From: from.Format(time.RFC3339), To: to.Format(time.RFC3339), Truncated: h.Truncated,
		Accounts: []limitHistoryAccount{}, Units: []limitHistoryUnit{}}
	firstSince := map[string]string{} // epoch -> earliest generation seen
	byUnit := map[string]map[string][]store.LimitRun{}
	for _, r := range h.Runs {
		if s, ok := firstSince[r.Epoch]; !ok || r.EpochSince < s {
			firstSince[r.Epoch] = r.EpochSince
		}
		if byUnit[r.Unit] == nil {
			byUnit[r.Unit] = map[string][]store.LimitRun{}
		}
		byUnit[r.Unit][r.Epoch] = append(byUnit[r.Unit][r.Epoch], r)
	}
	// The current account is marked even without runs: after a switch to B, A is never current.
	if haveEpoch {
		if _, ok := firstSince[curEpoch]; !ok {
			firstSince[curEpoch] = curSince
		}
	}
	epochs := make([]string, 0, len(firstSince))
	for e := range firstSince {
		epochs = append(epochs, e)
	}
	sort.Slice(epochs, func(i, j int) bool {
		if firstSince[epochs[i]] != firstSince[epochs[j]] {
			return firstSince[epochs[i]] < firstSince[epochs[j]]
		}
		return epochs[i] < epochs[j]
	})
	keyOf := map[string]string{}
	for i, e := range epochs {
		k := store.LimitSeriesKey(kind, e)
		keyOf[e] = k
		out.Accounts = append(out.Accounts, limitHistoryAccount{Key: k, Current: haveEpoch && e == curEpoch, Ordinal: i + 1, Nickname: nick[k]})
	}
	units := make([]string, 0, len(byUnit))
	for u := range byUnit {
		units = append(units, u)
	}
	sort.Strings(units)
	for _, u := range units {
		unit := limitHistoryUnit{Unit: u, Series: []limitHistorySeries{}}
		for _, e := range epochs {
			runs := byUnit[u][e]
			if len(runs) == 0 {
				continue
			}
			s := limitHistorySeries{Key: keyOf[e], Runs: make([]limitHistoryRun, 0, len(runs))}
			for _, r := range runs {
				s.Runs = append(s.Runs, limitHistoryRun{WindowID: r.WindowID, WindowReset: r.WindowReset, ResetApprox: r.ResetApprox,
					WindowMins: r.WindowMins, UsedPct: r.UsedPct, First: r.FirstObservedAt, Last: r.LastObservedAt, Period: r.Period})
			}
			unit.Series = append(unit.Series, s)
		}
		unit.Forecast = limitforecast.Forecast{State: limitforecast.None}
		if haveEpoch {
			unit.Forecast = limitforecast.Of(limitforecast.In{Runs: byUnit[u][curEpoch], EpochSince: curSince, Period: period, Now: now, Whole: kind == "claude"})
		}
		out.Units = append(out.Units, unit)
	}
	return out
}

type limitLabelIn struct {
	Kind      string `json:"kind"`
	SeriesKey string `json:"seriesKey"`
	Nickname  string `json:"nickname"`
}

func validSeriesKey(k string) bool {
	if len(k) != 12 {
		return false
	}
	for _, c := range k {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// cleanNickname trims a nickname and refuses an empty, over-long or control-character one.
func cleanNickname(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > limitNicknameMaxRunes || !utf8.ValidString(s) {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return s, true
}

func (a limitHistoryAPI) putLabel(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	var in limitLabelIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limitLabelBodyMax)).Decode(&in); err != nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "invalid JSON body"})
		return
	}
	nickname, ok := cleanNickname(in.Nickname)
	if !limitHistoryKinds[in.Kind] || !validSeriesKey(in.SeriesKey) || !ok {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "kind, a 12-character seriesKey and a nickname of 1 to 40 characters are required"})
		return
	}
	ctx := r.Context()
	if !a.requireBoardOn(w, ctx, mv.TenantID) {
		return
	}
	done, err := a.store.PutLimitSeriesLabel(ctx, mv.MembershipID, in.Kind, in.SeriesKey, nickname, a.now().UTC().Format(time.RFC3339), limitNicknamesPerKind)
	if errors.Is(err, store.ErrLimitLabelsFull) {
		writeAPIErr(w, &apiError{http.StatusConflict, "too_many_labels", "too many account nicknames for this kind"})
		return
	}
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !done {
		writeAPIErr(w, &apiError{http.StatusForbidden, "limit_board_off", "the limit board is off for this tenant"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a limitHistoryAPI) deleteLabel(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	kind, key := r.URL.Query().Get("kind"), r.URL.Query().Get("seriesKey")
	if !limitHistoryKinds[kind] || !validSeriesKey(key) {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_request", "kind and a 12-character seriesKey are required"})
		return
	}
	done, err := a.store.DeleteLimitSeriesLabel(r.Context(), mv.MembershipID, kind, key)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !done {
		writeAPIErr(w, &apiError{http.StatusForbidden, "limit_board_off", "the limit board is off for this tenant"})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// limitAccountLabels is the answer of GET /api/usage/account-labels: kind -> series key -> masked
// label. The Agent's own map is keyed by epoch; it is re-keyed here so the epoch never reaches the
// browser.
type limitAccountLabels struct {
	// Member is the fingerprint (limitMemberKey) of the membership this answer was approved for. The
	// Console applies the labels only to a history whose member is the same one: two requests a
	// membership's removal and re-creation apart can never feed each other's cache.
	Member string                       `json:"member,omitempty"`
	Labels map[string]map[string]string `json:"labels"`
}

// accountLabels relays the Agent's masked account names to the member. It checks, in this order,
// that the workspace is the caller's own, that the board is on and that the workspace is running
// (it is never started for this), then asks the Agent with a member-origin mark. The answer is
// passed through and never stored or logged: the promise is that the CP holds no account name,
// not that none passes through it.
func (a limitHistoryAPI) accountLabels(w http.ResponseWriter, r *http.Request, res *resolved) {
	if res.ws.MembershipID == "" || res.ws.MembershipID != res.mv.MembershipID {
		writeAPIErr(w, &apiError{http.StatusForbidden, "forbidden", "only the workspace's own member can read its account labels"})
		return
	}
	ctx := r.Context()
	if !a.stillEntitled(w, ctx, res.mv) {
		return
	}
	if res.rt.State(ctx) != "running" {
		writeAPIErr(w, &apiError{http.StatusConflict, "workspace_stopped", "the workspace is stopped"})
		return
	}
	const agentPath = "/usage/account-labels"
	mark, aerr := a.mgr.memberOriginSign(res, http.MethodGet, agentPath, "", nil, time.Now())
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, res.rt.Endpoint()+agentPath, bytes.NewReader(nil))
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if mark != "" {
		req.Header.Set(memberOriginHeader, mark)
	}
	if tok := res.rt.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := agentHTTPClient.Do(req)
	if err != nil {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_unreachable", "the Agent did not answer"})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, limitAccountLabelsMax+1))
	// The Agent's status is passed on without its body: an error text could name an account.
	if resp.StatusCode != http.StatusOK || len(body) > limitAccountLabelsMax {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_error", "the Agent could not give its account labels"})
		return
	}
	var in limitAccountLabels
	if json.Unmarshal(body, &in) != nil {
		writeAPIErr(w, &apiError{http.StatusBadGateway, "agent_error", "the Agent could not give its account labels"})
		return
	}
	// The Agent may have taken long: a board switched off or a member removed meanwhile wins.
	if !a.stillEntitled(w, ctx, res.mv) {
		return
	}
	out := rekeyAccountLabels(in)
	out.Member = limitMemberKey(res.mv.MembershipID)
	httpWriteJSONNoStore(w, out)
}

// rekeyAccountLabels turns the Agent's kind -> epoch -> label into kind -> series key -> label,
// for the charted kinds only, with over-long labels dropped.
func rekeyAccountLabels(in limitAccountLabels) limitAccountLabels {
	out := limitAccountLabels{Labels: map[string]map[string]string{}}
	for kind, byEpoch := range in.Labels {
		if !limitHistoryKinds[kind] {
			continue
		}
		m := map[string]string{}
		for epoch, label := range byEpoch {
			if label == "" || utf8.RuneCountInString(label) > limitMaskedLabelMax {
				continue
			}
			m[store.LimitSeriesKey(kind, epoch)] = label
		}
		out.Labels[kind] = m
	}
	return out
}
