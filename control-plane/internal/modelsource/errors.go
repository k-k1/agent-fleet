package modelsource

// APIError is a refusal with the status, the code and the words the caller answers with. The
// caller writes it to the wire, so this package never touches a ResponseWriter.
type APIError struct {
	Status  int
	Code    string
	Message string
}

// The codes this package refuses with. They are part of the API: errcodes.go in package main
// holds the same strings, and the Console has a message for each.
const (
	codeBadBody     = "bad_body"
	codeBadSource   = "bad_source"
	codeFileUnknown = "file_unknown"
	codeNoChecksum  = "no_checksum"
	codeUnreachable = "source_unreachable"
	codeForbidden   = "source_forbidden"
	codeSourceError = "source_error"
)
