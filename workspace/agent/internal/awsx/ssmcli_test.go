package awsx

import (
	"errors"
	"strings"
	"testing"
)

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
