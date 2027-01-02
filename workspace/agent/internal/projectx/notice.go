package projectx

import "github.com/k-k1/agent-fleet/workspace/agent/internal/notice"

// A notification of a project's session carries the project's name (notice.OriginOf).
func init() {
	notice.ProjectName = func(id string) (string, bool) {
		p, err := Get(id)
		return p.Name, err == nil
	}
}
