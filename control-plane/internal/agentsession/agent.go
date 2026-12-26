package agentsession

import (
	"encoding/json"
	"errors"
	"fmt"
)

// CreateKeyHeader and CreateOutcomeHeader are the Agent's create headers
// (workspace/agent sessionx createOutcomeWriter): the key the answer is about, and created or
// refused.
const (
	CreateKeyHeader     = "X-AF-Create-Key"
	CreateOutcomeHeader = "X-AF-Create-Outcome"
)

// ErrCode is the error code of an Agent's JSON error answer, "" for anything else.
func ErrCode(body []byte) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return e.Error.Code
}

// HTTPError keeps the Agent's status/body inspectable by callers that need
// protocol-level fallback or want to preserve a stable Agent error code. Error()
// is text that MCP answers pass on to a model, so it stays as it is.
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("agent %d: %s", e.Status, e.Body)
}

// ErrWorkspaceStopping refuses a keep-alive of a workspace whose idle stop has begun.
var ErrWorkspaceStopping = errors.New("workspace idle stop is in progress")
