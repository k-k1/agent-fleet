// Package enginemode is the mode setting of an engine the Control Plane starts and stops (ADR 0070
// decision 7).
package enginemode

const (
	Off      = "off"      // routing stops; the engine is stopped and stays stopped
	On       = "on"       // keep the engine running whatever the demand
	OnDemand = "ondemand" // start on demand, stop after the idle window
)

// Read reads a stored setting as a mode. "" is the deployment that has never touched
// the toggle: a managed engine defaults to on-demand (deploying the engine's stack is the
// opt-in, and leaving a $90/month — or $918/month — engine running because nobody picked a
// value is the outcome these ADRs exist to avoid), an unmanaged one to on: its lifecycle
// belongs to whoever runs it, and all "on" means there is that routing is not switched off.
// Anything unrecognised is treated as on rather than off — a typo must not silence a
// feature.
//
// `ondemand` on an UNMANAGED engine is read as `on` for the same reason (ADR 0076 decision 5):
// on-demand is a promise to stop the box when nobody wants it, and there is no box here to
// stop. The value is reachable on such a row from a stack default, from a setting stored while
// the role was still managed, and from any client written before the distinction existed.
func Read(v string, managed bool) string {
	switch v {
	case Off, On:
		return v
	case OnDemand:
		if managed {
			return v
		}
	case "":
		if managed {
			return OnDemand
		}
	}
	return On
}
