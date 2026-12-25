package gitx

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// GitLab and Gitea / Forgejo connections (#5793): a base URL, a personal access token and, for
// a server behind a private CA, the certificate the member chose to trust. They share
// PUT/DELETE /connections/git/{host} with GitHub and Bitbucket; a request carrying "kind" is a
// forge's. {host} must be the base URL's host[:port], because that is the key git's credential
// helper asks with.

// ForgeConnReq is the forge half of PUT /connections/git/{host}.
type ForgeConnReq struct {
	Kind    string
	BaseURL string
	Token   string
	CAPEM   string
}

type forgeConnResp struct {
	Connected bool   `json:"connected"`
	Host      string `json:"host"`
	Kind      string `json:"kind"`
	BaseURL   string `json:"base_url"`
	Username  string `json:"username"`
	// Every connected forge as GET /connections would list them right after this write, so the
	// Console can show the result without waiting for that request or guessing at an entry.
	Forges []ForgeStatus `json:"forges"`
}

// PutForgeConn verifies and stores a forge connection.
func PutForgeConn(w http.ResponseWriter, host string, req ForgeConnReq) {
	if !ValidForgeKind(req.Kind) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_kind", "kind must be gitlab or gitea")
		return
	}
	base, key, err := ParseForgeBaseURL(req.Kind, req.BaseURL)
	if err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_base_url", err.Error())
		return
	}
	if key != forgehost.Canon(host) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_host", "the path's host must be the base URL's host: "+key)
		return
	}
	// github.com and bitbucket.org have their own connections, and the internal git's
	// credential is the Control Plane's: a forge entry under either key would shadow it.
	if _, builtin := gitHosts[key]; builtin || forgehost.Same(key, internalGitHost()) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_host", "this host has its own connection: "+key)
		return
	}
	token := strings.TrimSpace(req.Token)
	if token == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_token", "token is required")
		return
	}
	caPEM := strings.TrimSpace(req.CAPEM)
	if caPEM != "" {
		if _, err := ParseCAPEM(caPEM); err != nil {
			httpx.WriteErr(w, http.StatusBadRequest, "bad_ca", err.Error())
			return
		}
		caPEM += "\n"
	}
	entry := secrets.GitEntry{Kind: req.Kind, BaseURL: base, Token: token, CAPEM: caPEM}

	// The token is checked before anything is stored: a wrong token, a wrong base URL or an
	// untrusted certificate is reported now, not as a clone that fails later.
	login, email, err := ForgeAccount(entry)
	switch {
	case errors.Is(err, ErrForgeUnauthorized):
		httpx.WriteErr(w, http.StatusBadRequest, "forge_unauthorized", err.Error())
		return
	case IsCertUntrusted(err):
		httpx.WriteErr(w, http.StatusBadRequest, "forge_cert_untrusted", err.Error())
		return
	case err != nil:
		httpx.WriteErr(w, http.StatusBadGateway, "forge_verify_failed", err.Error())
		return
	}
	entry.User, entry.Login, entry.Email = login, login, email

	var prev secrets.GitEntry
	var forges []ForgeStatus
	respelled := map[string]secrets.GitEntry{} // the connections this one replaces under another spelling of key
	if err := secrets.Update(func(s *secrets.Data) error {
		prev = s.Git[key]
		clear(respelled)
		for h, e := range s.Git {
			if h == key || e.Kind == "" || !forgehost.Same(h, key) {
				continue
			}
			respelled[h] = e
			delete(s.Git, h)
		}
		// Apart from the connections: an identity outlives its connection's removal, for the next one
		// to the server. The first by name wins, since map order is random.
		for _, h := range slices.Sorted(maps.Keys(s.GitIdentity)) {
			if _, held := s.Git[h]; held || h == key || !forgehost.Same(h, key) {
				continue
			}
			if _, set := s.GitIdentity[key]; !set {
				s.GitIdentity[key] = s.GitIdentity[h]
			}
			delete(s.GitIdentity, h)
		}
		s.Git[key] = entry
		forges = ForgeStatuses(s)
		return nil
	}); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	ForgeConnChanged(key)
	if err := ensureCredHelper(); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	if prev.BaseURL != "" && prev.BaseURL != base {
		RemoveForgeCA(key, prev)
	}
	for h, e := range respelled {
		RemoveForgeCA(h, e)
	}
	if err := ApplyForgeCA(key, entry); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "ca_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, forgeConnResp{Connected: true, Host: key, Kind: entry.Kind, BaseURL: base, Username: login, Forges: forges})
}

type forgeDisconnectResp struct {
	Disconnected string        `json:"disconnected"`
	Forges       []ForgeStatus `json:"forges"` // as in forgeConnResp
}

// DeleteForgeConn removes a forge connection and the certificate git was pointed at for it.
// The commit identity override is kept, as it is for GitHub and Bitbucket.
func DeleteForgeConn(w http.ResponseWriter, host string) {
	var prev secrets.GitEntry
	var forges []ForgeStatus
	if err := secrets.Update(func(s *secrets.Data) error {
		if key, ok := ForgeKeyIn(s, host); ok {
			host = key
		}
		prev = s.Git[host]
		delete(s.Git, host)
		forges = ForgeStatuses(s)
		return nil
	}); err != nil {
		httpx.WriteErr(w, http.StatusInternalServerError, "store_failed", err.Error())
		return
	}
	ForgeConnChanged(host)
	RemoveForgeCA(host, prev)
	httpx.WriteJSON(w, http.StatusOK, forgeDisconnectResp{Disconnected: host, Forges: forges})
}

// ForgeStatus is one entry of GET /connections' "forges". Never the token.
type ForgeStatus struct {
	Host        string `json:"host"`
	Kind        string `json:"kind"`
	BaseURL     string `json:"base_url"`
	Connected   bool   `json:"connected"`
	Username    string `json:"username,omitempty"`
	Email       string `json:"email,omitempty"`
	CommitName  string `json:"commitName,omitempty"`
	CommitEmail string `json:"commitEmail,omitempty"`
	CASHA256    string `json:"ca_sha256,omitempty"` // the pinned certificate; absent = system roots
}

// ForgeStatuses lists the connected GitLab and Gitea / Forgejo hosts, sorted by host.
func ForgeStatuses(s *secrets.Data) []ForgeStatus {
	out := []ForgeStatus{}
	for host, e := range s.Git {
		if e.Kind == "" {
			continue
		}
		id := s.GitIdentity[host]
		out = append(out, ForgeStatus{
			Host: host, Kind: e.Kind, BaseURL: e.BaseURL, Connected: true,
			Username: firstNonEmpty(e.Login, e.User), Email: e.Email,
			CommitName: firstNonEmpty(id.Name, e.Login), CommitEmail: firstNonEmpty(id.Email, e.Email),
			CASHA256: CertFingerprint(e.CAPEM),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

type forgeProbeReq struct {
	Kind    string `json:"kind"`
	BaseURL string `json:"base_url"`
}

type forgeProbeErr struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Probe ForgeCertProbe `json:"probe"`
}

// HandleForgeProbe (POST /connections/git-forge/probe) reports the certificate chain a forge
// presents and, when the system roots do not trust it, the certificate the member can pin after
// comparing its fingerprint. Nothing is stored here: the pinned PEM comes back with the PUT
// that saves the connection.
func HandleForgeProbe(w http.ResponseWriter, r *http.Request) {
	var req forgeProbeReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	p, err := ProbeForgeCert(req.Kind, req.BaseURL)
	if err != nil {
		var out forgeProbeErr
		out.Error.Code, out.Error.Message, out.Probe = "probe_failed", err.Error(), p
		if len(p.Chain) > 0 {
			out.Error.Code = "cert_unpinnable" // a name mismatch or an expired chain: pinning cannot fix it
		}
		httpx.WriteJSON(w, http.StatusBadRequest, out)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, p)
}
