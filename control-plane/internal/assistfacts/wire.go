package assistfacts

import (
	"encoding/json"
	"net/http"
)

// writeJSON and writeErr answer in the shape of package main's httpapi.go, which is the contract with
// the Console.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeErr(w http.ResponseWriter, message string) {
	var b errorBody
	b.Error.Code, b.Error.Message = "internal", message
	writeJSON(w, http.StatusInternalServerError, b)
}
