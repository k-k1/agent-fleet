package mcpx

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// mcp-run is the credential-injecting launcher for external ops MCP servers
// (docs/log/25 Phase 1). An MCP config references `workspace-agent mcp-run <provider>`
// instead of embedding the provider's API key, so no secret is ever written into
// a claude/.claude.json MCP config. The wrapper loads the encrypted store at
// spawn, sets the provider's env vars into ONLY the child process, and execs the
// real server (uvx pagerduty-mcp). This mirrors the git cred-helper idiom: the
// secret lives solely in secrets.enc and is materialized on demand, never on disk
// as plaintext. If no credential is configured, it exits non-zero so claude simply
// reports the server as unavailable (the assistant just has no PagerDuty tools).

// RunSubcommand handles `workspace-agent mcp-run <provider>[:<connection id>] [extra args...]`.
// Grafana, CloudWatch and AWS can hold several connections (#5778): the id picks one, and none
// picks the first, which is the only one a reference written before #5778 can mean.
func RunSubcommand(args []string) {
	dropUnexpandedEnv()
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "mcp-run: provider required (e.g. pagerduty)")
		os.Exit(2)
	}
	provider, connID, err := parseMCPRunTarget(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run: %v\n", err)
		os.Exit(2)
	}
	extra := args[1:]
	switch provider {
	case "pagerduty":
		runPagerDutyMCP(extra)
	case "grafana":
		runGrafanaMCP(connID, extra)
	case "cloudwatch":
		runCloudWatchMCP(connID, extra)
	case "aws":
		runAWSMCP(connID, extra)
	}
}

// parseMCPRunTarget splits `<provider>[:<connection id>]` and refuses what no provider can
// serve: an unknown provider, an empty id, and an id for PagerDuty, which has one connection.
func parseMCPRunTarget(arg string) (provider, connID string, err error) {
	provider, connID, hasID := strings.Cut(arg, ":")
	switch provider {
	case "pagerduty":
		if hasID {
			return "", "", fmt.Errorf("pagerduty has one connection and takes no id")
		}
	case "grafana", "cloudwatch", "aws":
		if hasID && connID == "" {
			return "", "", fmt.Errorf("empty connection id in %q", arg)
		}
	default:
		return "", "", fmt.Errorf("unknown provider %q", provider)
	}
	return provider, connID, nil
}

// runPagerDutyMCP execs `uvx pagerduty-mcp` with the stored API key injected as
// env. Read-only by default: --enable-write-tools is never passed here, so the
// server advertises only read tools regardless of the key's own scope.
func runPagerDutyMCP(extra []string) {
	s, err := secrets.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run pagerduty: load secrets: %v\n", err)
		os.Exit(1)
	}
	if s.PagerDuty == nil || s.PagerDuty.APIKey == "" {
		fmt.Fprintln(os.Stderr, "mcp-run pagerduty: no PagerDuty connection configured")
		os.Exit(1)
	}
	env := append(os.Environ(), "PAGERDUTY_USER_API_KEY="+s.PagerDuty.APIKey)
	if s.PagerDuty.Host != "" {
		env = append(env, "PAGERDUTY_API_HOST="+s.PagerDuty.Host)
	}
	uvx, err := uvxPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run pagerduty: %v\n", err)
		os.Exit(1)
	}
	argv := append([]string{uvx, "pagerduty-mcp"}, extra...)
	// exec replaces this process so stdio (JSON-RPC) is wired straight to the MCP
	// server; the injected key exists only in the exec'd child's env.
	if err := syscall.Exec(uvx, argv, env); err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run pagerduty: exec %s: %v\n", uvx, err)
		os.Exit(1)
	}
}

// withEnv returns base with every KEY=value in kv set exactly once. Appending to
// os.Environ() would leave a duplicate name, and a Go child's os.Getenv takes the
// FIRST one, so an inherited value would silently beat the injected one.
func withEnv(base []string, kv ...string) []string {
	drop := make(map[string]bool, len(kv))
	for _, e := range kv {
		k, _, _ := strings.Cut(e, "=")
		drop[k] = true
	}
	out := make([]string, 0, len(base)+len(kv))
	for _, e := range base {
		if k, _, _ := strings.Cut(e, "="); !drop[k] {
			out = append(out, e)
		}
	}
	return append(out, kv...)
}

// runGrafanaMCP execs the mcp-grafana binary (baked into the image) with the
// stored URL + service-account token injected as env. Read-only is enforced
// here, not in the MCP config: -disable-write -disable-admin are always
// prepended, so the config's wrapper reference alone can never yield write
// tools. Works unchanged for self-hosted / Grafana Cloud / Amazon Managed
// Grafana — AMG auth is the same Bearer service-account token (docs/log/25 AMG study).
func runGrafanaMCP(connID string, extra []string) {
	s, err := secrets.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run grafana: load secrets: %v\n", err)
		os.Exit(1)
	}
	c, _, err := pickOpsConn("Grafana", connID, s.GrafanaConns(), grafanaMeta)
	if err == nil && (c.URL == "" || c.Token == "") {
		err = fmt.Errorf("the Grafana connection %q has no URL or token", c.ID)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run grafana: %v\n", err)
		os.Exit(1)
	}
	env := withEnv(os.Environ(),
		"GRAFANA_URL="+c.URL,
		"GRAFANA_SERVICE_ACCOUNT_TOKEN="+c.Token,
		// mcp-grafana 2.x reports anonymous usage statistics unless told not to;
		// a workspace must not phone home on the user's behalf.
		"GRAFANA_USAGE_STATS=disabled",
		"DO_NOT_TRACK=1",
	)
	bin, err := grafanaMCPPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run grafana: %v\n", err)
		os.Exit(1)
	}
	argv := append([]string{bin, "-disable-write", "-disable-admin"}, extra...)
	if err := syscall.Exec(bin, argv, env); err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run grafana: exec %s: %v\n", bin, err)
		os.Exit(1)
	}
}

// runCloudWatchMCP execs the awslabs CloudWatch MCP server with the stored AWS
// profile/region set as env. No secret is injected — the server reads the AWS
// credential chain (the user's SSO login, same as ssm sessions), so an expired
// SSO session surfaces as per-tool errors and the fix is `aws sso login`. The
// server is read-only by design (all tools are read/analyze; verified v0.1.8),
// so no disable flags are needed.
func runCloudWatchMCP(connID string, extra []string) {
	s, err := secrets.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run cloudwatch: load secrets: %v\n", err)
		os.Exit(1)
	}
	c, _, err := pickOpsConn("CloudWatch", connID, s.CloudWatchConns(), cloudWatchMeta)
	if err == nil && c.Profile == "" {
		err = fmt.Errorf("the CloudWatch connection %q has no AWS profile", c.ID)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run cloudwatch: %v\n", err)
		os.Exit(1)
	}
	// withEnv, not append: an inherited AWS_PROFILE or AWS_CONFIG_FILE would stay beside ours,
	// and a child that reads the first one would use it.
	env := withEnv(os.Environ(), "AWS_PROFILE="+c.Profile)
	if c.Region != "" {
		env = withEnv(env, "AWS_REGION="+c.Region, "AWS_DEFAULT_REGION="+c.Region)
	}
	// SSM-linked profiles live in per-session isolated configs, not ~/.aws/config
	// (internal/agents/ssm/config.go), so regenerate a durable ops config from the stored SSO
	// meta and point boto3 at it. Idempotent per spawn — survives clean-home.
	// The file is the launch's own (writeOpsRunAWSConfig), never the login file the Agent
	// rewrites when the connections change.
	if c.StartURL != "" {
		cfg, err := writeOpsRunAWSConfig("cloudwatch", c.ID, c.AWSProfileRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mcp-run cloudwatch: write aws config: %v\n", err)
			os.Exit(1)
		}
		env = withEnv(env, "AWS_CONFIG_FILE="+cfg)
	}
	if os.Getenv("FASTMCP_LOG_LEVEL") == "" {
		env = append(env, "FASTMCP_LOG_LEVEL=ERROR")
	}
	// Baked entrypoint first (uv tool install in the image); uvx as the dev /
	// old-image fallback (fetches from PyPI on first run).
	if p, err := exec.LookPath("awslabs.cloudwatch-mcp-server"); err == nil {
		argv := append([]string{p}, extra...)
		if err := syscall.Exec(p, argv, env); err != nil {
			fmt.Fprintf(os.Stderr, "mcp-run cloudwatch: exec %s: %v\n", p, err)
			os.Exit(1)
		}
	}
	uvx, err := uvxPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run cloudwatch: %v\n", err)
		os.Exit(1)
	}
	// Pin the PyPI fetch to the verified version (versions.json) — on a lean
	// rootfs this fallback IS the normal path, and an unpinned uvx would pull
	// whatever latest is (docs/log/35 §35.7.2-6). No pin (dev build) = latest.
	pkg := "awslabs.cloudwatch-mcp-server"
	if pin := readBuildPins()["cloudwatch_mcp"]; pin != "" {
		pkg += "==" + pin
	}
	argv := append([]string{uvx, pkg}, extra...)
	if err := syscall.Exec(uvx, argv, env); err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run cloudwatch: exec %s: %v\n", uvx, err)
		os.Exit(1)
	}
}

// opsAWSConfigPath is the durable aws config generated for an ops integration that
// rides an SSO profile (id = the integration id: "cloudwatch" / "aws") — a sibling
// of the per-session ~/.aws/af-sessions/*.config files, but persistent and
// session-independent. The SSO token cache stays in the shared ~/.aws/sso/cache, so
// a login done in an SSM session (or via `AWS_CONFIG_FILE=<this> aws sso login`) is
// reused here, and by the other integrations too.
func opsAWSConfigPath(id string) string {
	return filepath.Join(homeDir(), ".aws", "af-ops", id+".config")
}

// WriteOpsAWSConfig (re)generates the durable ops aws config from the stored SSO
// meta. Idempotent; called at connect time and at Agent start (SyncOpsAWSConfigs), so it
// self-heals after a clean-home.
func WriteOpsAWSConfig(id string, p secrets.AWSProfileRef) error {
	return writeSSMConfig(opsAWSConfigPath(id), session.SSMMeta{
		Profile:   p.Profile,
		StartURL:  p.StartURL,
		SSORegion: p.SSORegion,
		AccountID: p.AccountID,
		RoleName:  p.RoleName,
		Region:    p.Region,
	})
}

// AWS MCP (Agent Toolkit for AWS) — the server is AWS-operated and remote, reached
// over Streamable HTTP with SigV4 auth. The registry's own remote transport can't
// express that (it only carries static headers, docs/log/48 §3.1), so the integration is
// the official stdio proxy: mcp-proxy-for-aws signs each call with the local
// credential chain. That also keeps the "credential never lands in an MCP config"
// property of the other builtins for free — there is no credential to write down.
const (
	awsMCPPackage         = "mcp-proxy-for-aws"
	AWSMCPDefaultEndpoint = "us-east-1" // the other published region is eu-central-1
)

// awsMCPEndpointURL builds the SigV4 MCP endpoint for a service region. Endpoint
// region ≠ resource region: this is where the MCP service itself runs.
func awsMCPEndpointURL(region string) string {
	if region == "" {
		region = AWSMCPDefaultEndpoint
	}
	return "https://aws-mcp." + region + ".api.aws/mcp"
}

// AWSMCPArgs builds the proxy's argv tail from the stored connection.
//
//   - --read-only unless the member opted into writes. Without it the server offers
//     call_aws (any of ~15,000 AWS API actions) and run_script (arbitrary code), and
//     the container is untrusted by design (reference/security.md §4.1-4.3).
//   - --retries: the first connect to the endpoint has been seen to fail once with a
//     transport read error and then succeed. From inside a CLI that reads as "the MCP
//     server is broken", so let the proxy retry rather than the human.
//   - --metadata AWS_REGION: the member's RESOURCE region, which the server uses to
//     scope calls. Distinct from the signing region (env, = the endpoint region).
func AWSMCPArgs(c *secrets.AWSConn, extra []string) []string {
	args := []string{awsMCPEndpointURL(c.Endpoint), "--retries", "3"}
	if !c.Write {
		args = append(args, "--read-only")
	}
	if c.Region != "" {
		args = append(args, "--metadata", "AWS_REGION="+c.Region)
	}
	return append(args, extra...)
}

// runAWSMCP execs the AWS MCP proxy against the stored profile. Same no-secret story
// as CloudWatch: SigV4 comes off the credential chain, so an expired SSO login
// surfaces as per-tool errors and the fix is `aws sso login`. The flags are in
// AWSMCPArgs above.
func runAWSMCP(connID string, extra []string) {
	s, err := secrets.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run aws: load secrets: %v\n", err)
		os.Exit(1)
	}
	c, _, err := pickOpsConn("AWS", connID, s.AWSConns(), awsMeta)
	if err == nil && c.Profile == "" {
		err = fmt.Errorf("the AWS connection %q has no AWS profile", c.ID)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run aws: %v\n", err)
		os.Exit(1)
	}
	env := withEnv(os.Environ(), "AWS_PROFILE="+c.Profile)
	// AWS_REGION here is the SIGNING region and must match the endpoint, not the
	// member's resource region — that one rides along as request metadata below.
	endpoint := c.Endpoint
	if endpoint == "" {
		endpoint = AWSMCPDefaultEndpoint
	}
	env = withEnv(env, "AWS_REGION="+endpoint, "AWS_DEFAULT_REGION="+endpoint)
	if c.StartURL != "" {
		cfg, err := writeOpsRunAWSConfig("aws", c.ID, c.AWSProfileRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mcp-run aws: write aws config: %v\n", err)
			os.Exit(1)
		}
		env = withEnv(env, "AWS_CONFIG_FILE="+cfg)
	}
	args := AWSMCPArgs(&c, extra)
	// Baked entrypoint first (uv tool install in the image); uvx as the dev / lean
	// rootfs fallback, pinned to the verified version (docs/log/35 §35.7.2-6).
	if p, err := exec.LookPath(awsMCPPackage); err == nil {
		argv := append([]string{p}, args...)
		if err := syscall.Exec(p, argv, env); err != nil {
			fmt.Fprintf(os.Stderr, "mcp-run aws: exec %s: %v\n", p, err)
			os.Exit(1)
		}
	}
	uvx, err := uvxPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run aws: %v\n", err)
		os.Exit(1)
	}
	pkg := awsMCPPackage
	if pin := readBuildPins()["aws_mcp_proxy"]; pin != "" {
		pkg += "==" + pin
	}
	argv := append([]string{uvx, pkg}, args...)
	if err := syscall.Exec(uvx, argv, env); err != nil {
		fmt.Fprintf(os.Stderr, "mcp-run aws: exec %s: %v\n", uvx, err)
		os.Exit(1)
	}
}

// grafanaMCPPath resolves the mcp-grafana binary: PATH (the image bakes it into
// /usr/local/bin) first, the per-user installs next (~/.local/bin from Phase 0,
// ~/.local/share/agent-fleet/bin from the on-demand installer), and as the last
// resort it downloads the pinned release on the spot (lean rootfs — the bake is
// absent by design; docs/log/35 §35.7.2-6).
func grafanaMCPPath() (string, error) {
	if p, err := exec.LookPath("mcp-grafana"); err == nil {
		return p, nil
	}
	if home := homeDir(); home != "" {
		for _, p := range []string{
			filepath.Join(home, ".local", "bin", "mcp-grafana"),
			filepath.Join(agentFleetShareDir(), "bin", "mcp-grafana"),
		} {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, nil
			}
		}
	}
	if p, err := installGrafanaMCP(readBuildPins()["mcp_grafana"]); err == nil {
		return p, nil
	} else {
		return "", fmt.Errorf("mcp-grafana not found and on-demand install failed: %v", err)
	}
}

// uvxPath resolves the uvx launcher: PATH first, then the per-user install under
// ~/.local/bin (uv installed via `pip install --user uv` persists there across
// container recreation).
func uvxPath() (string, error) {
	if p, err := exec.LookPath("uvx"); err == nil {
		return p, nil
	}
	if home := homeDir(); home != "" {
		p := filepath.Join(home, ".local", "bin", "uvx")
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("uvx not found (install with `pip install --user uv`)")
}
