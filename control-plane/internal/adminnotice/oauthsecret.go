package adminnotice

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The notices about the client secret of a tenant's integration app (#6966). When an Entra secret
// has expired, every member's sign-in stops being renewed at once, and nothing else says so
// beforehand. The day is the one an administrator entered; a refusal by the provider is told
// whatever that day says.

// The states of a secret, as the Console's card shows them.
const (
	OAuthSecretSoon       = "soon"
	OAuthSecretExpired    = "expired"
	OAuthSecretWasRefused = "refused"
)

const (
	oauthSecretKind = "oauth-secret-expiry"
	dayLayout       = "2006-01-02"
	day             = 24 * time.Hour
	// oauthSecretFirst and oauthSecretLast are how long before the day the two notices go out.
	oauthSecretFirst = 30 * day
	oauthSecretLast  = 7 * day
	oauthSecretTick  = time.Hour
	// oauthSecretBudget bounds one store call, so that one that hangs does not end the watch.
	oauthSecretBudget = 10 * time.Second
)

// ValidSecretDay reports whether s is a day an administrator can enter. The year is checked because
// a date field accepts one that is only half typed, such as 0002.
func ValidSecretDay(s string) bool {
	d, err := time.Parse(dayLayout, s)
	return err == nil && d.Year() >= 2000
}

// oauthSecretNotice is the notice due for a secret now ("" for none) and its state. Only the latest
// one is due: a Control Plane that was off, or a day entered late, does not send the earlier ones.
func oauthSecretNotice(expiresOn, refusedAt string, now time.Time) (notice, state string) {
	if refusedAt != "" {
		return "refused", OAuthSecretWasRefused
	}
	d, err := time.Parse(dayLayout, expiresOn)
	if err != nil {
		return "", ""
	}
	switch {
	// Entra shows the day in the reader's time zone, so it has passed only when it is over in all
	// of them: 12 hours after it ends in UTC.
	case !now.Before(d.Add(day + 12*time.Hour)):
		return "expired", OAuthSecretExpired
	case !now.Before(d.Add(-oauthSecretLast)):
		return "7d", OAuthSecretSoon
	case !now.Before(d.Add(-oauthSecretFirst)):
		return "30d", OAuthSecretSoon
	}
	return "", ""
}

// OAuthSecretState is what the card marks: "" for a secret whose day is not known or far off.
func OAuthSecretState(expiresOn, refusedAt string, now time.Time) string {
	_, state := oauthSecretNotice(expiresOn, refusedAt, now)
	return state
}

// oauthSecretNames are the providers' names in a notice.
var oauthSecretNames = map[string]string{"teams": "Microsoft Teams"}

// oauthSecretPayload is what the Console words the notice from.
type oauthSecretPayload struct {
	TenantSlug string `json:"tenantSlug"`
	Provider   string `json:"provider"`
	State      string `json:"state"`
	ExpiresOn  string `json:"expiresOn,omitempty"`
}

func tellOAuthSecret(ctx context.Context, st store.OAuthSecretStore, sec store.OAuthSecret, now time.Time) error {
	notice, state := oauthSecretNotice(sec.ExpiresOn, sec.RefusedAt, now)
	if notice == "" {
		return nil
	}
	name := oauthSecretNames[sec.Provider]
	if name == "" {
		name = sec.Provider
	}
	payload, err := json.Marshal(oauthSecretPayload{TenantSlug: sec.TenantSlug, Provider: sec.Provider, State: state, ExpiresOn: sec.ExpiresOn})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, oauthSecretBudget)
	defer cancel()
	// The store's own record decides who is told; the event id only has to differ between notices.
	_, err = st.TellOAuthSecret(ctx, sec, notice, now.UnixMilli(), store.Notification{
		EventID: fmt.Sprintf("%s:%s:%s:%d", oauthSecretKind, sec.TenantID, sec.Provider, now.UnixNano()),
		Kind:    oauthSecretKind, TargetType: "oauth-app", TargetID: sec.Provider,
		DisplayName: name, Payload: string(payload), CreatedAt: now.UTC().Format(time.RFC3339),
	})
	return err
}

// OAuthSecretRefused records that the provider refused the tenant's secret rev as expired, and
// tells the administrators. What fails here is made up by the next sweep, or the next refusal.
func OAuthSecretRefused(ctx context.Context, st store.OAuthSecretStore, tenantID, provider, rev string) {
	// The request that met the refusal may be gone by now; the refusal is not.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthSecretBudget)
	defer cancel()
	now := time.Now()
	err := st.MarkTenantOAuthSecretRefused(ctx, tenantID, provider, rev, now.UTC().Format(time.RFC3339))
	if err == nil {
		var sec store.OAuthSecret
		var ok bool
		if sec, ok, err = st.GetOAuthSecret(ctx, tenantID, provider); err == nil && ok && sec.Rev == rev && sec.RefusedAt != "" {
			err = tellOAuthSecret(ctx, st, sec, now)
		}
	}
	if err != nil {
		log.Printf("admin notice: refused client secret (%s/%s): %v", tenantID, provider, err)
	}
}

// sweepOAuthSecrets tells what is due now.
func sweepOAuthSecrets(ctx context.Context, st store.OAuthSecretStore, now time.Time) {
	lctx, cancel := context.WithTimeout(ctx, oauthSecretBudget)
	secs, err := st.ListExpiringOAuthSecrets(lctx, now.UTC().Add(oauthSecretFirst).Format(dayLayout))
	cancel()
	if err != nil {
		log.Printf("admin notice: list client secrets: %v", err)
		return
	}
	for _, sec := range secs {
		if err := tellOAuthSecret(ctx, st, sec, now); err != nil {
			log.Printf("admin notice: client secret (%s/%s): %v", sec.TenantSlug, sec.Provider, err)
		}
	}
}

// WatchOAuthSecrets sweeps at start and every oauthSecretTick until ctx ends. Every Control Plane
// runs it: the store's record of who was told keeps two from telling twice.
func WatchOAuthSecrets(ctx context.Context, st store.OAuthSecretStore) {
	t := time.NewTicker(oauthSecretTick)
	defer t.Stop()
	for {
		sweepOAuthSecrets(ctx, st, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
