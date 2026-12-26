// Package cronspec evaluates the 5-field cron expressions of schedules and message queues in their
// own time zone.
//
// TZ/DST semantics (self-contained evaluator, no external cron dep): cron fields are
// matched against wall-clock time in the schedule's IANA zone while stepping through
// absolute time minute by minute. A spring-forward gap (a wall minute that does not
// exist) is naturally skipped. A fall-back repeat (a wall minute that occurs twice)
// fires only once: Next refuses a candidate whose wall Y/M/D/H/M equals the
// reference instant's, so the duplicated hour does not double-fire.
package cronspec

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	// Embed the IANA tz database so cron evaluation resolves zones (and DST) even on
	// a minimal image with no /usr/share/zoneinfo. Without this, Location
	// would silently degrade every non-UTC schedule to UTC (docs/log/38 TZ/DST). The
	// embedded copy is only consulted when the OS database is absent, so it is a
	// safe ~450KB fallback that never overrides a present system zoneinfo.
	_ "time/tzdata"
)

// Location resolves a schedule's IANA zone, defaulting to UTC when the tz is
// blank or unknown (a bad tz should degrade to UTC, not wedge evaluation).
func Location(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

// Fields is a parsed 5-field cron expression (minute hour dom month dow). Each
// set holds the permitted values; domStar/dowStar record whether that field was "*"
// so day matching can apply the classic Vixie rule (see Match).
type Fields struct {
	minute, hour, dom, month, dow map[int]bool
	domStar, dowStar              bool
}

// Parse parses a standard 5-field cron expression. Supports "*", steps ("*/n",
// "a-b/n", "a/n"), ranges ("a-b"), lists ("a,b,c") and any combination. dow accepts
// 0-7 with both 0 and 7 meaning Sunday.
func Parse(spec string) (Fields, error) {
	parts := strings.Fields(strings.TrimSpace(spec))
	if len(parts) != 5 {
		return Fields{}, fmt.Errorf("cron %q: want 5 fields, got %d", spec, len(parts))
	}
	var f Fields
	var err error
	if f.minute, _, err = parseField(parts[0], 0, 59); err != nil {
		return f, fmt.Errorf("cron minute: %w", err)
	}
	if f.hour, _, err = parseField(parts[1], 0, 23); err != nil {
		return f, fmt.Errorf("cron hour: %w", err)
	}
	if f.dom, f.domStar, err = parseField(parts[2], 1, 31); err != nil {
		return f, fmt.Errorf("cron day-of-month: %w", err)
	}
	if f.month, _, err = parseField(parts[3], 1, 12); err != nil {
		return f, fmt.Errorf("cron month: %w", err)
	}
	if f.dow, f.dowStar, err = parseField(parts[4], 0, 7); err != nil {
		return f, fmt.Errorf("cron day-of-week: %w", err)
	}
	// Normalize dow 7 -> 0 (both are Sunday) so matching against time.Weekday works.
	if f.dow[7] {
		f.dow[0] = true
		delete(f.dow, 7)
	}
	return f, nil
}

// parseField parses one field into the set of permitted ints in [min,max].
// isStar reports whether the field was a bare "*" (needed for the day-match rule).
func parseField(field string, min, max int) (map[int]bool, bool, error) {
	set := map[int]bool{}
	isStar := field == "*"
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return nil, false, fmt.Errorf("empty term in %q", field)
		}
		rng := part
		step := 1
		if slash := strings.IndexByte(part, '/'); slash >= 0 {
			var err error
			if step, err = strconv.Atoi(part[slash+1:]); err != nil || step <= 0 {
				return nil, false, fmt.Errorf("bad step in %q", part)
			}
			rng = part[:slash]
		}
		lo, hi := min, max
		switch {
		case rng == "*":
			// full range with the step applied below
		case strings.IndexByte(rng, '-') >= 0:
			dash := strings.IndexByte(rng, '-')
			a, err1 := strconv.Atoi(rng[:dash])
			b, err2 := strconv.Atoi(rng[dash+1:])
			if err1 != nil || err2 != nil {
				return nil, false, fmt.Errorf("bad range %q", rng)
			}
			lo, hi = a, b
		default:
			v, err := strconv.Atoi(rng)
			if err != nil {
				return nil, false, fmt.Errorf("bad value %q", rng)
			}
			// "a/n" (single with a step) counts from a up to max; a bare "a" is just a.
			lo = v
			if strings.IndexByte(part, '/') >= 0 {
				hi = max
			} else {
				hi = v
			}
		}
		if lo < min || hi > max || lo > hi {
			return nil, false, fmt.Errorf("term %q out of range [%d,%d]", part, min, max)
		}
		for v := lo; v <= hi; v += step {
			set[v] = true
		}
	}
	if len(set) == 0 {
		return nil, false, fmt.Errorf("no values in %q", field)
	}
	return set, isStar, nil
}

// Match reports whether wall-clock time t satisfies the cron fields. Day-of-month
// and day-of-week combine with the classic Vixie rule: when both are restricted a day
// matches if EITHER matches; when only one is restricted only that one applies.
func Match(f Fields, t time.Time) bool {
	if !f.minute[t.Minute()] || !f.hour[t.Hour()] || !f.month[int(t.Month())] {
		return false
	}
	domOK := f.dom[t.Day()]
	dowOK := f.dow[int(t.Weekday())]
	switch {
	case f.domStar && f.dowStar:
		return true
	case !f.domStar && !f.dowStar:
		return domOK || dowOK
	case !f.domStar:
		return domOK
	default:
		return dowOK
	}
}

// Next returns the first instant strictly after `after` whose wall-clock time in
// loc matches the cron expression. It steps minute by minute over a bounded horizon
// (a valid cron always fires within ~a year). See the DST note at the top of the file
// for spring-forward (skipped) and fall-back (fire-once) handling.
func Next(spec string, after time.Time, loc *time.Location) (time.Time, error) {
	f, err := Parse(spec)
	if err != nil {
		return time.Time{}, err
	}
	prev := after.In(loc)
	// Start at the next whole minute strictly after `after`.
	start := after.Truncate(time.Minute).Add(time.Minute)
	// Four leap years of minutes plus slack. A year-wide horizon rejected a legitimate
	// Feb-29-only cron ("0 0 29 2 *") whose next match can be up to ~4 years out; four
	// years covers the leap cycle. (The 2100 non-leap century boundary is not covered —
	// an accepted, negligible edge.)
	const horizon = 4*366*24*60 + 60
	for i := 0; i < horizon; i++ {
		t := start.Add(time.Duration(i) * time.Minute)
		wt := t.In(loc)
		if !Match(f, wt) {
			continue
		}
		// Fall-back guard: the same wall minute can recur an hour later in absolute
		// time; do not fire twice for the wall minute equal to the reference.
		if sameWallMinute(wt, prev) {
			continue
		}
		return t, nil
	}
	return time.Time{}, fmt.Errorf("cron %q: no fire time within a year", spec)
}

func sameWallMinute(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd && a.Hour() == b.Hour() && a.Minute() == b.Minute()
}
