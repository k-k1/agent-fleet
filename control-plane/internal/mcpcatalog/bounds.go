package mcpcatalog

import (
	"encoding/json"
	"unicode/utf8"
)

// What a search keeps of the Registry's and mcporigin's answers. Both are the publishers' text
// read under a 4 MiB body limit, and the search cache holds up to 256 of them: without these
// bounds a registry answering with long descriptions or header lists could hold gigabytes of
// the Control Plane's heap for five minutes. The view is for display only, and the add flow
// reads both sources again, so a clipped field loses nothing that is acted on.
const (
	// maxSearchServers holds a registry that ignores the limit parameter to the pages asked for.
	maxSearchServers  = searchPageLimit * searchMaxPages
	maxServerRemotes  = 8
	maxRemoteHeaders  = 8
	maxEntryVerdicts  = 32
	maxReasons        = 4
	maxTitleRunes     = 200
	maxDescRunes      = 1000
	maxStatusMsgRunes = 500
	maxHeaderRunes    = 300
	// maxShortRunes bounds names, domains, terms and other values of a fact.
	maxShortRunes = 256
	// maxURLBytes: a remote whose URL is longer is left out of the view (it could not be
	// shown or added as written); a longer website URL is dropped.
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

// clip returns s cut to at most n runes, with "…" in place of what was cut.
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// boundServers returns servers as the search keeps them, and whether anything was left out.
func boundServers(servers []RegistryServer) ([]RegistryServer, bool) {
	cut := false
	if len(servers) > maxSearchServers {
		servers, cut = servers[:maxSearchServers], true
	}
	out := make([]RegistryServer, 0, len(servers))
	for _, s := range servers {
		b, c := boundServer(s)
		cut = cut || c
		if len(b.Remotes) > 0 {
			out = append(out, b)
		}
	}
	return out, cut
}

func boundServer(s RegistryServer) (RegistryServer, bool) {
	cut := false
	s.Name = clip(s.Name, maxShortRunes)
	s.Version = clip(s.Version, maxShortRunes)
	s.RawStatus = clip(s.RawStatus, maxShortRunes)
	s.Title = clip(s.Title, maxTitleRunes)
	s.Description = clip(s.Description, maxDescRunes)
	s.StatusMessage = clip(s.StatusMessage, maxStatusMsgRunes)
	if len(s.WebsiteURL) > maxURLBytes {
		s.WebsiteURL = ""
	}
	rems := s.Remotes
	if len(rems) > maxServerRemotes {
		rems, cut = rems[:maxServerRemotes], true
	}
	s.Remotes = make([]RegistryRemote, 0, len(rems))
	for _, r := range rems {
		if len(r.URL) > maxURLBytes {
			cut = true
			continue
		}
		if len(r.Variables) > maxVariablesBytes {
			r.Variables = oversizedVariables
		}
		r.Headers = boundHeaders(r)
		s.Remotes = append(s.Remotes, r)
	}
	return s, cut
}

// boundHeaders re-encodes the remote's declared headers as HeaderInputs reads them, at most
// maxRemoteHeaders with their text clipped.
func boundHeaders(r RegistryRemote) json.RawMessage {
	hs := r.HeaderInputs()
	if len(hs) == 0 {
		return nil
	}
	if len(hs) > maxRemoteHeaders {
		hs = hs[:maxRemoteHeaders]
	}
	for i := range hs {
		hs[i].Name = clip(hs[i].Name, maxShortRunes)
		hs[i].Description = clip(hs[i].Description, maxHeaderRunes)
	}
	b, err := json.Marshal(hs)
	if err != nil {
		return nil
	}
	return b
}

// boundEntry returns mcporigin's entry as the verdict cache keeps it.
func boundEntry(e OriginEntry) OriginEntry {
	e.Name = clip(e.Name, maxShortRunes)
	e.Version = clip(e.Version, maxShortRunes)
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
	return e
}

func boundFact(f Fact) Fact {
	f.Result = FactResult(clip(string(f.Result), maxShortRunes))
	for _, s := range []*string{&f.Match, &f.Organisation, &f.Term, &f.Integrator, &f.Domain, &f.Host,
		&f.HostDomain, &f.IssuerDomain, &f.WebsiteDomain, &f.Status} {
		*s = clip(*s, maxShortRunes)
	}
	return f
}

// sizeOf is the JSON size of v, the measure of the caches' byte budgets.
func sizeOf(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		return 0
	}
	return len(b)
}
