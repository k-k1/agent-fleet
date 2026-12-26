package adminnotice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func TestOAuthSecretNoticeByDay(t *testing.T) {
	const on = "2027-06-30"
	for _, c := range []struct {
		now   string
		stage int
		state string
	}{
		{"2027-05-30T23:59:59Z", stageNone, ""},
		{"2027-05-31T00:00:00Z", stageFirst, "soon"},
		{"2027-06-22T23:59:59Z", stageFirst, "soon"},
		{"2027-06-23T00:00:00Z", stageLast, "soon"},
		{"2027-06-30T23:00:00Z", stageLast, "soon"},
		// Still June 30 west of UTC.
		{"2027-07-01T11:59:59Z", stageLast, "soon"},
		{"2027-07-01T12:00:00Z", stageExpired, "expired"},
		{"2029-01-01T00:00:00Z", stageExpired, "expired"},
	} {
		now, err := time.Parse(time.RFC3339, c.now)
		if err != nil {
			t.Fatal(err)
		}
		if n, s := oauthSecretNotice(on, "", now); n != c.stage || s != c.state {
			t.Errorf("%s: %d %q, want %d %q", c.now, n, s, c.stage, c.state)
		}
		if n, s := oauthSecretNotice(on, "2027-01-01T00:00:00Z", now); n != stageRefused || s != "refused" {
			t.Errorf("%s: a refused secret reads %d %q", c.now, n, s)
		}
		if n, _ := oauthSecretNotice("", "", now); n != stageNone {
			t.Errorf("a secret without a day is due %d", n)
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

func (f *fakeSecrets) TellOAuthSecret(_ context.Context, sec store.OAuthSecret, stage int, _ int64, n store.Notification) (int, error) {
	f.told[fmt.Sprintf("%s %d", sec.TenantID, stage)] = n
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
	for _, k := range []string{"a 1", "b 2", "c 3", "d 1"} {
		if _, ok := f.told[k]; !ok {
			t.Errorf("%q was not told: %v", k, f.told)
		}
	}
	if len(f.told) != 4 {
		t.Errorf("told %d", len(f.told))
	}
	n := f.told["a 1"]
	var p map[string]string
	if err := json.Unmarshal([]byte(n.Payload), &p); err != nil {
		t.Fatal(err)
	}
	if n.Kind != "oauth-secret-expiry" || n.TargetType != "oauth-app" || n.TargetID != "teams" || n.DisplayName != "Microsoft Teams" ||
		p["tenantSlug"] != "sales" || p["provider"] != "teams" || p["state"] != "soon" || p["expiresOn"] != "2027-07-01" {
		t.Errorf("notice = %+v", n)
	}
}

// The secret of a sign-in method has a notice of its own kind, which names the method and its row.
func TestSweepTellsOfASignInMethod(t *testing.T) {
	f := &fakeSecrets{told: map[string]store.Notification{}, list: []store.OAuthSecret{
		{TenantID: "a", TenantSlug: "sales", Provider: store.SignInSecret("row-1"), Name: "entra", ExpiresOn: "2027-06-05"},
	}}
	sweepOAuthSecrets(context.Background(), f, time.Date(2027, 6, 1, 8, 0, 0, 0, time.UTC))
	n := f.told["a 2"]
	if n.Kind != "signin-secret-expiry" || n.TargetType != "signin-method" || n.TargetID != "row-1" || n.DisplayName != "entra" ||
		n.Payload != `{"tenantSlug":"sales","state":"soon","expiresOn":"2027-06-05"}` {
		t.Errorf("notice = %+v", n)
	}
}

// refusalStore fails the writes of a refusal until a time, as a database that is away does.
type refusalStore struct {
	fakeSecrets
	until   time.Time
	marks   int
	refused string
	done    chan struct{}
}

func (f *refusalStore) MarkTenantOAuthSecretRefused(_ context.Context, _, _, _, at string) error {
	if f.marks++; time.Now().Before(f.until) {
		return errors.New("database away")
	}
	f.refused = at
	return nil
}

func (f *refusalStore) GetOAuthSecret(context.Context, string, string) (store.OAuthSecret, bool, error) {
	return store.OAuthSecret{TenantID: "a", Provider: "teams", Rev: "r", RefusedAt: f.refused}, true, nil
}

func (f *refusalStore) TellOAuthSecret(context.Context, store.OAuthSecret, int, int64, store.Notification) (int, error) {
	close(f.done)
	return 1, nil
}

// A refusal that could not be recorded is told without anybody meeting it again: a tenant whose
// first sign-in failed has no connection that would.
func TestOAuthSecretRefusedIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const outage = 48 * time.Hour
		f := &refusalStore{until: time.Now().Add(outage), done: make(chan struct{})}
		ctx, cancel := context.WithCancel(context.Background())
		OAuthSecretRefused(ctx, f, "a", "teams", "r")
		cancel() // the request is over
		select {
		case <-f.done:
		case <-time.After(outage + time.Hour):
			t.Fatal("nobody was told")
		}
		synctest.Wait()
		if f.marks > 400 {
			t.Errorf("tried %d times", f.marks)
		}
	})
}
