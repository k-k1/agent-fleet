package opencode

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// WholeCatalog is one settled listing of the serve that is live now: every model this login can
// run on it, and the ids its vendor no longer offers.
type WholeCatalog struct {
	IDs     []string
	Retired map[string]bool
}

// WholeModels reads the running serve's catalog for a caller that refuses what it lacks. ok is
// false when the list is not known to be whole and current, and the caller then has no verdict:
// no live serve, one still loading its plugins, one replaced or invalidated during the read, one
// that waits for a restart to pick up a change, or no answer before ctx ends.
//
// It reads the serve directly. Models answers from a minute-long cache that outlives a restart,
// falls back to a CLI run of up to ten seconds, and holds modelsMu for both, which a launch and
// the picker wait on. There is no health probe first, since that one does not end with ctx, and
// the listing is not recorded for launch_ready, which must not lose a good one to an odd answer.
func WholeModels(ctx context.Context) (cat WholeCatalog, ok bool) {
	gen, live := Serve().liveGen()
	if !live {
		return WholeCatalog{}, false
	}
	epoch := listingStart()
	addr := Serve().Addr()
	// daemonSettled's rule, asked before the listing for the same reason.
	var plugins envelope[[]json.RawMessage]
	status, err := getWhole(ctx, addr+"/api/plugin", &plugins)
	if status != http.StatusNotFound && (err != nil || len(plugins.Data) == 0) {
		return WholeCatalog{}, false
	}
	var env envelope[[]daemonModel]
	if _, err := getWhole(ctx, addr+"/api/model", &env); err != nil {
		return WholeCatalog{}, false
	}
	cat = WholeCatalog{IDs: filterDaemonModels(env.Data), Retired: retiredOf(env.Data)}
	if len(cat.IDs) == 0 || !listingCurrent(gen, epoch) {
		return WholeCatalog{}, false
	}
	if _, waiting := PendingRestartInfo(); waiting {
		return WholeCatalog{}, false
	}
	return cat, true
}

// wholeBodyMax bounds one answer in memory. A listing of several hundred models is a few MiB at
// most.
const wholeBodyMax = 16 << 20

// getWhole decodes the JSON of a 200 whose body arrived to its end within wholeBodyMax. status is 0 without an answer.
func getWhole(ctx context.Context, u string, out any) (status int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	res, err := oauthClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, fmt.Errorf("opencode serve GET %s: %s", u, res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, wholeBodyMax+1))
	if err != nil {
		return res.StatusCode, err
	}
	if len(b) > wholeBodyMax {
		return res.StatusCode, fmt.Errorf("opencode serve GET %s: the answer is larger than %d bytes", u, wholeBodyMax)
	}
	return res.StatusCode, json.Unmarshal(b, out)
}

// HeldModels is the list Models would answer from its cache now, without waiting. held is false
// when it would read again; a held list may be empty. known is false while a read holds the cache.
func HeldModels() (ids []string, held, known bool) {
	if !modelsMu.TryLock() {
		return nil, false, false
	}
	defer modelsMu.Unlock()
	if modelsList == nil || time.Since(modelsAt) >= time.Minute {
		return nil, false, true
	}
	return modelsList, true, true
}
