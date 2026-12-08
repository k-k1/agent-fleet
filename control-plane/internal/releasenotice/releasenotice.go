// Package releasenotice looks up the latest release of the distribution repository, so the
// Console can tell deployment administrators that a newer one is out.
//
// A compose, ECS or Kubernetes administrator otherwise learns about a release only by
// reading the notes: the Console's update toast (console/src/lib/useUpdateCheck.tsx) fires
// after a newer build is already deployed, and update.go is native-only.
//
// Rules this obeys, and what breaks without each.
//
//   - Anonymous, and through the redirect. `<repo>/releases/latest` answers with a redirect
//     to `.../releases/tag/<tag>`, the lookup install.sh and update.sh already use. It needs
//     no token and is not the rate-limited API.
//   - Never block a request on GitHub. Snapshot returns whatever was fetched last and starts
//     the refresh on its own goroutine, so the first read after a boot answers "nothing yet"
//     and the Console's next poll sees the result.
//   - Never retry in a tight loop. The timestamp moves whether or not the lookup worked, so a
//     deployment with no route out dials once per TTL, not once per read.
//   - Say nothing when in doubt. A failed lookup keeps the previous answer, costs one log
//     line, and shows the administrator nothing. A build whose version is not a release
//     number (a dev build) never compares.
//
// Whether to look at all (the administrator's switch, native, an unknown runtime) is the
// caller's decision, taken before Snapshot is called: off means no outbound request. The
// switch can still go off between that decision and the dial, so Snapshot takes a check the
// refresh repeats right before it dials.
//
// This compares the running CP with what the project has published, which is exactly "am I
// behind". It is not the comparison version_info.go forbids, between the CP and the Agent,
// whose versions drift on purpose.
package releasenotice

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// GitHub is the real host. The cache carries it as a field so tests can point an
	// instance at an httptest server.
	GitHub = "https://github.com"
	// DefaultRepo is the distribution repository, the default of update.sh's AF_DIST_REPO.
	DefaultRepo = "k-k1/agent-fleet-dist"
	// TagPath is what separates the repository from the tag in a release URL.
	TagPath = "/releases/tag/"

	// TTL is how long an answer, successful or not, is kept before the next lookup.
	TTL     = 6 * time.Hour
	timeout = 10 * time.Second
)

var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// dotSegment is a path segment that would climb out of the repository in a URL.
func dotSegment(repo string) bool {
	for _, seg := range strings.Split(repo, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// Repo is the distribution repository to follow: AF_DIST_REPO (the variable update.sh
// reads) when it is an owner/name pair, otherwise DefaultRepo. The value ends up in a URL
// and in the notice's link, so anything else is ignored rather than escaped.
func Repo() string {
	if v := strings.TrimSpace(os.Getenv("AF_DIST_REPO")); repoRe.MatchString(v) && !dotSegment(v) {
		return v
	}
	return DefaultRepo
}

// Target names how a deployment of this runtime profile is upgraded, or "" where the notice
// does not apply (native, whose launcher stages updates itself, and anything unknown).
func Target(runtime string) string {
	switch runtime {
	case "local":
		return "compose"
	case "ecs", "ecs-ec2":
		return "ecs"
	case "kubernetes":
		return "kubernetes"
	}
	return ""
}

// Cache holds the last release tag read from GitHub for the whole deployment.
type Cache struct {
	// Base and Repo locate `releases/latest`: Base + "/" + Repo + "/releases/latest".
	Base, Repo string
	// Spawn runs a refresh. New hands it to a goroutine; tests run it inline so a refresh
	// has finished by the time Snapshot returns.
	Spawn func(func())
	http  *http.Client

	mu     sync.Mutex
	latest string    // version without the leading "v"; "" until a lookup worked
	at     time.Time // when the last ATTEMPT finished, successful or not
	busy   bool
}

func New(base, repo string) *Cache {
	return &Cache{
		Base:  base,
		Repo:  repo,
		Spawn: func(f func()) { go f() },
		http: &http.Client{
			Timeout: timeout,
			// The redirect IS the answer; following it would download the release page.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// ReleaseURL is the release notes page of a version.
func (c *Cache) ReleaseURL(version string) string {
	return c.Base + "/" + c.Repo + TagPath + "v" + version
}

// Expire makes the next Snapshot look again. For tests, which have no clock to move.
func (c *Cache) Expire() {
	c.mu.Lock()
	c.at = time.Now().Add(-TTL - time.Second)
	c.mu.Unlock()
}

// Busy reports whether a refresh is in flight.
func (c *Cache) Busy() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.busy
}

// Snapshot returns the last version read — "" until one has been — and starts a refresh
// when the answer is older than TTL. It never touches the network itself.
//
// stillOn, when non-nil, is asked by the refresh goroutine right before it dials, with that
// refresh's own context (never the caller's request, which is gone by then). A caller that
// read its switch as on and lost a race against the switch going off thus makes no request.
// A refresh it vetoes leaves the timestamp alone: it never looked, so the next read after
// the switch is turned on again may start one at once. An answer of false is also the answer
// when the switch cannot be read, so a store that is down costs a lookup, not a leak.
func (c *Cache) Snapshot(stillOn func(context.Context) bool) string {
	c.mu.Lock()
	start := !c.busy && time.Since(c.at) >= TTL
	if start {
		c.busy = true
	}
	c.mu.Unlock()
	if start {
		c.Spawn(func() { c.refresh(stillOn) })
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest
}

func (c *Cache) refresh(stillOn func(context.Context) bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if stillOn != nil && !stillOn(ctx) {
		c.mu.Lock()
		c.busy = false
		c.mu.Unlock()
		return
	}
	v, err := c.fetch(ctx)
	c.mu.Lock()
	c.busy = false
	c.at = time.Now()
	if err == nil {
		c.latest = v
	}
	c.mu.Unlock()
	// Logged after the unlock: a log sink that stalls must not hold up every reader.
	if err != nil {
		log.Printf("release notice: latest release lookup failed: %v", err)
	}
}

// fetch reads the `releases/latest` redirect and returns the version it names.
func (c *Cache) fetch(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.Base+"/"+c.Repo+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "agent-fleet")
	res, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	_ = res.Body.Close()
	if res.StatusCode < 300 || res.StatusCode >= 400 {
		// 200 means the repository has no release to redirect to; 404, 403 and 5xx are
		// plain failures. None of them names a version.
		return "", errors.New("releases/latest answered HTTP " + strconv.Itoa(res.StatusCode))
	}
	// A relative Location is valid HTTP; resolve it against the request before reading it.
	loc, err := req.URL.Parse(res.Header.Get("Location"))
	if err != nil {
		return "", err
	}
	return VersionFromLocation(loc.String())
}

// VersionFromLocation extracts "0.55.0" from a Location ending in `/releases/tag/v0.55.0`.
// Release tags are `v`-prefixed (install.sh and update.sh build their URLs that way), and
// ReleaseURL rebuilds the link from the version, so a tag without the `v` is an error rather
// than a link to a page that may not exist. So is a tag that is not a release number, or a
// prerelease: GitHub's `latest` never names one, and a stray tag must never become a notice.
func VersionFromLocation(loc string) (string, error) {
	u, err := url.Parse(loc)
	if err != nil {
		return "", err
	}
	i := strings.LastIndex(u.Path, TagPath)
	if i < 0 {
		return "", errors.New("releases/latest redirected to " + strconv.Quote(u.Path) + ", not a tag")
	}
	tag := u.Path[i+len(TagPath):]
	if strings.TrimSpace(tag) != tag || strings.ContainsAny(tag, " \t\r\n") {
		return "", errors.New("latest tag " + strconv.Quote(tag) + " carries whitespace")
	}
	if _, pre, ok := Parse(tag); !ok || pre != "" || !strings.HasPrefix(tag, "v") {
		return "", errors.New("latest tag " + strconv.Quote(tag) + " is not a v-prefixed release number")
	}
	return strings.TrimPrefix(tag, "v"), nil
}

var versionRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(-[0-9A-Za-z.-]+)?$`)

// Parse reads "0.55.0", "v0.55.0" or "0.55.0-rc1". ok is false for anything else ("dev"
// included), which callers treat as "cannot compare".
func Parse(s string) (core [3]int, pre string, ok bool) {
	m := versionRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return core, "", false
	}
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return core, "", false
		}
		core[i] = n
	}
	return core, m[4], true
}

// IsNewer reports whether `latest` is ahead of `current`. A prerelease build of the same
// number counts as behind its release. Anything unparsable is "no": a notice must never be
// shown on a guess.
func IsNewer(latest, current string) bool {
	lc, lpre, lok := Parse(latest)
	cc, cpre, cok := Parse(current)
	if !lok || !cok {
		return false
	}
	for i := range lc {
		if lc[i] != cc[i] {
			return lc[i] > cc[i]
		}
	}
	return lpre == "" && cpre != ""
}
