package ghrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpstream5xxInGhsOwnWords(t *testing.T) {
	const graphql = "https://api.github.com/graphql"
	long := strings.Repeat("x", 3*maxLine)
	for name, c := range map[string]struct {
		api             bool
		in, status, url string
	}{
		"rest":              {in: "HTTP 502: Bad Gateway (https://api.github.com/repos/o/r)\n", status: "502", url: "https://api.github.com/repos/o/r"},
		"no message":        {in: "HTTP 500 (" + graphql + ")\n", status: "500", url: graphql},
		"prefixed":          {in: "failed to get run: HTTP 503: Service Unavailable (" + graphql + ")\n", status: "503", url: graphql},
		"parentheses":       {in: "HTTP 503: try (later) (" + graphql + ")\n", status: "503", url: graphql},
		"no newline":        {in: "HTTP 503: x (" + graphql + ")", status: "503", url: graphql},
		"after other lines": {in: "Creating pull request\r\n\nHTTP 504: x (" + graphql + ")\r\n", status: "504", url: graphql},
		"graphql query":     {in: `non-200 OK status code: 502 Bad Gateway body: "<html>` + long + "\"\n", status: "502"},

		"a body with other text": {in: `non-200 OK status code: 503 Service Unavailable body: "GraphQL: down HTTP 404 ` + long + " GraphQL: HTTP 404\"\n", status: "503"},

		"api":                        {api: true, in: "gh: HTTP 503\n", status: "503"},
		"api message":                {api: true, in: "gh: Server Error (HTTP 500)\n", status: "500"},
		"api message in two lines":   {api: true, in: "gh: Server\nError (HTTP 503)\n", status: "503"},
		"api message of any length":  {api: true, in: "gh: " + long + " (HTTP 503)\n", status: "503"},
		"api 404":                    {api: true, in: "gh: Not Found (HTTP 404)\n"},
		"api 422 quoting a 5xx":      {api: true, in: "gh: hook answered HTTP 500 (HTTP 422)\n"},
		"api 422, long and in lines": {api: true, in: "gh: bad\nHTTP 500: up (https://api.github.com/x)\n" + long + " (HTTP 422)\n"},
		"api, not a line's start":    {api: true, in: strings.Repeat("x", maxLine-overlap) + "gh: " + strings.Repeat("x", 100) + " (HTTP 503)\n"},
		"api error list":             {api: true, in: "gh: HTTP 503: up (https://api.github.com/x)\nHTTP 503: up (https://api.github.com/x)\n"},

		"422":                     {in: "HTTP 422: Validation Failed (" + graphql + ")\n"},
		"graphql 401":             {in: "non-200 OK status code: 401 Unauthorized body: \"\"\n"},
		"graphql error text":      {in: "failed: GraphQL: HTTP 503: up (https://api.github.com/x)\n"},
		"graphql 5xx text":        {in: "GraphQL: non-200 OK status code: 503 Service Unavailable\n"},
		"graphql text in lines":   {in: "GraphQL: up\nHTTP 503: up (https://api.github.com/x)\n"},
		"5xx quoted before a URL": {in: "HTTP 422: hook said HTTP 500: no (" + graphql + ")\n"},
		"5xx on a 422's own line": {in: "HTTP 422: Validation Failed (" + graphql + ")\nHTTP 500: hook (https://api.github.com/x)\n"},
		"a title":                 {in: "could not add label: 'HTTP 500' not found\n"},
		"a port":                  {in: "dial tcp 127.0.0.1:5000: connection refused\n"},
		"debug trace":             {in: "< HTTP/2.0 503 Service Unavailable\n"},
		"nothing":                 {},
	} {
		// Whatever way the bytes arrive in.
		for _, size := range []int{1, 7, 1 << 20} {
			cl := classifier{api: c.api}
			for rest := c.in; rest != ""; {
				n := min(size, len(rest))
				cl.Write([]byte(rest[:n]))
				rest = rest[n:]
			}
			if status, url := cl.upstream5xx(); status != c.status || url != c.url {
				t.Errorf("%s by %d: got (%q, %q), want (%q, %q)", name, size, status, url, c.status, c.url)
			}
			if cap(cl.line) > 4*maxLine {
				t.Errorf("%s: kept %d bytes of a line", name, cap(cl.line))
			}
		}
	}
}

func TestTargetsGitHub(t *testing.T) {
	config := func(hosts string) string {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte(hosts), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	none := t.TempDir()
	onlyGitHub := config("# gh\ngithub.com:\n    user: ghe.example.com\n    users:\n        a:\n")
	both := config("github.com:\n    user: a\nghe.example.com:\n    user: a\n")
	proxied := config("github.com:\n    user: a\n    api_host: proxy.example.com\n")
	onlyGHE := config("  ghe.example.com:\n    user: a\n")
	flow := config("github.com: {user: a, api_host: proxy.example.com}\n")
	broken := config("github.com: [\n")
	const ghe = "ghe.example.com"
	for name, c := range map[string]struct {
		url  string
		args string
		env  map[string]string
		want bool
	}{
		"nothing named":                {args: "pr view 7", want: true},
		"only a github.com login":      {args: "pr view 7", env: map[string]string{"GH_CONFIG_DIR": onlyGitHub}, want: true},
		"an enterprise login":          {args: "pr view 7", env: map[string]string{"GH_CONFIG_DIR": both}},
		"an enterprise token":          {args: "pr view 7", env: map[string]string{"GH_ENTERPRISE_TOKEN": "x"}},
		"url":                          {url: "https://api.github.com/graphql", env: map[string]string{"GH_HOST": ghe}, want: true},
		"uploads":                      {url: "https://uploads.github.com/x", want: true},
		"another url":                  {url: "https://" + ghe + "/api/graphql"},
		"a tenancy":                    {url: "https://api.octo.ghe.com/graphql"},
		"a look-alike":                 {url: "https://api.github.com.example.com/graphql"},
		"--hostname":                   {args: "api --hostname " + ghe + " user"},
		"--hostname=":                  {args: "api user --hostname=" + ghe},
		"--hostname over GH_HOST":      {args: "api user --hostname github.com", env: map[string]string{"GH_HOST": ghe, "GH_CONFIG_DIR": both}, want: true},
		"-R with a host":               {args: "pr view 7 -R " + ghe + "/o/r"},
		"-R joined":                    {args: "pr view 7 -R" + ghe + "/o/r"},
		"--repo=URL":                   {args: "pr view 7 --repo=https://" + ghe + "/o/r"},
		"--repo ssh":                   {args: "pr view 7 --repo git@" + ghe + ":o/r.git"},
		"-R github.com":                {args: "pr view 7 -R github.com/o/r", env: map[string]string{"GH_CONFIG_DIR": both}, want: true},
		"-R without a host":            {args: "pr view 7 -R o/r", want: true},
		"-R without a host, GH_HOST":   {args: "pr view 7 -R o/r", env: map[string]string{"GH_HOST": ghe}},
		"GH_REPO":                      {args: "pr view 7", env: map[string]string{"GH_REPO": ghe + "/o/r"}},
		"GH_REPO without a host":       {args: "pr view 7", env: map[string]string{"GH_REPO": "o/r"}, want: true},
		"GH_HOST":                      {args: "pr view 7", env: map[string]string{"GH_HOST": ghe}},
		"GH_HOST github.com":           {args: "pr view 7", env: map[string]string{"GH_HOST": "GitHub.com", "GH_CONFIG_DIR": both}, want: true},
		"api ignores GH_REPO":          {args: "api user", env: map[string]string{"GH_REPO": "github.com/o/r", "GH_CONFIG_DIR": onlyGHE}},
		"api, GH_REPO elsewhere":       {args: "api user", env: map[string]string{"GH_REPO": ghe + "/o/r"}, want: true},
		"GH_REPO may be ignored":       {args: "search repos x", env: map[string]string{"GH_REPO": "github.com/o/r", "GH_CONFIG_DIR": onlyGHE}},
		"an indented hosts.yml":        {args: "api user", env: map[string]string{"GH_CONFIG_DIR": onlyGHE}},
		"a flow-style api_host":        {args: "api user", env: map[string]string{"GH_CONFIG_DIR": flow}},
		"a broken hosts.yml":           {args: "api user", env: map[string]string{"GH_CONFIG_DIR": broken}},
		"-i=false":                     {args: "api -i=false user", want: true},
		"-i=false, then a URL":         {args: "api -i=false https://" + ghe + "/x"},
		"--include=false":              {args: "api --include=false user", want: true},
		"GH_REPO and GH_HOST disagree": {args: "api user", env: map[string]string{"GH_REPO": "github.com/o/r", "GH_HOST": ghe}},
		"api on a URL":                 {args: "api https://" + ghe + "/api/v3/user"},
		"api on a github.com URL":      {args: "api https://api.github.com/user", env: map[string]string{"GH_HOST": ghe}, want: true},
		"after --":                     {args: "api -- user --hostname " + ghe, want: true},
		"the last --hostname":          {args: "api --hostname github.com user --hostname " + ghe},
		"a value is not the endpoint":  {args: "api --template https://api.github.com https://" + ghe + "/x"},
		"a short value neither":        {args: "api -iq https://" + ghe + " user", want: true},
		"a joined short value":         {args: "api -XGET -Fa=b https://" + ghe + "/x"},
		"a value like a flag":          {args: "api -f --hostname=" + ghe + " user", want: true},
		"an unknown flag":              {args: "api --new https://api.github.com user"},
		"-R and GH_HOST disagree":      {args: "pr view 7 -R github.com/o/r", env: map[string]string{"GH_HOST": ghe}},
		"an api_host":                  {args: "api user", env: map[string]string{"GH_CONFIG_DIR": proxied}},
	} {
		getenv := func(k string) string {
			if v, ok := c.env[k]; ok {
				return v
			}
			if k == "HOME" {
				return none
			}
			return ""
		}
		if got := targetsGitHub(c.url, strings.Fields(c.args), getenv); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
