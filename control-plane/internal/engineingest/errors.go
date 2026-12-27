package engineingest

import (
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken"
	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
)

// APIError is a refusal with the status, the code and the words the caller answers with.
type APIError struct {
	Status  int
	Code    string
	Message string
}

// The codes this package refuses with, and the ones FailureCode reads out of a failed task. They
// are part of the API: errcodes.go in package main holds the same strings, and the Console has a
// message for each.
const (
	codeBadBody          = "bad_body"
	codeStartFailed      = "ingest_start_failed"
	codeGatedNoToken     = "gated_no_token"
	codeGatedNotAccepted = "gated_not_accepted"
	codeCivitaiLogin     = "civitai_login_required"
	codeCivitaiNoToken   = "civitai_gated_no_token"
)

func internalErr(err error) *APIError {
	return &APIError{http.StatusInternalServerError, "internal", errref.Message(errref.Log(err))}
}

// tokenErr passes a refusal of internal/enginetoken on. Nil stays nil: every caller asks
// `aerr != nil` first.
func tokenErr(e *enginetoken.APIError) *APIError {
	if e == nil {
		return nil
	}
	return &APIError{Status: e.Status, Code: e.Code, Message: e.Message}
}
