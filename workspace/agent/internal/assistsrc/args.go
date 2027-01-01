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
// with :start and :end the RFC 3339 time of that day's first and last second.
func dated(args json.RawMessage, now time.Time, loc *time.Location) (json.RawMessage, error) {
	v, err := decode(args)
	if err != nil {
		return nil, errArgs
	}
	y, m, d := now.In(loc).Date()
	v = walk(v, func(s string) string {
		return placeholderRE.ReplaceAllStringFunc(s, func(p string) string {
			g := dateRE.FindStringSubmatch(p)
			if g == nil {
				return p
			}
			n, _ := strconv.Atoi(strings.TrimPrefix(g[1], "+"))
			switch g[2] {
			case ":start":
				return time.Date(y, m, d+n, 0, 0, 0, 0, loc).Format(time.RFC3339)
			case ":end":
				return time.Date(y, m, d+n, 23, 59, 59, 0, loc).Format(time.RFC3339)
			}
			return time.Date(y, m, d+n, 12, 0, 0, 0, loc).Format(time.DateOnly)
		})
	})
	return encode(v)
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
