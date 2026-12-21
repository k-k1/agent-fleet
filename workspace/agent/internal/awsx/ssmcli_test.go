package awsx

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudbridge"
)

func cacheList(p Profile, hosts []SSMHost) cloudbridge.List[Profile] {
	raw, _ := json.Marshal(hosts)
	return cloudbridge.List[Profile]{Profiles: []Profile{p}, Hosts: raw, Versioned: true}
}

func TestParseSSMArgs(t *testing.T) {
	for name, tc := range map[string]struct {
		in   []string
		want ssmArgs
	}{
		"alias":              {[]string{"web"}, ssmArgs{operands: []string{"web"}}},
		"list flag":          {[]string{"--list"}, ssmArgs{list: true}},
		"alias called list":  {[]string{"list"}, ssmArgs{operands: []string{"list"}}},
		"profile and login":  {[]string{"--profile", "prod", "--no-login", "web"}, ssmArgs{profile: "prod", login: "--no-login", operands: []string{"web"}}},
		"profile=":           {[]string{"--profile=prod", "web"}, ssmArgs{profile: "prod", operands: []string{"web"}}},
		"alias after dashes": {[]string{"--", "--odd"}, ssmArgs{operands: []string{"--odd"}}},
	} {
		t.Run(name, func(t *testing.T) {
			got := parseSSMArgs(ssmCmd(SSMDeps{Version: func() string { return "test" }}), tc.in)
			if got.list != tc.want.list || got.profile != tc.want.profile || got.login != tc.want.login || strings.Join(got.operands, "|") != strings.Join(tc.want.operands, "|") {
				t.Fatalf("parse(%q) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}

func TestViewSSM(t *testing.T) {
	hosts := []SSMHost{{Alias: "web", InstanceID: "i-0123456789abcdef0"}}
	for name, tc := range map[string]struct {
		pulled  SSMPulled
		problem string
		notice  bool
		n       int
	}{
		"fresh":               {SSMPulled{Res: SyncResult{Fetched: true, SSMHosts: hosts, SSMHostsKnown: true}}, "", false, 1},
		"fresh and empty":     {SSMPulled{Res: SyncResult{Fetched: true, SSMHostsKnown: true}}, "", false, 0},
		"older control plane": {SSMPulled{Res: SyncResult{Fetched: true}}, "does not send SSM hosts yet", false, 0},
		"no bridge":           {SSMPulled{Err: ErrBridgeOff}, "does not export Settings profiles", false, 0},
		"offline, last copy":  {SSMPulled{Err: errors.New("down"), Res: SyncResult{FromCache: true, SSMHosts: hosts, SSMHostsKnown: true}}, "", true, 1},
		"offline, no copy":    {SSMPulled{Err: errors.New("down")}, "there is no earlier copy", false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			v := viewSSM(tc.pulled)
			if (tc.problem == "") != (v.problem == "") || !strings.Contains(v.problem, tc.problem) || (v.notice != "") != tc.notice || len(v.hosts) != tc.n {
				t.Fatalf("view = %+v", v)
			}
		})
	}
}

func TestSafeSyncError(t *testing.T) {
	leaky := errors.New(`Get "http://203.0.113.9:8080/internal/aws-profiles": dial tcp 203.0.113.9:8080: connect: connection refused`)
	for name, err := range map[string]error{"net": leaky, "api": errors.New("CP AWS profiles API error (500): internal host db.example.com"),
		"apply": errors.New("could not save the Settings cache (open /home/dev/.local/state/x: denied); ~/.aws/config was left as it is")} {
		got := SafeSyncError(err)
		if got == nil || strings.Contains(got.Error(), "203.0.113") || strings.Contains(got.Error(), "example.com") || strings.Contains(got.Error(), "/home") {
			t.Errorf("%s: %v", name, got)
		}
	}
	for _, keep := range []error{nil, ErrBridgeOff, ErrAgentNoAnswer, errors.New(agentSyncFailed)} {
		if got := SafeSyncError(keep); got != keep && (got == nil || got.Error() != keep.Error()) {
			t.Errorf("%v became %v", keep, got)
		}
	}
}

// When the pull failed before it had a list, the last copy of the hosts and of the profiles were
// read separately: --list may show them, but a host is not opened from that mix.
func TestViewSSMFromTwoReadsIsListOnly(t *testing.T) {
	localSyncRig(t) // a bridge and an empty home
	p := prof("prod")
	p.ID = "p1"
	if err := bridge.SaveCache(cacheList(p, []SSMHost{{ID: "h1", Alias: "web", ProfileID: "p1", InstanceID: "i-0123456789abcdef0"}})); err != nil {
		t.Fatal(err)
	}
	v := viewSSM(SSMPulled{Err: errors.New("lock busy")}) // no Fetched, no FromCache
	if v.problem != "" || !v.listOnly || len(v.hosts) != 1 || v.notice == "" {
		t.Fatalf("view = %+v", v)
	}
	if strings.Contains(v.notice, "lock busy") {
		t.Errorf("the notice carries the raw error: %q", v.notice)
	}
	v = viewSSM(SSMPulled{Err: errors.New("down"), Res: SyncResult{FromCache: true, SSMHostsKnown: true, SSMHosts: v.hosts}})
	if v.listOnly {
		t.Errorf("a pull that chose its list once is not list-only: %+v", v)
	}
	if v = viewSSM(SSMPulled{Res: SyncResult{Fetched: true, SSMHostsUnavailable: true}}); !strings.Contains(v.problem, "could not read your SSM hosts") {
		t.Errorf("unavailable: %+v", v)
	}
}
