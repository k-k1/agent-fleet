package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func awsProfilesCall(mgr *manager, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/internal/aws-profiles", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	newAWSProfilesBridgeAPI(mgr).list(w, r)
	return w
}

func seedSSMProfile(t *testing.T, st *store.SQL, membershipID, label string) {
	t.Helper()
	err := st.CreateSSMProfile(context.Background(), store.SSMProfile{
		ID: store.NewID(), MembershipID: membershipID, Label: label,
		StartURL: "https://example.awsapps.com/start", SSORegion: "ap-northeast-1",
		AccountID: "123456789012", RoleName: "Dev", Region: "us-west-2", CreatedAt: store.NowTS(),
	})
	if err != nil {
		t.Fatalf("seed profile: %v", err)
	}
}

// The member receives their own profiles under the same names an SSM session uses. Two
// labels that sanitize to one name are both left out and reported: exporting either would
// let `--profile prod-app` mean whichever sorted first.
func TestAWSProfilesBridgeListsOwnProfilesWithSessionNames(t *testing.T) {
	st, mgr, mv := bridgeEnv(t)
	seedSSMProfile(t, st, mv.MembershipID, "prod app")
	seedSSMProfile(t, st, mv.MembershipID, "prod-app")
	seedSSMProfile(t, st, mv.MembershipID, "sandbox")

	tok := mintAWSProfilesToken(awsProfilesSignKey(mgr.tokenSignMaster()), mv.MembershipID)
	w := awsProfilesCall(mgr, tok)
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Profiles  []awsProfileWire     `json:"profiles"`
		Conflicts []awsProfileConflict `json:"conflicts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var names []string
	for _, p := range got.Profiles {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "sandbox" {
		t.Fatalf("names = %v, want [sandbox]", names)
	}
	if len(got.Conflicts) != 1 || got.Conflicts[0].Name != "prod-app" || strings.Join(got.Conflicts[0].Labels, "|") != "prod app|prod-app" {
		t.Fatalf("conflicts = %+v", got.Conflicts)
	}
	p := got.Profiles[0]
	if p.StartURL == "" || p.SSORegion != "ap-northeast-1" || p.AccountID != "123456789012" || p.RoleName != "Dev" || p.Region != "us-west-2" {
		t.Fatalf("profile fields not carried: %+v", p)
	}
}

func awsProfilesCallHosts(mgr *manager, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/internal/aws-profiles", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set(awsHostsHeader, "1")
	w := httptest.NewRecorder()
	newAWSProfilesBridgeAPI(mgr).list(w, r)
	return w
}

// failingHosts is a store whose host list fails.
type failingHosts struct{ store.Store }

func (failingHosts) ListSSMHosts(context.Context, string) ([]store.SSMHost, error) {
	return nil, errors.New("hosts table is down")
}

// The answer carries the member's SSM hosts for af-ssm, to an Agent that asks: only the caller's
// own, by profile id, in a stable order, and the key is there (empty) for a member with none, so
// an Agent can tell "no hosts" from an older Control Plane's answer without the key.
func TestAWSProfilesBridgeCarriesTheMembersHosts(t *testing.T) {
	ctx := context.Background()
	st, mgr, mv := bridgeEnv(t)
	tok := mintAWSProfilesToken(awsProfilesSignKey(mgr.tokenSignMaster()), mv.MembershipID)

	w := awsProfilesCallHosts(mgr, tok)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"hosts":[]`) {
		t.Fatalf("a member without hosts: %d %s", w.Code, w.Body.String())
	}

	seedSSMProfile(t, st, mv.MembershipID, "sandbox")
	profs, err := st.ListSSMProfiles(ctx, mv.MembershipID)
	if err != nil || len(profs) != 1 {
		t.Fatalf("profiles: %v %v", profs, err)
	}
	for _, h := range []store.SSMHost{
		{ID: "h2", MembershipID: mv.MembershipID, Alias: "web", ProfileID: profs[0].ID, InstanceID: "i-0123456789abcdef0", Region: "eu-west-1", DocumentName: "AF-RunAs"},
		{ID: "h1", MembershipID: mv.MembershipID, Alias: "db", ProfileID: profs[0].ID, InstanceID: "i-0123456789abcdef1"},
	} {
		h.CreatedAt = store.NowTS()
		if err := st.CreateSSMHost(ctx, h); err != nil {
			t.Fatalf("seed host: %v", err)
		}
	}
	other, _ := st.UpsertIdentity(ctx, "other@sub.co.jp", "other-sub-co-jp", "")
	om, err := st.EnsureMembership(ctx, other.ID, mv.TenantID, "member")
	if err != nil {
		t.Fatal(err)
	}
	seedSSMProfile(t, st, om.ID, "theirs")
	theirs, _ := st.ListSSMProfiles(ctx, om.ID)
	if err := st.CreateSSMHost(ctx, store.SSMHost{ID: "h3", MembershipID: om.ID, Alias: "intruder", ProfileID: theirs[0].ID,
		InstanceID: "i-0123456789abcdef2", CreatedAt: store.NowTS()}); err != nil {
		t.Fatal(err)
	}

	w = awsProfilesCallHosts(mgr, tok)
	var got awsProfilesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v (%s)", err, w.Body.String())
	}
	if got.Hosts == nil || len(*got.Hosts) != 2 || (*got.Hosts)[0].Alias != "db" || (*got.Hosts)[1].Alias != "web" {
		t.Fatalf("hosts = %+v", got.Hosts)
	}
	web := (*got.Hosts)[1]
	if web.ProfileID != profs[0].ID || web.InstanceID != "i-0123456789abcdef0" || web.Region != "eu-west-1" || web.DocumentName != "AF-RunAs" || got.Profiles[0].ID != web.ProfileID {
		t.Fatalf("web = %+v (profile %q)", web, got.Profiles[0].ID)
	}
	if strings.Contains(w.Body.String(), "intruder") {
		t.Fatalf("another member's host is in the answer: %s", w.Body.String())
	}

	// An Agent that does not ask for them gets the answer it always had, however many there are.
	w = awsProfilesCall(mgr, tok)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "hosts") || strings.Contains(w.Body.String(), "i-0123456789abcdef0") {
		t.Fatalf("an Agent that did not ask: %d %s", w.Code, w.Body.String())
	}
}

// The hosts never cost the profiles: a failing host read, or more hosts than fit, is reported as
// unavailable beside a complete profile list.
func TestAWSProfilesBridgeKeepsTheProfilesWhenTheHostsFail(t *testing.T) {
	ctx := context.Background()
	st, mgr, mv := bridgeEnv(t)
	seedSSMProfile(t, st, mv.MembershipID, "sandbox")
	profs, _ := st.ListSSMProfiles(ctx, mv.MembershipID)
	tok := mintAWSProfilesToken(awsProfilesSignKey(mgr.tokenSignMaster()), mv.MembershipID)

	check := func(name string) {
		t.Helper()
		w := awsProfilesCallHosts(mgr, tok)
		var got awsProfilesResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if len(got.Profiles) != 1 || got.Profiles[0].Name != "sandbox" || !got.HostsUnavailable || got.Hosts != nil || strings.Contains(w.Body.String(), `"hosts"`) {
			t.Fatalf("%s: %s", name, w.Body.String())
		}
	}

	big := strings.Repeat("a", 1000)
	for i := 0; i < 300; i++ {
		if err := st.CreateSSMHost(ctx, store.SSMHost{ID: store.NewID(), MembershipID: mv.MembershipID, Alias: big + string(rune('a'+i%26)) + store.NewID(),
			ProfileID: profs[0].ID, InstanceID: "i-0123456789abcdef0", CreatedAt: store.NowTS()}); err != nil {
			t.Fatal(err)
		}
	}
	check("too many bytes")

	mgr.store = failingHosts{mgr.store}
	check("a failing host read")
}

// The Agent reads 1 MiB of the whole answer. Hosts that fit alone but not beside the profiles
// are left out, the profiles with them intact: a cut answer would fail the profiles too.
func TestAWSProfilesBridgeLeavesTheHostsOutWhenTheWholeAnswerWouldNotFit(t *testing.T) {
	ctx := context.Background()
	st, mgr, mv := bridgeEnv(t)
	seedSSMProfile(t, st, mv.MembershipID, "sandbox")
	profs, _ := st.ListSSMProfiles(ctx, mv.MembershipID)
	for _, a := range []string{"web", "db"} {
		if err := st.CreateSSMHost(ctx, store.SSMHost{ID: store.NewID(), MembershipID: mv.MembershipID, Alias: a, ProfileID: profs[0].ID,
			InstanceID: "i-0123456789abcdef0", CreatedAt: store.NowTS()}); err != nil {
			t.Fatal(err)
		}
	}
	tok := mintAWSProfilesToken(awsProfilesSignKey(mgr.tokenSignMaster()), mv.MembershipID)
	full := awsProfilesCallHosts(mgr, tok)
	if !strings.Contains(full.Body.String(), `"alias":"web"`) {
		t.Fatalf("with room, the hosts are sent: %s", full.Body.String())
	}
	withoutHosts := awsProfilesCall(mgr, tok).Body.Len()

	old := awsAnswerBudget
	awsAnswerBudget = withoutHosts + 20 // the profiles fit, the hosts beside them do not
	t.Cleanup(func() { awsAnswerBudget = old })
	w := awsProfilesCallHosts(mgr, tok)
	var got awsProfilesResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Profiles) != 1 || got.Profiles[0].Name != "sandbox" || !got.HostsUnavailable || got.Hosts != nil || strings.Contains(w.Body.String(), "web") {
		t.Fatalf("answer = %s", w.Body.String())
	}

	// With the profiles alone one flag short of what an Agent reads, the flag is left out too: the
	// answer is exactly the profiles', as for an Agent that never asked.
	oldMax := awsAnswerHardMax
	awsAnswerHardMax = withoutHosts + 5
	t.Cleanup(func() { awsAnswerHardMax = oldMax })
	w = awsProfilesCallHosts(mgr, tok)
	if w.Body.Len() > awsAnswerHardMax || strings.Contains(w.Body.String(), "hosts") || !strings.Contains(w.Body.String(), `"name":"sandbox"`) {
		t.Fatalf("answer at the limit = %d bytes (%d max): %s", w.Body.Len(), awsAnswerHardMax, w.Body.String())
	}
}

// A forged or foreign-prefixed token is refused outright.
func TestAWSProfilesBridgeRefusesBadTokens(t *testing.T) {
	st, mgr, mv := bridgeEnv(t)
	seedSSMProfile(t, st, mv.MembershipID, "mine")

	for name, tok := range map[string]string{
		"missing":      "",
		"forged tag":   mintAWSProfilesToken([]byte("wrong-key"), mv.MembershipID),
		"other bridge": mintDocsToken(docsSignKey(mgr.tokenSignMaster()), mv.MembershipID),
		"unknown":      mintAWSProfilesToken(awsProfilesSignKey(mgr.tokenSignMaster()), "no-such-membership"),
	} {
		if w := awsProfilesCall(mgr, tok); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: code = %d, want 401", name, w.Code)
		}
	}
}

// Another member's token reads that member's list and never this one's, and a
// deactivated membership stops receiving anything on its next pull.
func TestAWSProfilesBridgeIsScopedToTheLiveMembership(t *testing.T) {
	ctx := context.Background()
	st, mgr, mv := bridgeEnv(t)
	seedSSMProfile(t, st, mv.MembershipID, "mine")
	other, _ := st.UpsertIdentity(ctx, "other@sub.co.jp", "other-sub-co-jp", "")
	om, err := st.EnsureMembership(ctx, other.ID, mv.TenantID, "member")
	if err != nil {
		t.Fatalf("membership: %v", err)
	}
	seedSSMProfile(t, st, om.ID, "theirs")

	key := awsProfilesSignKey(mgr.tokenSignMaster())
	w := awsProfilesCall(mgr, mintAWSProfilesToken(key, om.ID))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"mine"`) || !strings.Contains(w.Body.String(), `"theirs"`) {
		t.Fatalf("other member's pull: %d %s", w.Code, w.Body.String())
	}

	if err := st.SetMembershipStatus(ctx, mv.MembershipID, "inactive"); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	if w := awsProfilesCall(mgr, mintAWSProfilesToken(key, mv.MembershipID)); w.Code != http.StatusUnauthorized {
		t.Fatalf("deactivated membership: code = %d, want 401 (%s)", w.Code, w.Body.String())
	}
}

// The bridge fails silently if the token never reaches the container: the agent just
// sees "bridge off" and exports nothing. Pin the injection next to the other bridges.
func TestWorkspaceEnvCarriesTheAWSProfilesBridgeToken(t *testing.T) {
	_, mgr, mv := bridgeEnv(t)
	mgr.dataRoot = t.TempDir()
	mgr.publicBaseURL = "https://af.example"

	ws := store.Workspace{ID: "ws1", TenantID: mv.TenantID, MembershipID: mv.MembershipID}
	var token string
	for _, kv := range mgr.workspaceExtraEnv(context.Background(), ws) {
		if v, ok := strings.CutPrefix(kv, "AF_AWS_PROFILES_TOKEN="); ok {
			token = v
		}
	}
	mid, ok := verifyAWSProfilesToken(awsProfilesSignKey(mgr.tokenSignMaster()), token)
	if !ok || mid != mv.MembershipID {
		t.Fatalf("injected token %q does not verify to this membership: (%q,%v)", token, mid, ok)
	}
}

// The Settings list carries the name the bridge exports each row under, and flags the
// rows the bridge leaves out because their labels collide: the row's "Log in" (#1028)
// sends that name, so the two must agree.
func TestSettingsProfileListNamesMatchTheBridge(t *testing.T) {
	rows := []store.SSMProfile{{ID: "a", Label: "prod app"}, {ID: "b", Label: "prod-app"}, {ID: "c", Label: "dev (JP)"}}
	exported, _ := awsProfilesWire(rows)
	byName := map[string]bool{}
	for _, p := range exported {
		byName[p.Name] = true
	}
	got := profileListWire(rows)
	if len(got) != len(rows) {
		t.Fatalf("list = %+v", got)
	}
	for _, p := range got {
		if p.NameCollides == byName[p.Name] {
			t.Errorf("%q: name %q, nameCollides %t, but exported by the bridge is %t", p.Label, p.Name, p.NameCollides, byName[p.Name])
		}
	}
	if got[2].Name != "dev-JP-" {
		t.Errorf("name = %q", got[2].Name)
	}
}

// The Agent's opt-in for the workload AWS identity is a deployment setting, and on ECS
// nothing but workspaceExtraEnv reaches the container: without this the switch is inert.
func TestWorkspaceEnvCarriesTheWorkloadAWSOptIn(t *testing.T) {
	_, mgr, mv := bridgeEnv(t)
	ws := store.Workspace{ID: "ws1", TenantID: mv.TenantID, MembershipID: mv.MembershipID}
	has := func() bool {
		for _, kv := range mgr.workspaceExtraEnv(context.Background(), ws) {
			if kv == "AF_WS_WORKLOAD_AWS=1" {
				return true
			}
		}
		return false
	}
	t.Setenv("AF_WS_WORKLOAD_AWS", "")
	if has() {
		t.Error("opt-in injected while the CP has it off")
	}
	t.Setenv("AF_WS_WORKLOAD_AWS", "1")
	if !has() {
		t.Error("AF_WS_WORKLOAD_AWS=1 on the CP does not reach the workspace")
	}
}

// The member's bedrock routes have no gate on the Agent any more (ADR 0128 decision 14 passed),
// so a workspace start carries no acceptance switch: an AF_WS_*_BEDROCK_ROUTE left in a Control
// Plane's environment from the acceptance run adds nothing to the workspace.
func TestWorkspaceEnvCarriesNoBedrockAcceptanceSwitch(t *testing.T) {
	_, mgr, mv := bridgeEnv(t)
	ws := store.Workspace{ID: "ws1", TenantID: mv.TenantID, MembershipID: mv.MembershipID}
	t.Setenv("AF_WS_CLAUDE_BEDROCK_ROUTE", "1")
	t.Setenv("AF_WS_OPENCODE_BEDROCK_ROUTE", "1")
	for _, kv := range mgr.workspaceExtraEnv(context.Background(), ws) {
		if strings.Contains(kv, "BEDROCK_ROUTE") {
			t.Errorf("workspace env carries %q", kv)
		}
	}
}

// The deployment's opt-out of unsetting claude's telemetry gate variables is read by the Agent
// from AF_CLAUDE_KEEP_TELEMETRY_GATES, and on ECS only workspaceExtraEnv reaches the container.
// Only the exact value "1" counts, on the CP side as on the Agent's.
func TestWorkspaceEnvCarriesTheClaudeTelemetryGateOptOut(t *testing.T) {
	_, mgr, mv := bridgeEnv(t)
	ws := store.Workspace{ID: "ws1", TenantID: mv.TenantID, MembershipID: mv.MembershipID}
	has := func() bool {
		for _, kv := range mgr.workspaceExtraEnv(context.Background(), ws) {
			if kv == "AF_CLAUDE_KEEP_TELEMETRY_GATES=1" {
				return true
			}
		}
		return false
	}
	for _, off := range []string{"", "0", "true"} {
		t.Setenv("AF_WS_CLAUDE_KEEP_TELEMETRY_GATES", off)
		if has() {
			t.Errorf("opt-out injected for %q", off)
		}
	}
	t.Setenv("AF_WS_CLAUDE_KEEP_TELEMETRY_GATES", "1")
	if !has() {
		t.Error("AF_WS_CLAUDE_KEEP_TELEMETRY_GATES=1 on the CP does not reach the workspace")
	}
}
