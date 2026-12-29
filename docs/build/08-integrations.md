---
audience: "someone adding an external provider or a CLI agent"
source_of_truth: "the code (this is a map of the methods and the intent)"
---

# 08. External integrations

English | [日本語](08-integrations.ja.md)

Everything about talking to an outside provider is collected here. **Two patterns
recur**, and knowing which one you are in decides most of the design:

- **(a) No callback required** — a device flow, pasting a code back, a pasted token, or
  a connection the workspace opens outwards and keeps open. It works regardless of what
  sits at the edge.
- **(b) The CP owns a callback** — which means the CP needs a reachable public URL
  (`PUBLIC_BASE_URL`) and the redirect URI must be registered at the provider exactly.

**When considering a new provider, the house rule is to look for (a) first.** Only three
callbacks exist today: Console sign-in (`/oauth2/callback`), Bitbucket
(`/api/oauth/bitbucket/callback`) and Jira (`/api/oauth/jira/callback`). Every agent CLI
fits (a).

## 8.1 The integrations

| Party | Purpose | Method | Callback | Credential stored |
|---|---|---|---|---|
| Google, GitHub, any OIDC provider | L1 Console sign-in | OAuth authorisation code / OIDC, natively in the CP | CP | a signed cookie; the apps' client secrets are CP environment variables or a sealed tenant row (§8.2) |
| GitHub | git auth | a pasted token, or **a device flow run by the CP using the tenant's app** | none | the encrypted store |
| Bitbucket | git auth | a pasted email + token, or **an authorisation code flow with a CP-owned callback, using the tenant's app** | CP | the encrypted store; the refresh goes through the CP (§8.4.1) |
| Jira | the work-item inbox | a pasted email + API token, or **Atlassian OAuth (3LO) with a CP-owned callback, using the tenant's app** | CP | the encrypted store (§8.4.2) |
| SVN servers | checkouts | a pasted username + password | none | the encrypted store, fed to `svn` by a wrapper |
| Internal git | git hosting | a per-membership HMAC token | — | derived by the CP, never stored there; seeded into the agent's store ([91](91-internal-git.md)) |
| Agent CLIs (claude, codex, opencode, cursor, kiro, agy, muse, copilot) | L2 agent auth | the CLI's own login driven by the agent, a pasted key, or another connection (§8.5, §8.6) | none | the CLI's own credentials file, or the encrypted store (§8.5, §8.6) |
| External MCP clients | driving the fleet | a bearer PAT | — | only a hash, in the database ([06](06-data.md)) |
| MCP servers a user or tenant adds | tools for the agents | whatever the server wants, written into each CLI's config | — | each CLI's own config file; per-user header secrets in the encrypted store (§8.7) |
| AWS, the user's accounts | SSM sessions, `af-aws-exec` | SSO device code, started from the Console | none | the SSO cache **inside the workspace; the CP never sees it** (§8.8) |
| AWS, the deployment's own | the ECS runtimes, engines, cost, speech | the SDK with the CP's IAM role | — | nothing (§8.8) |
| Engines — the deployment's own, an external one, or another deployment's | local LLM and image generation | a gateway token the agent buys from the CP, per session or per workspace; the CP adds the upstream credential | none | upstream keys in the CP environment or SSM; the borrowing token in the CP environment; a member's own llama.cpp server in the encrypted store (§8.9) |
| Hugging Face, Civitai | model ingest | an API token | none | a sealed deployment setting (§8.9) |
| Discord, Slack | the chat bridge | a bot token (+ Slack's app-level token), outbound WebSocket | none | the encrypted store (§8.10) |
| PagerDuty, Grafana | the ops-tool MCP servers | an API token | none | the encrypted store (§8.10) |
| models.dev | model prices | an anonymous GET, once a day | none | — |
| Caddy / ALB / Tailscale Funnel | ingress and TLS | infrastructure, outside the code | — | — ([09 §9.3](09-deploy.md)) |

"The encrypted store" is the agent's `secrets.enc`, one per membership
([04 §4.8](04-agent.md)).

The design principle for connections: **a member's secret passes through the CP but is
never held or interpreted by it** ([07 §7.6](07-security.md)). What the CP does hold are
the deployment's and the tenants' own app credentials — OAuth client secrets, the model
ingest tokens — sealed with the master key. Connection state is exposed in one place,
`GET /api/connections`, which is a relay to the agent and so answers 502 while the
workspace is stopped. A provider API called only for display (the account name) is hit
**once per connection and cached in the store** — never on the polling loop.

## 8.2 Console sign-in (L1)

Implemented natively in the CP; the flow, the allowlist, the providers and the gate's
defences are [07 §7.3](07-security.md). What matters here:

- `AUTH=oauth` refuses to start without `AF_COOKIE_SECRET`, `PUBLIC_BASE_URL` and at
  least one provider: Google (`GOOGLE_OAUTH_CLIENT_ID` / `_SECRET`), any OIDC issuer
  (`AF_OIDC_PROVIDERS` with `AF_OIDC_<ID>_{ISSUER,CLIENT_ID,CLIENT_SECRET,TRUST}`), or
  GitHub (`AF_GITHUB_LOGIN_CLIENT_ID` / `_SECRET`, falling back to
  `GITHUB_OAUTH_CLIENT_*`, and enabled only when `AF_GITHUB_ALLOWED_ORGS` is set). A
  tenant may add its own IdPs as rows, whose secret is sealed
  ([07 §7.3.1](07-security.md)).
- Every provider shares one redirect URI, `<PUBLIC_BASE_URL>/oauth2/callback`, which must
  be registered at the provider **exactly**.
- No provider credential is kept after sign-in, with one exception: the GitHub adapter
  holds the user's access token **in memory** to re-check organisation membership.
- The GitHub **sign-in** app has nothing to do with the GitHub **git** app of §8.3.

## 8.3 GitHub

- **Pasted token**: `PUT /api/connections/git/github.com`, served to git by the
  credential helper as `x-access-token` + token.
- **Device flow** (the primary path): `POST /api/connections/git/github/oauth/{start,poll}`,
  run by the CP with the client id from **the tenant's row** (§8.4.1). No secret is
  needed, and **the app must have device flow enabled**. The user approves the code in
  their browser; the Console polls the CP, and each poll is one token request to
  GitHub. The scope is `repo workflow` (`ghDeviceScope`); a token issued earlier keeps
  the scope it had. The resulting token goes to the agent through the same entry point
  a pasted token uses. Needing no callback, **it works behind any edge**.
- The flow lives in the CP's memory (`ghDeviceFlows`): only the user who started it may
  poll it, and it must finish on the CP instance that started it.
- Listing remote repositories uses REST (`/user/repos`, most recently updated first);
  listing branches uses GraphQL, newest commit first.
- The connections accept only `github.com` and `bitbucket.org`; any other host is
  `bad_host`. **GitHub Enterprise and GitLab have no connection.**

### Making `gh` work without a separate login

`gh` does not read git's credential helper; it looks only at `GH_TOKEN` /
`GITHUB_TOKEN` or its own config. Left alone, a user with a token already stored in
Connections would still have to run `gh auth login`.

To avoid that, the image installs a **thin wrapper** as `/usr/local/bin/gh`
(`workspace/gh-auth-wrapper.sh`) and moves the real binary to `/usr/local/libexec/gh`.
On every call the wrapper runs `git credential fill` for `github.com` — **the same helper
git uses**, `workspace-agent cred` — and exports the token as `GH_TOKEN` before exec'ing
the real `gh`. Everyone gets a working `gh` with no extra login, **at the same freshness
as git**, and it self-heals across rotation because it fetches each time.

**Limits worth knowing:**

- **Scope**: the token carries the device flow's scope. Most of `gh` works;
  `gh pr edit` fails for want of `read:org` (it loads the PR over GraphQL, upstream
  cli/cli#13575), on a personal repository too, and so can any call that reads a field needing `read:org`.
  Workaround: `gh api -X PATCH repos/<owner>/<repo>/pulls/<N> -F body=@<file>`. There is no setting to
  widen it — a user who needs more pastes a token with more scope.
- **GitHub Enterprise is not covered** — the wrapper injects a github.com token only.
- **`gh auth token --user <login>`** is answered by the wrapper for the connection's own
  account: gh looks a named account up only in its own config, never in `GH_TOKEN`, and a
  Copilot Terminal session signs in through exactly that call. gh answers first; only its
  "no oauth token found", as the one line on stderr, leads to the connection (the login is
  read with `gh api user`: TERM after 5 s, KILL 2 s later), and every other result or account
  is gh's own. Supported syntax: `auth token`
  first, then only `-h`/`--hostname` and `-u`/`--user` with a separate value, `--hostname=`,
  `--user=` or `-u=`; other spellings reach gh untouched. On `auth token` the credential
  helper is limited to 40 s (above the helper's own 30 s); gh's own lookup gets the same limit
  only where the connection fallback is tried (injected token, named account, supported
  syntax). Every other call execs gh with no limit.
- **An explicit token wins**: if `GH_TOKEN` or `GITHUB_TOKEN` is already set, the
  wrapper does not override it.
- **5xx hint**: the commands that call GitHub's API (`pr`, `run`, `api`, …; the list is in the
  wrapper) run under `workspace-agent gh-run` (`internal/ghrun`) when stderr is not a terminal.
  It stays `gh`'s parent, relays stderr as it comes and adds one line naming the `status` watch
  when the call failed on a 5xx from github.com (ADR 0133). Catchable signals, descriptors and the
  wait status pass through. Differences from an exec'd `gh` that remain: with `2>&1`, a stdout
  write right after a stderr write can overtake it; a process `gh` leaves running loses its stderr
  when `gh` exits; a SIGSTOP sent to the wrapper alone does not stop `gh`; and a signal to the whole
  process group reaches `gh` twice, which changes nothing for gh 2.107.0.
- **Cost**: one helper invocation per `gh` call, comparable to a git push or fetch, and for the
  commands above one more short process start (about 60 ms) and that process for as long as `gh` runs.
- **Home shadowing**: a real `gh` in the user's own `~/.local/bin` would come first on
  `PATH` and hide the wrapper, so the entrypoint removes a non-symlink there at start.
- **Comes with the rootfs**: the wrapper is part of the Workspace image, and the native
  rootfs is built from the same Dockerfile. Only a native run that uses the host's own `gh`
  without that rootfs has no wrapper.

## 8.4 Bitbucket

- **Pasted**: an Atlassian email plus an API token (Basic auth for the REST API). For
  git, an email username is rewritten to `x-bitbucket-api-token-auth`; an app-password
  account name is passed through as it is.
- **OAuth**: `GET /api/connections/git/bitbucket/oauth/start` returns the authorise URL;
  the provider redirects to `GET /api/oauth/bitbucket/callback`. The consumer's key and
  secret are read from **the tenant's row**
  ([decisions/0052](../decisions/0052-tenant-git-oauth.md)). Without `PUBLIC_BASE_URL`
  the start fails with `no_public_base_url`. The browser's own CP session carries the
  callback through the gate, so **no exemption is needed**. The token goes to the agent
  (`PUT /connections/git/bitbucket/oauth`) without the key or secret.
  **The tenant travels with the state.** The callback is a plain redirect from the
  provider and carries no tenant header, so the CP keeps the user and tenant in memory
  under the state (`bbFlows`); resolving the tenant any other way could exchange the
  code against **another tenant's app**.
- **Refresh**: access tokens expire, so the credential helper renews with the stored
  refresh token when fewer than two minutes remain, and serves `x-token-auth` + token.
  There is one helper for every host, `workspace-agent cred`; `bitbucket-cred` survives
  only as an alias for old git configs.
- Listing remotes reads `GET /2.0/user/workspaces`, then each workspace's repositories
  (capped at 500, most recently updated first). The old `?role=member` listing answers
  410.

### Making `bkt` work without a separate login

`bkt` (the Bitbucket CLI, [avivsinai/bitbucket-cli](https://github.com/avivsinai/bitbucket-cli))
is the Bitbucket counterpart of `gh` and is wrapped the same way: the real binary is
`/usr/local/libexec/bkt`, and `/usr/local/bin/bkt` is `workspace/bkt-auth-wrapper.sh`. It has
no keychain to log in to in a container, but it takes `BKT_TOKEN` / `BKT_HOST` /
`BKT_AUTH_METHOD` / `BKT_USERNAME` from the environment, which is what the wrapper fills in
for one `exec` of the real binary:

- **OAuth connection**: `git credential fill` for `bitbucket.org` (the helper has refreshed
  the token if it was within two minutes of expiry) answers `x-token-auth` + the access token,
  and the wrapper sets `BKT_AUTH_METHOD=bearer`.
- **Pasted API token**: git cannot carry this one — the helper rewrites the Atlassian email
  to `x-bitbucket-api-token-auth`, and the REST API accepts only email + token as Basic. When
  the helper answers that username, the wrapper asks `workspace-agent bkt-cred`
  (`workspace/agent/bkt_cred.go`), which prints the stored email and token for the
  `bitbucket.org` API-token connection and nothing else (no OAuth connection, no other host,
  no app password), and sets `BKT_AUTH_METHOD=basic` + `BKT_USERNAME`.
- **Fails closed**: if either helper errors or answers nothing, `bkt` runs with no injected
  auth. The token is never an argument, never written to a file, and exists only in the
  environment of that one `bkt` process.
- **5xx hint**: when stderr is not a terminal, the wrapper stays `bkt`'s parent and filters its
  stderr, for the missing-scope line and for one line naming the `status` watch when a command that
  calls the API (`pr`, `pipeline`, `repo`, …; the list is in the wrapper) failed on a 5xx (ADR 0133).
  Only the status `bkt` itself reports on its `Error:` line counts, not one quoted in the API's
  message or in an error of `bkt`'s own. `bkt` follows redirects to other hosts without naming them,
  so `api` and `pipeline logs` get no hint.
  With the user's own setup `bkt` is exec'd and gets neither line.

**Limits worth knowing:**

- **Scopes**: the token carries what the tenant's OAuth consumer (or the pasted API token)
  was granted; `bkt` cannot widen it. For `bkt pr` and `bkt pipeline` to work, the OAuth
  consumer needs `repository`, `pullrequest:write` (for creating and merging; `pullrequest`
  reads only) and `pipeline` (read), plus `account`; starting or stopping a pipeline also needs `pipeline:write`. A pasted API token
  needs the granular equivalents (`read:repository:bitbucket`, `read:pullrequest:bitbucket` /
  `write:pullrequest:bitbucket`, `read:pipeline:bitbucket`, `read:user:bitbucket`, and `write:pipeline:bitbucket` to start or stop a pipeline — write does not imply read); one without
  the pull-request scopes lists repositories and branches but answers 403 to `bkt pr list`.
- **Data Center and any other host are the user's own setup**, the same as GitHub Enterprise.
  Connections accept only `bitbucket.org`, so nothing is injected for them. Because
  injecting `BKT_HOST` would override a user's contexts, the wrapper runs `bkt` unchanged
  when `BKT_TOKEN` or `BKT_HOST` is already set **or** bkt's own `config.yml` exists
  (`bkt auth login`, `bkt context create`).
- **Cloud only**: injection is for `https://bitbucket.org`.
- **Unverified**: whether Bitbucket Cloud accepts a *user* OAuth access token as a bearer for
  user-scoped commands (`bkt`'s README only shows bearer with resource access tokens) has not
  been exercised against a real OAuth connection; the API-token path has.
- **Pin**: `BKT_VERSION` and `BKT_COMMIT` in the Dockerfile. The binary is built from that tag in
  the `bktbuild` stage with our Go (upstream builds with the floating Go 1.26 line; 0.42.8 was
  go1.26.11; #6417), with upstream's ldflags and no module bumps; the stage fails when the tag's commit is not
  `BKT_COMMIT`. A `pr-gated` manifest row: the pin-bump PR moves both pins. The image smoke
  (`deploy/local/e2e-smoke.sh`) checks the pinned version.

### Making `glab` and `tea` work without a separate login

The same shape for a GitLab connection (`glab`, gitlab-org/cli) and a Gitea / Forgejo
connection (`tea`, gitea/tea): the real binaries are `/usr/local/libexec/{glab,tea}`, and
`/usr/local/bin/{glab,tea}` are `workspace/glab-auth-wrapper.sh` and `tea-auth-wrapper.sh`.
Neither CLI reads git's credential helper, so each wrapper asks
`workspace-agent forge-cred <glab|tea>` (`internal/gitx/forge_cli.go`) which server the command
is about and exports the answer into the one exec'd process:

- **Which server**: the repository the command names (glab `-R`, whose `HOST/…` form counts from
  three segments, as glab's does, and is matched by host only, as glab keeps the whole path; tea
  `--remote` or its preferences' default remote, or `--repo` as a local path, whose remotes
  `--remote` then names), else the directory's remotes. glab reads them as `git remote -v`
  resolves them and takes `origin` first. tea gets the remote tea 0.16 picks (the remote main /
  master / trunk tracks, judged by their `remote` / `merge` keys only, then upstream, origin,
  else any, in which case all must agree) with its raw URLs (`git config --get-all`, no
  insteadOf, all of them on one forge), and nothing when that remote is unconnected while
  another is on a connected forge. The tea wrapper trims arguments with Go's `unicode.IsSpace`
  set, as urfave/cli does, and keeps a value given as the next argument untrimmed. URLs are
  matched with the same rule as the session-row chips (`forgeOriginMatchIn`, against one
  snapshot of the store read with a 30 s bound). With no remote on a connected forge the only
  connection of the CLI's kind is used; with two, none. A named repository on a host that is
  not such a connection gets nothing.
- **glab**: `GITLAB_TOKEN`, `GITLAB_HOST=<host[:port]>` and always `GLAB_CONFIG_DIR`, a token-free
  `config.yml` under `AgentStateDir/forge-glab/<host>` that lists that host alone (plus
  `api_host: <host>/<path>` for a sub-path, which glab has no variable for). glab sends an
  environment token to its default host and to every host its config lists, so the member's own
  config (which lists gitlab.com by default) must not be in play. One directory per base URL, so
  a connection moving paths never pairs one base's token with the other's config; a base path
  outside `[A-Za-z0-9._~/-]` is refused (glab joins it into the URL as text, so `%3F` would become
  a query). `glab api` with a full URL, `--hostname`, `--placeholder` or a text placeholder
  (`:fullpath`, `:repo`, `:branch`…; glab tells a full URL by `://` anywhere after filling them,
  and their text keeps `:`) builds its own request with the token, so the wrapper leaves those calls
  alone, as it does `glab alias`, any `--`, and any variable that moves glab's server, API, TLS
  or credential.
- **tea**: its environment login, `GITEA_INSTANCE_URL=<base URL>` and `GITEA_TOKEN`; tea sends it
  only to that URL. `GITEA_INSTANCE_INSECURE` is cleared. Left alone: `clone`, `pulls checkout`,
  `pulls clean` and `pulls create --agit`, whose git backend passes the token as
  `-c http.extraHeader=…` in git's argv and prints that argv when git fails; `--debug` / `--vvv`,
  which print the login; `api` with a full URL, which tea checks by host only, with `--repo`,
  or with `{owner}` / `{repo}` / `{branch}` in an endpoint not starting with `/` (tea fills them
  unescaped and then tells a full URL by its `http(s)://` start); and any `--`, which urfave/cli
  ends one command level's flags with before the subcommand parses the rest again. The scan
  reads each argument trimmed, as urfave/cli does.
- **Pinned CA**: `SSL_CERT_FILE` at `AgentStateDir/forge-ca/<host>.bundle.pem`, the system roots
  plus the connection's certificate (Go replaces its whole trust list with that file).
- **The member's own setup wins**: an explicit variable or tea's `--login` skips the helper, and
  forge-cred answers nothing when any glab config glab could read holds a credential (token, job
  token, OAuth token, `valueFromCommand` / `valueFromEnv`, keyring, any custom header) or any tea
  config a login, for any host, read
  as YAML (a file that does not parse counts as a login). glab writes a
  default config on first run, so the file existing means nothing. `glab auth` / `glab config`
  and `tea login` / `logout` run unchanged.
- **Not covered**: a redirect or a pagination `Link` from the connected server itself to another
  host carries glab's `PRIVATE-TOKEN` (glab refuses cross-host redirects only for its artifact
  client). The server is the one the token belongs to, and the wrapper cannot see the request.
- **Fails closed** and never puts the token in argv or a file; `set +x` first, as in the others.
- **Pins**: `GLAB_VERSION` (tarball checked against the release's `checksums.txt`; a `pr-gated`
  manifest row) and `TEA_VERSION` with `TEA_COMMIT`. tea is built from that tag in the `teabuild`
  stage with our Go and a bumped `x/net` (upstream's latest release, 0.16.0, is built with go1.26.6;
  #6417), and the stage fails when the tag's commit is not `TEA_COMMIT`. tea is a watch-only
  `gittags` row, bumped by hand (both pins, then `govulncheck -mode=binary` on the result). The image
  smoke checks the versions. `workspace/forge-cli-wrappers-test.sh` is the stub-based test of both wrappers.

### 8.4.1 The OAuth apps belong to **the tenant**

The apps are rows in `tenant_git_oauth` — one each for `github`, `bitbucket` and `jira`
— registered by a tenant administrator from the Console
(`/api/admin/tenants/{slug}/git-oauth`). The secret is write-only and sealed with the
master key. **The environment is not read**: `GITHUB_OAUTH_CLIENT_ID` is now for
*sign-in* only (§8.2), and `BITBUCKET_OAUTH_KEY` / `_SECRET` are referenced from
nowhere.

- **The CP runs GitHub's device flow.** The agent used to, using a client id from the
  container's environment — but **that environment is fixed at container start, and
  there are four runtime implementations**, so making it per-tenant would have required
  restarting everybody's workspace for a change to land.
- **Whether to show a button is answered by a CP-native endpoint**, `GET /api/git-oauth`.
  `GET /api/connections` is a relay to the agent and fails while the workspace is
  stopped, so it cannot decide that. Saving the resulting token still needs a running
  workspace.
- **The CP runs the refresh too**: `POST /internal/git-oauth/bitbucket/refresh` and
  `POST /internal/git-oauth/jira/refresh` (`git_oauth_bridge.go`), authenticated with the
  per-membership `AF_GIT_OAUTH_TOKEN`. The tenant comes from the token, never from the
  request. It used to hand the key and secret to the agent, which meant **the tenant's
  client secret was copied into every member's encrypted store**. Now the agent sends
  the refresh token and the CP adds the secret.
  **The refresh token does not move** — it stays in the workspace and the CP does not
  store it, preserving "the CP passes secrets through but does not hold them". Old
  copies of the key and secret are destroyed **once the bridge has succeeded once**, and
  kept until then as a fallback. Deleting the tenant's app makes the next refresh fail
  with `not_configured`.
  The bridge's coordinates live in the encrypted store (`GitOAuthBridge`), **not in the
  environment**: the credential helper is a separate process started by git, whose
  environment cannot be guaranteed.
- **Bitbucket renewals are serialized like Jira's** (2026-11-10): every Bitbucket refresh
  (`BitbucketAuthHeader`, `RefreshBitbucketAndRetry`, the git credential helper) goes through
  `gitx.RefreshBitbucketStored`: in-process mutex, the cross-process `bitbucket-refresh`
  lock (a named file lock beside the store, separate from the store's own), re-read inside it and adopt a still-fresh pair another process renewed, write
  with `secrets.Update`. A connection disconnected or replaced during the grant is not
  written back. Whether bitbucket.org rotates refresh tokens is still unmeasured.

### 8.4.2 Jira

Jira feeds the work-item inbox ([decisions/0061](../decisions/0061-work-item-inbox.md)),
not git, but shares the machinery above.

- **Pasted**: `PUT /api/connections/jira` with an email and an API token.
- **OAuth (3LO)**: `POST /api/connections/jira/oauth/start` → the provider →
  `GET /api/oauth/jira/callback` (`internal/connectsrv/jira.go`). The scopes include `offline_access`,
  the refresh token rotates, and the refresh goes through the CP bridge. It is a separate
  Atlassian app from Bitbucket's.
- The API is reached through `api.atlassian.com/ex/jira/{cloudId}`;
  `PUT /api/connections/jira/site` picks the site.

The inbox is fetched **by the agent with credentials it already holds** — the GitHub
token, the Bitbucket connection, the Jira connection — on a schedule the CP drives. The
CP keeps only non-secret metadata (`work_item_cache`); nothing is a webhook.

#### Making `jira` work without a separate login

`jira` ([ankitpokhrel/jira-cli](https://github.com/ankitpokhrel/jira-cli)) gives every agent
kind the Jira counterpart of `gh` / `bkt`: viewing, listing, creating, editing, commenting on
and transitioning issues, plus boards, sprints and epics. The real binary is
`/usr/local/libexec/jira`, and `/usr/local/bin/jira` is `workspace/jira-auth-wrapper.sh`.
The binary is built from the pinned upstream tag in the Dockerfile's `jirabuild` stage with our Go and
bumped `x/net` / `x/text` / `goldmark` (upstream's latest release, 1.7.0, is built with go1.24.1; #3339).
`JIRA_CLI_COMMIT` pins the tag's commit.
jira-cli takes its token from `JIRA_API_TOKEN`, and the environment overrides its config
file key by key (`JIRA_SERVER`, `JIRA_LOGIN`, `JIRA_AUTH_TYPE`, `JIRA_INSTALLATION`). On each
run the wrapper asks `workspace-agent jira-cred` (`workspace/agent/internal/jirax/jira_cred.go`) and fills
those variables in for one `exec`:

- **API-token connection**: `auth_type` basic, the site as the server, and the stored email
  as the login.
- **OAuth connection**: `auth_type` bearer against `api.atlassian.com/ex/jira/{cloudId}`. The
  site's own host refuses a 3LO token. `jira-cred` renews a token with less than five minutes
  left before handing it out, because the token has to last a whole jira run, not one
  request. The login is the email `/myself` reported at connect time (`JiraCreds.Login`). It
  is absent when the account hides its email, and then `jira me` prints nothing.
- **The refresh is serialized across processes.** The Agent and every `jira-cred` hold the
  same rotating refresh token, so `jiraRefreshNow` takes the `jira-refresh` store lock
  (the same pattern as the GitHub refresh) and re-reads the store inside it. Presenting a
  spent refresh token twice can revoke the authorization.
- **Config, decided by location, never by contents**: a config's `server` can be spelt in more
  ways than a shell can parse (quoted keys, comments, other formats), and a wrong guess would
  send this connection's token to another Jira. So the credential goes only to a config under
  `~/.config/agent-fleet/jira/` (the managed directory) or to a generated one:
  - `jira init --project KEY --board NAME [--force]` (or any alias: `configure`, `config`,
    `setup`, `initialize`) run through the wrapper writes `~/.config/agent-fleet/jira/config.yml`
    and gets `--installation`, `--server`, `--login` and `--auth-type` from the connection, so it
    does not prompt. Another board is `jira init -c ~/.config/agent-fleet/jira/<board>.yml …`,
    then `jira -c` that file. The files hold no secret.
  - With no config named, the wrapper uses the managed `config.yml`, or else points
    `JIRA_CONFIG_FILE` at `~/.cache/agent-fleet/jira/config.yml`, which holds only
    `installation: Cloud`: enough for `issue view` and `issue list -p KEY`. `sprint list` and the
    epic commands need the board and epic fields that only `jira init` writes.
  - **`issue create` without `jira init`**: jira-cli reads `issue.types` from the config only
    (`setIssueTypes`, v1.7.0), and `jira init`, the only writer, calls the Agile board API first
    (401 on OAuth without the Jira Software scopes). So for `issue create`, when the effective
    config is the generated one or a managed one (not named with `-c`: that one wins over the
    environment) and has no `types:` key, the wrapper runs `workspace-agent jira-issue-types KEY`
    (`-p` in any spelling, else the config's `project.key`). The helper GETs
    `/rest/api/2/issue/createmeta?projectKeys=KEY` with the token it holds itself (classic
    `read:jira-work`) and prints only the non-secret `issue.types` block. The wrapper caches it as
    `~/.cache/agent-fleet/jira/derived/issue-types-<server hash>-KEY.yml` (reused only for the same
    connection when a later fetch fails) and points `JIRA_CONFIG_FILE` at
    `derived/config-KEY-<content hash>.yml`: the base config plus that block. The name follows the
    content, so concurrent runs with different bases never share a file; the directory is 0700 and
    the files 0600 because the whole base is copied. A config that already has `types:` is left
    alone. So is one that is not plain block style (the first line at column 0, every column-0
    line a bare `key:`, no `issue` key, no `---` / `...`): appending would not merge. Any failure runs jira on its
    own config after a one-line stderr hint to run `jira init` (and says that a 401 there can mean
    missing Jira Software scopes). A managed config that has types and a plain `project.key`
    serves that project only: for `issue create -p B` with B other than the key (case-insensitive,
    no `-c`) the wrapper derives `config-B-<hash>.yml` the same way (same cache, naming, modes and
    GC) but with the base's column-0 `issue:` block cut out first and B's types appended. That
    block also holds `fields.custom`, which jira-cli sends on create, and A's custom fields must not
    reach B, so they are dropped for B (the other keys, board and epic included, stay). The cut is
    made only when the file has exactly one bare `issue:` line (any case) and defines no YAML anchor, alias or `<<` merge (the cut could leave an alias undefined) (a `--parent` / `-P` no longer blocks the cut: the parent step below overrides `project.type` anyway); otherwise, or when the
    fetch fails with nothing cached, jira runs on the base and a hint names
    `jira init -c ~/.config/agent-fleet/jira/<name>.yml --project B --board "<name>"`. A config
    whose `project.key` cannot be read plainly, or that has no `-p`, is used as is.
- **`issue create -P KEY` / `--parent`** (#2812): jira-cli v1.7.0 sends `fields.parent` only for
  `project.type: next-gen` (or a sub-task type); otherwise the key goes to the epic-link custom field
  named by `epic.link`, and with that empty it is dropped from the request, so the issue is created
  without a parent and success is reported. The configs of ours have no `epic.link`. A create that
  carries a parent therefore runs on a derived copy (`config-nextgen-<hash>.yml`, same cache and
  modes) with `project.type: next-gen` set in the effective config of ours (replaced when
  `classic`, added when absent, the `project:` block added when there is none); the base file is
  never modified and a user-owned config, `-c` outside the managed directory, `JIRA_SERVER` and
  `JIRA_API_TOKEN` runs are not touched. `-c` inside the managed directory, or a layout that cannot
  be edited safely (flow style, anchors, two `project` keys), runs unchanged after a stderr warning
  that the parent may be dropped. Scope: only `issue create`. Other users of `project.type` in
  jira-cli v1.7.0 (`epic list|create|add|remove`, `issue clone`) read the config, not the derived
  copy, so they keep working as before; `issue edit -P` exists too but needs nothing: jira-cli always sends `fields.parent` for an edit, whatever `project.type` says (pkg/jira/edit.go), so the type only matters for create. Derived copies are written with the base's owner mode masked to 0600 (a 0400 base gives a 0400 copy; the mode is part of the file name, so a cached copy is never wider). A parent is detected by the wrapper's flag scanner (values of other flags, `--` and pflag clusters such as `-hPKEY` are read as pflag reads them), and the project block is only edited when it is a flat list of plain `key: scalar` lines with at most one `type` key. Not verified against a
  live Jira (team-managed and company-managed): fields.parent is accepted by Jira Cloud for both.
- **`issue comment edit|delete KEY ID`** (jira-cli has only `comment add`): for a config of ours
  the wrapper `exec`s `workspace-agent jira-comment` with its own argv, before it asks for the
  credential, so the token never passes through the shell. The helper does `PUT` / `DELETE` on
  `/rest/api/3/issue/KEY/comment/ID` (`write:jira-work`), with the body as Markdown converted to
  ADF (`internal/jirax/jira_adf.go`, goldmark) rather than through jira-cli's wiki converter (#2476), so an edit
  repairs a garbled comment. A `--debug` run is refused. The user's own setup (next bullet) is
  exec'd unchanged, where jira answers that it has no such command.
- **`issue attachment add|list|download|delete`** (#3945; jira-cli 1.7.0 has no attachment
  command): routed the same way to `workspace-agent jira-attachment`
  (`internal/jirax/jira_attachment.go`), stdin closed, refused under `--debug`. A value of `--name` /
  `-o` that starts with `-` (a lone `-` aside) is refused: the wrapper picks the credential from its own
  argv scan, which reads `--` as the end of the flags, so `--name -- --config other.yml` would
  otherwise upload to this connection's Jira. `add` POSTs each file
  as its own `multipart/form-data` request to `/rest/api/3/issue/KEY/attachments` with
  `X-Atlassian-Token: no-check` and an exact `Content-Length` (no chunked upload), never re-sent
  except once after an OAuth 401 and a renewal (Jira refused it, so nothing was stored); it stops at
  the first failure and names the files not sent, and a transport failure or a 5xx says the current
  file may have been attached. Redirects are never followed (the credential would go with them). `list` reads `?fields=attachment`;
  `download` and `delete` first check that the ID is on that issue, then
  `GET /rest/api/3/attachment/content/ID?redirect=false` (one request, to the host the credential is
  for; written to a temporary file and renamed, under the attachment's base name, never over an
  existing file without `--force`, published with link(2) so a file that appears meanwhile is kept;
  a TERM from the wrapper's timeout cancels the transfer and removes the temporary file) or `DELETE /rest/api/3/attachment/ID`. Scopes: `write:jira-work` /
  `read:jira-work`. Uploads and downloads use their own HTTP client (the 20 s one cannot carry a
  large file); the wrapper's default bound for `add` / `download` is 600 s (`AF_JIRA_TIMEOUT`
  still overrides it), 120 s for the others. Not yet run against a live Jira (non-ASCII file names,
  the site's size limit): #3945.
- **Bodies as ADF (`comment add`, `issue create -b/-T`, `issue edit -b`)** (#2809): jira-cli sends
  them as v2 wiki markup, where `{{code}}` and `*bold*` only work at a word boundary, which
  Japanese text and full-width brackets are not. For a config of ours, `comment add` with a body
  (on the command line, `-T`, or stdin) that jira-cli would not prompt or confirm for (stdin not a
  terminal, `-T -`, or an effective `--no-input`) goes to `workspace-agent jira-comment` (POST
  `/rest/api/3/issue/KEY/comment`, `--internal` as the `sd.public.comment` property; a POST is
  never re-sent; any flag it does not know, or a boolean pflag would refuse, is refused before the
  call). `create` / `edit` with a body and no prompt to make (stdin not a terminal, or an effective
  `--no-input`) read the body first, bounded like the write (a pipe that never closes exits 124
  before anything is sent), run jira-cli with `-b` / `-T` taken out and stdin `/dev/null`, then
  pipe the body to `workspace-agent jira-description KEY [--skip-notify]` (PUT
  `fields.description`) under the same timeout and signal forwarding. The key of a create is read
  from jira-cli's `/browse/KEY` line or `--raw` JSON; when it cannot be read or the PUT fails the
  wrapper exits 3 (124 on a timeout) and says the issue exists, never re-running the create.
  Before a create, `workspace-agent jira-description-required PROJECT TYPE` reads createmeta (the
  paged `/issue/createmeta/{project}/issuetypes[/{id}]`); when the description is required, the
  body goes with the create through jira-cli's own conversion (on stdin, argv untouched). A create
  that is still refused with `- description:` is not re-sent: jira-cli prints field errors
  without their status, so "refused, nothing created" cannot be told from a failure after the
  issue was made; the wrapper names `AF_JIRA_ADF=0`, which turns the three ADF paths off. A read
  error on the body stops before anything is sent. An edit whose only change is the
  body skips jira-cli. Flags are read the way pflag reads them (last value wins, `-h=v`, short
  clusters such as `-hpAB`; a shorthand it does not know leaves the run to jira-cli). Help,
  an effective `--web`, a bare-number key (jira-cli completes it from the config) and `edit -T`
  stay with jira-cli. The Markdown parser applies the CJK-friendly amendment to CommonMark's
  flanking rules (`goldmark-cjk-friendly`), so `**「x」**です` is bold.
- **The user's own setup wins**: an explicit `JIRA_API_TOKEN` or `JIRA_SERVER`, a `jira init`
  given its own `--server` / `--login` / `--installation` / `--auth-type`, or any config outside
  the managed directory (`-c` in any spelling, `JIRA_CONFIG_FILE`, or jira's own default
  `~/.config/.jira/.config.yml`) makes the wrapper exec jira unchanged. A misread argv can only
  make a config look like someone else's, which runs jira without the token.
- **No credential for a debug run**: `jira --debug` dumps every request, Authorization header
  included, so `--debug` or `JIRA_DEBUG` runs jira without the token and says why on stderr.
  A config's own `debug:` cannot be read reliably (YAML tags, flow style, JSON), so every
  injected run sets `JIRA_DEBUG=false`, which jira ranks above the config file.
- **Fails closed**: if `jira-cred` errors or answers without a token, jira runs with no
  injected auth. The token is never an argument, never written to a file, and exists only in
  the environment of that one jira process: the wrapper switches off an inherited xtrace and
  allexport before it holds the token. `jira version` skips the helper, so the
  Toolchains probe takes no store lock.
- **5xx hint**: when a Jira Cloud site (a host under `atlassian.net`, as `watch.JiraCloudHost`
  decides) answered a call with a 5xx, one line after the error names the `status` watch (ADR 0133).
  For jira-cli's read-only commands (`readonly_cmd`) it reads the stderr the wrapper captures for
  their re-runs (the last attempt), when stdout and stderr are not a terminal. Every other jira-cli
  run with no terminal (the writes, and commands `readonly_cmd` does not know) passes its stderr
  through a pipe to a relay run in a process substitution (`relay_5xx`: `tee` into the same rule),
  which hands every byte on as it comes, bounded or not. It is deliberately not a `coproc`: bash 5.3
  can abort while it exits with a coprocess that is just ending (#6844). The startup probe cannot promise
  that the relay's own `tee` runs, so the relay's shell holds jira's pipe until `tee` hands it a first
  byte; a `tee` that ends without one leaves that shell to become `cat` and copy jira's stderr to the
  caller, with no hint
  (#6875). A create on the description path reads the
  stderr it already holds. A run with a terminal, at its start or now, gets none. Only jira-cli
  1.7.0's `ExitIfError` form counts (an empty line, then Jira's error body or, without one, the
  status line, and at the end "Received unexpected response '<status>'" and its fixed line), not a status in Jira's message or
  in an error of jira-cli's own. The Agent's `jira-comment`, `jira-attachment` and
  `jira-description` add the line themselves.

**Limits worth knowing:**

- **Scopes on OAuth**: boards, sprints, epics and `jira init` call `/rest/agile/1.0`, which
  accepts no classic scope (`issue create` does not need them, see above). The tenant's Jira app has to grant read:board-scope:jira-software,
  read:project:jira, read/write:sprint:jira-software, read/write:epic:jira-software,
  read:issue-details:jira and read:jql:jira. The administrator then ticks the
  `jira_software` scope group on the app (`tenant_git_oauth.scope_groups`), and only then does
  the authorize URL ask for them: Atlassian refuses an authorization that names a scope the
  app lacks. Measured (2026-10-19): the refusal is a dead-end "Something went wrong" page on
  Atlassian's side with no redirect back to the callback, so there is no `error=invalid_scope`
  for af to catch and retry without the Software scopes; the tenant option cannot be dropped.
  Members already connected reconnect to receive them. An API-token connection has
  whatever the account can do.
  Making the absence visible: the Agent keeps the scopes accessible-resources reports for the
  current site (`JiraSite.Scopes`) and derives `softwareScopes` (`granted` / `missing`, absent
  when unknown: API token, or a failed lookup). A store from before the field is filled in
  from accessible-resources on the next `jira-cred` or Jira fetch (bounded, throttled, written
  only onto site entries that have no scopes), so no reconnect is needed to see the warning. The Settings Jira card shows
  "Boards, sprints and epics: not available" on `missing`, and `workspace-agent jira-cred`
  prints `software=missing`, on which the wrapper writes the same one line to stderr for
  `board`, `sprint`, `epic` and `init` and then runs jira unchanged.
- **Links on OAuth**: jira-cli builds browse URLs from its server, so with OAuth they point at
  `api.atlassian.com/ex/jira/...` rather than the site.
- **Pin**: `JIRA_CLI_VERSION` and `JIRA_CLI_COMMIT` in the Dockerfile (v1.7.0, the latest release).
  The `jirabuild` stage clones that tag, fails unless HEAD equals `JIRA_CLI_COMMIT`, bumps
  `x/net` / `x/text` / `goldmark`, and builds with the pinned `GO_VERSION` (the release tarball is
  go1.24.1 and carries the #3339 findings). Measured against a stub: v1.7.0 garbles multi-byte text
  only on the Data Center path (`/rest/api/2`, wiki markup). The Cloud path (`/rest/api/3`,
  ADF) renders Japanese correctly, so there is no reason to build `main` from source while the
  connection is Cloud-only. The image smoke checks the pinned version.

### 8.4.3 Confluence

`confluence` ([pchuri/confluence-cli](https://github.com/pchuri/confluence-cli), MIT, npm) gives
every agent kind reading, searching, creating and updating Confluence pages. It rides the Jira
connection: one Atlassian 3LO authorization covers both products, so there is no second
connection to make or to refresh. The package is installed into `/usr/local/lib/confluence-cli`,
`/usr/local/libexec/confluence` links to its bin, and `/usr/local/bin/confluence` is
`workspace/confluence-auth-wrapper.sh`. The CLI reads `CONFLUENCE_DOMAIN`, `CONFLUENCE_API_PATH`,
`CONFLUENCE_AUTH_TYPE`, `CONFLUENCE_API_TOKEN` and `CONFLUENCE_EMAIL` from the environment, and
when they are set it ignores its config file altogether. On each run the wrapper asks
`workspace-agent confluence-cred` (`workspace/agent/internal/jirax/confluence_cred.go`) and fills
them in for one `exec`:

- **OAuth connection**: `bearer` against `api.atlassian.com`, path
  `/ex/confluence/{cloudId}/wiki/rest/api`. The site's own host refuses a 3LO token.
  `CONFLUENCE_SITE_URL` is the site, so page links point at it. Measured against a stub server
  with the pinned CLI: it sends `Authorization: Bearer …` to exactly that path.
- **API-token connection**: `basic` with the stored email, against the site's host and
  `/wiki/rest/api`.
- **One refresh, one lock.** `confluence-cred` and `jira-cred` share `freshConnection`, so the
  renewal takes the same `jira-refresh` store lock and re-reads the store inside it. A rotating
  refresh token is exchanged once whichever of jira, confluence or the Agent notices the expiry
  (`TestConfluenceAndJiraCredShareOneRefreshExchange`).
- **Scopes are an opt-in group, like Jira Software.** Atlassian refuses an authorization that
  asks for a scope the app was not given, so the Confluence scopes (`confluenceScopes` in
  `control-plane/internal/connectsrv/jira.go`) are requested only when the administrator ticks the
  *Confluence* group on the tenant's Jira card (`scope_groups: ["confluence"]`) after adding them
  to the app. A tenant that does nothing keeps connecting with the Jira scopes exactly as before.
  A connection made without them gets, from `confluence-cred`, an `unusable=` reason (the site's
  recorded scopes contain nothing with `confluence`), and the wrapper prints one line telling the
  member to reconnect Jira instead of running into a bare 401. Unknown scopes (an older store,
  a failed lookup) are never a refusal. The verdict is the union over every accessible-resources row with the site's id (Jira and Confluence rows share it). Settings shows the same verdict
  (`confluenceScopes: "missing"` in the connection status).
- **v2 through the CLI itself (2.31.2, #3274).** Atlassian has removed the v1 `/content` and
  `/space` endpoints on current Cloud sites (410). From 2.31.1 confluence-cli switches a command to
  `/wiki/api/v2` once a v1 endpoint answers 410 (only on a host it takes for Cloud; the
  `api.atlassian.com` gateway always is), and 2.31.2 converts Markdown with CJK-friendly emphasis
  (pchuri/confluence-cli#300), so every subcommand goes to the CLI. From 2026-11-03 to that release
  an Agent-side v2 shim answered the page core (#3266); it was removed once the CLI covered both.
  The group's granular scopes follow the CLI's README table for pages, spaces, ancestors
  (`read:content.metadata`: `info`, `create-child`, `copy-tree`, `export`), blog posts and folders
  (incl. `read:hierarchical-content` for folder children). Not requested, on purpose: `delete:*`
  (agents do not delete pages) and the v2 comment scopes (replies, inline comments given only
  `--inline-selection`, `comment-resolve`), which answer 401/403. Listing comments, other comment
  adds, attachments, versions and properties are still v1 in the CLI and answer 410 where Atlassian
  removed them. `confluenceScopes` reads `"outdated"` for a grant that lacks any of the granular
  scopes (`jirax.confluenceRequiredScopes`): Settings shows a reconnect hint, and `confluence-cred`
  still serves the connection (search works) with an `outdated=` line the wrapper prints once
  before a command that moves to v2. `workspace/confluence-convert-golden-test.sh` (CI installs the
  pinned CLI) pins Markdown↔storage for Japanese and Korean goldens, so a bump that regresses CJK
  emphasis fails before it ships.
- **Read-only retry**: `readonly_cmd` in the wrapper re-runs the subcommands it lists
  (`attachments` only without `-d`/`--download`/`--dest`) up to twice after a transport error read
  from the CLI's own error line (ECONNRESET, ETIMEDOUT, …; never an HTTP status), replaying only the
  last attempt, and only when stdout and stderr are not terminals. `AF_CONFLUENCE_TIMEOUT` (default
  60 s, 0 = none) bounds one attempt with a shell watchdog rather than `timeout(1)`, so no helper
  process inherits the token. Unknown words count as writes and run once.
- **Page writes** (`create`, `create-child`, `update`, `move`; `run_write`) are never re-sent.
  Unattended they run once under the same bound, because the CLI sets no request timeout; with a
  terminal attached they are not bounded, and stderr is shown as it comes and kept (`tee`, which
  does not get the token). Either way a timeout or transport failure adds a "may or may not have
  been written" line, since the CLI only prints the socket error. A `--file` body is checked with
  `iconv -f UTF-8 -t UTF-32LE` (a UTF-8 target lets code points above U+10FFFF and 5-byte forms
  through) and refused if invalid: the CLI would decode it with replacement characters and write
  the mangled text with exit 0. A `--file` that is not a regular file (`/dev/stdin`, a pipe) is
  read once into a private copy that is checked and passed by path, because the CLI gets no stdin.
  The arguments are read the way commander reads them (a value-taking option takes the next word,
  nothing after `--` is an option, the last `--file` wins), so only the `--file` the CLI will use is
  checked or copied, and a body that merely looks like `--file=…` is left alone. With a terminal,
  tee is opened with `exec {fd}>` and waited for before its copy is read.
- **The user's own setup wins, decided by what is there, never by reading a config**: any
  `CONFLUENCE_*` variable that selects a host, identity or credential, a `--profile` flag, or a
  `config.json` in `CONFLUENCE_CONFIG_DIR` (else `$XDG_CONFIG_HOME/confluence-cli` and
  `~/.confluence-cli`) runs the CLI unchanged. `init`, `profile`, `stats`, `help`, `--version` and
  `--help` never ask the Agent, which also keeps the Toolchains probe off the store lock.
- **Fails closed**: any helper error runs the CLI with no injected auth (after a one-line hint
  that names Settings and `confluence init`); only an `unusable=` answer stops it. The token
  lives in the wrapper's variables and, at the end, in the CLI's environment (a prefix assignment on the one command that runs it): never argv,
  never a file, never printed (`workspace/confluence-auth-wrapper-test.sh`, run by CI, checks
  each of these against stubs). `CONFLUENCE_CLI_ANALYTICS=false` stops the CLI writing a usage
  counter into its config directory.
- **5xx hint**: when Confluence Cloud answered a call with a 5xx, one line after the error names
  the `status` watch (ADR 0133). Cloud means the connection's site under `atlassian.net` (the rule
  of `watch.JiraCloudHost`) and an API host that is that site or `api.atlassian.com`. Only the runs
  whose stderr the wrapper already holds get it: a read-only command (`readonly_cmd`, the last
  attempt) when stdout and stderr are not a terminal, and a page write (`create`, `create-child`,
  `update`, `move`), with or without a terminal. Only confluence-cli 2.31's own error handler counts:
  stderr that starts with `Error: Request failed with status code 5xx` (axios's message), alone or
  followed by `API response:`. A status in Confluence's response body, an error wrapped in a
  command's own message, or any line before it (a deprecation or front-matter warning) gives no
  hint, and neither does `confluence api` (it prints the bare body) or `--json` (its stderr is one
  JSON object, and a line after it would break a reader that parses it). No hint either when
  `https_proxy`, `HTTPS_PROXY`, `all_proxy` or `ALL_PROXY` is set: axios replays a proxy's failed
  CONNECT status as if the server had sent it. The status is taken as the site's. That is an
  assumption: axios follows a redirect to another host without naming it, and none of these
  commands is known to be redirected off the site, but a 5xx from such a target would be
  told as Confluence's. A hint line is written by a bounded `timeout --foreground printf`, so a
  closed or stalled stderr reader cannot end or hold the wrapper, and the writer stays in the
  terminal's foreground group (`stty tostop` would stop it otherwise). Without `timeout` on `PATH`
  the line is not written. Unattended, a signal during the check still exits 130.
- **Pin**: `CONFLUENCE_CLI_VERSION` in the Dockerfile. The package ships an
  `npm-shrinkwrap.json`, so its dependency tree is pinned with it. The Dockerfile checks that
  `--version` prints the pin.
- **Not verified end to end**: the image build and a live authorization holding the full scope
  list have not been run (neither is reachable from a development workspace). The scope list
  follows the CLI's README for the commands it documents.

## 8.5 Claude authentication and onboarding

**The method**: the CLI's own subscription sign-in, `claude auth login --claudeai`. The
agent drives a PTY, extracts the authorise URL, the Console shows it, the user approves
in their own browser and pastes the code back, and **the CLI itself writes its
credentials file** (`$CLAUDE_CONFIG_DIR/.credentials.json`, with a refresh token). The
endpoints are `POST /api/connections/claude/{start,complete}` and
`DELETE /api/connections/claude`. Status is `claude auth status`, disconnect is
`claude auth logout`. Running `/login` by hand in a terminal still works.

- **The foundation, established by measurement**: the subscription flow's redirect URI
  is a **hosted code-display page — it does not depend on a localhost callback at all**,
  so it works headless and remote unconditionally.
- **"It shows the login method chooser" is an onboarding problem, not an authentication
  one.** Even when `claude auth status` reports being logged in, a missing
  `hasCompletedOnboarding` makes the interactive TUI re-run its wizard, whose first step
  is choosing a login method — so it *looks* unauthenticated. The fix is to seed
  `hasCompletedOnboarding` and the folder's `hasTrustDialogAccepted` at every session
  start (`ensureFolderTrusted`); **skipping permissions does not skip those**.
  With `CLAUDE_CONFIG_DIR` set, **`.claude.json` is read from there too** — writing the
  one in the home has no effect.
- **Expiry is visible.** `CredentialExpiry` reads the credentials file's expiry; the
  status carries `expires_at` / `days_left` / `expired`, an expired session shows the
  `auth` state, and sends to it are refused with `auth_expired`. Re-authenticating is a
  disconnect plus the same flow. A token in the agent's own environment
  (`CLAUDE_CODE_OAUTH_TOKEN`, `ANTHROPIC_API_KEY`) overrides the file.
- **`claude auth status` is slow** (21–28 s measured), so the status probe runs off the
  request path with its own budget.
- **Lessons, kept here so they are not repeated:**
  1. Injecting a setup token through `CLAUDE_CODE_OAUTH_TOKEN` works **headless only —
     the interactive TUI does not read it**.
  2. A synthesised credentials file with no refresh token is **rejected** by the
     interactive TUI.
  3. `ANTHROPIC_AUTH_TOKEN` authenticates but is billed as API usage, which can disable
     subscription features.
  - **The judgement lesson**: neither the status command nor the banner proves
    authentication works. **Only a real prompt and a real answer do.** And **auth and
    onboarding are different things**
    ([decisions/0002](../decisions/0002-claude-auth-onboarding.md)).

## 8.6 The other agent CLIs

Which kinds can sign in, and how a member does it from the Console, is
[ref/agents](../../guide/ref/agents.md#sign-in-methods); this section is only the
contract underneath. **No kind needs a CP callback.** A kind's credential reaches it in
one of three ways:

- **The CLI's own login, driven by the agent**, after which the CLI writes its own
  credentials: codex, cursor, kiro, agy, muse, and opencode's account sign-in.
- **A key the member pastes**: opencode's provider keys are kept in the encrypted store
  and injected into the environment; codex's and muse's API keys are handed to the CLI,
  which writes its own file.
- **Another connection**: copilot rides the GitHub connection (§8.3); lcpp uses the
  deployment's engine (§8.9) or the member's own llama.cpp server.

| Kind | Endpoints (under `/api/connections/`) | Where the credential lives |
|---|---|---|
| codex | `codex/api-key`, `codex/device/{start,poll}`, `DELETE codex` | `~/.codex/auth.json`, the CLI's own |
| opencode | `PUT opencode`, `DELETE opencode/{env}`, `opencode/oauth/{start,poll,cancel}`, `DELETE opencode/oauth`, `opencode/serve/restart` | keys in the encrypted store; the account in opencode's own database |
| cursor | `cursor/{start,poll}`, `DELETE cursor` | `~/.config/cursor/auth.json`, the CLI's own |
| kiro | `kiro/{start,poll}`, `DELETE kiro`, `kiro/install` | the CLI's own database |
| agy | `agy/{start,complete}`, `DELETE agy` | the CLI's own token file |
| muse | `muse/{start,poll,api-key}`, `DELETE muse`, `muse/install` | `~/.config/muse/auth.json`, the CLI's own |
| copilot | — (its state is a field of `GET /api/connections`) | the GitHub connection; the Managed child gets it as `COPILOT_GITHUB_TOKEN` |
| lcpp | `PUT lcpp`, `DELETE lcpp`, `lcpp/check` | the member's own server in the encrypted store; the deployment's engine token is not stored |

How the logins are driven, which is where they break:

- A login's state lives only in the agent's memory, so the CP relays these flows through
  `restLoginFlow`, which refuses while the workspace is still converging rather than let
  a retiring task lose the flow.
- codex (`--device-auth`), cursor, kiro and agy run on a PTY, and the agent scrapes the
  URL (and code) off the screen. agy has no headless login at all: the agent walks its
  interactive TUI, including its onboarding. muse runs over **a pipe, not a PTY** — on a
  PTY it waits for Enter. opencode's account flow goes through `opencode serve`'s own
  HTTP API, not a screen.
- **codex**: injecting the credential by environment does not work (`codex login status`
  stays logged out), so both paths make the CLI write its own file. The CLI polls OpenAI
  itself. When the ChatGPT account has device-code login switched off, the start fails
  with `no_url`. The connected card reads the email and plan from `auth.json`'s
  `auth_mode` and id-token claims.
- **opencode**: the environment name must match `^[A-Z][A-Z0-9_]{1,63}$`. **The key is
  never put on the command line**: a Terminal (CLI) session receives it through
  `tmux new-session -e`, and a Managed session through the environment of the shared
  `opencode serve` daemon, which is why changing a key needs `serve/restart`. No
  plaintext auth file is created ([04 §4.3](04-agent.md)).
- **muse**: saving an API key is refused with `account_login_present` while an account is
  signed in.

## 8.7 MCP — the outward contract

| Surface | Who connects | Auth | Scope |
|---|---|---|---|
| The CP's `/mcp` | an external Claude client | bearer PAT, exempt from the login gate | member tools, plus admin read/write tools **with the role resolved live on every call** |
| The agent's `mcp-stdio`, assistant side | the in-container assistant chat | the agent's own token, from the same container | read-only by default; `--write` advertises the fleet operations |
| The agent's `mcp-stdio`, session side | every agent CLI in a session | the agent's own token, forwarded to the child | a narrow set, below |
| MCP servers a user or tenant adds | every agent CLI | whatever the server wants | — |

**The CP's endpoint** exists only when `AF_MCP_ENABLED=true`. It is POST-only JSON-RPC
answered with JSON (no SSE) and speaks both protocol eras
([decisions/0032](../decisions/0032-mcp-2026-07-28.md)). A PAT is stored as a hash
(`GET|POST /api/pat`, `DELETE /api/pat/{id}`) and carries a scope clamped to the role's
ceiling; the tenant always comes from the token. The member tools drive, launch, clean
up and meter your own sessions and manage memos; the admin tools read workspaces, usage,
egress and the audit log, and write only to stop a workspace or session, set a quota, or
*propose* an allowlist change, each write audited with the PAT as the actor. The
dangerous tier (key rotation, recreating workspaces, bulk stops) is not planned
([decisions/0006](../decisions/0006-mcp-unified.md)). A client is configured as:

```json
{"mcpServers":{"agent-fleet":{"type":"http","url":"<PUBLIC_BASE_URL>/mcp","headers":{"Authorization":"Bearer <PAT>"}}}}
```

**The session side** is the built-in server (`mcpreg` `BuiltinAF`), registered under a
per-boot name `af_<8 hex>` so a repository's own `af` cannot shadow it. It is written
into the native config of claude, opencode, codex, cursor, kiro, agy and copilot, sent
over the wire to muse, and called in-process by lcpp. Because codex starts MCP children
with an empty environment, `AGENT_TOKEN`, `AGENT_ADDR`, `AF_SESSION_NAME`,
`AF_CP_BASE_URL` and `AF_MEMO_TOKEN` are forwarded explicitly. What it advertises is
assembled in `mcpStdioToolList`:

| Group | When |
|---|---|
| handoff, `af_report`, `af_stop_after_turn`; session status and usage; memos (list, add, update); `branch_name` (the branch-name resolver, ADR 0103) | always |
| the Chromium attach tools | started with `--chromium-attach`, which the built-in registration always passes (`mcp-stdio --self-report --chromium-attach`) |
| `list_peer_sessions`, `send_to_peer_session`, `peek_session_output` (read-only) | the user's peer-messaging setting |
| `search_sessions` (full-text search over past sessions' conversations, read-only, ADR 0110) | the user's past-session search setting, on by default |
| `memory_index` / `memory_search` / `memory_read` / `memory_save` / `memory_forget` (AF-owned memory shared by every kind, ADR 0108) | the user's Agent Fleet memory setting, off by default |
| launching and steering sessions (`create_session` …); driving reaches only the caller's own children | the user's session-spawn setting |
| `generate_image` | the user's image-generation setting, then per `tools/list` |
| the image studio's tools | when the session is bound to a studio |

Anything not advertised is **refused on call as well**, checked against the last
`tools/list`; a watcher sends `notifications/tools/list_changed` when the set changes.
Deleting memos or sessions is never exposed here.

**Servers a user or tenant adds** ([decisions/0031](../decisions/0031-mcp-registry.md))
are written into each CLI's own global config; the agent removes only names it wrote
itself. Tenant servers come from `GET /internal/mcp-servers` (`AF_MCP_TOKEN`), and the
agent keeps its last copy when the CP is unreachable. The built-in ops servers
(PagerDuty, Grafana, CloudWatch, AWS) run as `workspace-agent mcp-run <id>`, which
injects the stored credential at spawn.

## 8.8 AWS

Two unrelated things talk to AWS, and they must not be confused: the CP using the
deployment's own account, and a member using theirs.

**The deployment's own account** (the CP's IAM role; nothing is stored). Production runs
`ecs-ec2`. The runtimes register task definitions, upsert services, create EFS access
points and inject secrets as SSM SecureString parameters; `ecs-ec2` adds a persistent
EBS home per user, the EC2 slot pool, snapshots and SSM `SendCommand`
([09 §9.5](09-deploy.md)). The CP also buys engine instances with EC2 Fleet
(`engineFleetAPI`, [decisions/0077](../decisions/0077-engine-boxes-bought-by-cp.md)), and
calls Cloud Map, Cost Explorer, Polly, S3, Secrets Manager and CloudWatch Logs. Each
SDK client sits behind an interface (`ecsAPI`, `ec2API`, `engineFleetAPI` …) so it can be
tested. The CP never calls Bedrock.

**A member's accounts** (pattern (a); **no AWS secret is stored in, or reaches, the
CP**):

- The profiles are rows in the CP (`ssm_profile`, plus `ssm_host` for SSM targets;
  [06 §6.2](06-data.md)). The workspace fetches them from `GET /internal/aws-profiles`
  (`AF_AWS_PROFILES_TOKEN`) and writes a managed block into `~/.aws/config`.
- A profile has a kind: `sso`, or `assume_role` (issue #1109), which holds a role ARN, the id of the
  `sso` profile it assumes from and optional external ID, session name and duration, and no portal. The
  managed block writes it as `role_arn` + `source_profile` only while that source is itself exported;
  the bridge wire carries `kind`, `roleArn`, `sourceProfile`, `externalId`, `sessionName` and
  `durationSeconds` for these and leaves them out for `sso` rows, so an `sso` profile's export is
  unchanged. The store refuses a source that is not an `sso` profile of the same member and a delete
  or kind change that would orphan a chain.
- **An SSM session** runs `aws sso login --use-device-code --no-browser` and then
  `aws ssm start-session` inside the workspace; the Console polls
  `GET /api/sessions/{name}/ssm-login` for the device code.
- **`af-aws-exec`** asks the Console for the login instead of starting one
  ([decisions/0102](../decisions/0102-aws-login-through-the-console.md)): the device code
  starts only when the member presses the button (`/api/aws-login/…`). The code and URL
  pass through the CP to the browser and are audited; the tokens do not. The child runs
  with the container and instance-metadata credentials removed, so it cannot fall back
  to the workload role.
- The SSO cache lives in `~/.aws/sso/cache/` inside the workspace.

The key custodian can be AWS KMS (`AF_KEY_CUSTODIAN=kms`; `KeyCustodian`, [07 §7.6](07-security.md)).

## 8.9 Engines

Engines are model servers the deployment provides — llama.cpp, ComfyUI, an
OpenAI-compatible image API. **A workspace never talks to an engine in the
deployment's table directly**, and never holds an upstream credential:

- The CP injects a per-membership issuing token, `AF_ENGINE_ISSUE_TOKEN`, at workspace
  start. With it the agent buys, from `POST /internal/engine/token`, a gateway token
  bound to the membership and one engine key, and also to one session when the caller
  names one. The routes that name none — opencode's shared Managed daemon, image
  generation and the boot-time probes — get a token for the whole workspace.
  `engineToken` caches it until half its lifetime. opencode receives it as `AF_ENGINE_TOKEN`; lcpp and image generation, which run inside
  the agent, use it directly. Either way the call goes to the CP's gateway,
  `/engine/{key}/v1/…`, which is exempt from the login gate. The CP adds the upstream
  credential: `AF_ENGINE_API_KEY_<KEY>` in its environment for an external row, or an SSM
  SecureString for one it manages
  ([decisions/0083](../decisions/0083-openai-compat-image-provider.md)).
- **A member's own llama.cpp server** (§8.6, lcpp) is the exception: the agent reaches
  its URL directly, with the optional API key from the encrypted store, and the CP is not
  involved. When it is set, it wins over the deployment's engine.
- **Borrowing another deployment's engines** is CP to CP, outbound only
  ([decisions/0079](../decisions/0079-remote-engine-from-another-deployment.md)). The
  borrower sets `AF_REMOTE_ENGINE_URL`, `AF_REMOTE_ENGINE_TOKEN` (issued by the lender's
  super_admin with `POST /api/admin/engines/issue-token`) and optionally
  `AF_REMOTE_ENGINE_KEYS`; it exchanges the issuing token for engine tokens it keeps
  only in memory, and polls the lender's `GET /internal/engine/catalog`. The lender
  stores nothing new. The procedure is
  [operate/engines/borrow](../../guide/operate/engines/borrow.md).
- **Model ingest** downloads from Hugging Face and Civitai with a deployment-wide token,
  set by a super_admin and sealed in a settings row; on AWS it is also copied into the
  stack's Secrets Manager secret for the ingest task, which the CP writes but never
  reads.
- Image generation through codex or agy spends that CLI's own sign-in (§8.6); no key is
  involved ([decisions/0069](../decisions/0069-image-generation-providers.md)).

## 8.10 Chat bridges and ops tools

- **Discord and Slack** ([decisions/0020](../decisions/0020-chat-bridge.md)): each user
  registers their own bot, and **the agent** — not the CP — opens an outbound WebSocket
  and keeps it open: Discord's Gateway with a bot token, Slack's Socket Mode with a bot
  token and an app-level token. No webhook and no public URL, so the bridge is live only
  while the workspace runs. The CP relays `PUT|DELETE /api/connections/{discord,slack}`
  and their inspection endpoints. A send-only Teams slot is designed but not built.
- **What reaches the chat, and once**: a notification is written to the outbox first
  (`internal/notice`) and then to the bridge's queue, both on local disk. When the queue
  cannot be written, the event is held beside the outbox (`*.bridge`), where the Control
  Plane's ack does not remove it, and the sender queues it on a later pass. Every queue entry
  carries its event's ID, and the sender keeps a marker per ID it is done with
  (`bridge-sent/`), so an event that is told again because its own marker could not be
  written goes out once.
- **PagerDuty and Grafana**: a pasted API token in the encrypted store
  (`PUT /api/connections/{pagerduty,grafana}`), used by the ops MCP servers of §8.7.
  CloudWatch and AWS store only a profile name and use the member's AWS profiles
  (§8.8).
