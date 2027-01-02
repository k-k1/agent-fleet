package assistsrc

// A record as a person, and a model with little room, can read it. It knows no server: it goes by
// the names members commonly have.

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Plain is the readable form of a record. All empty when it holds nothing to read.
type Plain struct {
	Title string `json:"title,omitempty"`
	Who   string `json:"who,omitempty"`
	When  string `json:"when,omitempty"`
	Text  string `json:"text,omitempty"`
}

// Readable reports whether p says what the record is about, not only when or whose it is.
func (p Plain) Readable() bool { return p.Title != "" || p.Text != "" }

const (
	maxPlainTitle = 200
	maxPlainWho   = 150
	maxPlainText  = 200
	// The model is given more of the text than the member is shown.
	maxToldText = 600
	maxToldNote = 120
	// maxWalked bounds the levels of a record that are looked through.
	maxWalked = 8
)

// The members looked for, the more telling first. Names are compared lower-case without _ and -.
var (
	titleNames = []string{"subject", "title", "summary", "headline"}
	// topNames name the record only at its top: further in they name people and labels.
	topNames  = []string{"name", "displayname", "topic"}
	whoNames  = []string{"from", "sender", "organizer", "author", "creator", "owner", "assignee"}
	whenNames = []string{"date", "start", "due", "duedate", "lastmodified", "modifiedtime", "modified", "updatedtime",
		"updated", "timestamp", "time", "createtime", "createdat", "created", "internaldate"}
	textNames = []string{"snippet", "preview", "description", "notes", "text", "body", "content", "message"}
)

// Plainly is the readable form of a record's text: JSON, the beginning of JSON, or prose.
func Plainly(text string) Plain {
	text = unfenced(text)
	v, ok := structured(text)
	if !ok && looksJSON(text) {
		return Plain{} // nothing to read out of it; it stays under the raw text
	}
	if !ok {
		return Plain{Text: clip(prose(text), maxPlainText)}
	}
	f := fields(v)
	return Plain{Title: clip(f.Title, maxPlainTitle), Who: f.Who, When: f.When, Text: clip(f.Text, maxPlainText)}
}

// forModel is the record compacted to max runes: what it is about first, so that a long list
// further in never pushes it out, then its other members while there is room.
func forModel(text string, max int) (string, bool) {
	text = unfenced(text)
	v, ok := structured(text)
	if !ok {
		s := prose(text)
		return clip(s, max), len([]rune(s)) > max
	}
	f := fields(v)
	var b strings.Builder
	for _, l := range [][2]string{{"title", clip(f.Title, maxPlainTitle)}, {"from", f.Who}, {"date", f.When}, {"text", clip(f.Text, maxToldText)}} {
		if l[1] != "" {
			b.WriteString(l[0] + ": " + l[1] + "\n")
		}
	}
	notes(v, "", 0, func(name, value string) {
		if value != f.Title && value != f.Text && value != f.Who && value != f.When {
			b.WriteString(name + ": " + clip(value, maxToldNote) + "\n")
		}
	})
	s := strings.TrimSpace(b.String())
	return clip(s, max), len([]rune(s)) > max || len([]rune(f.Text)) > maxToldText
}

func fields(v any) (p Plain) {
	p.Title = find(v, titleNames, topNames, false, words)
	p.Who = clip(find(v, whoNames, nil, true, func(x any) string { return who(v, x) }), maxPlainWho)
	p.When = find(v, whenNames, nil, true, when)
	p.Text = find(v, textNames, nil, true, words)
	return p
}

// find is the first of names that reads as something, level by level from the top. last takes
// the newest of a list (a thread's messages) instead of its first.
func find(v any, names, top []string, last bool, read func(any) string) string {
	level := []any{v}
	for depth := 0; depth < maxWalked && len(level) > 0; depth++ {
		want := names
		if depth == 0 {
			want = append(slices.Clone(names), top...)
		}
		var objects []map[string]any
		var next []any
		var walk func(any)
		walk = func(x any) {
			switch x := x.(type) {
			case map[string]any:
				objects = append(objects, x)
				for _, k := range sortedKeys(x) {
					next = append(next, x[k])
				}
			case []any:
				for i := range x {
					j := i
					if last {
						j = len(x) - 1 - i
					}
					walk(x[j])
				}
			}
		}
		for _, x := range level {
			walk(x)
		}
		for _, name := range want {
			for _, o := range objects {
				for _, k := range sortedKeys(o) {
					if plainName(k) != name {
						continue
					}
					if s := read(o[k]); s != "" {
						return s
					}
				}
			}
		}
		level = next
	}
	return ""
}

func sortedKeys(o map[string]any) []string {
	keys := make([]string, 0, len(o))
	for k := range o {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func plainName(k string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(k))
}

// words is x as text a person reads, "" for anything else.
func words(x any) string {
	s, ok := x.(string)
	if !ok {
		return ""
	}
	s = prose(s)
	if machine(s) {
		return ""
	}
	return s
}

func prose(s string) string { return strings.Join(strings.Fields(s), " ") }

// machine reports a value no person reads: a link, an id, a hash, a label code.
func machine(s string) bool {
	if s == "" || strings.Contains(s, "://") {
		return true
	}
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r > unicode.MaxASCII }) {
		return false
	}
	var digits, upper, letters int
	for _, r := range s {
		switch {
		case unicode.IsDigit(r):
			digits++
		case unicode.IsUpper(r):
			upper++
			letters++
		case unicode.IsLetter(r):
			letters++
		}
	}
	switch {
	case strings.ContainsRune(s, '/'): // users/123, spaces/AAA
		return true
	case len(s) >= 12 && digits >= 3:
		return true
	case upper == letters && strings.ContainsRune(s, '_'): // CATEGORY_UPDATES
		return true
	}
	return len(s) >= 24
}

// who is x as a person's name, else their address.
func who(record, x any) string {
	switch x := x.(type) {
	case string:
		s := prose(x)
		if name, _, ok := strings.Cut(s, "<"); ok && strings.TrimSpace(strings.Trim(name, `" `)) != "" {
			return strings.Trim(name, `" `)
		}
		s = strings.Trim(s, "<>")
		if strings.Contains(s, "@") {
			if name := nameOf(record, s, 0); name != "" {
				return name
			}
			return s
		}
		return words(s)
	case map[string]any:
		for _, name := range []string{"displayname", "name", "fullname", "email", "address", "login"} {
			for _, k := range sortedKeys(x) {
				if plainName(k) == name {
					if s, ok := x[k].(string); ok && s != "" && (name == "login" || !machine(prose(s)) || strings.Contains(s, "@")) {
						return prose(s)
					}
				}
			}
		}
	case []any:
		var names []string
		for _, e := range x {
			if s := who(record, e); s != "" {
				names = append(names, s)
			}
		}
		if len(names) > 2 {
			return strings.Join(names[:2], ", ") + " +" + strconv.Itoa(len(names)-2)
		}
		return strings.Join(names, ", ")
	}
	return ""
}

// nameOf is the display name the record gives for an address.
func nameOf(v any, address string, depth int) string {
	if depth >= maxWalked {
		return ""
	}
	switch x := v.(type) {
	case map[string]any:
		var name string
		match := false
		for k, val := range x {
			s, _ := val.(string)
			switch n := plainName(k); {
			case (n == "displayname" || n == "name") && !strings.Contains(s, "@"):
				name = prose(s)
			case strings.EqualFold(s, address):
				match = true
			}
		}
		if match && name != "" {
			return name
		}
		for _, k := range sortedKeys(x) {
			if s := nameOf(x[k], address, depth+1); s != "" {
				return s
			}
		}
	case []any:
		for _, e := range x {
			if s := nameOf(e, address, depth+1); s != "" {
				return s
			}
		}
	}
	return ""
}

// when is x as a date and, if it has one, a time of day, in the record's own offset.
func when(x any) string {
	if o, ok := x.(map[string]any); ok {
		for _, k := range []string{"dateTime", "date"} {
			if s := when(o[k]); s != "" {
				return s
			}
		}
		return ""
	}
	s, ok := x.(string)
	if !ok {
		return ""
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", time.RFC1123Z} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("2006-01-02 15:04")
		}
	}
	if _, err := time.Parse(time.DateOnly, s); err == nil {
		return s
	}
	return ""
}

// notes gives every other readable member with its name; a list of people is shortened.
func notes(v any, name string, depth int, give func(name, value string)) {
	if depth >= maxWalked {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(x) {
			n := plainName(k)
			if strings.HasSuffix(n, "id") || strings.HasSuffix(n, "ids") || strings.HasSuffix(n, "url") || strings.HasSuffix(n, "uri") ||
				strings.HasSuffix(n, "link") || slices.Contains([]string{"etag", "kind", "hash", "checksum", "mimetype"}, n) {
				continue
			}
			notes(x[k], k, depth+1, give)
		}
	case []any:
		if len(x) > 3 {
			notes(x[:3], name, depth, give)
			give(name, "+"+strconv.Itoa(len(x)-3))
			return
		}
		for _, e := range x {
			notes(e, name, depth+1, give)
		}
	case string:
		if s := words(x); s != "" {
			give(name, s)
		}
	case json.Number:
		give(name, x.String())
	case bool:
		give(name, strconv.FormatBool(x))
	}
}

// unfenced is what a Markdown code fence or a JSON string of JSON holds, and any other text as it is.
func unfenced(text string) string {
	t := strings.TrimSpace(text)
	for range maxWalked {
		var s string
		if !strings.HasPrefix(t, `"`) || json.Unmarshal([]byte(t), &s) != nil {
			break
		}
		if s = strings.TrimSpace(s); !strings.HasPrefix(s, "```") && !looksJSON(s) {
			break
		}
		t = s
	}
	_, body, ok := strings.Cut(t, "\n")
	if !strings.HasPrefix(t, "```") || !ok {
		return t
	}
	body, _, _ = strings.Cut(body, "```")
	return strings.TrimSpace(body)
}

// looksJSON tells JSON from prose that starts with a bracket, as "[repo] Run failed" does.
func looksJSON(s string) bool {
	if (strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")) && json.Valid([]byte(s)) {
		return true
	}
	// A cut one is told by how it begins, also one that was a string.
	if cutString(s) {
		return true
	}
	rest, ok := strings.CutPrefix(s, "{")
	if !ok {
		rest, ok = strings.CutPrefix(s, "[")
	}
	rest = strings.TrimSpace(rest)
	return ok && (strings.HasPrefix(rest, `"`) || strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "["))
}

// cutString tells a JSON string of an object or array from how it begins: brackets, then the quote
// of a first key or value, with the white space between them written as it is or escaped.
func cutString(s string) bool {
	rest, ok := strings.CutPrefix(s, `"`)
	for opened := false; ok; {
		switch {
		case strings.HasPrefix(rest, `\n`), strings.HasPrefix(rest, `\r`), strings.HasPrefix(rest, `\t`):
			rest = rest[2:]
		case strings.HasPrefix(rest, " "):
			rest = rest[1:]
		case strings.HasPrefix(rest, "{"), strings.HasPrefix(rest, "["):
			rest, opened = rest[1:], true
		default:
			return opened && strings.HasPrefix(rest, `\"`)
		}
	}
	return false
}

// Cleaned is p without a title or text that is JSON: a form stored by an earlier Agent can hold one.
func (p Plain) Cleaned() Plain {
	if looksJSON(unfenced(p.Title)) {
		p.Title = ""
	}
	if looksJSON(unfenced(p.Text)) {
		p.Text = ""
	}
	return p
}

// structured is the tree of a JSON text, with the JSON that its strings carry read as well.
func structured(text string) (any, bool) {
	if !looksJSON(text) {
		return nil, false
	}
	v, ok := lenient(text)
	if !ok {
		return nil, false
	}
	return expand(v, 0), true
}

func expand(v any, depth int) any {
	if depth >= maxWalked {
		return v
	}
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = expand(e, depth+1)
		}
	case []any:
		for i, e := range x {
			x[i] = expand(e, depth+1)
		}
	case string:
		if s := unfenced(x); looksJSON(s) {
			if in, ok := lenient(s); ok {
				return expand(in, depth+1)
			}
			return ""
		}
	}
	return v
}

// lenient reads the JSON object or array text begins with, keeping what is whole of one that was
// cut; ok is false for anything else. A string cut in the middle is lost with its member.
func lenient(text string) (any, bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "{") && !strings.HasPrefix(text, "[") {
		return nil, false
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var value func(depth int) (any, bool)
	value = func(depth int) (any, bool) {
		tok, err := d.Token()
		if err != nil || depth > 4*maxWalked {
			return nil, false
		}
		switch tok {
		case json.Delim('{'):
			o := map[string]any{}
			for d.More() {
				k, err := d.Token()
				name, ok := k.(string)
				if err != nil || !ok {
					return o, false
				}
				v, whole := value(depth + 1)
				if v != nil {
					o[name] = v
				}
				if !whole {
					return o, false
				}
			}
			_, err := d.Token()
			return o, err == nil
		case json.Delim('['):
			a := []any{}
			for d.More() {
				v, whole := value(depth + 1)
				if v != nil {
					a = append(a, v)
				}
				if !whole {
					return a, false
				}
			}
			_, err := d.Token()
			return a, err == nil
		}
		return tok, true
	}
	v, _ := value(0)
	return v, v != nil
}

// clip is s in at most max runes.
func clip(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return s
}
