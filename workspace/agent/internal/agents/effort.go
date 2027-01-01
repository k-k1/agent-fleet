package agents

// EffortLister is an optional Agent capability (ADR 0124 Phase 3): the kind can say by itself which
// effort levels a model takes. A kind without it has no local list, as its efforts are read from its
// CLI or service, and nothing holds an effort against its model. No levels means the model takes none.
type EffortLister interface {
	EffortsFor(model string) []string
}
