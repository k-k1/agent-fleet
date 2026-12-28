package teamssignin

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/errref"
)

// apiError is the CP's API error shape (package main's apiError).
type apiError struct {
	status  int
	code    string
	message string
}

func internalErr(err error) *apiError {
	return &apiError{http.StatusInternalServerError, "internal", errref.Message(errref.Log(err))}
}

// writeJSON and writeAPIErr answer in the shape of package main's httpapi.go, which is the
// contract with the Console.
func writeJSON(w http.ResponseWriter, status int, v any) {
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeAPIErr(w http.ResponseWriter, e *apiError) {
	if e.status >= 500 {
		log.Printf("api error %d %s: %q", e.status, e.code, e.message)
	}
	writeJSON(w, e.status, map[string]any{
		"error": map[string]string{"code": e.code, "message": e.message},
	})
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
