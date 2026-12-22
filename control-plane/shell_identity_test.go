package main

import (
	"context"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// What a Workspace shell calls the deployment reaches a prompt that bash expands, so every row
// here is something a person can type into the brand label or the tenant.
func TestShellName(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"prod", "prod"},
		{"EU staging (2)", "EU staging (2)"},
		{"af.example.com", "af.example.com"},
		{"a$(id)b", "a(id)b"},
		{"a`id`b", "aidb"},
		{`\u\[`, "u"},
		{"x\x1b]0;y\x07\n", "x0y"},
		{"a\u009b31m", "a31m"},
		{`a"b'c!d%e`, "abcde"},
		{"prod ★", "prod"},
		{"本番", ""},
		{"社内2", ""},
		{"Ａ", ""},
		{strings.Repeat("a", 100), strings.Repeat("a", 64)},
		{"  ", ""},
	} {
		if got := shellName(c.in); got != c.want {
			t.Errorf("shellName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestShellIdentity(t *testing.T) {
	for _, c := range []struct{ label, base, deployment, url string }{
		{"prod", "https://af.example.com", "prod", "https://af.example.com"},
		{"", "https://af.example.com", "af.example.com", "https://af.example.com"},
		{"", "https://af.example.com:8443/af", "af.example.com", "https://af.example.com:8443/af"},
		// A label with nothing usable falls back to the host name.
		{"本番", "https://af.example.com", "af.example.com", "https://af.example.com"},
		{"", "https://user:pw@af.example.com", "af.example.com", ""},
		{"", "https://af.example.com/$(id)", "af.example.com", ""},
		{"", "", "", ""},
		{"prod", "", "prod", ""},
	} {
		d, u := shellIdentity(c.label, c.base)
		if d != c.deployment || u != c.url {
			t.Errorf("shellIdentity(%q, %q) = (%q, %q), want (%q, %q)", c.label, c.base, d, u, c.deployment, c.url)
		}
	}
}

// Without these in the container environment the Workspace shell is unchanged and nothing says so.
func TestWorkspaceEnvCarriesTheShellIdentity(t *testing.T) {
	st, mgr, mv := bridgeEnv(t)
	ctx := context.Background()
	mgr.dataRoot = t.TempDir()
	tn, err := st.GetTenant(ctx, mv.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	ws := store.Workspace{ID: "ws1", TenantID: mv.TenantID, MembershipID: mv.MembershipID}
	shellEnv := func() map[string]string {
		got := map[string]string{}
		for _, kv := range mgr.workspaceExtraEnv(ctx, ws) {
			name, v, _ := strings.Cut(kv, "=")
			switch name {
			case "AF_WS_TENANT", "AF_WS_DEPLOYMENT", "AF_WS_CONSOLE_URL":
				got[name] = v
			}
		}
		return got
	}
	check := func(name string, want map[string]string) {
		t.Helper()
		got := shellEnv()
		if len(got) != len(want) {
			t.Errorf("%s: env = %v, want %v", name, got, want)
			return
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %s = %q, want %q", name, k, got[k], v)
			}
		}
	}

	mgr.publicBaseURL = ""
	check("no Console URL", map[string]string{"AF_WS_TENANT": tn.Slug})

	mgr.publicBaseURL = "https://af.example.com"
	check("host name", map[string]string{"AF_WS_TENANT": tn.Slug,
		"AF_WS_DEPLOYMENT": "af.example.com", "AF_WS_CONSOLE_URL": "https://af.example.com"})

	brand, _ := buildBrand("", "prod")
	mgr.brand = newBrandResolver(brand, nil)
	check("brand label", map[string]string{"AF_WS_TENANT": tn.Slug,
		"AF_WS_DEPLOYMENT": "prod", "AF_WS_CONSOLE_URL": "https://af.example.com"})
}
