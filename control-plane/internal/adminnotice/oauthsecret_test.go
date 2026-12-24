package adminnotice

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestOAuthSecretNoticeByDay(t *testing.T) {
	const on = "2027-06-30"
	for _, c := range []struct{ now, notice, state string }{
		{"2027-05-30T23:59:59Z", "", ""},
		{"2027-05-31T00:00:00Z", "30d", "soon"},
		{"2027-06-22T23:59:59Z", "30d", "soon"},
		{"2027-06-23T00:00:00Z", "7d", "soon"},
		{"2027-06-30T23:00:00Z", "7d", "soon"},
		// Still June 30 west of UTC.
		{"2027-07-01T11:59:59Z", "7d", "soon"},
		{"2027-07-01T12:00:00Z", "expired", "expired"},
		{"2029-01-01T00:00:00Z", "expired", "expired"},
	} {
		now, err := time.Parse(time.RFC3339, c.now)
		if err != nil {
			t.Fatal(err)
		}
		if n, s := oauthSecretNotice(on, "", now); n != c.notice || s != c.state {
			t.Errorf("%s: %q %q, want %q %q", c.now, n, s, c.notice, c.state)
		}
		if n, s := oauthSecretNotice(on, "2027-01-01T00:00:00Z", now); n != "refused" || s != "refused" {
			t.Errorf("%s: a refused secret reads %q %q", c.now, n, s)
		}
		if n, _ := oauthSecretNotice("", "", now); n != "" {
			t.Errorf("a secret without a day is due %q", n)
		}
	}
	for s, want := range map[string]bool{"2027-06-30": true, "2027-02-30": false, "0027-06-30": false, "30/06/2027": false, "": false} {
		if ValidSecretDay(s) != want {
			t.Errorf("ValidSecretDay(%q) = %v", s, !want)
		}
	}
}

type fakeSecrets struct {
	store.OAuthSecretStore
	until string
	list  []store.OAuthSecret
	told  map[string]store.Notification
}

func (f *fakeSecrets) ListExpiringOAuthSecrets(_ context.Context, until string) ([]store.OAuthSecret, error) {
	f.until = until
	return f.list, nil
}

func (f *fakeSecrets) TellOAuthSecret(_ context.Context, sec store.OAuthSecret, notice string, _ int64, n store.Notification) (int, error) {
	f.told[sec.TenantID+" "+notice] = n
	return 1, nil
}

func TestSweepOAuthSecrets(t *testing.T) {
	now := time.Date(2027, 6, 1, 8, 0, 0, 0, time.UTC)
	f := &fakeSecrets{told: map[string]store.Notification{}, list: []store.OAuthSecret{
		{TenantID: "a", TenantSlug: "sales", Provider: "teams", ExpiresOn: "2027-07-01"},
		{TenantID: "b", Provider: "teams", ExpiresOn: "2027-06-03"},
		{TenantID: "c", Provider: "teams", ExpiresOn: "2027-05-01"},
		{TenantID: "d", Provider: "teams", ExpiresOn: "2028-05-01", RefusedAt: "2027-05-01T00:00:00Z"},
	}}
	sweepOAuthSecrets(context.Background(), f, now)
	if f.until != "2027-07-01" {
		t.Errorf("listed until %q", f.until)
	}
	for _, k := range []string{"a 30d", "b 7d", "c expired", "d refused"} {
		if _, ok := f.told[k]; !ok {
			t.Errorf("%q was not told: %v", k, f.told)
		}
	}
	if len(f.told) != 4 {
		t.Errorf("told %d", len(f.told))
	}
	n := f.told["a 30d"]
	var p map[string]string
	if err := json.Unmarshal([]byte(n.Payload), &p); err != nil {
		t.Fatal(err)
	}
	if n.Kind != "oauth-secret-expiry" || n.TargetType != "oauth-app" || n.TargetID != "teams" || n.DisplayName != "Microsoft Teams" ||
		p["tenantSlug"] != "sales" || p["provider"] != "teams" || p["state"] != "soon" || p["expiresOn"] != "2027-07-01" {
		t.Errorf("notice = %+v", n)
	}
}
