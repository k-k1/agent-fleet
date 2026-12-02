package claude

import "regexp"

// lowerAutoWindowAskedKey is the .claude.json list of identities the CLI keeps for its one-off
// "Autocompact now defaults to <size> tokens" picker (claude 2.1.334). The picker is a modal over
// the composer: while it is open the pane is not at the prompt, so an unattended first prompt (a
// child session's initial prompt, a queue run, a schedule) is never delivered. In a local session
// the CLI does not open the picker for an identity already in this list. Dismissing it with Esc
// records the identity here and in lowerAutoWindowToldTo (the marker of the informational line
// that follows); seeding only this list keeps the picker away and leaves that line to the CLI.
// The list is not consulted in a cloud-hosted session (CLAUDE_CODE_REMOTE), which a Workspace does
// not run.
const lowerAutoWindowAskedKey = "lowerAutoWindowAskedOf"

// userIDRe is the shape the CLI accepts for its own `userID`; anything else it replaces with a
// fresh id, so an entry of another shape could never match.
var userIDRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// markAutocompactPickerAnswered appends the identities the picker is keyed by to that list, and
// reports whether root changed. The CLI uses the account UUID of oauthAccount and falls back to
// userID when it has no account; which one applies depends on how the session authenticates, so
// both are listed. Existing entries are never removed or reordered, and no setting that decides
// the window is touched: the member's own choice, and the CLI's default where they made none, stay
// in force.
//
// Limits: an identity the file does not hold yet is skipped, and one the CLI only learns after it
// started (an account UUID fetched from the profile within the picker's first minute) is covered
// by the next launch, not this one. The CLI exempts a config for its first hour, which covers a
// brand-new one. The write happens once per identity; later launches find it and leave the file
// alone. A running claude saving its own copy of the file between our read and rename can still
// lose the entry, as it can lose the trust entry beside it; the next launch seeds it again.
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
