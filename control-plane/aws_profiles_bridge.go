package main

// AWS profiles bridge — the PULL face of the member's SSO profiles (issue #998).
//
//	member's container ──(AF_AWS_PROFILES_TOKEN)──▶ CP GET /internal/aws-profiles
//	                                                    │ the member's SSM profiles
//	                                     managed block in ~/.aws/config
//
// Why this exists. The profiles a member registers in Settings → AWS profiles/SSM live in this
// database, and the Agent only ever saw them inside a single SSM session launch or an
// ops connection, each written to an isolated AWS_CONFIG_FILE. A plain `aws --profile
// <name>`, an SDK or a build tool reads ~/.aws/config and found nothing, so members
// re-typed the same non-secret settings by hand. The container pulls the list instead,
// because the CP cannot push while the workspace is stopped, which is exactly when the
// settings page is usually edited.
//
// The response is non-secret (start URL, SSO region, account id, role name, region):
// SSO credentials are obtained by the aws CLI inside the container and never pass
// through here. The token is still a SEPARATE credential from the other bridges, so a
// leak reads this member's profile list and grants nothing else.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func awsProfilesSignKey(master32 []byte) []byte {
	mac := hmac.New(sha256.New, master32)
	mac.Write([]byte("af-aws-profiles-token-sign/v1"))
	return mac.Sum(nil)
}

// mintAWSProfilesToken returns the deterministic bridge token for a membership. Format:
// "afp_" + b64url(membershipID) + "." + tag. Deterministic, so re-injecting it on every
// container start is idempotent (same as the other bridge tokens).
func mintAWSProfilesToken(signKey []byte, membershipID string) string {
	return "afp_" + base64.RawURLEncoding.EncodeToString([]byte(membershipID)) + "." + awsProfilesTokenTag(signKey, membershipID)
}

func awsProfilesTokenTag(signKey []byte, membershipID string) string {
	mac := hmac.New(sha256.New, signKey)
	mac.Write([]byte(membershipID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

// verifyAWSProfilesToken checks the tag and returns the embedded membership id. It does
// NOT resolve the membership; the caller does a live lookup so a revoked membership
// stops receiving profiles on the next pull.
func verifyAWSProfilesToken(signKey []byte, token string) (membershipID string, ok bool) {
	body, hasPrefix := strings.CutPrefix(strings.TrimSpace(token), "afp_")
	if !hasPrefix {
		return "", false
	}
	dot := strings.LastIndexByte(body, '.')
	if dot < 0 {
		return "", false
	}
	idRaw, err := base64.RawURLEncoding.DecodeString(body[:dot])
	if err != nil || len(idRaw) == 0 {
		return "", false
	}
	mid := string(idRaw)
	if !hmac.Equal([]byte(body[dot+1:]), []byte(awsProfilesTokenTag(signKey, mid))) {
		return "", false
	}
	return mid, true
}

// awsProfileWire is one exported profile. Name is the aws profile name the Agent writes,
// derived here with ssmProfileName so it is the same name an SSM session's isolated
// config uses — and therefore the same sso-session, whose cached login is shared.
type awsProfileWire struct {
	// ID is the Settings row's id: a confirmation grant is keyed by it, never by the name a
	// relabel or a recreated profile can reuse (ADR 0126 decision 5).
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Label     string `json:"label"`
	StartURL  string `json:"startUrl"`
	SSORegion string `json:"ssoRegion"`
	AccountID string `json:"accountId,omitempty"`
	RoleName  string `json:"roleName,omitempty"`
	Region    string `json:"region,omitempty"`
	// Kind is "assume_role" for a profile that assumes RoleARN from the exported SSO profile
	// SourceProfile (issue #1109), and absent for an sso profile, so the bytes an sso profile
	// exports do not change. A chained profile has no portal: StartURL and SSORegion are empty
	// and AccountID is the role ARN's. ExternalID, SessionName and DurationSeconds are
	// optional assume-role parameters; none of them is a secret.
	Kind            string `json:"kind,omitempty"`
	RoleARN         string `json:"roleArn,omitempty"`
	SourceProfile   string `json:"sourceProfile,omitempty"`
	ExternalID      string `json:"externalId,omitempty"`
	SessionName     string `json:"sessionName,omitempty"`
	DurationSeconds int    `json:"durationSeconds,omitempty"`
	// ConfirmBeforeUse: af-aws-exec asks the member in the Console before the first use in a
	// session, and the profile is not written to ~/.aws/config (ADR 0126 decisions 4 to 6).
	ConfirmBeforeUse bool `json:"confirmBeforeUse,omitempty"`
	// ModelRoute: the member marked the profile as usable by the AF route gateway for Bedrock
	// model calls (ADR 0128 decision 11). An Agent that predates it ignores the field, and has no
	// gateway to use it.
	ModelRoute bool `json:"modelRoute,omitempty"`
	// SignIn and SignInID name the shared sign-in an SSO profile is in (ADR 0125): its
	// sso-session is af-<SignIn>. Absent for a sign-in of its own. An Agent that predates them
	// renders af-<Name> with the copied portal: a separate login, never another member's.
	SignIn   string `json:"signIn,omitempty"`
	SignInID string `json:"signInId,omitempty"`
}

// awsProfilesVersionHeader names the bridge version on both sides (ADR 0126 decision 8). An
// Agent that sends it understands confirmBeforeUse; the CP answers with it, so an Agent can
// tell this answer from an older CP's, which carries no gates.
const (
	awsProfilesVersionHeader = "X-AF-AWS-Profiles"
	awsProfilesVersion       = "2"
)

// awsHostWire is one of the member's registered SSM hosts (Settings > AWS profiles/SSM > "SSM
// hosts (per instance)"), for af-ssm. ProfileID names the profile row by its id, the same id
// awsProfileWire.ID carries: the Agent joins the two, so a relabel or a name that two labels share
// never retargets a host. Nothing here is a secret.
type awsHostWire struct {
	ID         string `json:"id"`
	Alias      string `json:"alias"`
	ProfileID  string `json:"profileId"`
	Region     string `json:"region,omitempty"` // per-host override; "" = the profile's
	InstanceID string `json:"instanceId"`
	// DocumentName is the run-as document of the Console's SSM session ("" = the default shell).
	DocumentName string `json:"documentName,omitempty"`
}

// awsProfilesResponse is the body of GET /internal/aws-profiles.
//
// Hosts is sent only to an Agent that asks for it (awsHostsHeader), so an Agent that predates it
// gets the bytes it always had, however many hosts there are. For one that asks it is always
// present, empty included: an Agent reading an older Control Plane's answer finds no key, which it
// tells from "this member has no hosts". HostsUnavailable says the hosts could not be read or fit
// this time and the profiles are good; it never fails the profiles.
type awsProfilesResponse struct {
	Profiles         []awsProfileWire     `json:"profiles"`
	Conflicts        []awsProfileConflict `json:"conflicts,omitempty"`
	Hosts            *[]awsHostWire       `json:"hosts,omitempty"` // a pointer: an empty list is still sent
	HostsUnavailable bool                 `json:"hostsUnavailable,omitempty"`
}

// awsHostsHeader is the request header of an Agent that reads the hosts. The Agent reads at most
// 1 MiB of the answer, and a longer one is cut and fails as JSON, profiles and all. So the hosts
// are left out (as unavailable) when they alone pass awsHostsMaxBytes, or when the whole answer
// with them would pass awsAnswerBudget, a margin under the 1 MiB. A variable for the test.
const (
	awsHostsHeader   = "X-AF-AWS-Hosts"
	awsHostsMaxBytes = 256 << 10
)

var awsAnswerBudget = 1<<20 - 16<<10

// awsAnswerHardMax is what an Agent reads of an answer, newline included. Past it the answer is cut
// and fails as JSON. A variable for the test.
var awsAnswerHardMax = 1 << 20

// awsHostsWire maps the member's host rows to the wire, ordered by alias then id so the bytes
// do not move between pulls.
func awsHostsWire(rows []store.SSMHost) []awsHostWire {
	out := make([]awsHostWire, 0, len(rows))
	for _, h := range rows {
		out = append(out, awsHostWire{ID: h.ID, Alias: h.Alias, ProfileID: h.ProfileID, Region: h.Region,
			InstanceID: h.InstanceID, DocumentName: h.DocumentName})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Alias != out[j].Alias {
			return out[i].Alias < out[j].Alias
		}
		return out[i].ID < out[j].ID
	})
	return out
}

type awsProfilesBridgeAPI struct{ mgr *manager }

func newAWSProfilesBridgeAPI(m *manager) awsProfilesBridgeAPI { return awsProfilesBridgeAPI{m} }

// list (GET /internal/aws-profiles) returns the caller's own profiles. The membership
// comes from the token, never from the request, so there is no request shape that reads
// another member's list.
func (a awsProfilesBridgeAPI) list(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	mid, ok := a.mgr.verifyBridge(r.Context(), awsProfilesSignKey(a.mgr.tokenSigningRoot()), tok, verifyAWSProfilesToken)
	if !ok {
		writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "invalid aws profiles token"})
		return
	}
	mv, ok, err := a.mgr.store.GetMembershipByID(r.Context(), mid)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	if !ok {
		writeAPIErr(w, &apiError{http.StatusUnauthorized, "unauthenticated", "membership not active"})
		return
	}
	rows, err := a.mgr.store.ListSSMProfiles(r.Context(), mv.MembershipID)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	ps, conflicts := awsProfilesWire(rows)
	if r.Header.Get(awsProfilesVersionHeader) != awsProfilesVersion {
		// An Agent that predates the gate would ignore confirmBeforeUse and write the profile
		// to ~/.aws/config ungated. It gets none of the gated profiles instead: unusable there,
		// never ungated.
		ps = withoutGated(ps)
	}
	resp := awsProfilesResponse{Profiles: ps, Conflicts: conflicts}
	if r.Header.Get(awsHostsHeader) == "1" {
		hosts, unavailable := a.hostsFor(r.Context(), mv.MembershipID)
		if !unavailable {
			// The hosts are added only if the whole answer still fits what the Agent reads.
			if base, merr := json.Marshal(resp); merr != nil || len(base)+len(`,"hosts":`)+hostsBytes(hosts) > awsAnswerBudget {
				log.Printf("aws profiles bridge: membership %s: the answer with the hosts would pass %d bytes; hosts not sent", mv.MembershipID, awsAnswerBudget)
				unavailable = true
			}
		}
		resp.HostsUnavailable = unavailable
		if !unavailable {
			resp.Hosts = &hosts
		}
		// Even the "hostsUnavailable" field must not tip a profile list that is itself near the
		// limit over it: then nothing about the hosts is said and the profiles go out as before.
		if b, merr := json.Marshal(resp); merr == nil && len(b)+1 > awsAnswerHardMax {
			resp.Hosts, resp.HostsUnavailable = nil, false
		}
	}
	w.Header().Set(awsProfilesVersionHeader, awsProfilesVersion)
	writeJSON(w, http.StatusOK, resp)
}

func hostsBytes(h []awsHostWire) int {
	b, _ := json.Marshal(h)
	return len(b)
}

// hostsFor reads the member's hosts for the answer. A failure, or more than awsHostsMaxBytes of
// them, is reported as unavailable and logged here: it must not turn into the profiles' failure.
func (a awsProfilesBridgeAPI) hostsFor(ctx context.Context, membershipID string) (hosts []awsHostWire, unavailable bool) {
	rows, err := a.mgr.store.ListSSMHosts(ctx, membershipID)
	if err != nil {
		log.Printf("aws profiles bridge: hosts of membership %s: %v", membershipID, err)
		return nil, true
	}
	hosts = awsHostsWire(rows) // never nil: an empty list is sent as []
	if b, merr := json.Marshal(hosts); merr != nil || len(b) > awsHostsMaxBytes {
		log.Printf("aws profiles bridge: hosts of membership %s are %d bytes, over %d; not sent", membershipID, len(b), awsHostsMaxBytes)
		return nil, true
	}
	return hosts, false
}

// withoutGated drops the gated profiles, and the chains whose source is gated: such a chain
// runs on its source's role, which is what the gate protects.
func withoutGated(ps []awsProfileWire) []awsProfileWire {
	gated := map[string]bool{}
	for _, p := range ps {
		if p.ConfirmBeforeUse {
			gated[p.Name] = true
		}
	}
	out := ps[:0:0]
	for _, p := range ps {
		if p.ConfirmBeforeUse || (p.SourceProfile != "" && gated[p.SourceProfile]) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// awsProfileConflict names a profile name that two or more Settings labels sanitize to
// ("prod app" / "prod-app"), and those labels.
type awsProfileConflict struct {
	Name   string   `json:"name"`
	Labels []string `json:"labels"`
}

// awsProfilesWire maps rows to the wire list. When two labels sanitize to the same
// profile name, NEITHER is exported: keeping one would hand `--profile prod-app` to
// whichever label happens to sort first, which may be the other account. The collision
// is reported instead so the member can rename one.
func awsProfilesWire(rows []store.SSMProfile) ([]awsProfileWire, []awsProfileConflict) {
	labels := map[string][]string{}
	byID := make(map[string]store.SSMProfile, len(rows))
	for _, p := range rows {
		byID[p.ID] = p
		n := ssmProfileName(p.Label)
		labels[n] = append(labels[n], p.Label)
	}
	collided := sessionCollisions(rows)
	out := make([]awsProfileWire, 0, len(rows))
	var conflicts []awsProfileConflict
	reported := map[string]bool{}
	report := func(name string, ls []string) {
		if !reported[name] {
			reported[name] = true
			conflicts = append(conflicts, awsProfileConflict{Name: name, Labels: ls})
		}
	}
	for _, p := range rows {
		name := ssmProfileName(p.Label)
		if ls := labels[name]; len(ls) > 1 {
			report(name, ls)
			continue
		}
		// Every profile left out for an sso-session collision is reported under its own name:
		// an Agent refuses a run of a name in conflicts (checkAmbiguous), also one that predates
		// sign-ins or runs from a block an earlier sync left.
		if ls, ok := collided[p.ID]; ok {
			report(name, ls)
			continue
		}
		if ssmKindOf(p) == store.SSMKindAssumeRole {
			// A source that is gone or is not an sso profile exports nothing: the Agent could
			// not tell a typo from a chain it must refuse, so the chained profile is left out
			// rather than written with a source_profile that names something else.
			src, ok := byID[p.SourceProfileID]
			if !ok || ssmKindOf(src) != store.SSMKindSSO {
				continue
			}
			if ls, gone := collided[src.ID]; gone {
				report(name, append([]string{p.Label}, ls...))
				continue
			}
			out = append(out, awsProfileWire{
				ID: p.ID, Name: name, Label: p.Label, AccountID: p.AccountID, Region: p.Region,
				Kind: store.SSMKindAssumeRole, RoleARN: p.RoleARN, SourceProfile: ssmProfileName(src.Label),
				ExternalID: p.ExternalID, SessionName: p.SessionName, DurationSeconds: p.DurationSeconds,
				ConfirmBeforeUse: p.ConfirmUse, ModelRoute: p.ModelRoute,
			})
			continue
		}
		out = append(out, awsProfileWire{
			ID: p.ID, Name: name, Label: p.Label, StartURL: p.StartURL, SSORegion: p.SSORegion,
			AccountID: p.AccountID, RoleName: p.RoleName, Region: p.Region, ConfirmBeforeUse: p.ConfirmUse, ModelRoute: p.ModelRoute,
			SignIn: p.SignInName, SignInID: p.SignInID,
		})
	}
	return out, conflicts
}

// sessionCollisions finds the SSO profiles whose sso-session name another owner renders too
// (ADR 0125 decision 2): a sign-in named like a profile with a sign-in of its own. The store
// refuses that state, but rows an older binary wrote after a rollback can hold it. It is worked
// out over every SSO row, before any other exclusion, so a collision is never hidden by a row
// that is left out for another reason; and it holds whatever the portals, since two equal
// portals under one name would share a login nobody asked to share. Members of one sign-in
// render one name by design and are no collision. It returns, by profile id, the labels of
// every profile on that sso-session.
func sessionCollisions(rows []store.SSMProfile) map[string][]string {
	type owners struct {
		ids    map[string]bool
		labels []string
		rows   []string
	}
	bySession := map[string]*owners{}
	for _, p := range rows {
		if ssmKindOf(p) != store.SSMKindSSO {
			continue
		}
		session, owner := ssmProfileName(p.Label), "profile:"+p.ID
		if p.SignInID != "" {
			session, owner = p.SignInName, "sign-in:"+p.SignInID
		}
		o := bySession[session]
		if o == nil {
			o = &owners{ids: map[string]bool{}}
			bySession[session] = o
		}
		o.ids[owner] = true
		o.labels = append(o.labels, p.Label)
		o.rows = append(o.rows, p.ID)
	}
	out := map[string][]string{}
	for _, o := range bySession {
		if len(o.ids) < 2 {
			continue
		}
		ls := append([]string{}, o.labels...)
		sort.Strings(ls)
		for _, id := range o.rows {
			out[id] = ls
		}
	}
	return out
}
