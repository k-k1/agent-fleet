package assistmain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
)

// switchesWait bounds the question to the Control Plane, which a view waits on.
const switchesWait = 5 * time.Second

// Switches is what the Control Plane holds for a member who allowed a start for the daily summary
// (ADR 0159 decisions 5 and 12), so that it can be changed while the workspace is stopped.
type Switches struct {
	// Held: the Control Plane holds them. Without it the rest says nothing.
	Held    bool  `json:"held"`
	Version int64 `json:"version"`
	Wake    bool  `json:"wake"`
	Paused  bool  `json:"paused"`
	// Hour of the daily summary, nil from nothing held.
	Hour *int `json:"hour"`
}

// switchesFromCP is GET /internal/assistant-switches of the Control Plane. A Control Plane from before
// it holds none.
func switchesFromCP(ctx context.Context) (Switches, error) {
	base, token := cpurl.Request(), os.Getenv("AF_ASSISTANT_TOKEN")
	if base == "" || token == "" {
		return Switches{}, errNoBridge
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/internal/assistant-switches", nil)
	if err != nil {
		return Switches{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := redirectpolicy.Client(0).Do(req)
	if err != nil {
		return Switches{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Switches{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return Switches{}, fmt.Errorf("the Control Plane's switches: status %d", resp.StatusCode)
	}
	var out Switches
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<10)).Decode(&out); err != nil {
		return Switches{}, fmt.Errorf("the Control Plane's switches: %w", err)
	}
	return out, nil
}

// errStaleSwitches: an answer older than what was applied here, with no newer one heard to use instead.
var errStaleSwitches = errors.New("the Control Plane's switches: an older answer arrived late")

// Sync takes over the pause switch and the hour from the Control Plane, which decides them where it
// holds them. It answers the newest switches heard: an answer that arrives late is not used for anything.
func (k *Keeper) Sync(ctx context.Context) (Switches, error) {
	if k.SwitchesFromCP == nil {
		return Switches{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, switchesWait)
	defer cancel()
	s, err := k.SwitchesFromCP(ctx)
	switch {
	case errors.Is(err, errNoBridge):
		s, err = Switches{}, nil
	case err != nil:
		return Switches{}, err
	default:
		k.bridged.Store(true)
	}
	stale := false
	if s.Held {
		if stale, err = k.apply(s); err != nil {
			return s, err
		}
	}
	for {
		last := k.heard.Load()
		if last != nil && (stale || s.Version < last.Version) {
			return *last, nil
		}
		if stale {
			return Switches{}, errStaleSwitches
		}
		if k.heard.CompareAndSwap(last, &s) {
			return s, nil
		}
	}
}

// apply writes the switches s over the ones here, unless a newer version was applied: an answer that
// arrives late takes back nothing, and stale says so. The check and the writes are under one lock.
func (k *Keeper) apply(s Switches) (stale bool, err error) {
	unlock, err := k.lock()
	if err != nil {
		return false, err
	}
	defer unlock()
	v, err := k.voice()
	if err != nil {
		return false, err
	}
	if s.Version < v.summary.Held {
		return true, nil
	}
	if v.Off != s.Paused {
		if _, err := k.setVoice(VoiceChange{Off: &s.Paused}); err != nil {
			return false, err
		}
	}
	record := k.summaryVoice()
	if s.Hour != nil && *s.Hour >= 0 && *s.Hour <= 23 && *s.Hour != v.summaryHour() {
		record.Hour = s.Hour
	} else if record.Held == s.Version {
		return false, nil
	}
	record.Held = s.Version
	return false, k.saveSummaryVoice(record)
}

// mayStart reports whether the Agent may speak by itself: once it has heard the Control Plane's switches,
// which may have been turned off while the workspace was stopped.
func (k *Keeper) mayStart(ctx context.Context) bool {
	if _, err := k.Sync(ctx); err != nil {
		log.Printf("assistant: the Control Plane's switches: %v", err)
		return k.heard.Load() != nil
	}
	return true
}

// startEnv is set by the Control Plane on a start of the workspace for a day's summary: "date/version".
const startEnv = "AF_ASSISTANT_START"

// booking is the summary a workspace was started for: the date and the version.
type booking struct {
	date    string
	version int64
}

// bookedFrom reads the value of startEnv, nil for a start that was not for the summary. A value that
// cannot be read is a booking that allows nothing.
func bookedFrom(value string) *booking {
	if value == "" {
		return nil
	}
	date, version, _ := strings.Cut(value, "/")
	n, err := strconv.ParseInt(version, 10, 64)
	if err != nil {
		return &booking{}
	}
	return &booking{date, n}
}

// summaryAllowed asks whether the summary the Agent writes by itself may be written for day. A workspace
// that was started for a summary writes by itself only what it was booked for, by that start or by a
// later HandleSummaryRun, while the permission and the version of the booking stand: this holds whether
// or not a call reached it. A workspace started any other way goes by the pause switch alone. What cannot
// be asked now is not allowed. Not to be called under the keeper's lock.
func (k *Keeper) summaryAllowed(ctx context.Context, day string) bool {
	if k.SwitchesFromCP == nil {
		return true
	}
	s, err := k.Sync(ctx)
	if err != nil {
		log.Printf("assistant: the Control Plane's switches: %v", err)
		return false
	}
	if b := k.booked.Load(); b != nil {
		return day == b.date && s.Held && s.Wake && !s.Paused && s.Version == b.version
	}
	return !s.Held || !s.Paused
}

// HandleSummaryRun is POST /assistant/summary-run {date, version}: the Control Plane started the
// workspace for the day's summary. The booking is checked against what the Control Plane holds now, and
// the run of the morning, which goes by the clock here, is looked at once.
func HandleSummaryRun(w http.ResponseWriter, r *http.Request) { handleSummaryRun(w, r, agentKeeper) }

func handleSummaryRun(w http.ResponseWriter, r *http.Request, k *Keeper) {
	var in struct {
		Date    string `json:"date"`
		Version int64  `json:"version"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil || in.Date == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "date and version are required")
		return
	}
	s, err := k.Sync(r.Context())
	if err != nil {
		log.Printf("assistant: summary run: %v", err)
		httpx.WriteErr(w, http.StatusBadGateway, "assistant_main_failed", "the switches could not be read")
		return
	}
	v, err := k.voice()
	if err != nil {
		log.Printf("assistant: summary run: %v", err)
		httpx.WriteErr(w, http.StatusInternalServerError, "assistant_main_failed", "the Assistant's settings could not be read")
		return
	}
	accepted := s.Held && s.Wake && !s.Paused && s.Version == in.Version && k.localOf(k.Now()).Format(time.DateOnly) == in.Date
	if accepted {
		// A workspace an earlier summary started is booked for this one too.
		if k.booked.Load() != nil {
			k.booked.Store(&booking{in.Date, in.Version})
		}
		select {
		case k.wake <- struct{}{}:
		default:
		}
	}
	httpx.WriteJSON(w, http.StatusOK, struct {
		Accepted bool   `json:"accepted"`
		Hour     int    `json:"hour"`
		Zone     string `json:"zone"`
	}{accepted, v.summaryHour(), k.zoneName()})
}

// zoneName is the member's time zone by a name another machine can load.
func (k *Keeper) zoneName() string {
	name := k.Zone().String()
	if name == "Local" {
		if name = os.Getenv("TZ"); name == "" {
			name = "UTC"
		}
	}
	return name
}
