package adminnotice

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The notices about the client secret of a tenant's integration app (#6966) or own sign-in method
// (#7002). When an Entra secret has expired, every member's sign-in stops being renewed, or nobody can
// sign in with the method any more, and nothing else says so beforehand. The day is the one an
// administrator entered; a refusal by the provider is told whatever that day says.
//
// The notices before the day matter most for a sign-in method: an administrator who signs in with it
// reads a later one only in a session that is still open.

// The states of a secret, as the Console's card shows them.
const (
	OAuthSecretSoon       = "soon"
	OAuthSecretExpired    = "expired"
	OAuthSecretWasRefused = "refused"
)

const (
	oauthSecretKind  = "oauth-secret-expiry"
	signInSecretKind = "signin-secret-expiry"
	dayLayout        = "2006-01-02"
	day              = 24 * time.Hour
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

// The stages of a secret's notices, in the order they fall due. A refusal is a notice of its own, not
// a stage after the others.
const (
	stageNone = iota
	stageFirst
	stageLast
	stageExpired

	stageRefused = 1
)

// oauthSecretNotice is the stage due for a secret now (stageNone for none) and its state. Only the latest
// one is due: a Control Plane that was off, or a day entered late, does not send the earlier ones.
func oauthSecretNotice(expiresOn, refusedAt string, now time.Time) (stage int, state string) {
	if refusedAt != "" {
		return stageRefused, OAuthSecretWasRefused
	}
	d, err := time.Parse(dayLayout, expiresOn)
	if err != nil {
		return stageNone, ""
	}
	switch {
	// Entra shows the day in the reader's time zone, so it has passed only when it is over in all
	// of them: 12 hours after it ends in UTC.
	case !now.Before(d.Add(day + 12*time.Hour)):
		return stageExpired, OAuthSecretExpired
	case !now.Before(d.Add(-oauthSecretLast)):
		return stageLast, OAuthSecretSoon
	case !now.Before(d.Add(-oauthSecretFirst)):
		return stageFirst, OAuthSecretSoon
	}
	return stageNone, ""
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
	Provider   string `json:"provider,omitempty"` // of an integration app
	State      string `json:"state"`
	ExpiresOn  string `json:"expiresOn,omitempty"`
}

func tellOAuthSecret(ctx context.Context, st store.OAuthSecretStore, sec store.OAuthSecret, now time.Time) error {
	stage, state := oauthSecretNotice(sec.ExpiresOn, sec.RefusedAt, now)
	if stage == stageNone {
		return nil
	}
	n := store.Notification{Kind: oauthSecretKind, TargetType: "oauth-app", TargetID: sec.Provider, DisplayName: oauthSecretNames[sec.Provider]}
	p := oauthSecretPayload{TenantSlug: sec.TenantSlug, Provider: sec.Provider, State: state, ExpiresOn: sec.ExpiresOn}
	if id, ok := store.SignInMethodID(sec.Provider); ok {
		n.Kind, n.TargetType, n.TargetID, n.DisplayName = signInSecretKind, "signin-method", id, sec.Name
		p.Provider = ""
	} else if n.DisplayName == "" {
		n.DisplayName = sec.Provider
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, oauthSecretBudget)
	defer cancel()
	// The store's own record decides who is told; the event id only has to differ between notices.
	n.EventID = fmt.Sprintf("%s:%s:%s:%d", n.Kind, sec.TenantID, sec.Provider, now.UnixNano())
	n.Payload, n.CreatedAt = string(payload), now.UTC().Format(time.RFC3339)
	_, err = st.TellOAuthSecret(ctx, sec, stage, now.UnixMilli(), n)
	return err
}

// The waits after a refusal could not be recorded: doubled from the first up to the longest, for as
// long as it takes. The sweep cannot make the refusal up, and the tenant may have no connection whose
// renewal meets it again.
const (
	refusalRetryFirst   = time.Second
	refusalRetryLongest = 10 * time.Minute
)

// refusalsPending holds the secrets being retried, so that a refusal met by every member of a tenant
// is retried once.
var refusalsPending sync.Map

type refusedSecret struct{ tenantID, provider, rev string }

// OAuthSecretRefused records that the provider refused the tenant's secret rev as expired, and
// tells the administrators. What fails is tried again in the background. provider is what
// store.OAuthSecret has.
func OAuthSecretRefused(ctx context.Context, st store.OAuthSecretStore, tenantID, provider, rev string) {
	// The request that met the refusal may be gone by now; the refusal is not.
	ctx = context.WithoutCancel(ctx)
	at := time.Now()
	key := refusedSecret{tenantID, provider, rev}
	err := recordOAuthSecretRefusal(ctx, st, key, at)
	if err == nil {
		return
	}
	log.Printf("admin notice: refused client secret (%s/%s): %v", tenantID, provider, err)
	if _, busy := refusalsPending.LoadOrStore(key, true); busy {
		return
	}
	go func() {
		defer refusalsPending.Delete(key)
		for wait := refusalRetryFirst; err != nil; wait = min(2*wait, refusalRetryLongest) {
			time.Sleep(wait)
			// Without an error too when the secret was replaced or the app is gone.
			err = recordOAuthSecretRefusal(ctx, st, key, at)
		}
	}()
}

func recordOAuthSecretRefusal(ctx context.Context, st store.OAuthSecretStore, r refusedSecret, at time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, oauthSecretBudget)
	defer cancel()
	if err := st.MarkTenantOAuthSecretRefused(ctx, r.tenantID, r.provider, r.rev, at.UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	sec, ok, err := st.GetOAuthSecret(ctx, r.tenantID, r.provider)
	if err != nil || !ok || sec.Rev != r.rev || sec.RefusedAt == "" {
		return err
	}
	return tellOAuthSecret(ctx, st, sec, time.Now())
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
