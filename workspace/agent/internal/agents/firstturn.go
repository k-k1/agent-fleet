package agents

// FirstTurnAttributer is an optional Agent capability: whether, for sessions of the kind on this
// driver, the Agent can tell which session made a call and when the turn that delivered the first
// prompt ended. A scheduled run may post to Teams without a card only then (ADR 0154 decision 8). A
// kind behind one shared server, or whose turn end is polled, does not have it. It is resolved by
// exact registry key.
type FirstTurnAttributer interface {
	AttributesFirstTurn(driver string) bool
}
