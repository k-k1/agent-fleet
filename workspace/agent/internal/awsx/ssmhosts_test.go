package awsx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func hostsProfiles() map[string]Profile {
	prod := prof("prod")
	prod.ID, prod.Label = "p1", "Prod"
	noRegion := prof("noregion")
	noRegion.ID, noRegion.Region = "p2", ""
	chain := Profile{ID: "p3", Name: "deploy", Label: "deploy", Kind: KindAssumeRole, SourceProfile: "noregion", RoleARN: "arn:aws:iam::111111111111:role/Deploy"}
	return map[string]Profile{"prod": prod, "noregion": noRegion, "deploy": chain}
}

func TestDecodeSSMHosts(t *testing.T) {
	for name, tc := range map[string]struct {
		in    string
		n     int
		known bool
	}{
		"absent":  {"", 0, false},
		"null":    {"null", 0, false},
		"junk":    {`{"a":1}`, 0, false},
		"empty":   {"[]", 0, true},
		"one":     {`[{"alias":"web","profileId":"p1","instanceId":"i-0123456789abcdef0"}]`, 1, true},
		"unknown": {`[{"alias":"web","futureKey":1}]`, 1, true},
	} {
		t.Run(name, func(t *testing.T) {
			h, known := decodeSSMHosts(json.RawMessage(tc.in))
			if known != tc.known || len(h) != tc.n {
				t.Fatalf("decode(%q) = %v, %v", tc.in, h, known)
			}
		})
	}
}

// The host's own region, else the profile's, else the SSO region, else (for a chain) the
// source's: what the Console's SSM session runs in.
func TestSSMTargetsJoinByProfileIDAndPickTheRegion(t *testing.T) {
	hosts := []SSMHost{
		{ID: "h3", Alias: "web", ProfileID: "p1", InstanceID: "i-0123456789abcdef0"},
		{ID: "h1", Alias: "db", ProfileID: "p1", InstanceID: "i-0123456789abcdef1", Region: "eu-west-1"},
		{ID: "h2", Alias: "edge", ProfileID: "p2", InstanceID: "i-0123456789abcdef2"},
		{ID: "h4", Alias: "chained", ProfileID: "p3", InstanceID: "i-0123456789abcdef3"},
		{ID: "h5", Alias: "ghost", ProfileID: "gone", InstanceID: "i-0123456789abcdef4"},
		{ID: "h6", Alias: "web", ProfileID: "p2", InstanceID: "i-0123456789abcdef5"},
	}
	got := SSMTargets(hosts, hostsProfiles())
	var order []string
	byAlias := map[string]SSMTarget{}
	for _, tg := range got {
		order = append(order, tg.Host.Alias+"/"+tg.Profile)
		byAlias[tg.Host.Alias+"/"+tg.Host.ID] = tg
	}
	if want := "chained/deploy,db/prod,edge/noregion,ghost/,web/noregion,web/prod"; strings.Join(order, ",") != want {
		t.Fatalf("order = %s, want %s", strings.Join(order, ","), want)
	}
	for key, want := range map[string]string{"web/h3": "us-west-2", "db/h1": "eu-west-1", "edge/h2": "ap-northeast-1", "chained/h4": "ap-northeast-1", "ghost/h5": ""} {
		if byAlias[key].Region != want {
			t.Errorf("%s region = %q, want %q", key, byAlias[key].Region, want)
		}
	}
	if byAlias["ghost/h5"].Profile != "" || byAlias["web/h3"].Label != "Prod" {
		t.Errorf("join: %+v / %+v", byAlias["ghost/h5"], byAlias["web/h3"])
	}
}

func TestPickSSMHost(t *testing.T) {
	targets := SSMTargets([]SSMHost{
		{ID: "1", Alias: "web", ProfileID: "p1"}, {ID: "2", Alias: "Web", ProfileID: "p2"},
		{ID: "3", Alias: "db", ProfileID: "p1"}, {ID: "4", Alias: "list", ProfileID: "p1"},
		{ID: "5", Alias: "batch-db", ProfileID: "p1"},
		{ID: "6", Alias: "aσ", ProfileID: "p1"}, {ID: "7", Alias: "aς", ProfileID: "p2"},
	}, hostsProfiles())
	cases := map[string]struct {
		alias, profile string
		ok, ambiguous  bool
		id             string
		candidates     int
	}{
		"exact":                     {"db", "", true, false, "3", 0},
		"ignoring case":             {" DB ", "", true, false, "3", 0},
		"a host called list":        {"list", "", true, false, "4", 0},
		"same alias, two profiles":  {"web", "", false, true, "", 2},
		"narrowed by profile name":  {"web", "prod", true, false, "1", 0},
		"narrowed by profile label": {"web", "Prod", true, false, "1", 0},
		"narrowed to nothing":       {"web", "other", false, false, "", 2}, // the two hosts called web
		"unknown, near ones":        {"d", "", false, false, "", 2},        // db, batch-db
		"unknown, none near":        {"zzz", "", false, false, "", 7},
		"empty":                     {"", "", false, false, "", 7},
		"the Console's folding":     {"aσ", "", false, true, "", 2}, // σ and ς fold together, as for strings.EqualFold
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			pick, ok := PickSSMHost(targets, tc.alias, tc.profile)
			if ok != tc.ok || pick.Ambiguous != tc.ambiguous || (ok && pick.Target.Host.ID != tc.id) || len(pick.Candidates) != tc.candidates {
				t.Fatalf("pick = %+v ok=%v", pick, ok)
			}
		})
	}
}

// The host row becomes arguments of the aws CLI: only what it accepts goes there, and the
// "--name=value" form means a value is never read as an option.
func TestSSMStartArgs(t *testing.T) {
	good := SSMTarget{Host: SSMHost{Alias: "web", InstanceID: "i-0123456789abcdef0", DocumentName: "arn:aws:ssm:eu-west-1:111111111111:document/AF-RunAs"}}
	args, err := SSMStartArgs(good)
	if err != nil || strings.Join(args, " ") != "aws ssm start-session --target=i-0123456789abcdef0 --document-name=arn:aws:ssm:eu-west-1:111111111111:document/AF-RunAs" {
		t.Fatalf("args = %q, %v", args, err)
	}
	if args, err := SSMStartArgs(SSMTarget{Host: SSMHost{Alias: "a", InstanceID: "mi-0123456789abcdef0"}}); err != nil || len(args) != 4 {
		t.Fatalf("managed instance, no document: %q, %v", args, err)
	}
	for name, h := range map[string]SSMHost{
		"empty target":       {Alias: "a"},
		"option as target":   {Alias: "a", InstanceID: "--profile"},
		"space in target":    {Alias: "a", InstanceID: "i-1 --profile x"},
		"newline in target":  {Alias: "a", InstanceID: "i-1\n"},
		"option as document": {Alias: "a", InstanceID: "i-1", DocumentName: "--target"},
		"shell in document":  {Alias: "a", InstanceID: "i-1", DocumentName: "x;rm"},
	} {
		if args, err := SSMStartArgs(SSMTarget{Host: h}); err == nil {
			t.Errorf("%s: accepted %q", name, args)
		}
	}
	for region, want := range map[string]bool{"us-west-2": true, "ap-northeast-1": true, "us-gov-west-1": true, "": false, "--x": false, "us west": false, "eu-west-1\n": false, "eusc-de-east-1": true, "cn-north-1": true, "us-iso-east-1": true, "e": false, "eu-west": false} {
		if SSMRegionOK(region) != want {
			t.Errorf("SSMRegionOK(%q) = %v", region, !want)
		}
	}
	if got := PrintableText("a\x1b[2Jb\u202ec\u0085"); got != "a?[2Jb?c?" {
		t.Errorf("PrintableText = %q", got)
	}
}

// One sync reads the hosts with the profiles: the CP's list, the cached one when the CP is down,
// none for an older CP, and a CP that does not send them is not mistaken for a member without.
func TestSyncCarriesTheHosts(t *testing.T) {
	var body map[string]any
	up := true
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		w.Header().Set(profilesVersionHeader, profilesVersion)
		json.NewEncoder(w).Encode(body)
	}))
	defer cp.Close()
	localSyncRig(t)
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	p := prof("prod")
	p.ID = "p1"
	hosts := []SSMHost{{ID: "h1", Alias: "web", ProfileID: "p1", InstanceID: "i-0123456789abcdef0"}}

	body = map[string]any{"profiles": []Profile{p}, "hosts": hosts}
	res, err := Sync()
	if err != nil || !res.SSMHostsKnown || len(res.SSMHosts) != 1 || res.SSMHosts[0].Alias != "web" {
		t.Fatalf("online: %+v, %v", res, err)
	}
	up = false
	res, err = Sync()
	if err == nil || !res.FromCache || !res.SSMHostsKnown || len(res.SSMHosts) != 1 {
		t.Fatalf("offline: %+v, %v", res, err)
	}
	if h, known := CachedSSMHosts(); !known || len(h) != 1 {
		t.Fatalf("CachedSSMHosts = %v, %v", h, known)
	}

	up, body = true, map[string]any{"profiles": []Profile{p}}
	res, err = Sync()
	if err != nil || res.SSMHostsKnown || len(res.SSMHosts) != 0 {
		t.Fatalf("a CP without hosts: %+v, %v", res, err)
	}
	body = map[string]any{"profiles": []Profile{p}, "hosts": []SSMHost{}}
	if res, err = Sync(); err != nil || !res.SSMHostsKnown || len(res.SSMHosts) != 0 {
		t.Fatalf("a member without hosts: %+v, %v", res, err)
	}
}
