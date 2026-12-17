package ghrun

import (
	"bufio"
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// maxLine is how much of one stderr line is looked at. The rest is relayed but not classified:
// a GraphQL 5xx carries the whole HTML error page in its line.
const maxLine = 8 << 10

// How gh 2.107.0 words an HTTP status:
//
//	HTTP 503: Service Unavailable (https://api.github.com/…)   a REST or GraphQL call; often prefixed
//	gh: HTTP 503        gh: Server Error (HTTP 503)            `gh api`, without a URL
//	non-200 OK status code: 502 Bad Gateway body: "…"          a GraphQL query or mutation, without a URL
var (
	anyStatus  = regexp.MustCompile(`\b(?:HTTP|status code:?) ([0-9]{3})\b`)
	withURL    = regexp.MustCompile(`\bHTTP (5[0-9]{2})(?:: .*)? \((https?://\S+)\)$`)
	fromAPI    = regexp.MustCompile(`^gh: (?:.* \(HTTP (5[0-9]{2})\)|HTTP (5[0-9]{2}))$`)
	fromGraphQ = regexp.MustCompile(`\bnon-200 OK status code: (5[0-9]{2})\b`)
)

// classifier reads gh's stderr as it passes and remembers whether it reported an upstream 5xx.
// Its memory is one line head, whatever gh writes.
type classifier struct {
	line []byte
	// other is set by any status that is not a 5xx. An API message can quote one ("HTTP 500" in a
	// 422, possibly on a line of its own), and then the failure is not GitHub's: no hint.
	other bool
	// status is the last 5xx gh reported ("" for none) and url the address in that report, if any.
	status, url string
}

func (c *classifier) Write(p []byte) {
	for len(p) > 0 {
		chunk, rest, ended := bytes.Cut(p, []byte{'\n'})
		if room := maxLine - len(c.line); room > 0 {
			c.line = append(c.line, chunk[:min(room, len(chunk))]...)
		}
		if ended {
			c.endLine()
		}
		p = rest
	}
}

func (c *classifier) endLine() {
	line := strings.TrimRight(string(c.line), "\r")
	c.line = c.line[:0]
	for _, m := range anyStatus.FindAllStringSubmatch(line, -1) {
		if m[1][0] != '5' {
			c.other = true
		}
	}
	if m := withURL.FindStringSubmatch(line); m != nil {
		c.status, c.url = m[1], m[2]
	} else if m := fromAPI.FindStringSubmatch(line); m != nil {
		c.status, c.url = m[1]+m[2], ""
	} else if m := fromGraphQ.FindStringSubmatch(line); m != nil {
		c.status, c.url = m[1], ""
	}
}

// upstream5xx returns the 5xx gh reported and the URL it named, after the last byte was written.
func (c *classifier) upstream5xx() (status, url string) {
	if len(c.line) > 0 {
		c.endLine()
	}
	if c.other {
		return "", ""
	}
	return c.status, c.url
}

// isGitHub reports whether a gh host name is github.com, whose outages the status page covers.
// A *.ghe.com tenancy and a GitHub Enterprise Server are not.
func isGitHub(host string) bool {
	host = strings.ToLower(host)
	return host == "github.com" || strings.HasSuffix(host, ".github.com")
}

// targetsGitHub reports whether the failed call went to github.com. The URL gh reported settles
// it. Without one a host named on the command line does, then one in GH_REPO / GH_HOST, and last
// what gh is signed in to: gh only picks another host by itself when it has an account there.
// When in doubt, it answers false.
func targetsGitHub(reported string, args []string, getenv func(string) string) bool {
	if reported != "" {
		u, err := url.Parse(reported)
		return err == nil && isGitHub(u.Hostname())
	}
	if h := flagHost(args); h != "" {
		return isGitHub(h)
	}
	named := false
	for _, h := range []string{repoHost(getenv("GH_REPO")), getenv("GH_HOST")} {
		if h == "" {
			continue
		}
		if !isGitHub(h) {
			return false
		}
		named = true
	}
	return named || !otherAccount(getenv)
}

// flagHost is the host --hostname, a host-qualified -R / --repo or the absolute URL given to
// `gh api` names, "" for none.
func flagHost(args []string) string {
	host := ""
	if len(args) > 0 && args[0] == "api" {
		for _, a := range args[1:] {
			if strings.HasPrefix(a, "https://") || strings.HasPrefix(a, "http://") {
				return repoHost(a)
			}
		}
	}
	for i := 0; i < len(args) && args[i] != "--"; i++ {
		a := args[i]
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		switch {
		case a == "--hostname":
			host = next
		case strings.HasPrefix(a, "--hostname="):
			host = strings.TrimPrefix(a, "--hostname=")
		case a == "-R" || a == "--repo":
			host = repoHost(next)
		case strings.HasPrefix(a, "--repo="):
			host = repoHost(strings.TrimPrefix(a, "--repo="))
		case strings.HasPrefix(a, "-R"):
			host = repoHost(strings.TrimPrefix(strings.TrimPrefix(a, "-R"), "="))
		default:
			continue
		}
		if host != "" {
			return host
		}
	}
	return ""
}

// repoHost is the host in a repository as gh accepts it: HOST/OWNER/REPO, a URL or git@HOST:….
// OWNER/REPO names none.
func repoHost(repo string) string {
	if strings.Contains(repo, "://") {
		u, err := url.Parse(repo)
		if err != nil {
			return ""
		}
		return u.Hostname()
	}
	if user, rest, ok := strings.Cut(repo, "@"); ok && !strings.Contains(user, "/") {
		host, _, _ := strings.Cut(rest, ":")
		return host
	}
	if parts := strings.Split(repo, "/"); len(parts) == 3 {
		return parts[0]
	}
	return ""
}

// otherAccount reports whether gh has, or may have, credentials for a host other than github.com.
func otherAccount(getenv func(string) string) bool {
	if getenv("GH_ENTERPRISE_TOKEN") != "" || getenv("GITHUB_ENTERPRISE_TOKEN") != "" {
		return true
	}
	dir := getenv("GH_CONFIG_DIR")
	if dir == "" {
		if x := getenv("XDG_CONFIG_HOME"); x != "" {
			dir = filepath.Join(x, "gh")
		} else {
			dir = filepath.Join(getenv("HOME"), ".config", "gh")
		}
	}
	f, err := os.Open(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		return !os.IsNotExist(err)
	}
	defer f.Close()
	// Only the top-level keys are looked at; they are the host names.
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		key, _, ok := strings.Cut(sc.Text(), ":")
		if !ok || key == "" || strings.ContainsAny(key[:1], " \t#") {
			continue
		}
		if !isGitHub(strings.Trim(key, `"' `)) {
			return true
		}
	}
	return sc.Err() != nil
}
