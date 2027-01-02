package assistsrc

// The records as they may leave this package: scanned whole, then cut.

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpc"
)

// maxLink bounds a record's link to its source.
const maxLink = 500

// linkNames are the members of a record that name its page, most specific first.
var linkNames = []string{"htmlLink", "html_url", "webViewLink", "viewUrl", "webLink", "permalink", "url", "link"}

// Item is one record of a usable source. A record with a finding of the scanner is not among them.
type Item struct {
	SourceID, Server, Tool string
	// SavedAt is the save of the source the result is of.
	SavedAt int64
	// Mark names the read the record is of, as Outcome.Mark does.
	Mark         string
	Key, Version string
	// KeyedByResult: the key holds only while the whole result stays the same.
	KeyedByResult bool
	// Text is the record compacted for a model (forModel), and TextCut that it is not all of it.
	Text    string
	TextCut bool
	// Raw is the beginning of the record as the server gave it, which the member may open.
	Raw string
	Cut bool
	// Plain is its readable form, and Words what the member wants from its server.
	Plain Plain
	Words string
	// Link is an https page the record names, "" when it names none that can be shown.
	Link string
}

// Readable are the sources whose records may be used now, each with its save, as one look at the
// registry, the store and the tenant switch. It reads no result, so it is short enough to be the last
// check before records leave.
func (s *Service) Readable() (map[string]int64, error) {
	servers, err := s.Servers()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.loadLocked()
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	if !s.allowed() {
		return out, nil
	}
	standing, err := s.standingLocked(f, servers)
	if err != nil {
		return nil, err
	}
	for _, x := range f.Sources {
		srv, ok := servers[x.ServerID]
		if standing[x.ID] && x.Stopped == "" && x.Last == "" && ok && serverHash(srv.Def) == x.ServerHash && srv.SignIn == x.SignIn {
			out[x.ID] = x.SavedAt
		}
	}
	return out, nil
}

// Items are the records of the latest results, Text and Raw each at most max runes. A source that is stopped, whose
// server or sign-in changed, whose last read failed, or with the tenant switch off gives none: what
// it holds now cannot be told.
func (s *Service) Items(max int) ([]Item, error) {
	results, err := s.Results()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	f, err := s.loadLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	switches, err := s.loadSwitchesLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var out []Item
	for _, res := range results {
		i := f.index(res.SourceID)
		if i < 0 || f.Sources[i].SavedAt != res.SavedAt || f.Sources[i].Last != "" {
			continue
		}
		src := f.Sources[i]
		keyedBy, recs, _ := records(identity(src.ServerID, src.Tool, src.Args), answerOf(res))
		for _, r := range recs {
			p := s.preview(r)
			if p.Withheld || p.Text == "" {
				continue
			}
			it := Item{SourceID: src.ID, SavedAt: src.SavedAt, Mark: res.mark(), Server: src.Server, Tool: src.Tool, Key: r.Key, Version: r.Version,
				KeyedByResult: keyedBy == KeyedByResult, Raw: p.Text, Link: s.linkOf(r), Words: switches.Servers[src.ServerID].Words}
			if rs := []rune(it.Raw); len(rs) > max {
				it.Raw, it.Cut = string(rs[:max]), true
			}
			// From the whole record, which the secret check above has seen; the structured form of
			// an answer that has both.
			it.Plain = Plainly(string(r.full()))
			it.Text, it.TextCut = forModel(string(r.full()), max)
			if it.Text == "" {
				it.Text, it.TextCut = it.Raw, it.Cut
			}
			out = append(out, it)
		}
	}
	return out, nil
}

func (s *Service) linkOf(r Record) string {
	// The structured form of an answer that has both: the two joined do not parse.
	v, err := decode(r.full())
	if err != nil {
		return ""
	}
	o, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	for _, name := range linkNames {
		text, ok := o[name].(string)
		if !ok || len(text) > maxLink || !utf8.ValidString(text) || strings.ContainsAny(text, " \t\r\n\"'<>`") {
			continue
		}
		u, err := url.Parse(text)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || s.secret([]byte(text)) {
			continue
		}
		return text
	}
	return ""
}

// full is what the readable form and the link are taken from.
func (r Record) full() []byte {
	if len(r.parts) > 1 && len(r.parts[1]) > 0 {
		return r.parts[1]
	}
	return r.body
}

// answerOf is the answer a stored result was made from.
func answerOf(r Result) mcpc.Answer { return mcpc.Answer{Text: r.Text, Structured: r.Structured} }
