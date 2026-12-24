package secrets

import "encoding/json"

// TeamsGrant is the member's Microsoft Teams sign-in (ADR 0154 decision 4). It holds the tokens,
// so it lives only in this store and is never put on a wire.
type TeamsGrant struct {
	// SignInID is a random id given at each completed sign-in and kept by renewals. It names the
	// sign-in the member confirms, and tells two sign-ins to one account apart.
	SignInID string `json:"signInId"`
	// ClientID and DirectoryID are the tenant's app the grant came from; the Control Plane renews
	// it only while they are still the app's.
	ClientID    string `json:"clientId"`
	DirectoryID string `json:"directoryId"`
	// ObjectID identifies the account in its directory. Name and Username are for display only.
	ObjectID     string `json:"objectId"`
	Name         string `json:"name,omitempty"`
	Username     string `json:"username,omitempty"`
	Scope        string `json:"scope"`
	AccessToken  string `json:"accessToken,omitempty"`
	RefreshToken string `json:"refreshToken,omitempty"`
	ExpiresAt    int64  `json:"expiresAt,omitempty"`
	ConnectedAt  int64  `json:"connectedAt"`
	// SignInAgain is set when a renewal was refused for good; the tokens are dropped.
	SignInAgain bool `json:"signInAgain,omitempty"`
	// EndedAt is when that was, and EndedBy why: Entra's error ("AADSTS50076") or "app_changed".
	EndedAt int64  `json:"endedAt,omitempty"`
	EndedBy string `json:"endedBy,omitempty"`
}

func teamsJSON(s *Data) []byte {
	b, err := json.Marshal([2]*TeamsGrant{s.Teams, s.TeamsPending})
	if err != nil {
		return nil
	}
	return b
}
