// Package frontmatter reads the YAML block at the head of a skill or command Markdown file.
package frontmatter

import "strings"

// Split peels a leading "---\n … \n---" YAML block off a Markdown file and
// returns its top-level `key: value` pairs (lowercased keys, quotes trimmed) plus the
// remaining body. No YAML dependency — commands/skills only use flat scalar frontmatter.
func Split(s string) (map[string]string, string) {
	meta := map[string]string{}
	if !strings.HasPrefix(s, "---\n") && !strings.HasPrefix(s, "---\r\n") {
		return meta, s
	}
	rest := s[strings.IndexByte(s, '\n')+1:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return meta, s // unterminated block — treat the whole file as body
	}
	fm := rest[:end]
	body := rest[end+len("\n---"):]
	if i := strings.IndexByte(body, '\n'); i >= 0 { // drop the rest of the closing --- line
		body = body[i+1:]
	} else {
		body = ""
	}
	for _, ln := range strings.Split(fm, "\n") {
		ln = strings.TrimRight(ln, "\r")
		if i := strings.IndexByte(ln, ':'); i > 0 {
			k := strings.ToLower(strings.TrimSpace(ln[:i]))
			v := strings.Trim(strings.TrimSpace(ln[i+1:]), `"'`)
			meta[k] = v
		}
	}
	return meta, strings.TrimLeft(body, "\n")
}
