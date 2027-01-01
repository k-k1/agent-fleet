---
audience: "operators, helper authors and auditors who need the exact wire contract, audit actions, limits and variables of Workspace SSH"
source_of_truth: "the Control Plane's SSH routes (`control-plane/internal/sshsrv/relay.go`, `helper.go`, `signin.go`), the helper's request signing (`ssh-helper/sign.go`) and the Agent's SSH endpoint (`workspace/agent/internal/sshx`)"
---

# Workspace SSH reference

English | [日本語](workspace-ssh.ja.md)

Workspace SSH is a gated preview. This page is the contract a client of the Control Plane has to match. The helper that members run is described in [SSH helper reference](ssh-helper.md), and the task pages are [Connect to your workspace over SSH](../user/workspace/ssh.md), [Allow Workspace SSH for a tenant](../admin/access/workspace-ssh.md) and [Turn on Workspace SSH](../operate/secure/workspace-ssh.md).

## Routes

Every route answers 404 (and a wrong method 405) when the deployment does not serve SSH: `AF_SSH` is not `1`, or the public URL is not an `https` origin. The 404 and the 405 carry none of the headers below.

| Method and path | Called by | Authentication |
|---|---|---|
| `GET /ssh/login` | The member's browser, opened by `af-ssh-helper login` | The Console session |
| `POST /ssh/login/allow` | The approval page | The Console session, a single-use ticket and same-origin |
| `POST /ssh/login/exchange` | The helper | A signature by the new device key over the sign-in code |
| `GET /ssh/stream` | The helper's `connect` | The signed request headers |
| `POST /ssh/logout` | The helper's `logout` | The signed request headers |
| `GET /ssh/hostkey` | The helper's `trust` | The signed request headers |
| `GET /api/ssh/devices`, `DELETE /api/ssh/devices/{id}` | The Console (SSH devices) | The Console session |
| `GET /api/ssh/helper` | The Console (Install the helper) | The Console session |
| `GET /api/ssh/workspace`, `POST` and `DELETE /api/ssh/workspace/hold`, `POST /api/ssh/workspace/host-key` | The Console (SSH and your Workspace, [The workspace's state](#the-workspaces-state)) | The Console session |

No other credential is accepted on the stream: not a personal access token, an MCP token or a Console cookie.

## Sign-in

1. The helper makes an ed25519 key, listens on `127.0.0.1` on an unprivileged port, and opens `GET /ssh/login` with the query `pubkey` (`ssh-ed25519 <base64>`), `state` (random, one attempt), `callback` (exactly `http://127.0.0.1:<port>/callback`, port 1024 to 65535), `name`, `os` and `version`. `name`, `os` and `version` are self-declared. `name` and `os` only label the device. `version` is also what the minimum-version check reads on this page. An optional `tenant_slug` (a tenant slug: lower-case letters, digits and hyphens, at most 40) names the tenant to approve for. The page looks it up among the signed-in member's own memberships only and goes straight to that approval; an unknown slug, someone else's tenant and a tenant that SSH is off for get the same refusal page. `tenant_slug` together with the chooser's `tenant` (a membership id) is a bad request, and one is never turned into the other.
2. The page shows the account, the tenant, the device and the key fingerprint. A member of several opted-in tenants chooses one. Pressing Allow posts `POST /ssh/login/allow`, which sends the browser to the callback with a one-time `code` and the `state`. The code lives 30 seconds and works once. The approval ticket lives 5 minutes.
3. The helper checks the `state`, then calls `POST /ssh/login/exchange` with a JSON body `{"code","public_key","signature"}`. The signature is the base64 (standard) ed25519 signature over `af-ssh-signin/v1`, the code and the origin, joined by line feeds. Redeeming the code and registering the device are one transaction.
4. `200 {"device_id","name","fingerprint","membership_id","tenant"}`, where `membership_id` and `tenant` (the slug) name what the code was approved for, read from the approval and never from the request. A server that does not send them is an older server; `400 {"error":"invalid_request"}` for a malformed body or signature; `400 {"error":"invalid_code"}` for a code that is unknown, used, expired or for another key; `403 {"error":"forbidden"}` when the tenant switch, the membership or the network rule refuses; `426 helper_too_old` (the body of [Helper version policy](#helper-version-policy)); `429 {"error":"rate_limited"}`; `500 {"error":"unavailable"}`. Which request checks which part of the tenant's rule: the candidate list, the approval and the code exchange check the sign-in provider and the address; the stream and the host-key lookup check the address only; logout checks neither.

   A code that was already used is not simply refused. The exchange first checks the signature and that the key is the one that was approved. Only when a used code is presented again with a valid signature by that approved key does it revoke the device the first redemption made, and answer `400 invalid_code`. A used code alone, or with another key, revokes nothing.

A device belongs to one membership and so to one tenant. A helper may hold one device per tenant of an address, each with its own key. It ends 30 days after its last use and 90 days after sign-in. A new key needs a new approval.

## Signed requests

`GET /ssh/stream`, `POST /ssh/logout` and `GET /ssh/hostkey` carry no body and no token. The device signs the request itself and sends four headers:

| Header | Value |
|---|---|
| `X-AF-SSH-Device` | The device id (at most 64 characters). |
| `X-AF-SSH-Nonce` | 22 to 64 URL-safe characters (`A-Z a-z 0-9 _ -`). The helper sends 128 random bits. |
| `X-AF-SSH-Expires` | Unix seconds. |
| `X-AF-SSH-Signature` | The base64 (standard) ed25519 signature of the message below. |

The signed message is these six lines, joined by `\n` with no trailing one: the purpose string, the origin, `METHOD path`, the device id, the nonce and the expiry.

| Route | Purpose string | Method and path line |
|---|---|---|
| Stream | `af-ssh-connect/v1` | `GET /ssh/stream` |
| Logout | `af-ssh-logout/v1` | `POST /ssh/logout` |
| Host key | `af-ssh-trust/v1` | `GET /ssh/hostkey` |

A request is accepted when its expiry is after the server's now and at most 60 seconds ahead of it. There is no allowance on the past side. The helper sets the expiry 20 seconds ahead. Each refusal of these routes that reaches the handler carries `X-AF-Server-Time` (Unix seconds). A successful `101` does not. The helper acts on it only for a `401` whose time differs from its own by 2 seconds or more, corrects its clock and retries once. The nonce is recorded under a unique constraint with the device, so a request works once, on any replica.

The helper sends `X-AF-SSH-Helper: af-ssh-helper/<semver> (<os>/<arch>)` on every request. An unknown device, a wrong signature, a replay and a malformed request all answer `401 {"error":"invalid_request"}` alike.

## The stream

`GET /ssh/stream` with `Upgrade: websocket`. Frames are binary and carry the SSH bytes. Each side pings every 20 seconds, and the read limit is 1 MiB per WebSocket message. A device may hold 8 streams at once, counted by each Control Plane instance on its own: streams of the same device that reach different instances are not added up.

| Status and code | Cause |
|---|---|
| `101` | The stream is open. It carries `X-AF-SSH-Helper-Latest` when the deployment sets one. |
| `401 invalid_request` | Unknown, revoked or expired device; bad signature, window, header or nonce; a replay. |
| `403 forbidden` | The tenant switch is off, the membership is inactive, or the network rule refuses. Audited as `ssh.stream.deny`. |
| `409 workspace_not_running` | The member has no Workspace open for SSH: it is stopped, was started before SSH was on, or a stop closed admission. |
| `426 helper_too_old` | The helper is below `AF_SSH_HELPER_MIN`. The body is `{"error":"helper_too_old","min":"…","latest":"…"}`. |
| `429 too_many_streams`, `429 rate_limited` | Eight streams are open for the device, or a request budget is spent. |
| `502 workspace_unavailable`, `503 workspace_unavailable` | Examples: the Control Plane could not use the Workspace's address (502); the Agent's identity could not be read; the Agent reported another incarnation than the one issued; the hand-off was cancelled, or ran past its deadline, because of a stop or revocation (503). Other causes of the same answers are possible. |
| `503 host_key_changed` | The host key changed without approval and is held. Audited as `ssh.stream.deny`. |
| `503 unavailable` | The database did not answer, or the stream could not be signed. |
| Another status | The Agent's own refusal is passed on with its status and body as they are (for example `404 ssh_disabled` when the Workspace runs without SSH). When the Control Plane cannot connect to the Agent at all, the answer is a plain-text `502`, not JSON. |

The Control Plane's own refusals have the body `{"error":"<code>"}`. The exceptions are the `426` (which adds `min`, and `latest` when set), the Agent's own answers and the plain-text `502`.

**Admission** is one decision: device, membership, tenant switch, network rule and incarnation are checked and the nonce is recorded, serialised against stops and revocations across replicas. A request that was admitted is one of the streams a stop or a revocation has to close. **Re-check:** the replica that holds a stream reads device, membership, tenant switch, network rule and incarnation again every 20 seconds. A clear refusal (device gone, rule refused, switch off, membership inactive) closes the stream at once. A read that fails with a database error, or hangs, decides nothing and extends nothing. The deadline is 60 seconds after the *start* of the last read that allowed the stream. Each read that succeeds moves the deadline to 60 seconds after its own start, and a stream that has had no successful read for 60 seconds closes as `not re-authorised in time`. The Agent ends a stream 60 seconds after its last frame from the Control Plane.

## Logout

`POST /ssh/logout`. `200 {"revoked":true}` for a live device and for one already revoked, so repeating it with a new nonce is safe. A replay, an unknown device or a bad signature answer `401 invalid_request`. The tenant switch, membership and network rule are not consulted, so a device can always leave. The Control Plane instance that handled it closes the device's streams after the commit, and other instances at their next re-check. Audited as `ssh.device.revoke`.

## Host key

`GET /ssh/hostkey` asks for the key the Control Plane has on record for the member's Workspace. It needs a live device, an active member, the tenant switch on and the network rule satisfied. It does not need the Workspace to be running, and it does not move the device's idle deadline.

| Answer | Meaning |
|---|---|
| `200 {"state":"trusted","host_key":"ssh-ed25519 AAAA…","membership_id","tenant"}` | The recorded key, with the membership and tenant slug of the device that signed the request. |
| `200 {"state":"held","membership_id","tenant"}` | A changed key waits for approval. There is no key in the answer. |
| `409 {"error":"workspace_never_started","membership_id","tenant"}` | No key has been recorded yet. |
| `503 {"error":"unavailable"}` | The tenant of the device could not be read; the answer is never sent without its labels, because a helper reads that as an older server. |
| `503 {"error":"host_key_unverified"}` with `Retry-After: 5` | The Workspace runs and the Control Plane has not yet checked the key it carried over. No nonce is spent. After the `Retry-After` the request can be sent again, signed afresh with a new nonce and expiry; the original request can be resent only while its own expiry has not passed. |
| `403 {"error":"forbidden"}` | The tenant switch is off, the member was removed, or the network rule refuses. Audited as `ssh.hostkey.deny`. |

## Helper version policy

- `X-AF-SSH-Helper-Latest` is on every answer of a helper route (a `401` included) and on the `101`, when `AF_SSH_HELPER_LATEST` is set.
- A request from a helper below `AF_SSH_HELPER_MIN` is refused first, with `426 helper_too_old`. A missing or unreadable `X-AF-SSH-Helper` counts as too old only where a minimum is set. On `/ssh/login` the page answers 426 as HTML and reads the version from the `version` query value.
- A value of either variable that is not a strict semantic version is logged and ignored.
- A wire change that is not additive changes the purpose string (`…/v2`) and keeps the old one accepted for at least one release.

## Limits

| What | Value |
|---|---|
| Streams per device | 8 |
| Stream re-check | every 20 s, closes 60 s after the last allowing read |
| Idle-stop hold | 8 h from the first stream of an incarnation; keepalives and reconnects do not move it, only [a renewal or a release](#the-workspaces-state) does |
| Sign-in code | 30 s, single use |
| Approval ticket | 5 min |
| Device | 30 days idle, 90 days absolute; ended devices are kept 7 days |
| Request limits | Streams: 120 per hour per source address before the signature, 600 per hour per device after it. Logout and host-key lookups share one limit of 60 per hour per source and 30 per hour per device, apart from the stream's. Each Control Plane instance keeps its own counts. A `429 rate_limited` spends no nonce. |
| Workspace SSH settings | All forwarding refused (TCP, Unix socket, agent, X11); public keys only, for the Agent's own user; 10 sessions per connection |

## Audit actions

The device is the target of every action except `tenant.ssh`, `ssh.hold.*` and `ssh.hostkey.approve`; the last three name the workspace. The actor is the member, except that revocations caused by the tenant switch, a member's removal or a used code presented again by the approved key are written by the system. Not every refusal is audited: only the ones in the table are. No credential and no stream content is recorded.

| Action | Written when | Detail |
|---|---|---|
| `tenant.ssh` | The tenant switch is saved | `enabled=true` or `enabled=false` |
| `ssh.device.register` | The helper redeems the approval code (not when "Allow" is pressed) | The key fingerprint |
| `ssh.device.revoke` | A device is revoked by logout, tenant switch-off, member removal or a used code presented again by the approved key | The reason and the membership |
| `ssh.stream.open` | A stream is admitted | `workspace <id> from <address>` (the workspace appears on open and close only) |
| `ssh.stream.close` | A stream ends | `workspace <id> after <duration>: <reason>` |
| `ssh.stream.deny` | A stream is refused for the switch, the membership, the rule or a held host key | `refused: <reason>`, or `host key changed: held until approved` |
| `ssh.hostkey.deny` | A host-key lookup is refused | `refused: <reason>` |
| `ssh.hostkey.approve` | A held host key is approved | `<old fingerprint> replaced by <new fingerprint>` |
| `ssh.hold.renew` | The idle-stop hold is renewed | `until <time>` |
| `ssh.hold.release` | The idle-stop hold is released | Empty |

## Environment variables

| Variable | Where | Meaning |
|---|---|---|
| `AF_SSH` | Control Plane | Exactly `1` serves the sign-in, devices, relay and tenant switch. Needs an `https` `PUBLIC_BASE_URL`; otherwise nothing is served and the Control Plane logs why. On ECS it is the `Ssh` parameter of the `30-ingress` stack (`Ssh=on`, [Turn on Workspace SSH](../operate/aws-ecs/options.md#turn-on-workspace-ssh)). Compose and Kubernetes have it commented in `.env.example` and `cp.env`; the native launcher passes it through. |
| `AF_SSH_HELPER_MIN` | Control Plane | The lowest helper version accepted, a semantic version. Normally unset, so nothing is refused. Not tied to the Control Plane version. On ECS it is the `SshHelperMin` parameter. |
| `AF_SSH_HELPER_LATEST` | Control Plane | The newest helper version, a semantic version, announced as a hint. Never refuses. On ECS it is the `SshHelperLatest` parameter. |
| `AF_SSH_HELPER_INSTALL_URL` | Control Plane | The `https` channel address the Console writes into its install command. Unset means the project's own channel; an unusable value is logged once (the setting and the reason, not the value) and ignored. No ECS parameter and no line in the templates ([Install the helper](../operate/run/ssh-helper.md#a-deployment-that-mirrors-the-files)). Not `AF_SSH_HELPER_CHANNEL`, which the installer reads on the member's computer. |
| `AF_MEMBER_ORIGIN_KEY_VERSION` | Control Plane | The version of the member-origin signing key. `0` turns signing off, and SSH then refuses every stream. Unset means `1`. |
| `AF_WS_SSH`, `AF_WS_INCARNATION` | Workspace | Set by the Control Plane on each Workspace it starts, on every runtime. `AF_WS_SSH=1` makes the Agent serve its SSH endpoint. Do not set them. |
| `AF_WS_TENANT`, `AF_WS_DEPLOYMENT`, `AF_WS_CONSOLE_URL` | Workspace | Set by the Control Plane at each start, except on the native runtime. The [shell prompt and login banner](../user/sessions/terminals.md#tell-which-workspace-you-are-on) show them; the Agent hands them to SSH sessions with `SetEnv`. Do not set them. |
| `AF_WS_SSHD`, `AF_WS_SSH_DIR` | Workspace | Agent defaults for the `sshd` binary and its state folder. Do not set them. |
| `AF_SSH_HELPER_UPDATE_URL` | Member's computer | The HTTPS address of `manifest.json` that `update` reads instead of its built-in channel. |
| `AF_SSH_HELPER_CHANNEL`, `AF_SSH_HELPER_FILES`, `AF_SSH_HELPER_DIR`, `AF_SSH_HELPER_ALLOW_PRERELEASE`, `AF_SSH_HELPER_ALLOW_DOWNGRADE`, `AF_SSH_HELPER_ADD_TO_PATH` | Member's computer | Read by the installers: where the manifest and the files are, the install folder, whether to accept a release candidate or an older version, and whether to put the folder on `PATH` on Windows. |

`AF_SSH_HELPER_MIN` and `AF_SSH_HELPER_LATEST` are optional and empty by default, and no deployment sets them for you. The ECS stack has the parameters `SshHelperMin` and `SshHelperLatest` (empty adds nothing to the task), Compose's `.env.example` and Kubernetes' `cp.env` carry them as commented lines, the native launcher passes them through when they are set, and on AWS EC2 single they go into the instance's `.env` because that template has no pass-through. The Control Plane trims spaces around a value and accepts it only as a strict semantic version whose major, minor and patch numbers each fit in an unsigned 64-bit integer. Any other value is logged as a warning and ignored, for that variable only: an invalid `AF_SSH_HELPER_MIN` sets no minimum, and an invalid `AF_SSH_HELPER_LATEST` announces nothing, while a valid one next to it still applies (a valid minimum still refuses older helpers). Only the ECS parameters check the format, and only the syntax: they refuse spaces around a value, which the Control Plane would strip, and they accept a number that does not fit in 64 bits, which the Control Plane then ignores. Where to set them and when to raise the minimum: [Tell Agent Fleet which helper versions to accept](../operate/run/ssh-helper.md#tell-agent-fleet-which-helper-versions-to-accept).

## The Console's device list

The member's own devices are listed and revoked in the Console, under Settings → Connections → Access from outside → Workspace SSH, "**SSH devices**". The page is absent when the deployment does not serve SSH. It uses `GET /api/ssh/devices`, which answers `{"devices":[…]}` for the signed-in member's own devices (id, name, OS, helper version, fingerprint, creation, last use, last address (the address the Control Plane worked out for the last SSH stream request it accepted, whether or not the connection was then carried through; it is the proxy's when `AF_TRUSTED_PROXY_HOPS` is lower than the number of proxies, and, for example, `127.0.0.1` when it is `0` and the connection's peer is `127.0.0.1`: see [What the proxy in front must do](../operate/secure/workspace-ssh.md#what-the-proxy-in-front-must-do)), the two expiries and a `revoked` flag), and `DELETE /api/ssh/devices/{id}`, which answers `204`, also for a device of the member's that is already revoked, and `404` for one that is unknown or belongs to someone else. The Console shows each device as "Active", "Expired" (a deadline has passed) or "Revoked". An administrator cannot revoke another member's device through it.

Below the devices is "**Install the helper**": a tab for macOS / Linux and one for Windows (PowerShell) (preselected from the browser's platform, macOS / Linux when it is unknown), the install command in a read-only box with a copy button, a line under the tabs that tells WSL users to pick macOS / Linux and run it in WSL, a sentence saying to run it on the computer you are sitting at, a second read-only box with its own copy button that holds the sign-in command (the helper named by its path in the default install directory, then `login '<the Console's address>'`; the same tab switches both boxes, and with an address a shell cannot take as it is, the box is left out and a sentence says to run `af-ssh-helper login` with the Console's address), and a link to [Connect to your workspace over SSH](../user/workspace/ssh.md). The commands are the ones in `ssh-helper/install/oneliners.md` with `<CHANNEL_URL>` (and `<ORIGIN>` in the sign-in box) replaced, and the address comes from `GET /api/ssh/helper`, which answers `{"channel_url":"https://…"}` for a signed-in member: the project's channel, or the value of `AF_SSH_HELPER_INSTALL_URL`. Like the device list, it answers a plain-text `404` before any session check when the deployment does not serve SSH.

## The workspace's state

`GET /api/ssh/workspace` answers for the signed-in member's own workspace and never creates or starts one. Times are Unix seconds.

| Field | Meaning |
|---|---|
| `open` | The workspace admits SSH connections: from a start until it is stopped. |
| `hold.active` | An open connection is keeping the workspace from idle auto-stop. It can stay true for up to 60 seconds after the last connection closed. |
| `hold.until` | When connections stop (or stopped) counting as use; `0` before the first connection of a start. |
| `hold.renewable`, `hold.max_seconds` | Whether a renewal is possible, and how long it lasts. |
| `host_key.state` | `none` (no key recorded), `trusted`, or `held`: the workspace presents another key and connections are refused. |
| `host_key.fingerprint`, `host_key.pending_fingerprint`, `host_key.changed_at` | The recorded key, the held one, and when either last changed. |
| `host_key.checked` | `false` while the key of the current start has not been compared yet. |

Three requests change it, and each answers with the new state:

- `POST /api/ssh/workspace/hold` sets the hold to its full length from now. Open connections that had stopped holding the workspace hold it again, within about 20 seconds. `409 ssh_no_hold` when no connection has been opened since the workspace started.
- `DELETE /api/ssh/workspace/hold` ends the hold now. Connections stay open and stop counting as use within about 20 seconds. Later ones do not count either until a renewal or the next start. Repeating it is not an error.
- `POST /api/ssh/workspace/host-key` with `{"fingerprint":"SHA256:…"}` approves the held key with that fingerprint. `409 ssh_host_key_not_held` when no such key is held, for example because it changed again; `400 bad_request` for a malformed body. Each device then has to replace its own pin with `af-ssh-helper trust --replace <fingerprint>`.

The Console shows this in the block "**SSH and your Workspace**" of Settings → Connections → Access from outside → Workspace SSH, below the install block, and reads it again every 20 seconds. One sentence says which of the states of the hold applies. The button "Renew for 8 hours from now" is there while `hold.renewable` is true, and "**Stop keeping awake**", which asks first, while the hold is active or its end lies ahead. A held key is shown with both fingerprints and "**Approve the new key**", which asks first and sends the fingerprint that was on screen when the button was pressed. The approval is disabled while `host_key.checked` is `false`, because the held key is then the previous start's. For a trusted key the block shows the recorded fingerprint and the `trust --replace` command for it, and with no key recorded it says so.

## Not built

- Port forwarding and VS Code Remote - SSH are stage 2.
