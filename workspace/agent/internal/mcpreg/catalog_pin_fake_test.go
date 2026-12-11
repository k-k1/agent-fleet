package mcpreg

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
)

// answerCatalogPin answers r when it is the Control Plane's catalog pin check, as the Control
// Plane would for the set defs (a []ServerDef; anything else holds no pin), signed for the test
// token "tok". It reports whether r was one.
func answerCatalogPin(w http.ResponseWriter, r *http.Request, defs any) bool {
	id, ok := strings.CutPrefix(r.URL.Path, "/internal/mcp-servers/")
	if !ok || r.Method != http.MethodPost {
		return false
	}
	if id, ok = strings.CutSuffix(id, "/catalog-pin"); !ok {
		return false
	}
	var in struct {
		Nonce string `json:"nonce"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Nonce == "" {
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	list, _ := defs.([]ServerDef)
	_ = json.NewEncoder(w).Encode(signedPin(in.Nonce, id, livePinOf(list, id), "tok"))
	return true
}

// livePinOf is what the Control Plane answers for id when it distributes defs.
func livePinOf(defs []ServerDef, id string) livePinAnswer {
	for _, d := range defs {
		if d.ID == id && d.Enabled && d.CatalogRef != nil {
			r := d.CatalogRef
			return livePinAnswer{Pinned: true, Gen: r.PinGen, URL: d.URL, Issuer: r.Issuer, NoOAuth: r.NoOAuth}
		}
	}
	return livePinAnswer{}
}

// signedPin is a signed with token over nonce and id.
func signedPin(nonce, id string, a livePinAnswer, token string) livePinAnswer {
	a.Sig = base64.RawURLEncoding.EncodeToString(catalogPinSig(token, catalogPinSigned(nonce, id, a)))
	return a
}
