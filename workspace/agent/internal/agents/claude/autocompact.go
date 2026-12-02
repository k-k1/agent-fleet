package claude

import "regexp"

// lowerAutoWindowAskedKey is the .claude.json list of member identities the CLI has already shown
// its one-off "Autocompact now defaults to <size> tokens" picker to (claude 2.1.334). The picker is
// a modal over the composer: while it is open the pane is not at the prompt, so an unattended first
// prompt (a child session's initial prompt, a queue run, a schedule) is never delivered. The CLI
// skips the picker when the member's identity is already in this list, and Esc on it only adds that
// identity, which is why seeding the identity is the same as dismissing it with its own default.
const lowerAutoWindowAskedKey = "lowerAutoWindowAskedOf"

// userIDRe is the shape the CLI accepts for its own `userID`; anything else it replaces with a
// fresh id, so an entry of another shape could never match.
var userIDRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// markAutocompactPickerAnswered appends the identities the CLI would record when the picker is
// dismissed, and reports whether root changed. The CLI keys the picker by the account UUID of
// oauthAccount and falls back to userID when it has no account; which one applies depends on how
// the session authenticates, so both are listed. Existing entries are never removed or reordered,
// and no setting that decides the window is touched: the member's own choice, and the CLI's default
// where they made none, stay in force. An identity the file does not hold yet (a config that has
// never signed in or started) is skipped; the CLI itself exempts the first hour of such a config.
//
// The same list also silences the CLI's mid-session autocompact offer for that identity, a second
// dialog that would stop an unattended turn.
func markAutocompactPickerAnswered(root map[string]any) bool {
	var ids []string
	if acct, _ := root["oauthAccount"].(map[string]any); acct != nil {
		// The CLI accepts an account UUID of 8–128 characters.
		if id, _ := acct["accountUuid"].(string); len(id) >= 8 && len(id) <= 128 {
			ids = append(ids, id)
		}
	}
	if id, _ := root["userID"].(string); userIDRe.MatchString(id) {
		ids = append(ids, id)
	}
	asked, _ := root[lowerAutoWindowAskedKey].([]any)
	changed := false
	for _, id := range ids {
		found := false
		for _, v := range asked {
			if s, _ := v.(string); s == id {
				found = true
				break
			}
		}
		if !found {
			asked = append(asked, id)
			changed = true
		}
	}
	if changed {
		root[lowerAutoWindowAskedKey] = asked
	}
	return changed
}
