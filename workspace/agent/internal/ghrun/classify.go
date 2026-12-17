package ghrun

import (
	"bytes"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// maxLine is how much of one stderr line is held. A longer one (a GraphQL 5xx carries the whole HTML
// error page in its line) is looked at in pieces that overlap by overlap bytes.
const (
	maxLine = 8 << 10
	overlap = 64
)

// How gh 2.107.0 words an HTTP status:
//
//	HTTP 503: Service Unavailable (https://api.github.com/…)   a REST or GraphQL call; often prefixed
//	non-200 OK status code: 502 Bad Gateway body: "…"          a GraphQL query or mutation, without a URL
//	gh: HTTP 503        gh: Server Error (HTTP 503)            `gh api`, without a URL
//
// `gh api` uses only the last form, and prints the API's own text as "gh: …" (several lines for a
// message or an error list with line breaks); the other commands print it as "GraphQL: …" when the
// call itself was answered with 200. A status quoted in such text is not gh's report.
var (
	anyStatus   = regexp.MustCompile(`\b(?:HTTP|status code:?) ([0-9]{3})\b`)
	withURL     = regexp.MustCompile(`\bHTTP (5[0-9]{2})(?:: .*)? \((https?://\S+)\)$`)
	fromGraphQL = regexp.MustCompile(`\bnon-200 OK status code: (5[0-9]{2})\b`)
	apiBare     = regexp.MustCompile(`^gh: HTTP (5[0-9]{2})$`)
	apiMessage  = regexp.MustCompile(` \(HTTP (5[0-9]{2})\)$`)
)

// classifier reads gh's stderr as it passes and remembers whether it reported an upstream 5xx.
// Its memory is one piece of a line, whatever gh writes.
type classifier struct {
	// api is set for `gh api`, which words its errors in its own way.
	api  bool
	line []byte
	// long is set while line holds a later piece of a longer line.
	long bool
	// body is set for the rest of a line once the status of a failed GraphQL call was found: what
	// follows is the response body.
	body bool
	// message is set from the first "gh: " line of `gh api` on.
	message bool
	// other is set by any status that is not a 5xx, and by a GraphQL error in an answered call. An API message can quote one ("HTTP 500" in a
	// 422, possibly on a line of its own), and then the failure is not GitHub's: no hint.
	other bool
	// status is the last 5xx gh reported ("" for none) and url the address in that report, if any.
	status, url string
}

func (c *classifier) Write(p []byte) {
	for len(p) > 0 {
		chunk, rest, ended := bytes.Cut(p, []byte{'\n'})
		for len(chunk) > 0 {
			n := min(maxLine-len(c.line), len(chunk))
			c.line = append(c.line, chunk[:n]...)
			chunk = chunk[n:]
			if len(c.line) == maxLine {
				c.look(false)
				c.line = c.line[:copy(c.line, c.line[maxLine-overlap:])]
				c.long = true
			}
		}
		if ended {
			c.look(true)
			c.line, c.long, c.body = c.line[:0], false, false
		}
		p = rest
	}
}

// look classifies the held piece; end tells that the line ends with it.
func (c *classifier) look(end bool) {
	if c.body {
		return
	}
	line := strings.TrimRight(string(c.line), "\r")
	if !c.api {
		// GitHub answered a call that ends in "GraphQL: …"; from there on it is its text, which may
		// have more lines.
		answered := strings.Index(line, "GraphQL: ")
		if m := fromGraphQL.FindStringSubmatchIndex(line); m != nil && (answered < 0 || m[0] < answered) {
			c.status, c.url, c.body = line[m[2]:m[3]], "", true
			line = line[:m[1]]
		} else if answered >= 0 {
			c.other = true
		}
	}
	for _, m := range anyStatus.FindAllStringSubmatch(line, -1) {
		if m[1][0] != '5' {
			c.other = true
		}
	}
	c.message = c.message || c.api && !c.long && strings.HasPrefix(line, "gh: ")
	if !end {
		return
	}
	if !c.api {
		if m := withURL.FindStringSubmatch(line); m != nil && !c.long {
			c.status, c.url = m[1], m[2]
		}
		return
	}
	if !c.message {
		return
	}
	if m := apiBare.FindStringSubmatch(line); m != nil && !c.long {
		c.status, c.url = m[1], ""
	} else if m := apiMessage.FindStringSubmatch(line); m != nil {
		c.status, c.url = m[1], ""
	}
}

// upstream5xx returns the 5xx gh reported and the URL it named, after the last byte was written.
func (c *classifier) upstream5xx() (status, url string) {
	if len(c.line) > 0 {
		c.look(true)
		c.line = c.line[:0]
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
// it, then what `gh api` was told on its command line. Otherwise every host named by GH_HOST, -R and
// GH_REPO has to be github.com, and unless one of the first two names it gh must have no account
// elsewhere: it picks another host by itself only then. When in doubt, it answers false.
func targetsGitHub(reported string, args []string, getenv func(string) string) bool {
	if reported != "" {
		u, err := url.Parse(reported)
		return err == nil && isGitHub(u.Hostname())
	}
	hosts := []string{getenv("GH_HOST")}
	if len(args) > 0 && args[0] == "api" {
		host, absolute, ok := apiTarget(args[1:])
		switch {
		case !ok:
			return false
		case absolute:
			return isGitHub(host)
		case host != "":
			hosts = []string{host}
		}
	} else {
		// Not every command reads GH_REPO, so it can speak against github.com but not for it.
		// `gh api` takes only placeholders from it.
		if h := repoHost(getenv("GH_REPO")); h != "" && !isGitHub(h) {
			return false
		}
		hosts = append(hosts, repoFlagHosts(args)...)
	}
	named := false
	for _, h := range hosts {
		if h == "" {
			continue
		}
		if !isGitHub(h) {
			return false
		}
		named = true
	}
	accounts, redirected := logins(getenv)
	return !redirected && (named || !accounts)
}

// The flags of `gh api` (2.107.0) that take a value, and those that do not.
var (
	apiValueFlags = map[string]bool{
		"hostname": true, "method": true, "field": true, "raw-field": true, "header": true,
		"preview": true, "input": true, "template": true, "jq": true, "cache": true,
	}
	apiBoolFlags = map[string]bool{
		"include": true, "slurp": true, "paginate": true, "silent": true, "verbose": true,
		"allow-escape-sequences": true, "help": true,
	}
)

const (
	apiValueShorthands = "XFfHptq"
	apiBoolShorthands  = "ih"
)

// apiTarget reads the arguments of `gh api` as gh does: the host of an absolute URL given as the
// endpoint (absolute), else of the last --hostname ("" without one). ok is false for a flag it
// does not know, because what follows may then be a value or the endpoint.
func apiTarget(args []string) (host string, absolute, ok bool) {
	endpoint, seen := "", false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if !seen && i+1 < len(args) {
				endpoint, seen = args[i+1], true
			}
			i = len(args)
		case strings.HasPrefix(a, "--"):
			name, value, inline := strings.Cut(a[2:], "=")
			switch {
			case apiValueFlags[name]:
				if !inline {
					i++
					if i < len(args) {
						value = args[i]
					}
				}
				if name == "hostname" {
					host = value
				}
			case !apiBoolFlags[name]:
				return "", false, false
			}
		case len(a) > 1 && a[0] == '-':
			for j := 1; j < len(a); j++ {
				if strings.IndexByte(apiValueShorthands, a[j]) >= 0 {
					if j == len(a)-1 {
						i++
					}
					break
				}
				if strings.IndexByte(apiBoolShorthands, a[j]) < 0 {
					return "", false, false
				}
				if j+1 < len(a) && a[j+1] == '=' { // -i=false
					break
				}
			}
		case !seen:
			endpoint, seen = a, true
		}
	}
	if strings.Contains(endpoint, "://") {
		return repoHost(endpoint), true, true
	}
	return host, false, true
}

// repoFlagHosts are the hosts that -R / --repo may name. A value of another flag can look like one;
// that can only add a host, and every host has to be github.com.
func repoFlagHosts(args []string) []string {
	var hosts []string
	for i, a := range args {
		switch {
		case a == "-R" || a == "--repo":
			if i+1 < len(args) {
				hosts = append(hosts, repoHost(args[i+1]))
			}
		case strings.HasPrefix(a, "--repo="):
			hosts = append(hosts, repoHost(strings.TrimPrefix(a, "--repo=")))
		case strings.HasPrefix(a, "-R"):
			hosts = append(hosts, repoHost(strings.TrimPrefix(strings.TrimPrefix(a, "-R"), "=")))
		}
	}
	return hosts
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

// logins reads what gh is signed in to: whether it has, or may have, credentials for a host other
// than github.com, and whether an api_host sends a host's API calls somewhere else.
func logins(getenv func(string) string) (other, redirected bool) {
	other = getenv("GH_ENTERPRISE_TOKEN") != "" || getenv("GITHUB_ENTERPRISE_TOKEN") != ""
	dir := getenv("GH_CONFIG_DIR")
	if dir == "" {
		if x := getenv("XDG_CONFIG_HOME"); x != "" {
			dir = filepath.Join(x, "gh")
		} else {
			dir = filepath.Join(getenv("HOME"), ".config", "gh")
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if errors.Is(err, os.ErrNotExist) {
		return other, false
	}
	// Only the host names and whether one has an api_host; the file also holds tokens.
	var hosts map[string]map[string]yaml.Node
	if err != nil || yaml.Unmarshal(b, &hosts) != nil {
		return true, true
	}
	for name, host := range hosts {
		if !isGitHub(name) {
			other = true
		}
		if _, ok := host["api_host"]; ok {
			redirected = true
		}
	}
	return other, redirected
}
