package sessionx

// Finding a usage-limit booking whose id the Agent never learned (#6941). The id comes only in the
// answer to the booking request, so an answer that is lost, or an Agent that stops before it writes
// the id, leaves a row that wakes the session and that nobody can cancel. Asking again gets the same
// row only for the same instant and for a session that still wants it.
//
// So every request carries an id of its own, the op, which is on file before the request goes out.
// While the episode names an op (BookingOp, or the one of Rebook) the Control Plane may hold a row for
// it, and nothing books, retires or forgets that episode before the lookup has settled it. A session
// that goes away first hands the op to the cancellation ledger, where it stands for the id
// (bookingOpKey) until the lookup names one.
//
// A Control Plane without the lookup answers as if it held nothing, which leaves such a row to the
// resend window, as before.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// newBookingOp makes the id of one booking request.
func newBookingOp() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return "lr_" + hex.EncodeToString(b[:])
}

// The CP read is replaceable in tests.
var lookUpLimitBooking = fetchLimitBooking

// errBookingUnread: the CP gave no answer that says whether it holds the row.
var errBookingUnread = errors.New("the Control Plane did not say whether it holds the booking")

// fetchLimitBooking asks the CP which row it answered the request op with, "" for none. The answers of
// a CP without the route (a bare 404 or 405, or its Console page) count as none. Everything else, a
// gateway's error page included, is no answer: taken for "none", it would forget a live row.
func fetchLimitBooking(op string, timeout time.Duration) (id string, err error) {
	code, body, err := outcomeGet("/internal/schedules/limit-resume?op="+url.QueryEscape(op), timeout)
	if err != nil {
		return "", err
	}
	switch code {
	case http.StatusOK:
		var wire struct {
			ScheduleID string `json:"schedule_id"`
		}
		if !json.Valid([]byte(body)) {
			return "", nil
		}
		if json.Unmarshal([]byte(body), &wire) == nil && wire.ScheduleID != "" {
			return wire.ScheduleID, nil
		}
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return "", nil
	}
	return "", fmt.Errorf("%w (%d)", errBookingUnread, code)
}

// lookUpBooking is lookUpLimitBooking within the sweep's budget for reads.
func (s *rateLimitSweep) lookUpBooking(name, op string) (id string, err error) {
	if s.outcomeTimeLeft <= 0 {
		if s.firstSkippedSession == "" {
			s.firstSkippedSession = name
		}
		return "", errBookingUnread
	}
	start := time.Now()
	id, err = lookUpLimitBooking(op, s.outcomeTimeLeft)
	s.outcomeTimeLeft -= time.Since(start)
	return id, err
}

// bookingUnknown reports that the CP may hold a row for the episode itself whose id is not known.
func bookingUnknown(st rateLimitState) bool { return st.ScheduleID == "" && st.BookingOp != "" }

// unknownBookings lists the bookings the episode asked for without learning their ids, as the
// cancellation ledger names them.
func unknownBookings(st rateLimitState) []string {
	var keys []string
	if st.BookingOp != "" {
		keys = append(keys, bookingOpKey(st.BookingOp))
	}
	if st.Rebook != nil && st.Rebook.BookingOp != "" {
		keys = append(keys, bookingOpKey(st.Rebook.BookingOp))
	}
	return keys
}

// bookUnderOp books the episode's resume at at. The op is on file before the request, and stays there
// unless the CP's answer says what became of it.
func bookUnderOp(m session.Meta, st rateLimitState, at time.Time) (rateLimitState, error) {
	st.BookingOp = newBookingOp()
	if err := RateLimitStates.Write(m.Name, st); err != nil {
		// Not booking at all would cost the resume; without the op a lost answer is what it was.
		log.Printf("rate-limit: could not record the booking request of %s: %v", m.Name, err)
		st.BookingOp = ""
	}
	id, err := bookRateLimitSchedule(m, at, st.BookingOp)
	if err == nil {
		st.ScheduleID = id
	}
	if err == nil || refusedByCP(err) || errors.Is(err, errBookingBeingCancelled) {
		st.BookingOp = ""
	}
	return st, err
}

// takeUpUnknownBooking looks up the row the CP made for op, for the episode that names op to hold; ""
// when there is none to hold, which includes one whose op is on the cancellation ledger: that row goes.
// A row whose own cancellation is not settled (takeUpBooking) is an error, and op is still open: the row
// may stay after all, and nothing else would know of it.
func (s *rateLimitSweep) takeUpUnknownBooking(name, op string) (id string, err error) {
	id, err = s.lookUpBooking(name, op)
	if err != nil || id == "" || rateLimitCancelRecorded(bookingOpKey(op)) {
		return "", err
	}
	if !takeUpBooking(id) {
		return "", errBookingBeingCancelled
	}
	return id, nil
}

// findUnknownBooking settles st.BookingOp: the row the CP made is the episode's booking from here on,
// and when it made none the episode has none. Without an answer the op stays (bookingUnknown), until
// rateLimitOutcomeHold past the instant asked for: the clock decides then, and the row, if there is
// one, is cancelled once the CP answers.
func (s *rateLimitSweep) findUnknownBooking(m session.Meta, st rateLimitState, now time.Time) rateLimitState {
	id, err := s.takeUpUnknownBooking(m.Name, st.BookingOp)
	switch {
	case err != nil && withinOutcomeHold(st, now):
		return st
	case err != nil:
		if recordCancelUnlessPaused(m.Name, bookingOpKey(st.BookingOp)) != nil {
			return st
		}
	case id != "":
		log.Printf("rate-limit: found the auto-resume of %s whose id was not known (schedule=%s)", m.Name, id)
		st.ScheduleID = id
	}
	st.BookingOp = ""
	_ = RateLimitStates.Write(m.Name, st)
	return st
}

// --- the op on the cancellation ledger -------------------------------------------------------

// bookingOpPrefix marks a ledger key that is an op. A schedule id never holds a colon.
const bookingOpPrefix = "op:"

func bookingOpKey(op string) string { return bookingOpPrefix + op }

// bookingOpSettle is how long a cancelled op is asked for after the CP first said it holds no row: a
// request whose answer the Agent gave up waiting for may still be about to commit.
const bookingOpSettle = 2 * time.Minute

// forgetOpIfEpisodeLetGo is forgetIfEpisodeLetGo for an op whose cancellation is settled. While the
// episode names the op, a rollback must learn that its booking is gone, and the op must not go out with
// another request: the ledger would cancel the row that one makes. Without Since the CP is not asked
// again (settleOpCancel).
func forgetOpIfEpisodeLetGo(all map[string]rateLimitScheduleCleanup, key string, c rateLimitScheduleCleanup) {
	if st, ok := RateLimitStates.Read(c.Session); ok && slices.Contains(unknownBookings(st), key) {
		c.Done, c.LastErr, c.Since = true, "", ""
		all[key] = c
		return
	}
	delete(all, key)
}

// settleOpCancel is settleRateLimitCancel for an op. The row it finds takes the op's place on the
// ledger, with its conditions, so what holds for a cancelled id (the retries, refusing a delivery that
// is under way) holds for it.
func settleOpCancel(all map[string]rateLimitScheduleCleanup, key string, c rateLimitScheduleCleanup) (end cancelEnd) {
	if c.Done && c.Since == "" {
		forgetOpIfEpisodeLetGo(all, key, c)
		return c.end()
	}
	id, err := lookUpLimitBooking(strings.TrimPrefix(key, bookingOpPrefix), rateLimitOutcomeBudget)
	switch {
	case err != nil:
		c.Tries++
		c.LastErr = err.Error()
		all[key] = c
		log.Printf("rate-limit: could not look up a booking of %s to cancel it, keeping it to retry: %v", c.Session, err)
		return cancelTried
	case id == "":
		// Decided by an answer given after the window, never by its end alone: the row may have been
		// made since the last answer.
		if since, err := time.Parse(time.RFC3339, c.Since); err != nil || time.Since(since) >= bookingOpSettle {
			forgetOpIfEpisodeLetGo(all, key, c)
			return cancelTried
		}
		c.Done, c.LastErr = true, "" // nothing to cancel, as far as the CP knows
		all[key] = c
		return cancelTried
	}
	row, had := all[id]
	if !had {
		row = c
		row.Tries, row.LastErr, row.Done = 0, "", false
	} else if !c.leavesPaused() {
		row.KeepPaused, row.Unpaused = false, false
		row.KeepUntil = max(row.KeepUntil, c.KeepUntil)
	}
	all[id] = row
	end = settleRateLimitCancel(all, id, row)
	if row, pending := all[id]; pending && !row.Done {
		// The op stays as well, so a caller that asks whether its cancellation went through is not
		// told that it did.
		c.Tries++
		c.Done, c.LastErr = false, row.LastErr
		all[key] = c
		return end
	}
	c.Edited = end == cancelEdited
	forgetOpIfEpisodeLetGo(all, key, c)
	return end
}

// dropBooking ends a booking of session name, given by its id or its op, when the ledger could not take
// its cancellation. edited is endSessionBooking's.
func dropBooking(name, key string) (edited bool, err error) {
	op, isOp := strings.CutPrefix(key, bookingOpPrefix)
	if !isOp {
		return endSessionBooking(name, key)
	}
	id, err := lookUpLimitBooking(op, rateLimitOutcomeBudget)
	if err != nil || id == "" {
		return false, err
	}
	refuseInMemory(id, archiveCancelKeep) // a delivery may be under way
	return endSessionBooking(name, id)
}
