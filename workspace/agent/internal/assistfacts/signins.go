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
	type signIn struct {
		fact  Fact
		group string
	}
	// shared is what was read of one grant that several servers use.
	type shared struct {
		state, generation, label string
		members                  []string
		busy                     bool
	}
	var order []string
	byKey := map[string]*signIn{}
	groups := map[string]*shared{}
	var groupOrder []string
	busy := func(key, subject string) {
		src.Gaps = append(src.Gaps, Gap{Key: key, Reason: GapBusy, Subject: subject})
	}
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
		ended := st.State == mcpreg.OAuthStateSignInAgain
		// The members are read one after the other. One that is being signed in, or that saw another
		// state of the grant than the one before it, leaves the whole group unjudged this time.
		if st.GrantGroup != "" {
			g := groups[st.GrantGroup]
			if g == nil {
				g = &shared{state: st.State, generation: st.GrantGeneration, label: d.Name}
				if st.GroupLabel != "" {
					g.label = st.GroupLabel
				}
				groups[st.GrantGroup] = g
				groupOrder = append(groupOrder, st.GrantGroup)
			}
			g.members = append(g.members, d.ID)
			g.busy = g.busy || st.Exchanging || g.generation != st.GrantGeneration ||
				ended != (g.state == mcpreg.OAuthStateSignInAgain)
		} else if st.Exchanging {
			busy(mcpKey(d.ID), d.Name) // whatever its state reads as meanwhile
			continue
		}
		var why, missing string
		switch {
		case ended:
			why = "sign_in_again"
		case st.State == mcpreg.OAuthStateNeedsMoreOAu:
			why, missing = "needs_permission", st.StepUpScope
		default:
			continue
		}
		key, title := mcpKey(d.ID), d.Name
		// One shared sign-in covers all its servers, so signing in again once repairs them all.
		if st.GrantGroup != "" && ended {
			key = groupKey(st.GrantGroup)
			if st.GroupLabel != "" {
				title = st.GroupLabel
			}
		}
		if byKey[key] != nil {
			continue
		}
		order = append(order, key)
		byKey[key] = &signIn{group: st.GrantGroup,
			fact: Fact{Key: key, Kind: KindSignIn, Reasons: []string{why}, Title: title, Provider: "mcp", Item: d.ID,
				ObservedAt: v.at, Seen: SeenNow, source: SourceMCP, mark: mark{State: why + "|" + missing, Detail: st.GrantGeneration}}}
	}
	var out []Fact
	for _, key := range order {
		x := byKey[key]
		if x.group == "" || !groups[x.group].busy {
			out = append(out, x.fact)
		}
	}
	// Told for the group and not for a fact: a group caught in between can have none.
	for _, id := range groupOrder {
		if g := groups[id]; g.busy {
			busy(groupKey(id), g.label)
			for _, m := range g.members {
				busy(mcpKey(m), g.label)
			}
		}
	}
	return out, src
}

func mcpKey(id string) string { return "sign_in:mcp:" + id }

func groupKey(id string) string { return "sign_in:mcp-group:" + id }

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
