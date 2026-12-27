package engineadmin

// tokens.go — the admin routes of the two source accounts, Hugging Face and
// Civitai. The tokens themselves are internal/enginetoken.

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

func (a Panel) hfTokens() *enginetoken.HF {
	if ing := a.Reg.Ingester(); ing != nil {
		return ing.HFTokens()
	}
	return nil
}

// GetHfToken (GET /api/admin/engines/hf-token) answers whether a token is registered, by whom
// and when — never the value. There is no route that returns it: the CP cannot read the secret
// and does not offer to unseal the setting for a screen.
func (a Panel) GetHfToken(w http.ResponseWriter, r *http.Request, _ store.Identity) {
	writeJSON(w, http.StatusOK, a.hfTokens().View(r.Context()))
}

// PutHfToken registers or replaces the token.
func (a Panel) PutHfToken(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	t := a.hfTokens()
	if t == nil {
		writeAPIErr(w, engineTokenErr((&enginetoken.HF{}).Unsupported()))
		return
	}
	var b struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&b); err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, errCodeEngineBadBody, "invalid JSON"})
		return
	}
	if apiErr := engineTokenErr(t.Set(r.Context(), b.Token, ident.ID)); apiErr != nil {
		writeAPIErr(w, apiErr)
		return
	}
	a.audit(r.Context(), ident, "engine.hf_token", "register")
	log.Print("engines: Hugging Face token registered (sealed setting + stack secret)")
	writeJSON(w, http.StatusOK, t.View(r.Context()))
}

// DeleteHfToken forgets it.
func (a Panel) DeleteHfToken(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	t := a.hfTokens()
	if t == nil {
		writeAPIErr(w, engineTokenErr((&enginetoken.HF{}).Unsupported()))
		return
	}
	if apiErr := engineTokenErr(t.Clear(r.Context(), ident.ID)); apiErr != nil {
		writeAPIErr(w, apiErr)
		return
	}
	a.audit(r.Context(), ident, "engine.hf_token", "remove")
	log.Print("engines: Hugging Face token removed (the stack secret holds the sentinel again)")
	writeJSON(w, http.StatusOK, t.View(r.Context()))
}

func (a Panel) civitaiTokens() *enginetoken.Civitai {
	if ing := a.Reg.Ingester(); ing != nil {
		return ing.Civitai()
	}
	return nil
}

// GetCivitaiToken (GET /api/admin/engines/civitai-token) answers whether a token is registered,
// by whom and when — never the value.
func (a Panel) GetCivitaiToken(w http.ResponseWriter, r *http.Request, _ store.Identity) {
	writeJSON(w, http.StatusOK, a.civitaiTokens().View(r.Context()))
}

// PutCivitaiToken registers or replaces the token.
func (a Panel) PutCivitaiToken(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	t := a.civitaiTokens()
	if t == nil {
		writeAPIErr(w, engineTokenErr((&enginetoken.Civitai{}).Unsupported()))
		return
	}
	var b struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&b); err != nil {
		writeAPIErr(w, &APIError{http.StatusBadRequest, errCodeEngineBadBody, "invalid JSON"})
		return
	}
	if apiErr := engineTokenErr(t.Set(r.Context(), b.Token, ident.ID)); apiErr != nil {
		writeAPIErr(w, apiErr)
		return
	}
	a.audit(r.Context(), ident, "engine.civitai_token", "register")
	log.Print("engines: Civitai token registered (sealed setting + stack secret)")
	writeJSON(w, http.StatusOK, t.View(r.Context()))
}

// DeleteCivitaiToken forgets it.
func (a Panel) DeleteCivitaiToken(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	t := a.civitaiTokens()
	if t == nil {
		writeAPIErr(w, engineTokenErr((&enginetoken.Civitai{}).Unsupported()))
		return
	}
	if apiErr := engineTokenErr(t.Clear(r.Context(), ident.ID)); apiErr != nil {
		writeAPIErr(w, apiErr)
		return
	}
	a.audit(r.Context(), ident, "engine.civitai_token", "remove")
	log.Print("engines: Civitai token removed (the stack secret holds the sentinel again)")
	writeJSON(w, http.StatusOK, t.View(r.Context()))
}
