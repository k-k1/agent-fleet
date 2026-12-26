package assistfacts

import (
	"sort"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudlogin"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
)

// mcpFacts answers the MCP servers whose OAuth sign-in ended or lacks a permission. A server the
// member never signed in to is not among them, and neither is the health of one without OAuth: only
// a connection test shows that.
func (v *view) mcpFacts() ([]Fact, Source) {
	src := Source{Name: SourceMCP, Read: true, ObservedAt: v.at}
	defs, err := v.r.Servers()
	if err != nil {
		src.Read = false
		return nil, src
	}
	var out []Fact
	shared := map[string]bool{}
	for _, d := range defs {
		if !d.Enabled || d.Transport != mcpreg.TransportHTTP {
			continue
		}
		st, err := v.r.OAuth(d.ID)
		if err != nil {
			// Which shared sign-in it belongs to is not known either, so no fact of this source ends.
			src.Read = false
			src.Gaps = append(src.Gaps, Gap{Key: mcpKey(d.ID), Reason: GapUnreadable, Subject: d.Name})
			continue
		}
		var why, missing string
		switch st.State {
		case mcpreg.OAuthStateSignInAgain:
			why = "sign_in_again"
		case mcpreg.OAuthStateNeedsMoreOAu:
			why, missing = "needs_permission", st.StepUpScope
		default:
			continue
		}
		key := mcpKey(d.ID)
		// One shared sign-in covers all its servers, so signing in again once repairs them all.
		if st.GrantGroup != "" && why == "sign_in_again" {
			key = "sign_in:mcp-group:" + st.GrantGroup
			if shared[key] {
				continue
			}
			shared[key] = true
		}
		if st.Exchanging {
			src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapBusy, Subject: d.Name})
			continue
		}
		title := d.Name
		if st.GrantGroup != "" && st.GroupLabel != "" && why == "sign_in_again" {
			title = st.GroupLabel
		}
		out = append(out, Fact{Key: key, Kind: KindSignIn, Reasons: []string{why}, Title: title, Provider: "mcp", Item: d.ID,
			ObservedAt: v.at, Seen: SeenNow, source: SourceMCP, mark: mark{State: why + "|" + missing, Detail: st.GrantGeneration}})
	}
	return out, src
}

func mcpKey(id string) string { return "sign_in:mcp:" + id }

// cloudFacts answers the cloud sign-ins a run is waiting for. A sign-in nobody asked for is not
// told, and the end of a renewable one is not known in advance.
func (v *view) cloudFacts() ([]Fact, Source) {
	src := Source{Name: SourceCloud, Read: true, ObservedAt: v.at}
	var out []Fact
	for _, c := range []struct {
		name string
		read func(time.Time) ([]cloudlogin.PendingLogin, bool)
	}{{"aws", v.r.AWS}, {"gcp", v.r.GCP}} {
		pending, read := c.read(v.now)
		if !read {
			src.Read = false
			src.Gaps = append(src.Gaps, Gap{Reason: GapUnreadable, Subject: c.name})
		}
		for _, p := range pending {
			title := p.Label
			if title == "" {
				title = p.Profile
			}
			out = append(out, Fact{Key: "sign_in:" + c.name + ":" + p.Key, Kind: KindSignIn, Reasons: []string{"sign_in_again"},
				Title: title, Provider: c.name, Item: p.Profile, ObservedAt: v.at, Seen: SeenNow, source: SourceCloud,
				mark: mark{State: "sign_in_again", Detail: p.ID}})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, src
}
