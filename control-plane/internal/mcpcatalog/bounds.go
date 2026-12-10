package mcpcatalog

import (
	"encoding/json"
	"unicode/utf8"
)

// What a search keeps of the Registry's and mcporigin's answers. Both are the publishers' text
// read under a 4 MiB body limit per request, and the search cache holds up to 256 searches:
// without these bounds a registry answering with long text could hold gigabytes of the Control
// Plane's heap for five minutes.
//
// Display text is clipped. An identifier never is: a name, a version, a URL or a header name
// is a lookup key, a join key or something a member types, and a clipped one would name
// another entry or none. A row whose identifier is over its bound is left out instead, and
// what was left out is said (Truncated, RemotesOmitted, HeadersOmitted).
const (
	// maxSearchServers holds a registry that ignores the limit parameter to the pages asked for.
	maxSearchServers = searchPageLimit * searchMaxPages
	// maxIDBytes bounds a server's name and version. The Registry's own limits are lower.
	maxIDBytes = 255
	// maxServerRemotes and maxRemoteHeaders sit well above what the Registry's entries
	// declare (com.cloudflare.mcp/mcp lists about 15 remotes).
	maxServerRemotes = 64
	maxRemoteHeaders = 32
	// maxHeaderNameBytes: a remote with a longer header name has its headers left out.
	maxHeaderNameBytes = 256
	maxEntryVerdicts   = 64
	maxReasons         = 4
	maxTitleRunes      = 200
	maxDescRunes       = 1000
	maxStatusMsgRunes  = 500
	maxHeaderDescRunes = 300
	// maxShortRunes bounds the display values of a verdict: domains, terms, organisations.
	maxShortRunes = 256
	// maxURLBytes: a remote or a verdict whose URL is longer is left out; a longer website
	// URL or issuer is dropped.
	maxURLBytes = 2048
	// maxVariablesBytes: declared variables longer than this are kept as a stand-in that is
	// still a non-empty map, so HasVariables stays true and the remote stays not addable.
	maxVariablesBytes = 4096

	// The caches' byte budgets, measured as the JSON size of what they hold.
	searchCacheBytes  = 32 << 20
	verdictCacheBytes = 16 << 20
)

// oversizedVariables stands in for declared variables over maxVariablesBytes.
var oversizedVariables = json.RawMessage(`{"…":{}}`)

// clip returns s cut to at most n runes, with "…" in place of what was cut. Display text only.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// boundedServer is a server as a search keeps it, with what was left out of it.
type boundedServer struct {
	server         RegistryServer
	remotesOmitted int
	headersOmitted map[int]bool
}

// boundServers returns servers as the search keeps them, and whether a server was left out.
func boundServers(servers []RegistryServer) ([]boundedServer, bool) {
	cut := false
	if len(servers) > maxSearchServers {
		servers, cut = servers[:maxSearchServers], true
	}
	out := make([]boundedServer, 0, len(servers))
	for _, s := range servers {
		b, ok := boundServer(s)
		if !ok {
			cut = true
			continue
		}
		out = append(out, b)
	}
	return out, cut
}

// boundServer returns s as kept; ok is false when the server is left out: its name or version
// is over maxIDBytes, or none of its remotes is kept.
func boundServer(s RegistryServer) (boundedServer, bool) {
	if len(s.Name) > maxIDBytes || len(s.Version) > maxIDBytes {
		return boundedServer{}, false
	}
	s = boundServerText(s)
	b := boundedServer{}
	rems := s.Remotes
	if len(rems) > maxServerRemotes {
		b.remotesOmitted = len(rems) - maxServerRemotes
		rems = rems[:maxServerRemotes]
	}
	s.Remotes = make([]RegistryRemote, 0, len(rems))
	for _, r := range rems {
		if len(r.URL) > maxURLBytes {
			b.remotesOmitted++
			continue
		}
		r, headersOK := boundRemote(r)
		if !headersOK {
			if b.headersOmitted == nil {
				b.headersOmitted = map[int]bool{}
			}
			b.headersOmitted[r.Index] = true
		}
		s.Remotes = append(s.Remotes, r)
	}
	b.server = s
	return b, len(s.Remotes) > 0
}

// boundServerText clips s's display text.
func boundServerText(s RegistryServer) RegistryServer {
	s.RawStatus = clip(s.RawStatus, maxShortRunes)
	s.Title = clip(s.Title, maxTitleRunes)
	s.Description = clip(s.Description, maxDescRunes)
	s.StatusMessage = clip(s.StatusMessage, maxStatusMsgRunes)
	if len(s.WebsiteURL) > maxURLBytes {
		s.WebsiteURL = ""
	}
	return s
}

// boundRemote bounds one remote's declared variables and headers; headersOK is false when its
// headers were left out. The URL is the caller's to check (maxURLBytes).
func boundRemote(r RegistryRemote) (RegistryRemote, bool) {
	if len(r.Variables) > maxVariablesBytes {
		r.Variables = oversizedVariables
	}
	var ok bool
	r.Headers, ok = boundHeaders(r)
	return r, ok
}

// boundHeaders re-encodes the remote's declared headers as HeaderInputs reads them, with their
// descriptions clipped. ok is false when they are left out: more than maxRemoteHeaders, or a
// name over maxHeaderNameBytes. The add form could not then ask for every one of them.
func boundHeaders(r RegistryRemote) (json.RawMessage, bool) {
	hs := r.HeaderInputs()
	if len(hs) == 0 {
		return nil, true
	}
	if len(hs) > maxRemoteHeaders {
		return nil, false
	}
	for i := range hs {
		if len(hs[i].Name) > maxHeaderNameBytes {
			return nil, false
		}
		hs[i].Description = clip(hs[i].Description, maxHeaderDescRunes)
	}
	b, err := json.Marshal(hs)
	if err != nil {
		return nil, false
	}
	return b, true
}

// boundLookup returns mcporigin's answer as the verdict cache keeps it: the publication's time
// alone of its info (nothing else of it is shown), and the entry bounded. ok is false when the
// entry's name or version is over maxIDBytes: it cannot be joined to a server the search kept.
func boundLookup(info OriginInfo, e OriginEntry) (*OriginLookup, bool) {
	if len(e.Name) > maxIDBytes || len(e.Version) > maxIDBytes {
		return nil, false
	}
	vs := e.Verdicts
	if len(vs) > maxEntryVerdicts {
		vs = vs[:maxEntryVerdicts]
	}
	e.Verdicts = make([]Verdict, 0, len(vs))
	for _, v := range vs {
		if len(v.URL) > maxURLBytes {
			continue
		}
		if len(v.Auth.Issuer) > maxURLBytes {
			v.Auth.Issuer = ""
		}
		v.Auth.Kind = clip(v.Auth.Kind, maxShortRunes)
		v.UnconfirmedBy = clip(v.UnconfirmedBy, maxShortRunes)
		if v.RelativeTo != nil {
			rt := *v.RelativeTo
			rt.Organisation = clip(rt.Organisation, maxShortRunes)
			rt.Name = clip(rt.Name, maxShortRunes)
			rt.Domain = clip(rt.Domain, maxShortRunes)
			rt.RegistrableDomain = clip(rt.RegistrableDomain, maxShortRunes)
			v.RelativeTo = &rt
		}
		for _, f := range []*Fact{&v.Facts.Host, &v.Facts.Issuer, &v.Facts.BrandClaim, &v.Facts.Lookalike, &v.Facts.Status} {
			*f = boundFact(*f)
		}
		rs := v.Reasons
		if len(rs) > maxReasons {
			rs = rs[:maxReasons]
		}
		v.Reasons = make([]string, len(rs))
		for i, r := range rs {
			v.Reasons[i] = clip(r, maxStatusMsgRunes)
		}
		e.Verdicts = append(e.Verdicts, v)
	}
	return &OriginLookup{Info: OriginInfo{GeneratedAt: info.GeneratedAt}, Entry: e}, true
}

func boundFact(f Fact) Fact {
	f.Result = FactResult(clip(string(f.Result), maxShortRunes))
	for _, s := range []*string{&f.Match, &f.Organisation, &f.Term, &f.Integrator, &f.Domain, &f.Host,
		&f.HostDomain, &f.IssuerDomain, &f.WebsiteDomain, &f.Status} {
		*s = clip(*s, maxShortRunes)
	}
	return f
}

// sizeOf is the JSON size of v, the measure of the caches' byte budgets. Called without the
// Searcher's lock: it allocates as much as v holds.
func sizeOf(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}

// BoundServerAt returns s bounded as a search bounds what it shows, keeping only the remotes at
// indexes, however many remotes come before them: the featured list names its remotes by index,
// and the search's cap on how many remotes an entry shows must not decide which of them exist.
// Display text is clipped and declared headers are bounded as the search bounds them
// (headersOmitted). A remote at one of indexes whose URL is over the display bound is not kept
// and is in overBound, so a caller can tell it from a remote that is gone. ok is false when the
// name or the version is over its bound: such an entry is no lookup key.
func BoundServerAt(s RegistryServer, indexes map[int]bool) (bounded RegistryServer, headersOmitted, overBound map[int]bool, ok bool) {
	if len(s.Name) > maxIDBytes || len(s.Version) > maxIDBytes {
		return RegistryServer{}, nil, nil, false
	}
	s = boundServerText(s)
	kept := make([]RegistryRemote, 0, len(indexes))
	for _, r := range s.Remotes {
		if !indexes[r.Index] {
			continue
		}
		if len(r.URL) > maxURLBytes {
			if overBound == nil {
				overBound = map[int]bool{}
			}
			overBound[r.Index] = true
			continue
		}
		r, headersOK := boundRemote(r)
		if !headersOK {
			if headersOmitted == nil {
				headersOmitted = map[int]bool{}
			}
			headersOmitted[r.Index] = true
		}
		kept = append(kept, r)
	}
	s.Remotes = kept
	return s, headersOmitted, overBound, true
}
