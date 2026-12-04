package mcpsrv

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// internalErr answers a fixed message plus a reference; the cause stays in the server log.
func TestInternalErrHidesCause(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })

	e := internalErr(errors.New("kms: key arn:aws:kms:region:000000000000:key/x denied"))
	rec := httptest.NewRecorder()
	writeAPIErr(rec, e)
	if e.Code != "internal" || e.Status != 500 || strings.Contains(rec.Body.String(), "kms") {
		t.Fatalf("response: %+v %s", e, rec.Body.String())
	}
	ref := strings.TrimSuffix(strings.TrimPrefix(e.Message, "internal error (ref: "), ")")
	if len(ref) != 8 || !strings.Contains(buf.String(), "ref="+ref) || !strings.Contains(buf.String(), "denied") {
		t.Fatalf("message %q log %s", e.Message, buf.String())
	}
}

// A save past the tenant's definition bound answers 409 with its own code, wrapped or not, so the
// Console can say why instead of showing an internal error.
func TestMCPServerWriteErrorNamesTheLimit(t *testing.T) {
	for _, err := range []error{store.ErrMCPServerLimit, fmt.Errorf("save: %w", store.ErrMCPServerLimit)} {
		e := mcpServerWriteError(err)
		if e.Status != 409 || e.Code != codeMCPServerLimit || !strings.Contains(e.Message, "500") {
			t.Fatalf("%v: %+v", err, e)
		}
	}
}
