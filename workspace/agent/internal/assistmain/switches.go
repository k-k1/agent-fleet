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
	// StartDay and StartVersion are the booking the Control Plane last started this workspace for.
	StartDay     string `json:"startDay"`
	StartVersion int64  `json:"startVersion"`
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

// Sync takes over the pause switch and the hour from the Control Plane, which decides them where it
// holds them.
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
	if s.Held {
		if err := k.apply(s); err != nil {
			return s, err
		}
	}
	k.heard.Store(&s)
	return s, nil
}

// apply writes the switches s over the ones here, unless a newer version was applied: an answer that
// arrives late takes back nothing. The check and the writes are under one lock.
func (k *Keeper) apply(s Switches) error {
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	v, err := k.voice()
	if err != nil {
		return err
	}
	if s.Version < v.summary.Held {
		return nil
	}
	if v.Off != s.Paused {
		if _, err := k.setVoice(VoiceChange{Off: &s.Paused}); err != nil {
			return err
		}
	}
	record := k.summaryVoice()
	if s.Hour != nil && *s.Hour >= 0 && *s.Hour <= 23 && *s.Hour != v.summaryHour() {
		record.Hour = s.Hour
	} else if record.Held == s.Version {
		return nil
	}
	record.Held = s.Version
	return k.saveSummaryVoice(record)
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

// summaryAllowed asks, immediately before the day's summary is written, whether it still may be: on a
// date the Control Plane started this workspace for, the permission and the version it started under
// must still stand. It holds whether or not the Control Plane's call reached the Agent.
func (k *Keeper) summaryAllowed(ctx context.Context, day string) bool {
	if k.SwitchesFromCP == nil {
		return true
	}
	s, err := k.Sync(ctx)
	if err != nil {
		log.Printf("assistant: the Control Plane's switches: %v", err)
		last := k.heard.Load()
		if last == nil {
			return false
		}
		s = *last
	}
	if !s.Held {
		return true
	}
	return !s.Paused && (s.StartDay != day || s.Wake && s.Version == s.StartVersion)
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
