package assistsrc

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxArgs = 8 << 10

var (
	errArgs        = errors.New("arguments must be one JSON object of at most 8 KiB")
	errNoDay       = errors.New("a date in the arguments does not exist in your time zone")
	errPlaceholder = errors.New("a date placeholder is {{today}}, {{today+1}}, {{today-7:slash}}, {{today-7:start}} or {{today:end}}")

	// placeholderRE is anything that looks like a date placeholder; dateRE is what one may be.
	placeholderRE = regexp.MustCompile(`\{\{\s*today[^}]*\}*`)
	dateRE        = regexp.MustCompile(`^\{\{today([+-][0-9]{1,3})?(:start|:end|:slash)?\}\}$`)
)

func decode(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// fixedArgs is the canonical form of a source's arguments: what is shown, saved and compared.
// Empty means no arguments. A placeholder that is not spelled as one is refused, so that a typo
// is not sent to the server as text.
func fixedArgs(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		raw = json.RawMessage(`{}`)
	}
	if len(raw) > maxArgs {
		return nil, errArgs
	}
	v, err := decode(raw)
	if err != nil {
		return nil, errArgs
	}
	if _, ok := v.(map[string]any); !ok {
		return nil, errArgs
	}
	bad := false
	walk(v, func(s string) string {
		for _, m := range placeholderRE.FindAllString(s, -1) {
			bad = bad || !dateRE.MatchString(m)
		}
		return s
	})
	if bad {
		return nil, errPlaceholder
	}
	return encode(v)
}

// dated is fixedArgs with its placeholders filled in for the day of now in loc: a plain date, or
// with :slash the date written YYYY/MM/DD, with :start and :end the RFC 3339 time of that day's first and last second. A day the zone
// skipped has neither.
func dated(args json.RawMessage, now time.Time, loc *time.Location) (json.RawMessage, error) {
	v, err := decode(args)
	if err != nil {
		return nil, errArgs
	}
	y, m, d := now.In(loc).Date()
	// day is the date n days on, free of any zone's gaps.
	day := func(n int) time.Time { return time.Date(y, m, d+n, 12, 0, 0, 0, time.UTC) }
	missing := false
	v = walk(v, func(s string) string {
		return placeholderRE.ReplaceAllStringFunc(s, func(p string) string {
			g := dateRE.FindStringSubmatch(p)
			if g == nil {
				return p
			}
			n, _ := strconv.Atoi(strings.TrimPrefix(g[1], "+"))
			switch g[2] {
			case ":start", ":end":
				first, last, ok := daySpan(day(n), loc)
				if !ok {
					missing = true // the zone skipped the whole date
					return p
				}
				if g[2] == ":start" {
					return first.Format(time.RFC3339)
				}
				return last.Format(time.RFC3339)
			case ":slash":
				return day(n).Format("2006/01/02")
			}
			return day(n).Format(time.DateOnly)
		})
	})
	if missing {
		return nil, errNoDay
	}
	return encode(v)
}

// daySpan is the first and the last second at which loc's clock shows date (a UTC noon); ok is
// false when it never does. Not time.Date, and not a search: a clock set forward at midnight has
// no 00:00, and one set back across midnight shows the earlier date a second time. Within one
// offset the clock only runs forward, so each such stretch is intersected with the date.
func daySpan(date time.Time, loc *time.Location) (first, last time.Time, ok bool) {
	midnight := date.Unix() - 12*3600 // of the date's wall clock, read as if UTC
	end := midnight + 72*3600
	for t := midnight - 48*3600; t < end; {
		at := time.Unix(t, 0).In(loc)
		_, off := at.Zone()
		_, bound := at.ZoneBounds()
		next := end
		if !bound.IsZero() && bound.Unix() < end {
			next = max(bound.Unix(), t+1)
		}
		from, to := max(t, midnight-int64(off)), min(next, midnight+24*3600-int64(off))
		if from < to {
			if !ok {
				first, ok = time.Unix(from, 0).In(loc), true
			}
			last = time.Unix(to-1, 0).In(loc)
		}
		t = next
	}
	return first, last, ok
}

// walk applies f to every string value of v; object keys are left alone.
func walk(v any, f func(string) string) any {
	switch x := v.(type) {
	case string:
		return f(x)
	case []any:
		for i := range x {
			x[i] = walk(x[i], f)
		}
	case map[string]any:
		for k := range x {
			x[k] = walk(x[k], f)
		}
	}
	return v
}
