// Package patscope is the scope ladder of the credentials the MCP endpoint takes (PATs and OAuth
// grants).
//
// read < write < admin:dangerous: a token grants its level and every level below it. member/drive
// read tools need `read`, send_to_session needs `write`; admin mutating tools (P3-6 later phases)
// need higher levels.
package patscope

const (
	Read      = "read"
	Write     = "write"
	Dangerous = "admin:dangerous"
)

// Rank is the height of a scope on the ladder, 0 for one that is not on it.
func Rank(s string) int {
	switch s {
	case Read:
		return 1
	case Write:
		return 2
	case Dangerous:
		return 3
	}
	return 0
}
