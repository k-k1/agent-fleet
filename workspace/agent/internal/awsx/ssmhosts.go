package awsx

// The member's registered SSM hosts (Settings > AWS profiles/SSM > "SSM hosts (per instance)"),
// for af-ssm. They ride the profiles bridge: the CP answers GET /internal/aws-profiles with a
// "hosts" array beside the profiles, the Agent caches both together, and a shell that arrived
// over Workspace SSH asks the Agent over the local sync socket, so hosts and profiles are always
// one consistent pull. Nothing in a host is a secret.

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// SSMHost is one host row as the CP sends it. ProfileID is the Settings row id of the profile it
// logs in with (Profile.ID).
type SSMHost struct {
	ID           string `json:"id"`
	Alias        string `json:"alias"`
	ProfileID    string `json:"profileId"`
	Region       string `json:"region,omitempty"`
	InstanceID   string `json:"instanceId"`
	DocumentName string `json:"documentName,omitempty"`
}

// decodeSSMHosts reads the bridge's opaque "hosts" value. known is false when the CP sent none
// (an older Control Plane) or something that is not a host list; a list is known even when empty.
func decodeSSMHosts(raw json.RawMessage) (hosts []SSMHost, known bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	if json.Unmarshal(raw, &hosts) != nil {
		return nil, false
	}
	return hosts, true
}

// CachedSSMHosts is the hosts of the last list the CP gave, for when it cannot be asked now.
func CachedSSMHosts() (hosts []SSMHost, known bool) {
	l, ok := bridge.Cached()
	if !ok {
		return nil, false
	}
	return decodeSSMHosts(l.Hosts)
}

// SSMTarget is a host joined with the profile it logs in with. Profile is "" when that profile
// is not among the ones Settings exported to this Agent (deleted since, or left out because two
// labels collide), and the host cannot be opened until that is fixed.
type SSMTarget struct {
	Host    SSMHost
	Profile string // the aws profile name af-aws-exec takes
	Label   string // the profile's Settings label
	Region  string // what the Console's SSM session uses: the host's, else the profile's, else its SSO region
	Account string // the profile's AWS account, which af-ssm pins the run to
}

// SSMTargets joins hosts with the Settings profiles by profile id and orders them by alias, then
// profile name, then id.
func SSMTargets(hosts []SSMHost, settings map[string]Profile) []SSMTarget {
	byID := make(map[string]Profile, len(settings))
	for _, p := range settings {
		if p.ID != "" {
			byID[p.ID] = p
		}
	}
	out := make([]SSMTarget, 0, len(hosts))
	for _, h := range hosts {
		t := SSMTarget{Host: h, Region: h.Region}
		if p, ok := byID[h.ProfileID]; ok {
			t.Profile, t.Label, t.Account = p.Name, p.Label, p.AccountID
			if t.Region == "" {
				t.Region = profileRegionFor(p, settings)
			}
		}
		out = append(out, t)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Host.Alias != b.Host.Alias {
			return a.Host.Alias < b.Host.Alias
		}
		if a.Profile != b.Profile {
			return a.Profile < b.Profile
		}
		return a.Host.ID < b.Host.ID
	})
	return out
}

// profileRegionFor is the region the Console's SSM session runs a profile in: its own, else its
// SSO region; a chained profile, which has no portal, takes its source's.
func profileRegionFor(p Profile, settings map[string]Profile) string {
	if p.Region != "" {
		return p.Region
	}
	if p.SSORegion != "" {
		return p.SSORegion
	}
	if p.Chained() {
		if src, ok := settings[p.SourceProfile]; ok {
			if src.Region != "" {
				return src.Region
			}
			return src.SSORegion
		}
	}
	return ""
}

// SSMPick is what PickSSMHost found.
type SSMPick struct {
	Target SSMTarget
	// Candidates are the hosts to show when there is no single answer: the near misses of an
	// unknown alias (all hosts when none is near), or the hosts an ambiguous alias names.
	Candidates []SSMTarget
	Ambiguous  bool
}

// PickSSMHost finds the host for alias, comparing it whole and ignoring case the way the
// Console tells two hosts of one alias apart. profile, when set, narrows the match to the host
// of that profile name or Settings label. ok is false for no host or several; Candidates then
// says which.
func PickSSMHost(targets []SSMTarget, alias, profile string) (SSMPick, bool) {
	want := strings.TrimSpace(alias)
	var hit []SSMTarget
	for _, t := range targets {
		// The Console's own comparison (strings.EqualFold on trimmed aliases), not a lower-casing
		// of both: they disagree for letters with several cases (a final and a medial sigma).
		if !strings.EqualFold(strings.TrimSpace(t.Host.Alias), want) {
			continue
		}
		if profile != "" && t.Profile != profile && t.Label != profile {
			continue
		}
		hit = append(hit, t)
	}
	switch len(hit) {
	case 1:
		return SSMPick{Target: hit[0]}, true
	case 0:
		var near []SSMTarget
		for _, t := range targets {
			a, w := strings.ToLower(t.Host.Alias), strings.ToLower(want)
			if w != "" && (strings.Contains(a, w) || strings.Contains(w, a)) {
				near = append(near, t)
			}
		}
		if len(near) == 0 {
			near = targets
		}
		return SSMPick{Candidates: near}, false
	default:
		return SSMPick{Candidates: hit, Ambiguous: true}, false
	}
}

// A host row is member-entered text that becomes arguments of the aws CLI; it is checked before
// it goes there. The target and document are what the CLI accepts (instance and managed-instance
// ids, document names and ARNs); a value starting with "-" would read as an option, and the
// arguments are passed in the "--name=value" form besides.
var ssmArgRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]*$`)

// A region is lower-case ASCII words and a number ("eusc-de-east-1" has a four-letter first word,
// "us-gov-west-1" three words); nothing else reaches the aws CLI.
var ssmRegionRe = regexp.MustCompile(`^[a-z]{2,}(-[a-z]+)+-[0-9]+$`)

// SSMStartArgs is the aws CLI command af-aws-exec runs for t: the same start-session the
// Console's SSM session execs, with the host's run-as document when it has one. An error says
// which part of the host row is not usable.
func SSMStartArgs(t SSMTarget) ([]string, error) {
	if !ssmArgRe.MatchString(t.Host.InstanceID) {
		return nil, fmt.Errorf("the instance id of host %q is not one the AWS CLI accepts; fix it in Settings", PrintableText(t.Host.Alias))
	}
	args := []string{"aws", "ssm", "start-session", "--target=" + t.Host.InstanceID}
	if d := t.Host.DocumentName; d != "" {
		if !ssmArgRe.MatchString(d) {
			return nil, fmt.Errorf("the document name of host %q is not one the AWS CLI accepts; fix it in Settings", PrintableText(t.Host.Alias))
		}
		args = append(args, "--document-name="+d)
	}
	return args, nil
}

// SSMRegionOK reports whether region is a plausible AWS region name; "" is not.
func SSMRegionOK(region string) bool { return ssmRegionRe.MatchString(region) }

// PrintableText makes member-entered text safe to print on a terminal: control characters,
// including the escape that starts a terminal sequence, become "?".
func PrintableText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return '?'
		}
		return r
	}, s)
}
