package modelsource

import (
	"io"
	"log"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource/modelsourcetest"
)

func hfStub(t *testing.T) *httptest.Server { return modelsourcetest.HuggingFace(t) }

func civitaiStub(t *testing.T, download int) *httptest.Server {
	return modelsourcetest.Civitai(t, &CivitaiBase, download)
}

func hfSearchStub(t *testing.T, body string) (*httptest.Server, *[]url.Values) {
	return modelsourcetest.HFSearch(t, &HFBase, body)
}

func captureLog(w io.Writer) func() {
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(w)
	log.SetFlags(0)
	return func() { log.SetOutput(prevOut); log.SetFlags(prevFlags) }
}
