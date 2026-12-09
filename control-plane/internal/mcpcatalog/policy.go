package mcpcatalog

// Policy is the tenant's rule for which catalog entries a member may add (ADR 0150 decision
// 6). It steers the Console's catalog; it is not a boundary, and it never restricts the plain
// URL form.
type Policy string

const (
	// PolicyOfficial admits Official only. It is the default for a tenant that has not
	// chosen: the narrowest level, which an admin can widen.
	PolicyOfficial Policy = "official"
	// PolicyOwnDomain also admits Publisher's own domain.
	PolicyOwnDomain Policy = "own-domain"
	// PolicyNotWarning admits every badge but Warning.
	PolicyNotWarning Policy = "not-warning"
)

// Policies lists the levels from the narrowest to the widest.
var Policies = []Policy{PolicyOfficial, PolicyOwnDomain, PolicyNotWarning}

// ValidPolicy reports whether s names one of the levels.
func ValidPolicy(s string) bool {
	for _, p := range Policies {
		if string(p) == s {
			return true
		}
	}
	return false
}

// PolicyOf interprets the stored value. "" is the default, and so is a value this build does
// not know (written by a newer one): an unknown level must not widen what members may add.
// isDefault is true when the stored value is "".
func PolicyOf(stored string) (p Policy, isDefault bool) {
	if stored == "" {
		return PolicyOfficial, true
	}
	if !ValidPolicy(stored) {
		return PolicyOfficial, false
	}
	return Policy(stored), false
}

// Admits reports whether a member may add an entry with badge b under p. Warning is never
// admitted, whatever the level.
func (p Policy) Admits(b Badge) bool {
	switch b {
	case BadgeWarning:
		return false
	case BadgeOfficial:
		return true
	case BadgePublisherOwnDomain:
		return p == PolicyOwnDomain || p == PolicyNotWarning
	case BadgeThirdParty, BadgeOperatorNotConfirmed, BadgeNotJudged:
		return p == PolicyNotWarning
	}
	return false
}
