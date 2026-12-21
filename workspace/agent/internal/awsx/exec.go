package awsx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cloudexec"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// ExecOptions is one `af-aws-exec` invocation.
type ExecOptions struct {
	Profile string
	Region  string // "" = the profile's own region, unless the caller already exported one
	// Login: "auto" logs in only when a person is at a terminal to approve the code,
	// "always" logs in whenever the cached SSO login is not usable, "never" fails with
	// the command to run instead. An agent's shell has no terminal, and blocking it for
	// the whole device-code expiry would look like a hang.
	Login string
	Quiet bool
	Argv  []string
	// Account, when set, must be the profile's SSO account; anything else is refused
	// before a login or a credential is fetched. For scripts and agents that know which
	// account a command belongs to.
	Account string
	// KeepConfig hands the child the member's own AWS config and credentials files. By
	// default the child gets empty ones, so a tool that names a profile of its own
	// (Terraform's `profile =`, a CDK --profile, AWS_PROFILE in a script) fails with
	// "profile not found" instead of quietly running under that other profile.
	KeepConfig bool
	// CredentialHelper is the credential_process command of the child's one-profile
	// config (see childEnv); "" gives the child an empty config instead.
	CredentialHelper string
	// Settings and Conflicts come from the sync that preceded the run (nil when the CP
	// could not be asked). They let a Settings name that the member's own ~/.aws
	// definition shadows, or that two Settings labels share, be refused.
	Settings  map[string]Profile
	Conflicts []Conflict
	// DefaultClash is SyncResult.DefaultClash: Settings profiles held back because a
	// [DEFAULT] line would make the CLI refuse them, so the run can say why.
	DefaultClash map[string]string
	// ChainBroken is SyncResult.ChainBroken: role-chaining Settings profiles held back
	// because their source is not exported, so the run can say why.
	ChainBroken map[string]string
	// Exported is SyncResult.Usable(): the profiles this sync wrote to the managed block and
	// those it withheld from it (ADR 0126 decision 6). A Settings role chain runs only when it
	// and its source are both in it.
	Exported []string

	Stderr      io.Writer
	Interactive bool // stdin and stderr are terminals

	// ConsoleLogin lets a run with nobody at a terminal ask the Console for the login
	// (ADR 0102) instead of only failing; ConsoleWait bounds how long it then waits, and
	// Waiter says who asks. Only for a Settings profile the files define as Settings does.
	ConsoleLogin bool
	ConsoleWait  time.Duration
	Waiter       LoginWaiter
	// TerminalConsole makes a run at a person's terminal (Interactive) ask the Console
	// too, instead of running the device-code login in the terminal; Ctrl-C ends the wait.
	// Set only for a terminal that is not an agent's (an agent's run keeps its own path).
	// --login still forces the in-terminal login.
	TerminalConsole bool
	// SSHTerminal marks a run at a terminal that reached the Workspace over sshd and so did
	// not get the Console request TerminalConsole would have made: its in-terminal login says
	// why the Console is not asked. Set by the caller only when that choice was made for the
	// member, never for --login.
	SSHTerminal bool
	// Hyperlinks makes the in-terminal login print its URLs as OSC 8 hyperlinks (with the
	// plain URL as the link text). Set by the caller when stderr is a terminal whose TERM
	// suggests it understands them.
	Hyperlinks bool

	// GatedConfig, when set, is the config the profile is read from instead of the member's
	// ~/.aws/config: a profile the sync withheld from the managed block (GatedConfigPath).
	GatedConfig string

	// Resolved, when set, is told the account, role and region the command will run as,
	// once STS has confirmed them: the run's row in the session's mirror (ADR 0126).
	Resolved func(account, role, region string)
}

// ErrLoginRequired means the SSO login is missing or expired and no login was attempted.
var ErrLoginRequired = errors.New("SSO login required")

// scrubbedEnv lists every variable through which the default credential chain could
// pick an identity other than the requested SSO profile. The container can have a
// workload role (ECS task role via the container credentials endpoint, or the EC2
// instance role via IMDS); a missing or expired SSO login must fail, not quietly run
// the command as that role.
var scrubbedEnv = []string{
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_SECURITY_TOKEN",
	"AWS_CREDENTIAL_EXPIRATION", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
	"AWS_CONTAINER_AUTHORIZATION_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
	"AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_ROLE_ARN", "AWS_ROLE_SESSION_NAME",
	"AWS_EC2_METADATA_DISABLED", "AWS_CREDENTIAL_FILE", "BOTO_CONFIG", execKeyIDVar,
}

// baseEnv is environ minus scrubbedEnv, with IMDS turned off for every SDK that honours
// the variable (the CLI, boto3, the Go/JS/Java SDKs).
func baseEnv(environ []string) []string {
	return append(cloudexec.Scrub(environ, cloudexec.DropNames(scrubbedEnv...)), "AWS_EC2_METADATA_DISABLED=true")
}

// fileAndEndpointVars says which variables pick the AWS files and endpoints: the ones
// the verifier's and the child's environments replace or drop.
func fileAndEndpointVars(k string) bool {
	return k == "AWS_CONFIG_FILE" || k == "AWS_SHARED_CREDENTIALS_FILE" || k == "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS" ||
		strings.HasPrefix(k, "AWS_ENDPOINT_URL")
}

// steerIsolatedConfig replaces an AWS_CONFIG_FILE that points at one of the Agent's own
// isolated files (an SSM session pane exports its per-session config) with the default
// config, where the exported profiles live. A config file the person chose themselves
// is kept.
func steerIsolatedConfig(env []string) ([]string, bool) {
	aws := filepath.Dir(ConfigPath())
	steered, fromChild := false, false
	out := env[:0:0]
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if k != "AWS_CONFIG_FILE" {
			out = append(out, kv)
			continue
		}
		// /dev/null and ChildConfigDir are af-aws-exec's own child isolation: a nested
		// af-aws-exec (a Makefile target run under an outer one) should still find the
		// profiles.
		dir := realPath(filepath.Dir(expandHome(v)))
		switch {
		case v == os.DevNull || dir == realPath(ChildConfigDir()):
			kv, steered, fromChild = "AWS_CONFIG_FILE="+ConfigPath(), true, true
		case dir == realPath(filepath.Join(aws, "af-sessions")) || dir == realPath(filepath.Join(aws, "af-ops")) ||
			dir == realPath(filepath.Join(aws, "af-ops", "conn")) || dir == realPath(filepath.Join(aws, "af-ops", "run")):
			kv, steered = "AWS_CONFIG_FILE="+ConfigPath(), true
		}
		out = append(out, kv)
	}
	// The outer run's AWS_SHARED_CREDENTIALS_FILE=/dev/null goes with its config. Next
	// to a config file the caller chose, a /dev/null credentials file is also their
	// choice: dropping it would let ~/.aws/credentials add keys to their profile.
	if fromChild {
		kept := out[:0]
		for _, kv := range out {
			if kv != "AWS_SHARED_CREDENTIALS_FILE="+os.DevNull {
				kept = append(kept, kv)
			}
		}
		out = kept
	}
	return out, steered
}

// realPath resolves symlinks where it can, so a ~/.aws linked onto other storage still
// matches whichever spelling of the path a caller exported.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// expandHome expands a leading "~/" the way the AWS CLI does for its file variables.
func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(paths.HomeDir(), rest)
	}
	return p
}

// profileKeys returns the keys the CLI would merge for profile: its section of the
// config file ([profile X], or [default]) and its section of the credentials file
// ([X]), both located the way the CLI locates them from env. Read here rather than
// through `aws configure get`: each of those is a CLI start (~0.8 s measured), and ten
// of them put eight seconds in front of every af-aws-exec.
func profileKeys(env []string, profile string) (map[string]string, error) {
	keys, _, err := profileKeysFrom(env, profile)
	return keys, err
}

// profileKeysFrom is profileKeys with where each key came from (see readINISectionFrom).
func profileKeysFrom(env []string, profile string) (map[string]string, map[string]string, error) {
	cfg, creds := profileFiles(env)
	keys, origin := map[string]string{}, map[string]string{}
	if err := readINISectionFrom(expandHome(cfg), configPicker("profile", profile), keys, origin, ""); err != nil {
		return nil, nil, err
	}
	if err := readINISectionFrom(expandHome(creds), credentialsPicker(profile), keys, origin, expandHome(creds)); err != nil {
		return nil, nil, err
	}
	return keys, origin, nil
}

// profileFiles is the config and credentials files the CLI reads under env, as the
// variables spell them (a leading "~/" not yet expanded).
func profileFiles(env []string) (cfg, creds string) {
	cfg = cloudexec.EnvValue(env, "AWS_CONFIG_FILE")
	if cfg == "" {
		cfg = ConfigPath()
	}
	creds = cloudexec.EnvValue(env, "AWS_SHARED_CREDENTIALS_FILE")
	if creds == "" {
		creds = filepath.Join(filepath.Dir(ConfigPath()), "credentials")
	}
	return cfg, creds
}

// checkSSOProfile admits only a profile the CLI will resolve through its SSO provider
// and nothing else. Having sso_session alone is not enough: botocore's SSO provider
// only claims a profile that also names the account and role, and otherwise the chain
// falls through to ~/.aws/credentials, credential_process and the rest (measured with
// aws-cli 2.36.46: sso_session without an account plus a credential_process in
// ~/.aws/credentials handed the child the process's keys). The assume-role and
// web-identity providers run before SSO, so a profile carrying their keys is refused
// too.
// IsSSORoleARN reports whether arn is a session of the IAM Identity Center role for
// permission set role in account. Identity Center names that role
// AWSReservedSSO_<permission set>_<16 hex> (permission set names are at most 32
// characters, so the name is never truncated), and a session of it reads
// arn:<partition>:sts::<account>:assumed-role/<role>/<session>.
func IsSSORoleARN(arn, account, role string) bool {
	if account == "" || role == "" {
		return false
	}
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || !strings.HasPrefix(parts[1], "aws") || parts[2] != "sts" || parts[4] != account {
		return false
	}
	res := strings.Split(parts[5], "/")
	if len(res) != 3 || res[0] != "assumed-role" || res[2] == "" {
		return false
	}
	suffix, ok := strings.CutPrefix(res[1], "AWSReservedSSO_"+role+"_")
	if !ok || len(suffix) != 16 {
		return false
	}
	for _, c := range suffix {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func checkSSOProfile(keys map[string]string, profile string) error {
	if keys["sso_session"] == "" && keys["sso_start_url"] == "" {
		_, role := keys["role_arn"]
		_, process := keys["credential_process"]
		if role || process {
			return fmt.Errorf("profile %q mixes sso_* settings with role_arn or credential_process, so the name would mean different "+
				"identities to different tools; af-aws-exec refuses it", profile)
		}
		return fmt.Errorf("profile %q is not an SSO profile in the AWS config, nor a role_arn or credential_process profile "+
			"(af-aws-exec never passes long-lived keys; see `af-aws-exec --list` for the Settings profiles)", profile)
	}
	if keys["sso_account_id"] == "" || keys["sso_role_name"] == "" {
		return fmt.Errorf("profile %q has no SSO account and role; set both on the profile in Settings > AWS profiles/SSM", profile)
	}
	// These take the profile away from SSO in the CLI itself. role_arn does by presence
	// alone: an empty `role_arn =` (set or inherited) still sends the CLI to assume-role
	// ("Partial credentials found in assume-role", exit 253). web_identity_token_file
	// does only with a value; an empty one leaves the CLI on SSO and falls to the policy
	// check below (both measured with aws-cli 2.36.46). And role_arn next to an EMPTY
	// web_identity_token_file leaves the CLI on SSO too: the assume-role provider skips a
	// profile with that key and the web-identity one skips an empty value (measured).
	webID, hasWebID := keys["web_identity_token_file"]
	for _, k := range []string{"role_arn", "web_identity_token_file"} {
		v, set := keys[k]
		if set && ((k == "role_arn" && !(hasWebID && webID == "")) || (k == "web_identity_token_file" && v != "")) {
			return fmt.Errorf("profile %q also sets %s (in the profile, a [DEFAULT] section, or ~/.aws/credentials), so the AWS CLI "+
				"would not use its SSO login; af-aws-exec refuses it", profile, k)
		}
	}
	// These the CLI resolves after SSO, but not every SDK does: the Go v2 SDK takes static
	// keys and credential_source before SSO, the JS v3 SDK static keys and
	// credential_process, so the one profile name would mean different identities to
	// different tools. Refusing them is a policy stricter than the CLI's, and the message
	// says so.
	for _, k := range []string{"role_arn", "web_identity_token_file", "source_profile", "credential_source", "credential_process",
		"aws_access_key_id", "aws_secret_access_key", "aws_session_token"} {
		if _, set := keys[k]; set {
			return fmt.Errorf("profile %q also sets %s (in the profile, a [DEFAULT] section, or ~/.aws/credentials); the AWS CLI would still use its SSO "+
				"login, but other SDKs and tools may use %s first, so the name would mean different identities to different tools. "+
				"Remove it from this profile; a tool that syncs credentials into ~/.aws/credentials under this name (yawsso, for "+
				"one) writes it back, so sync to another name", profile, k, k)
		}
	}
	return nil
}

// awsRunner runs the aws CLI with env and returns stdout. Stderr is captured for the
// error message; the CLI never prints credentials there.
type awsRunner struct {
	bin string
	env []string
	// ctx, when set, kills the child when it ends and makes out return only after the child
	// exited (a Console wait's Ctrl-C and budget); nil runs to the child's own end.
	ctx context.Context
	// target, when set, is checked under the sso-session's lock right before every export
	// (plannedTarget); an error stops the export.
	target func(ssoSession string) error
	// targetID names the owner and portal target holds the key to, for the login request.
	targetID string
}

func (r awsRunner) out(args ...string) (string, error) {
	var cmd *exec.Cmd
	if r.ctx != nil {
		cmd = exec.CommandContext(r.ctx, r.bin, args...)
		cmd.WaitDelay = 2 * time.Second
	} else {
		cmd = exec.Command(r.bin, args...)
	}
	cmd.Env = r.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if r.ctx != nil && r.ctx.Err() != nil {
			return "", fmt.Errorf("stopped: %w", r.ctx.Err())
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

type processCreds struct {
	Version         int    `json:"Version"`
	AccessKeyID     string `json:"AccessKeyId"`
	SecretAccessKey string `json:"SecretAccessKey"`
	SessionToken    string `json:"SessionToken"`
	Expiration      string `json:"Expiration,omitempty"`
}

// PlanExec resolves the SSO credentials for o.Profile and returns the program, argv and
// environment to exec. The credentials exist only in the returned env: nothing here
// writes them to a file or prints them.
//
// For a profile withheld from ~/.aws/config (o.GatedConfig), the role credentials the CLI
// cached while exporting are removed whatever the outcome, an STS refusal or a command not
// found included: the caller exits or execs, and runs nothing after this (ADR 0126 decision 6).
// A plan that succeeded but could not remove them fails instead. Another run of the same
// profile may export again in between; it removes its own on the way out.
func PlanExec(awsBin string, environ []string, o ExecOptions) (string, []string, []string, error) {
	prog, argv, env, err := planExec(awsBin, environ, o)
	if o.GatedConfig != "" {
		if cerr := ForgetRoleCredentials(o.Settings, o.Profile); cerr != nil && err == nil {
			return "", nil, nil, fmt.Errorf("profile %q: could not remove the role credentials the AWS CLI cached (%v); not running it", o.Profile, cerr)
		}
	}
	return prog, argv, env, err
}

func planExec(awsBin string, environ []string, o ExecOptions) (string, []string, []string, error) {
	if o.Profile == "" {
		return "", nil, nil, errors.New("--profile is required")
	}
	if len(o.Argv) == 0 {
		return "", nil, nil, errors.New("no command given after --")
	}
	// The CLI resolves "default" from [profile default] when that exists and from
	// [default] otherwise, and every bare command already uses it; a Settings profile is
	// never exported under that name, so there is nothing here to pick it for.
	if o.Profile == "default" {
		return "", nil, nil, errors.New("af-aws-exec does not run under the default profile; name the SSO profile from Settings (`af-aws-exec --list`)")
	}
	env, steered := steerIsolatedConfig(baseEnv(environ))
	if o.GatedConfig != "" {
		// The sync checked this profile against the member's files exactly as it checks an
		// exported one; it only did not write it there.
		env, steered = cloudexec.SetEnv(env, "AWS_CONFIG_FILE="+o.GatedConfig), false
	}
	keys, origin, err := profileKeysFrom(env, o.Profile)
	if err != nil {
		return "", nil, nil, err
	}
	if err := checkAmbiguous(o); err != nil {
		return "", nil, nil, err
	}
	sp, listed := o.Settings[o.Profile]
	chained := listed && sp.Chained()
	if listed && !chained {
		if why := IncompleteReason(sp); why != "" {
			return "", nil, nil, fmt.Errorf("profile %q is not exported: %s (Settings > AWS profiles/SSM)", o.Profile, why)
		}
		if _, rerr := renderProfile(sp); rerr != nil && len(keys) == 0 {
			return "", nil, nil, fmt.Errorf("profile %q is not exported: %s", o.Profile, InvalidReason(sp, rerr))
		}
	}
	if reason, ok := o.DefaultClash[o.Profile]; ok && len(keys) == 0 {
		return "", nil, nil, fmt.Errorf("profile %q is not exported: [DEFAULT] %s (in ~/.aws/config); remove that line from [DEFAULT]",
			o.Profile, reason)
	}
	if why, ok := o.ChainBroken[o.Profile]; ok && len(keys) == 0 {
		return "", nil, nil, fmt.Errorf("profile %q is not exported: %s", o.Profile, why)
	}
	if len(keys) == 0 {
		return "", nil, nil, notDefined(env, o)
	}
	// Identity first: a colliding or shadowed name is the more useful answer even when
	// the definition found is not an SSO profile at all.
	sso, err := resolveSSO(env, keys, origin)
	if err != nil {
		return "", nil, nil, fmt.Errorf("profile %q: %w", o.Profile, err)
	}
	chainINI := ""
	if chained {
		// A Settings role-chaining profile is known by its role, so the caller need not
		// repeat the account; one that is given must still match.
		var err error
		if chainINI, err = checkChainedIdentity(env, sp, keys, origin, &o); err != nil {
			return "", nil, nil, err
		}
	} else if err := checkIdentity(sso, o); err != nil {
		return "", nil, nil, err
	}
	if nonSSOProfile(keys) {
		return planNonSSO(awsBin, env, keys, origin, steered, o, chainINI)
	}
	if err := checkSSOProfile(keys, o.Profile); err != nil {
		return "", nil, nil, err
	}
	if err := checkRegion(env, keys, o); err != nil {
		return "", nil, nil, err
	}

	// Credentials come from a config written here that holds nothing but the profile's
	// validated SSO fields, with the credentials file and every endpoint override
	// switched off. Asking the CLI to resolve the member's own profile would make this
	// only as safe as profileKeys' imitation of the CLI's parser, and each review round
	// found another divergence that let assume-role or a process provider win.
	ini, err := ssoOnlyConfig(sso)
	if err != nil {
		return "", nil, nil, fmt.Errorf("profile %q: %w", o.Profile, err)
	}
	dir, err := os.MkdirTemp("", "af-aws-exec-")
	if err != nil {
		return "", nil, nil, err
	}
	defer os.RemoveAll(dir)
	cfg := filepath.Join(dir, "config")
	if err := os.WriteFile(cfg, []byte(ini), 0o600); err != nil {
		return "", nil, nil, err
	}
	aws := awsRunner{bin: awsBin, env: verifierEnv(env, cfg)}
	aws.target, aws.targetID = plannedTarget(o.Settings, sso.Session)

	// Read before the check, not after: a login landing between the two must not be
	// recorded as the cache that failed (ADR 0102 decision 1).
	snap := ReadCacheState(sso.Session)
	creds, err := exportSSOCreds(aws, sso.Session)
	if err != nil && !loginNeeded(err.Error()) {
		return "", nil, nil, fmt.Errorf("could not get credentials for profile %q: %v", o.Profile, err)
	}
	if err != nil {
		// The hint runs in the caller's shell, where AWS_CONFIG_FILE may still be the SSM
		// pane's own file that does not define this profile. Quoted: it is meant to be
		// pasted into a shell, and a profile name can hold anything a quoted INI header can.
		prefix := ""
		if steered {
			prefix = "AWS_CONFIG_FILE=~/.aws/config "
		}
		hint := fmt.Sprintf("%saws sso login --profile %s --use-device-code --no-browser", prefix, session.ShellQuote(o.Profile))
		switch {
		case o.Login == "always" || (o.Login != "never" && o.Interactive && !(o.TerminalConsole && consoleEligible(sso, o))):
			creds, err = terminalLogin(aws, awsBin, sso, o)
			if err != nil {
				return "", nil, nil, err
			}
		case consoleEligible(sso, o):
			if creds, err = consoleLogin(aws, consoleTarget{Profile: o.Profile, Session: sso.Session, Check: func(a awsRunner) (processCreds, error) { return exportSSOCreds(a, sso.Session) }}, snap, o, err, hint); err != nil {
				// At a terminal, a Console that cannot be asked at all is no reason to
				// stop: the in-terminal login still works.
				if !(o.TerminalConsole && errors.Is(err, errConsoleNotAsked)) {
					return "", nil, nil, err
				}
				if creds, err = terminalLogin(aws, awsBin, sso, o); err != nil {
					return "", nil, nil, err
				}
			}
		default:
			return "", nil, nil, fmt.Errorf("%w for profile %q: %v\nlog in with: %s", ErrLoginRequired, o.Profile, err, hint)
		}
	}

	// Confirm the credentials are a session of the profile's permission-set role in its
	// account. With the SSO-only config this is a consistency check, not the proof of
	// provenance (an ARN shows a role name and account, not that Identity Center issued
	// it).
	return planChild(awsBin, env, keys, creds, cfg, o, scalar(keys["sso_role_name"]), func(arn string) error {
		if !IsSSORoleARN(arn, keys["sso_account_id"], keys["sso_role_name"]) {
			return fmt.Errorf("profile %q resolved to %s, not its SSO role %s in account %s; af-aws-exec refuses it",
				o.Profile, arn, keys["sso_role_name"], keys["sso_account_id"])
		}
		return nil
	})
}

// checkRegion refuses a region that spans lines, which is no region to the CLI either,
// when nothing else names one, rather than run the command with no region at all (and a
// tool's own default).
func checkRegion(env []string, keys map[string]string, o ExecOptions) error {
	if r, set := keys["region"]; set && r != "" && scalar(r) == "" && o.Region == "" && !cloudexec.EnvHas(env, "AWS_REGION") && !cloudexec.EnvHas(env, "AWS_DEFAULT_REGION") {
		return fmt.Errorf("profile %q has a region that spans several lines; fix it or pass --region", o.Profile)
	}
	return nil
}

// planChild finishes a plan once creds are in hand: it picks the region, isolates the
// child, puts the credentials in its environment, and asks STS whose they are for check
// to accept or refuse. The STS call runs with verifierCfg as its only config and no
// endpoint override, so nothing but AWS answers it.
func planChild(awsBin string, env []string, keys map[string]string, creds processCreds, verifierCfg string, o ExecOptions,
	role string, check func(arn string) error) (string, []string, []string, error) {
	var err error
	// --region, then a region the caller exported (as for any aws command), then the
	// profile's. AWS_DEFAULT_REGION alone is copied to AWS_REGION: the JS SDK and CDK
	// read only the latter, and the child's config carries no region to fall back on.
	// Both variables get the chosen region: some tools read only AWS_DEFAULT_REGION, and
	// leaving a different one there would send them elsewhere.
	region := o.Region
	switch {
	case region != "":
	case cloudexec.EnvHas(env, "AWS_REGION"):
		region = cloudexec.EnvValue(env, "AWS_REGION")
	case cloudexec.EnvHas(env, "AWS_DEFAULT_REGION"):
		region = cloudexec.EnvValue(env, "AWS_DEFAULT_REGION")
	default:
		region = scalar(keys["region"])
	}
	if region != "" {
		env = cloudexec.SetEnv(env, "AWS_REGION="+region, "AWS_DEFAULT_REGION="+region)
	}
	if !o.KeepConfig {
		var warn string
		if env, warn, err = childEnv(env, o.Profile, o.CredentialHelper); err != nil {
			return "", nil, nil, err
		}
		if warn != "" && o.Stderr != nil {
			fmt.Fprintln(o.Stderr, warn)
		}
	}
	env = cloudexec.SetEnv(env,
		execKeyIDVar+"="+creds.AccessKeyID,
		"AWS_ACCESS_KEY_ID="+creds.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY="+creds.SecretAccessKey,
		"AWS_SESSION_TOKEN="+creds.SessionToken)
	if creds.Expiration != "" {
		env = cloudexec.SetEnv(env, "AWS_CREDENTIAL_EXPIRATION="+creds.Expiration)
	}

	who := awsRunner{bin: awsBin, env: verifierEnv(env, verifierCfg)}
	who.env = cloudexec.SetEnv(who.env,
		"AWS_ACCESS_KEY_ID="+creds.AccessKeyID,
		"AWS_SECRET_ACCESS_KEY="+creds.SecretAccessKey,
		"AWS_SESSION_TOKEN="+creds.SessionToken)
	arn, err := who.out("sts", "get-caller-identity", "--query", "Arn", "--output", "text")
	if err != nil {
		return "", nil, nil, fmt.Errorf("could not confirm the identity of the credentials for profile %q: %v", o.Profile, err)
	}
	if err := check(arn); err != nil {
		return "", nil, nil, err
	}
	if o.Resolved != nil {
		if role == "" {
			role = assumedRoleName(arn)
		}
		o.Resolved(callerAccount(arn), role, cloudexec.EnvValue(env, "AWS_REGION"))
	}
	if !o.Quiet && o.Stderr != nil {
		exp := ""
		if creds.Expiration != "" {
			exp = " (expires " + creds.Expiration + ")"
		}
		reg := cloudexec.EnvValue(env, "AWS_REGION")
		if reg == "" {
			reg = "(none)"
		}
		fmt.Fprintf(o.Stderr, "af-aws-exec: running as %s in region %s%s\n", arn, reg, exp)
	}

	prog, err := exec.LookPath(o.Argv[0])
	if err != nil {
		return "", nil, nil, err
	}
	return prog, o.Argv, env, nil
}

// checkAmbiguous refuses a name two or more Settings labels map to.
func checkAmbiguous(o ExecOptions) error {
	for _, c := range o.Conflicts {
		if c.Name == o.Profile {
			return fmt.Errorf("profile %q is ambiguous: Settings labels %s all map to it; rename all but one in Settings > AWS profiles/SSM",
				o.Profile, strings.Join(quoteAll(c.Labels), ", "))
		}
	}
	return nil
}

// checkIdentity refuses the remaining ways a correct-looking name can still mean the
// wrong account: the member's own definition of a Settings name pointing somewhere else,
// and a caller-pinned account that does not match.
func checkIdentity(sso ssoInfo, o ExecOptions) error {
	sp, listed := o.Settings[o.Profile]
	if listed && !sameSSO(sp, sso) {
		mine := "not an SSO profile with an account and role"
		if sso.Account != "" || sso.Role != "" {
			mine = fmt.Sprintf("account %s, role %s, portal %s (%s)", orNone(sso.Account), orNone(sso.Role), orNone(sso.StartURL), orNone(sso.Region))
		}
		return fmt.Errorf("profile %q in your own AWS config is %s, but the Settings profile %q is account %s, role %s, portal %s (%s); "+
			"rename one of them so the name means one account", o.Profile, mine, sp.Label, orNone(sp.AccountID), orNone(sp.RoleName), orNone(sp.StartURL), orNone(sp.SSORegion))
	}
	// No account at all is checkSSOProfile's to report ("has no SSO account and role"):
	// an --account message about "(none)" would send the user after the wrong fix.
	if sso.Account == "" {
		return nil
	}
	// A name that is not a Settings profile is one the member (or a typo) picked from
	// their own files; without --account nothing says which account it was meant to be.
	if !listed && o.Account == "" {
		return fmt.Errorf("profile %q is not one of your Settings profiles; name the account it must be with --account <id> "+
			"(it is account %s), or use a Settings profile (`af-aws-exec --list`)", o.Profile, orNone(sso.Account))
	}
	if o.Account != "" && o.Account != sso.Account {
		return fmt.Errorf("profile %q is account %s, not the %s given with --account", o.Profile, orNone(sso.Account), o.Account)
	}
	return nil
}

// sameSSO compares a Settings profile with what the files say, on every field that
// picks the Identity Center session and role. The same account and role through a
// different portal is a different sign-in, so the portal counts too.
func sameSSO(sp Profile, sso ssoInfo) bool {
	trim := func(u string) string { return strings.TrimRight(u, "/") }
	return sp.AccountID == sso.Account && sp.RoleName == sso.Role &&
		trim(sp.StartURL) == trim(sso.StartURL) && sp.SSORegion == sso.Region
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// notDefined explains a profile that neither file defines, naming the files actually
// read, so the fix is aimed at the right place rather than at Settings.
func notDefined(env []string, o ExecOptions) error {
	cfg, creds := profileFiles(env)
	msg := fmt.Sprintf("profile %q is not defined in %s or %s", o.Profile, cfg, creds)
	if _, ok := o.Settings[o.Profile]; ok {
		b, _ := os.ReadFile(expandHome(cfg))
		if _, sessions := configNames(string(b)); sessions[o.Settings[o.Profile].SSOSession()] {
			msg += fmt.Sprintf(" although Settings has it: your [sso-session %s] in %s uses the name its sso-session needs, "+
				"so it is not exported; rename that section", o.Settings[o.Profile].SSOSession(), cfg)
		} else {
			msg += " although Settings has it; check that AWS_CONFIG_FILE is not pointing elsewhere"
		}
	} else {
		msg += "; see `af-aws-exec --list` for the Settings profiles"
	}
	return errors.New(msg)
}

func quoteAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = strconv.Quote(s)
	}
	return out
}

// childConfigName is the profile names childEnv will write a one-profile config for
// (the characters an exported Settings profile can have; see sessionx).
var childConfigName = regexp.MustCompile(`^[A-Za-z0-9._@+ -]{1,64}$`)

// childEnv gives the child the AWS files and endpoints af-aws-exec vouches for, not the
// member's. Its config defines exactly one profile, the selected one, whose
// credential_process hands back the credentials already in the child's environment
// (helper is that command, `workspace-agent aws-env-credentials`): so a tool that names
// this same profile works, and a tool that names any other profile fails with "could
// not be found" instead of quietly switching. The file holds no secret and does not
// depend on the run, so concurrent runs can share it; the region travels in AWS_REGION.
// Endpoint overrides are dropped: an AWS_ENDPOINT_URL left in the shell would receive
// the new credentials with every signed call (verified with aws-cli 2.36.46).
func childEnv(env []string, profile, helper string) ([]string, string, error) {
	out := cloudexec.Scrub(env, fileAndEndpointVars)
	cfg, warn := os.DevNull, ""
	if helper != "" {
		// Without a private place for it the child gets an empty config instead: it
		// stays isolated and only loses "a tool naming this same profile works". Failing
		// the run would leave --keep-aws-config as the only way through.
		var err error
		if cfg, err = writeChildConfig(profile, helper); err != nil {
			cfg, warn = os.DevNull, fmt.Sprintf("af-aws-exec: %v; the command gets an empty AWS config instead, "+
				"so a tool that names profile %q itself will not find it", err, profile)
		}
	}
	return append(out, "AWS_CONFIG_FILE="+cfg, "AWS_SHARED_CREDENTIALS_FILE="+os.DevNull), warn, nil
}

// ChildConfigDir holds the one-profile configs of af-aws-exec's children. It is in the
// Agent's state directory, not under ~/.aws, so a ~/.aws linked onto other storage is
// never followed to write it.
func ChildConfigDir() string { return cloudexec.StateDir("aws-exec") }

// writeChildConfig writes the one-profile config for profile and returns its path. The
// header is quoted (botocore shlex-splits it), so a name with spaces works; the
// character set leaves nothing for the quotes to escape. The file name is the escaped
// profile name, one file per profile; the content does not depend on the run.
func writeChildConfig(profile, helper string) (string, error) {
	if !childConfigName.MatchString(profile) || !iniValueRe.MatchString(strings.ReplaceAll(helper, " ", "")) {
		return "", fmt.Errorf("profile name %q cannot be written into an AWS config header", profile)
	}
	dir, err := cloudexec.PrivateDir(ChildConfigDir())
	if err != nil {
		return "", err
	}
	cfg := filepath.Join(dir, url.PathEscape(profile)+".config")
	ini := fmt.Sprintf("# Written by af-aws-exec for the command it runs; regenerated on each run.\n[profile \"%s\"]\ncredential_process = %s\n", profile, helper)
	if old, err := os.ReadFile(cfg); err != nil || string(old) != ini {
		if err := writeAtomic(cfg, []byte(ini), 0o600); err != nil {
			return "", err
		}
	}
	return cfg, nil
}

// execKeyIDVar pins the child's profile to the credentials af-aws-exec handed over: it
// holds their access key id (an identifier, not a secret). EnvCredentials refuses once
// AWS_ACCESS_KEY_ID no longer matches it, so a script that exports another account's
// keys (after an assume-role, say) does not silently turn `--profile prod` into that
// account.
const execKeyIDVar = "AF_AWS_EXEC_KEY_ID"

// EnvCredentials is the credential_process document for the credentials in environ,
// for `workspace-agent aws-env-credentials`.
func EnvCredentials(environ []string) ([]byte, error) {
	c := processCreds{Version: 1,
		AccessKeyID: cloudexec.EnvValue(environ, "AWS_ACCESS_KEY_ID"), SecretAccessKey: cloudexec.EnvValue(environ, "AWS_SECRET_ACCESS_KEY"),
		SessionToken: cloudexec.EnvValue(environ, "AWS_SESSION_TOKEN"), Expiration: cloudexec.EnvValue(environ, "AWS_CREDENTIAL_EXPIRATION")}
	pinned := cloudexec.EnvValue(environ, execKeyIDVar)
	if pinned == "" || c.AccessKeyID == "" || c.SecretAccessKey == "" || c.SessionToken == "" {
		return nil, errors.New("no af-aws-exec credentials in the environment; run the command under af-aws-exec")
	}
	if c.AccessKeyID != pinned {
		return nil, errors.New("AWS_ACCESS_KEY_ID was changed after af-aws-exec started this command, so it is no longer the " +
			"profile af-aws-exec ran it under; use the new credentials without --profile, or run that step under its own af-aws-exec")
	}
	return json.Marshal(c)
}

// ssoOnlyProfile is the one profile name in the SSO-only config; the member's profile
// name never enters that file.
const ssoOnlyProfile = "sso"

var (
	iniValueRe   = regexp.MustCompile(`^[!-~]+$`)
	iniSessionRe = regexp.MustCompile(`^[A-Za-z0-9._@+ -]+$`)
)

// ssoOnlyConfig renders the minimal config the CLI needs to turn the profile's SSO
// login into role credentials, and nothing else. The sso-session keeps its own name so
// the CLI finds the token an ordinary `aws sso login` cached for it. Values come from
// single parsed lines, but are still held to printable, space-free ASCII so none can
// add a key.
func ssoOnlyConfig(sso ssoInfo) (string, error) {
	var b strings.Builder
	if sso.Session != "" {
		if !iniSessionRe.MatchString(sso.Session) {
			return "", fmt.Errorf("sso-session name %q is not usable", sso.Session)
		}
		fmt.Fprintf(&b, "[sso-session \"%s\"]\n", sso.Session)
		if sso.Scopes != "" {
			if !iniValueRe.MatchString(strings.ReplaceAll(sso.Scopes, " ", "")) {
				return "", errors.New("sso_registration_scopes is not usable")
			}
			fmt.Fprintf(&b, "sso_registration_scopes = %s\n", sso.Scopes)
		}
	}
	fields := [][2]string{
		{"sso_start_url", sso.StartURL}, {"sso_region", sso.Region},
		{"sso_account_id", sso.Account}, {"sso_role_name", sso.Role},
	}
	for _, f := range fields {
		if !iniValueRe.MatchString(f[1]) {
			return "", fmt.Errorf("%s is missing or not usable", f[0])
		}
	}
	if sso.Session != "" {
		fmt.Fprintf(&b, "sso_start_url = %s\nsso_region = %s\n\n[profile %s]\nsso_session = %s\n", sso.StartURL, sso.Region, ssoOnlyProfile, sso.Session)
	} else {
		fmt.Fprintf(&b, "[profile %s]\nsso_start_url = %s\nsso_region = %s\n", ssoOnlyProfile, sso.StartURL, sso.Region)
	}
	fmt.Fprintf(&b, "sso_account_id = %s\nsso_role_name = %s\n", sso.Account, sso.Role)
	return b.String(), nil
}

// ssoInfo is everything that decides which Identity Center session and role a profile
// yields: the portal (start URL + SSO region), the account and the role.
type ssoInfo struct {
	Session, Scopes  string
	StartURL, Region string
	Account, Role    string
}

// resolveSSO reads the profile's SSO settings the way the CLI does: through its
// sso-session section when it names one, from the profile itself otherwise.
func resolveSSO(env []string, keys, origin map[string]string) (ssoInfo, error) {
	sso := ssoInfo{Session: keys["sso_session"], Account: keys["sso_account_id"], Role: keys["sso_role_name"]}
	// Present but empty is not absent: the CLI looks for an sso-session named "" and fails
	// ("specified sso-session does not exist"), so it is no legacy profile either.
	if _, set := keys["sso_session"]; set && sso.Session == "" {
		return ssoInfo{}, errors.New("sso_session is empty; name the sso-session or remove the line")
	}
	if sso.Session == "" {
		sso.StartURL, sso.Region = keys["sso_start_url"], keys["sso_region"]
		return sso, nil
	}
	sess, sessOrigin := map[string]string{}, map[string]string{}
	cfg := cloudexec.EnvValue(env, "AWS_CONFIG_FILE")
	if cfg == "" {
		cfg = ConfigPath()
	}
	if err := readINISectionFrom(expandHome(cfg), configPicker("sso-session", sso.Session), sess, sessOrigin, ""); err != nil {
		return ssoInfo{}, err
	}
	// botocore merges the whole sso-session into the profile, and ANY key both give (an
	// SSO field, region, even an unrelated one; set, inherited from [DEFAULT], or empty)
	// must agree or the CLI refuses the profile (measured with aws-cli 2.36.46: "The value
	// for region is inconsistent between profile (us-west-2) and sso-session (eu-west-1)",
	// exit 253, for [DEFAULT] region = eu-west-1 under a profile with its own region).
	shared := make([]string, 0, len(sess))
	for k := range sess {
		if _, set := keys[k]; set {
			shared = append(shared, k)
		}
	}
	sort.Strings(shared)
	for _, k := range shared {
		if keys[k] != sess[k] {
			// Say where each side's value is written: a value the session inherits from
			// [DEFAULT] is not in its own section, where the user would look first. Values
			// only for settings known not to be secret: the shared key can be anything,
			// aws_secret_access_key included.
			if !nonSecretKey[k] {
				return ssoInfo{}, fmt.Errorf("it sets %s (%s) to a different value than its sso-session %q does (%s); the AWS CLI "+
					"refuses that, remove one", k, where(origin[k]), sso.Session, where(sessOrigin[k]))
			}
			return ssoInfo{}, fmt.Errorf("it sets %s = %q (%s) but its sso-session %q has %q (%s); the AWS CLI refuses that, "+
				"remove one", k, keys[k], where(origin[k]), sso.Session, sess[k], where(sessOrigin[k]))
		}
	}
	// The account and role: the CLI treats the profile as SSO when at least one of them is
	// on the profile, and then takes the other from the session (measured: account on the
	// profile plus role in the session reaches the SSO token). With neither on the
	// profile it is not SSO at all ("no credentials found"), so nothing is borrowed.
	_, hasAcct := keys["sso_account_id"]
	_, hasRole := keys["sso_role_name"]
	switch {
	case hasAcct || hasRole:
		for _, k := range []string{"sso_account_id", "sso_role_name"} {
			if _, set := keys[k]; !set {
				if sv, ok := sess[k]; ok {
					keys[k] = sv
				}
			}
		}
	case sess["sso_account_id"] != "" || sess["sso_role_name"] != "":
		// Say where they are: otherwise the user only sees "no account" and looks in
		// the wrong place.
		return ssoInfo{}, fmt.Errorf("sso_account_id / sso_role_name are only in [sso-session %s]; the AWS CLI needs at least one of them on the profile itself", sso.Session)
	}
	sso.Account, sso.Role = keys["sso_account_id"], keys["sso_role_name"]
	sso.StartURL, sso.Region, sso.Scopes = sess["sso_start_url"], sess["sso_region"], sess["sso_registration_scopes"]
	return sso, nil
}

// nonSecretKey are the settings whose values a message may quote.
var nonSecretKey = map[string]bool{
	"sso_start_url": true, "sso_region": true, "sso_account_id": true, "sso_role_name": true, "sso_session": true,
	"sso_registration_scopes": true, "region": true, "output": true,
}

func where(origin string) string {
	switch {
	case origin == "":
		return "set in the profile"
	case strings.HasPrefix(origin, "[DEFAULT]"):
		return "from " + origin
	default:
		return "in " + origin
	}
}

// loginNeeded tells an export failure that a (re)login fixes from any other one. Only
// those get exit 3: an agent hands exit 3 to the user as "log in", and an AccessDenied
// or a broken CLI is not fixed by that. The phrases are botocore's SSO token errors.
func loginNeeded(msg string) bool {
	for _, p := range []string{"Error loading SSO Token:", "Error when retrieving token from sso:",
		"The SSO session associated with this profile has expired or is otherwise invalid"} {
		if strings.Contains(msg, p) {
			return true
		}
	}
	return false
}

// verifierEnv is env for the CLI calls that obtain and check credentials: the SSO-only
// config, no credentials file, and no endpoint override from the environment or any
// config. An AWS_ENDPOINT_URL left in a shell for a local emulator would otherwise
// receive the SSO and STS calls (and the session token) and could answer as AWS
// (verified with aws-cli 2.36.46: a local server's forged ARN came back with exit 0).
// The child command keeps the member's own settings.
func verifierEnv(env []string, cfg string) []string {
	return append(cloudexec.Scrub(env, fileAndEndpointVars), "AWS_CONFIG_FILE="+cfg, "AWS_SHARED_CREDENTIALS_FILE="+os.DevNull,
		"AWS_IGNORE_CONFIGURED_ENDPOINT_URLS=true")
}

// errNoSessionToken is an export that holds keys but no session token: long-lived keys,
// which af-aws-exec never hands to a command.
var errNoSessionToken = errors.New("aws configure export-credentials returned no temporary credentials")

func exportCreds(aws awsRunner, profile string) (processCreds, error) {
	out, err := aws.out("configure", "export-credentials", "--profile", profile, "--format", "process")
	if err != nil {
		return processCreds{}, err
	}
	var c processCreds
	if err := json.Unmarshal([]byte(out), &c); err != nil {
		// Never echo out: it is the credential document.
		return processCreds{}, errors.New("aws configure export-credentials returned something that is not credentials JSON")
	}
	if c.AccessKeyID == "" || c.SecretAccessKey == "" {
		return processCreds{}, errors.New("aws configure export-credentials returned no credentials")
	}
	if c.SessionToken == "" {
		return processCreds{}, errNoSessionToken
	}
	return c, nil
}

// terminalLogin runs the device-code login in the person's terminal and then reads the
// credentials it produced.
func terminalLogin(aws awsRunner, awsBin string, sso ssoInfo, o ExecOptions) (processCreds, error) {
	if lerr := deviceLogin(awsBin, aws.env, ssoOnlyProfile, o, loginLinkFilter(sso)); lerr != nil {
		return processCreds{}, fmt.Errorf("aws sso login for profile %s: %w", o.Profile, lerr)
	}
	creds, err := exportSSOCreds(aws, sso.Session)
	if err != nil {
		return processCreds{}, fmt.Errorf("credentials for profile %q after login: %w", o.Profile, err)
	}
	return creds, nil
}

// deviceLogin runs the device-code login with the person's terminal attached. Its
// stdout goes to stderr so the wrapped command's stdout stays clean for pipes. The
// default authorization-code flow redirects the browser to a 127.0.0.1 listener inside
// this container, which the person's browser cannot reach.
func deviceLogin(awsBin string, env []string, profile string, o ExecOptions, linkable func(rawURL string) bool) error {
	stderr := o.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	fmt.Fprintln(stderr, "af-aws-exec: SSO login needed. Approve only a code you started yourself just now.")
	if o.SSHTerminal {
		fmt.Fprintln(stderr, "af-aws-exec: this terminal came in over Workspace SSH, so the login runs here and the Agent Fleet Console is not asked "+
			"(--no-login never prompts)")
	}
	out := stderr
	var links io.WriteCloser
	if o.Hyperlinks {
		links = cloudexec.LinkURLs(stderr, linkable)
		out = links
	}
	cmd := exec.Command(awsBin, "sso", "login", "--profile", profile, "--use-device-code", "--no-browser")
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, out, out
	err := cmd.Run()
	if links != nil {
		// Writes the line `aws` left unfinished, if any.
		_ = links.Close()
	}
	return err
}

// loginLinkFilter says which URLs of sso's login may become links: the ones its verification
// URL may be (allowedDeviceHosts: the device host of the profile's SSO region and partition, and
// its start URL's portal, with an issuer-form start URL's documented portal hosts), the same
// decision that vets a Console login's URL. A host that is merely on amazonaws.com does not
// qualify.
func loginLinkFilter(sso ssoInfo) func(rawURL string) bool {
	hosts := allowedDeviceHosts(Profile{SSORegion: sso.Region, StartURL: sso.StartURL})
	return func(raw string) bool { return deviceURLAllowed(raw, hosts) }
}
