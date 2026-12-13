package mcpcatalog

import (
	"context"
	"errors"
	"fmt"
	"net"
)

// FailureKind names what went wrong with a fetch or its validation, as a fixed code that is
// safe to store and show. An error's text can carry a URL (a source that is not the official
// Registry, a dial error naming the address), so only this code is ever kept: never err.Error().
// An error it does not know is "error".
func FailureKind(err error) string {
	var se *StatusError
	var ne net.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrShortlistUnverified):
		return "unverified"
	case errors.Is(err, ErrShortlistUnavailable):
		return "unavailable"
	case errors.Is(err, ErrShortlistNotNewer):
		return "not-newer"
	case errors.Is(err, ErrShortlistFuture):
		return "future"
	case errors.Is(err, ErrNotFound):
		return "not-found"
	case errors.Is(err, ErrRedirect):
		return "redirect"
	case errors.Is(err, ErrTooLarge):
		return "too-large"
	case errors.Is(err, ErrMalformed):
		return "malformed"
	case errors.As(err, &se):
		return fmt.Sprintf("http-%d", se.Code)
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &ne):
		return "network"
	}
	return "error"
}
