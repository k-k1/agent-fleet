// version_info.go — the surface that answers "which build is running right now"
// (docs/log/35 §35.6.1).
//
// `GET /api/version` carries both a version and an image because they are different
// questions. Deployments that ship the binary itself (native / compose) need only the
// version, but on ECS the code arrives as an *image*, and CP and workspace are both built
// from the single `ImageTag` in 30-ingress.yaml — the thing an operator actually moves up
// and down. A bug report needs both (bottom of the Console's account menu).
//
// Extending this existing route instead of adding a new one is deliberate:
//   - `{"version": ...}` is only added to, so existing readers (routes_test, the on-machine
//     procedure in docs/log/35) keep working.
//   - a new REST endpoint has to be registered both on the agent side and in the CP proxy
//     allowlist, and forgetting one is a 404 every time. A CP-only route has no such pair.
//
// An unknown item is dropped key and all. docker/native have neither task metadata nor
// `AF_ECS_WORKSPACE_IMAGE`, so the keys disappear on their own without branching on a
// profile string — decide by capability (golden_bake.go's style). The Console likewise
// decides what to draw from the presence of a key alone.
//
// Never compare two versions HERE and report "an update is available". CP and Agent
// versions drift on purpose, so the comparison would light up permanently (the prohibition
// in workspace_stale.go). This surface only displays; deciding that a restart is required
// belongs to the existing stale machinery (runtime_ecs_stale.go). Do not grow a second
// badge out of here.
//
// The registry host (`<account>.dkr.ecr.<region>.amazonaws.com`) is stripped before
// returning: there is no reason to put an AWS account ID on a surface every member reads,
// tag and digest already say which artifact it is, and querying ECR is something an
// operator does from their own machine.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/releasenotice"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// imageInfo is one image as the Console is allowed to print it: repository name
// (registry host stripped), the tag it was deployed under, and the content digest
// when it is known. `:dev` is mutable, so a tag alone does not identify the artifact; the
// digest is there for that, not as material for a comparison.
type imageInfo struct {
	Repo   string `json:"repo"`
	Tag    string `json:"tag,omitempty"`
	Digest string `json:"digest,omitempty"`
}

// versionPayload composes GET /api/version. Everything past "version" is best-effort
// and omitted when unknown.
func versionPayload(ctx context.Context, m *manager) map[string]any {
	out := map[string]any{"version": buildVersion}
	if m != nil {
		// Which KIND of deployment this is — free (pure function of the factory) and
		// the single most useful word in a bug report after the version itself.
		if rt := m.cloudCostProfile().Runtime; rt != "" {
			out["runtime"] = rt
		}
		// The image a Start would launch for a workspace. Only the ECS factories
		// implement WorkspaceImage(); on docker/native the workspace runs whatever
		// mgr.image names locally, which is not a deployed version and stays out.
		if f, ok := m.rtFactory.(interface{ WorkspaceImage() string }); ok {
			if ii := parseImageRef(f.WorkspaceImage(), ""); ii != nil {
				out["workspace_image"] = ii
			}
		}
	}
	// The image THIS control plane (and therefore the Console bundle it serves) was
	// launched from.
	if ii := controlPlaneImage(ctx); ii != nil {
		out["image"] = ii
	}
	return out
}

// --- the CP's own image ------------------------------------------------------------

// ecsMetadataTimeout bounds the task-metadata probe. It is a link-local endpoint on the
// same host and answers in milliseconds; the timeout exists so that a hung one costs the
// account menu a beat rather than the request.
const ecsMetadataTimeout = 2 * time.Second

// cpImageRetryAfter throttles retries after a failed probe. A SUCCESS is cached forever
// on purpose: the image a running task was launched from cannot change while that task
// lives, so re-asking could only produce the same answer.
const cpImageRetryAfter = 60 * time.Second

var cpImageCache struct {
	mu    sync.Mutex
	info  *imageInfo
	tried bool
	at    time.Time
}

// controlPlaneImage reports the image this CP task runs, or nil when that cannot be
// known (every non-ECS deployment, where the metadata endpoint does not exist).
func controlPlaneImage(ctx context.Context) *imageInfo {
	cpImageCache.mu.Lock()
	if cpImageCache.info != nil {
		info := cpImageCache.info
		cpImageCache.mu.Unlock()
		return info
	}
	if cpImageCache.tried && time.Since(cpImageCache.at) < cpImageRetryAfter {
		cpImageCache.mu.Unlock()
		return nil
	}
	cpImageCache.mu.Unlock()

	info := fetchECSContainerImage(ctx) // outside the lock: one slow probe blocks nobody
	cpImageCache.mu.Lock()
	cpImageCache.tried, cpImageCache.at = true, time.Now()
	if info != nil {
		cpImageCache.info = info
	}
	cpImageCache.mu.Unlock()
	return info
}

// fetchECSContainerImage reads the ECS task metadata endpoint (v4) for THIS container.
// It needs no IAM and no AWS SDK — the agent injects the URL into the container's
// environment and serves it over the link-local address — which is why the CP can name
// its own image on a deployment where nothing else tells it (the CFN passes ImageTag to
// the container's Image, not to an env var).
func fetchECSContainerImage(ctx context.Context) *imageInfo {
	base := os.Getenv("ECS_CONTAINER_METADATA_URI_V4")
	if base == "" {
		base = os.Getenv("ECS_CONTAINER_METADATA_URI") // v3 (older agents)
	}
	if base == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, ecsMetadataTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base, nil)
	if err != nil {
		return nil
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var meta struct {
		Image   string `json:"Image"`   // e.g. <acct>.dkr.ecr.<rg>.amazonaws.com/af-control-plane:0.6.0
		ImageID string `json:"ImageID"` // the digest ECS resolved that tag to at pull time
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&meta); err != nil {
		return nil
	}
	return parseImageRef(meta.Image, meta.ImageID)
}

// --- reference parsing -------------------------------------------------------------

// parseImageRef splits an image reference into what the Console may print, dropping the
// registry host. digest is the separately-known content digest (metadata ImageID); a
// digest carried by the reference itself wins nothing over it — either identifies the
// same content — so the explicit one is preferred and the embedded one is the fallback.
//
// nil for an empty/unusable reference: the caller's answer for "unknown" is to omit the
// key, never to print a half-parsed string.
func parseImageRef(ref, digest string) *imageInfo {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}
	info := &imageInfo{Digest: strings.TrimSpace(digest)}
	if i := strings.Index(ref, "@"); i >= 0 {
		if info.Digest == "" {
			info.Digest = ref[i+1:]
		}
		ref = ref[:i]
	}
	// A ":" is the tag separator only when nothing after it looks like a path — that is
	// what keeps a registry port (localhost:5000/foo) from being read as a tag.
	if i := strings.LastIndex(ref, ":"); i >= 0 && !strings.Contains(ref[i+1:], "/") {
		info.Repo, info.Tag = ref[:i], ref[i+1:]
	} else {
		info.Repo = ref
	}
	// Strip the registry host: the first path element is a host when it carries a "."
	// or a ":" (the Docker reference rule), which is exactly the ECR case.
	if i := strings.Index(info.Repo, "/"); i > 0 && strings.ContainsAny(info.Repo[:i], ".:") {
		info.Repo = info.Repo[i+1:]
	}
	if info.Repo == "" {
		return nil
	}
	return info
}

// --- the newer-release notice for deployment administrators ------------------------------
//
// The lookup and the comparison live in internal/releasenotice; this is the route. The
// switch is read BEFORE the cache is touched, so "off" means no outbound request at all, and
// native (update.go's launcher flow) and unknown runtimes never look.

const (
	// releaseNoticeSettingKey holds "on" or "off"; no row means on.
	releaseNoticeSettingKey = "release_notice"
)

// releaseNotice is the deployment-wide instance. A var so TestMain can point it at a port
// that refuses, which keeps every handler test off the public internet.
var releaseNotice = releasenotice.New(releasenotice.GitHub, releasenotice.Repo())

// releaseNoticeWire is GET/PUT /api/admin/release-notice, mirrored by the Console's
// `ReleaseNoticeStatus` (console/src/features/settings/admin/adminReleaseNotice.tsx).
//
// Every key is unconditional: "no newer release" is the empty string, and an absent key
// must not read as that.
type releaseNoticeWire struct {
	// Enabled is the stored switch; true when nobody turned it off.
	Enabled bool `json:"enabled"`
	// Target is how this deployment upgrades (compose | ecs | kubernetes), "" where the
	// notice does not apply.
	Target  string `json:"target"`
	Current string `json:"current"`
	// Latest is the newer release's version, "" unless one is known, the switch is on and
	// the target applies. URL is its release notes page, "" with it.
	Latest string `json:"latest"`
	URL    string `json:"url"`
}

type releaseNoticeAPI struct {
	memberAuth
	cache *releasenotice.Cache
}

func registerReleaseNoticeRoutes(mux *http.ServeMux, cfg config) {
	a := releaseNoticeAPI{memberAuth{cfg.mgr}, releaseNotice}
	mux.HandleFunc("GET /api/admin/release-notice", a.withSuperAdmin(a.noticeGet))
	mux.HandleFunc("PUT /api/admin/release-notice", a.withSuperAdmin(a.noticePut))
}

func (a releaseNoticeAPI) enabled(ctx context.Context) (bool, error) {
	v, err := a.mgr.store.GetSetting(ctx, releaseNoticeSettingKey)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(v) != "off", nil
}

// now composes the answer. The cache is consulted only with the switch on and a target
// that applies: that is what makes "off" mean no outbound request at all.
func (a releaseNoticeAPI) noticeNow(ctx context.Context) (releaseNoticeWire, error) {
	on, err := a.enabled(ctx)
	if err != nil {
		return releaseNoticeWire{}, err
	}
	out := releaseNoticeWire{Enabled: on, Current: buildVersion}
	if updateEnabled() {
		return out, nil // native: the launcher's own timer covers it
	}
	out.Target = releasenotice.Target(a.mgr.declaredRuntime())
	if !on || out.Target == "" {
		return out, nil
	}
	// The refresh re-reads the switch before it dials: a PUT that turned it off after the
	// read above must not be followed by one more request to GitHub.
	stillOn := func(ctx context.Context) bool {
		on, err := a.enabled(ctx)
		return err == nil && on
	}
	if latest := a.cache.Snapshot(stillOn); releasenotice.IsNewer(latest, buildVersion) {
		out.Latest = latest
		out.URL = a.cache.ReleaseURL(latest)
	}
	return out, nil
}

func (a releaseNoticeAPI) noticeGet(w http.ResponseWriter, r *http.Request, _ store.Identity) {
	s, err := a.noticeNow(r.Context())
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (a releaseNoticeAPI) noticePut(w http.ResponseWriter, r *http.Request, ident store.Identity) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.Enabled == nil {
		writeAPIErr(w, &apiError{http.StatusBadRequest, "bad_body", `want {"enabled": true|false}`})
		return
	}
	ctx := r.Context()
	state := "off"
	if *body.Enabled {
		state = "on"
	}
	// One transaction with the audit row, refused when the row cannot be written: the log never
	// records an "off" that did not happen, and the switch never moves unrecorded.
	if err := a.mgr.store.SetSettingAudited(ctx, releaseNoticeSettingKey, state, store.AuditLog{
		ID: store.NewID(), TenantID: "", ActorKind: "admin", ActorID: ident.ID,
		Action: "release_notice.set", Target: state, HTTPStatus: http.StatusOK, At: store.NowTS(),
	}); err != nil {
		if errors.Is(err, store.ErrAuditWrite) {
			writeAPIErr(w, &apiError{http.StatusServiceUnavailable, errCodeAuditUnavailable, "nothing was changed: " + err.Error()})
			return
		}
		writeAPIErr(w, internalErr(err))
		return
	}
	s, err := a.noticeNow(ctx)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	writeJSON(w, http.StatusOK, s)
}
