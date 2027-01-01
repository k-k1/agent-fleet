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
	errPlaceholder = errors.New("a date placeholder is {{today}}, {{today+1}}, {{today-7:start}} or {{today:end}}")

	// placeholderRE is anything that looks like a date placeholder; dateRE is what one may be.
	placeholderRE = regexp.MustCompile(`\{\{\s*today[^}]*\}*`)
	dateRE        = regexp.MustCompile(`^\{\{today([+-][0-9]{1,3})?(:start|:end)?\}\}$`)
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
// with :start and :end the RFC 3339 time of that day's first and last second. A day the zone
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
				first, next := firstInstant(day(n), loc), firstInstant(day(n+1), loc)
				if !first.Before(next) {
					missing = true // the zone skipped the whole date
					return p
				}
				if g[2] == ":start" {
					return first.Format(time.RFC3339)
				}
				return next.Add(-time.Second).Format(time.RFC3339)
			}
			return day(n).Format(time.DateOnly)
		})
	})
	if missing {
		return nil, errNoDay
	}
	return encode(v)
}

// firstInstant is the first second at which loc's clock shows date's day or a later one. Not
// time.Date at 00:00: where summer time starts at midnight that hour does not exist, and the
// answer lands on the day before.
func firstInstant(date time.Time, loc *time.Location) time.Time {
	want := date.Format(time.DateOnly)
	lo, hi := date.Unix()-48*3600, date.Unix()+48*3600
	for lo < hi {
		mid := lo + (hi-lo)/2
		if time.Unix(mid, 0).In(loc).Format(time.DateOnly) < want {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return time.Unix(lo, 0).In(loc)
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
