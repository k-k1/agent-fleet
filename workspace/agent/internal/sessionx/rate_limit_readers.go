package sessionx

// What the rest of the Agent reads of the usage-limit resume. Each reader gives an answer, so that no
// other file depends on the fields of the episode's record (#7443).

import (
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// stoppedAtLimit names the limit a stopped session waits on ("" for none) and when its resume is
// booked for, "" without a booking: a candidate resume time is no promise to restart.
func stoppedAtLimit(m session.Meta, turnEnd status.TurnEndRead, now time.Time) (limit, resumeAt string) {
	if !rateLimitWatched(m) {
		return "", ""
	}
	episode, limit := currentRateLimitEpisode(m, now, false)
	if limit == "" {
		limit, _, _ = refusedRunWaits(m, turnEnd, now)
	} else {
		forgetRefusedRun(m.Name)
	}
	if limit == agents.StateLimited && episode.ScheduleID != "" {
		resumeAt = futureInstant(episode.ResumeAt, now)
	}
	return limit, resumeAt
}

// hasLimitEpisode reports whether name has an episode on record. A closed one (an archive that could
// not delete it) records no limit.
func hasLimitEpisode(name string) bool {
	st, ok := RateLimitStates.Read(name)
	return ok && st != closedEpisode
}

// SavedLimitResume is the booking and the resume instant of name's episode as they are on record.
func SavedLimitResume(name string) (scheduleID, resumeAt string, ok bool) {
	st, ok := RateLimitStates.Read(name)
	return st.ScheduleID, st.ResumeAt, ok
}

// isLimitResumeNotice reports whether text is the resume the Agent sends, with its notice mark.
func isLimitResumeNotice(text string) bool {
	return strings.HasPrefix(text, rateLimitResumeNotice) && isRateLimitResumePrompt(text)
}

// fleetLimitEpisode names the usage-limit episode that holds the session back now, "" when none
// does. An episode with a reset instant is over at that instant (the booked resume is sent a
// little later, and the session can work from the reset on); one without an instant, or a spend
// limit, lasts until the sweep retires it.
func fleetLimitEpisode(name string, now time.Time) string {
	st, ok := RateLimitStates.Read(name)
	if !ok || st.At == "" {
		return ""
	}
	if !st.Spend && st.ResumeAt != "" {
		if t, err := time.Parse(time.RFC3339, st.ResumeAt); err == nil && !now.Before(t) {
			return ""
		}
	}
	return st.At
}
