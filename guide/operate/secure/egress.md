---
audience: "the deployment administrator (super_admin) narrowing what workspaces can reach"
source_of_truth: "the Console's Admin > \"Egress\" and the Control Plane's egress allowlist (`control-plane/internal/egresssrv`)"
---

# Control outbound traffic

English | [日本語](egress.ja.md)

Record traffic from workspaces to the internet, add approved destinations to an allowlist, and enforce that list. These settings require the deployment administrator (super_admin) role.

The forward proxy checks the destination name in CONNECT and SNI. It does not decrypt TLS.

> [!WARNING]
> Observe traffic in `log-only` before switching to `enforce`. Switching before the allowlist is ready can block required traffic, including agent updates and MCP endpoints.

## Open the Egress tab

Open **Admin → Deployment → Egress**. From the top: the mode, Proposed (needs approval), Suggested for the enabled agents (while an enabled agent needs a host that is not allowed), Allowlist (added), and Observed destinations.

![Admin › Egress. The mode is log-only; Proposed (needs approval) holds one request for an MCP server; Suggested for the enabled agents offers one host; Allowlist (added) shows the built-in Control Plane host and two entries; Observed destinations lists allowed and would-block counts](../../assets/operate-egress-en-light.webp)

## 1. Observe in log-only

The default mode is **log-only**. Nothing is blocked; destinations are recorded, and "Observed destinations" shows an "allowed" and a "would block" count per host.
Start here to learn what goes where. The period can be 1 day, 7 days or 30 days.

The counts are approximate.

- A report re-sent after a timeout can be counted twice.
- While the Control Plane is unreachable, the proxy holds up to 5000 destinations; the overflow appears as `egress.dropped` in the audit log.
- Restarting the proxy loses what it held in memory.

**A host missing from the list was not seen, which is not the same as not used.** Before you switch to enforce, check the audit log for `egress.dropped`.

## 2. Configure the allowlist

While you watch the observations, add legitimate destinations under "Allowlist (added)".

1. Choose **HTTP(S) host** and enter it as `host` or `.suffix.example.com`.
2. Add a reason if you like, and press **Add**.
3. Remove an entry you no longer need with **Retire**.

The allowlist is versioned, and each entry is active, proposed or retired. AI only proposes; a person approves.

### Default allowed destinations

| Destination | Treatment |
|---|---|
| The product defaults | The sources of the workspace's own installers (JDK, Node.js, Go, gcloud, MySQL, Postgres, Chromium) and of the agent CLIs installed and updated at start (Claude, Cursor, Kiro, muse, Antigravity). They apply with no added entries, so Settings › Toolchains and the install at start keep working in enforce. |
| The agent CLIs' run-time hosts | Exact hosts (plus the suffix `.claude.com`) for sign-in, inference and model catalogues: Claude Code, codex (`chatgpt.com`, `auth.openai.com`, `api.openai.com`), Antigravity (`daily-cloudcode-pa.googleapis.com`, `cloudcode-pa.googleapis.com`, `accounts.google.com`, `oauth2.googleapis.com`), opencode (`models.dev`, `opencode.ai`, `models.opencode.ai`, `console.opencode.ai`), Gradle and Maven (`plugins.gradle.org`, `services.gradle.org`, `repo.maven.apache.org`), and the docs-sourced hosts of Copilot, Cursor, Kiro and muse. The list, with each host's agent kind, destination and whether it was measured, is `control-plane/testdata/runtime-egress-hosts.txt`. |
| Git hosting | `github.com`, `bitbucket.org` and `gitlab.com`, with the hosts they serve git and downloads from. A self-managed GitLab, Gitea or Forgejo server is not in the defaults: add its host before members connect it under Settings › Git hosting. |
| This deployment's Control Plane | The host of the public URL and, when set, the internal URL. Shown as "**Built-in**" and cannot be retired, because workspaces reach the Control Plane through the egress path. |

- `www.googleapis.com` is not in the defaults either: it also serves the Cloud Storage upload API, the same exposure as `storage.googleapis.com`. Add it when a workspace uses Antigravity sign-in.
- `graph.microsoft.com` is not in the defaults: it also accepts file uploads. Add it when a tenant uses Microsoft Teams. Workspaces do not need `login.microsoftonline.com` for it, because the Control Plane does the sign-in.
- Cursor is moving its sign-in to `accounts.spacexsi.com`. That host is not in the defaults yet; until it is, add it when a workspace uses Cursor in enforce.
- Antigravity's side traffic (`www.gstatic.com`, `lh3.googleusercontent.com`, `play.googleapis.com`, `antigravity-unleash.goog`: assets, avatar, telemetry, feature flags) is left out on purpose. If Antigravity fails in enforce, add the host the Egress records show.
- Only the hosts marked measured in that list were seen on a live gateway; the rest come from vendor docs and have not been run in enforce yet.
- `storage.googleapis.com` is not in the defaults: anyone can upload to it, and a default could not be retired by an admin who needs it closed. Add it when a workspace uses Antigravity (first install and every update) or installs Chromium on x64.
- Without it in enforce, the failure says so: Settings › Toolchains shows "blocked by the egress policy", the start refusal and the Chromium install error name the host, and this tab suggests it while Antigravity is enabled.
- Behind the AWS egress gateway such a refusal can still read as a network error, because that gateway decides after the connection is open.
- A built-in entry allows the whole host (any port, any path). Give the Control Plane a host name it shares with no other service.
- A built-in entry does not lift the gateway's other refusals (other ports, internal addresses).

When the Control Plane's URL is an IPv6 address (`https://[2001:db8::5]`):

- It reaches the gateway as a lower-case, compressed address, both with and without brackets.
- Zone IDs, IPv4-mapped and IPv4-compatible addresses, and loopback, link-local and multicast addresses are not allowed; the Control Plane logs a warning at start.
- Whether the Control Plane is actually reached over IPv6 has not been checked yet; confirm that workspaces reach it.
- The entries you add yourself are host names and `.suffix` only; you cannot add an IPv6 address by hand.

### Allow a non-HTTP destination (AWS egress gateway only)

Git over SSH and databases are not HTTP, so a host entry does not let them through. Choose **TCP port** and enter the host and the port.

| Field | Example |
|---|---|
| Host | A full host name or one public IPv4 address (`git.example.com`, `203.0.113.7`). No wildcards and no `.suffix`. |
| Port | One port (`22`) or a range (`11000-11999`). A range is at most 2048 ports. 53, 80, 443, 853 and 3128 are refused. |

- In enforce, a destination with no TCP entry is dropped; in log-only it passes and is recorded as would-block.
- Approving opens non-HTTP access to that port of that host from every workspace. The gateway passes only that port, on the addresses the host resolves to.
- Let the gateway's egress address through the destination's firewall first.

> [!WARNING]
> **A blocked TCP connection still looks connected at first.** The gateway accepts the connection, reads the destination and then closes it, so `nc -z` or a bare `connect()` succeeds and the reads and writes after it fail with EOF or a reset (`Connection reset by peer`).
> Do not read "connected" as "allowed"; check the Egress records or the `deny` lines in `/var/log/squid/af-tcp.log` on the gateway.

Settings and limits are in [Control outbound traffic with a gateway](../aws-ecs/egress-gateway.md).

## Approve members' requests

When a server a member registers under Settings > Connections > MCP servers (used by sessions) points at a destination not on the allowlist, the member can request it right there.

- A request appears under "**Proposed (needs approval)**" with the destination, the reason and who asked.
- **Approve** adds it to the allowlist; **Reject** turns it down.
- Until you decide, the member's screen says the host is awaiting an administrator's approval.
- A TCP request carries a note on what approving it opens.

## 3. Switch to enforce

Once the allowlist is settled, set the mode to **enforce**. From then on, destinations not on the allowlist are blocked.

- Clearing the would-block entries in "Observed destinations" while still in log-only makes the switch smooth.
- Check the audit log for `egress.dropped` before switching ([1. Observe in log-only](#1-observe-in-log-only)).

## Controls by deployment type

Setting `AF_EGRESS_PROXY_ADDR` on the Control Plane gives every workspace `http_proxy`, `https_proxy` and `no_proxy` (and their upper-case twins). It is off by default.
Programs that honour those variables go through the proxy; **a process that ignores them goes straight out**.

| Deployment | Does enforce hold? |
|---|---|
| AWS (`ecs`, `ecs-ec2`) with `EgressRoute=gateway` in `00-network` | Yes. The workspaces' route table goes through the egress gateway, and there is no other way out. |
| Docker Compose with the egress fence ([below](#restrict-workspace-traffic-on-docker-compose)) | Yes for direct connections to the outside: workspace networks have no route out, and the proxy is the only exit. Through the proxy, a host entry covers every port ([limits](#restrict-workspace-traffic-on-docker-compose)). |
| Everything else | No. A network or security-group rule that leaves the proxy as the only way out is not provided yet. You can run it up to observing and growing the allowlist. |

- The egress gateway is new and has been checked on a test deployment only; it is not in production use yet ([Choose where to deploy](../choose.md#choose-the-egress-route-on-aws)).
- The gateway decides by the name the client sends (the HTTP Host, the TLS SNI). Its other limits are in `SECURITY.md`.
- The Control Plane's internal address (`AF_CP_INTERNAL_URL`) is excluded from the proxy on docker, Kubernetes, ecs and ecs-ec2. With the Docker Compose fence it goes through the proxy instead.
- On ecs and ecs-ec2 the proxy refuses link-local destinations, so the task and instance metadata addresses (`169.254.170.2`, `169.254.169.254`) are excluded too.

## Restrict workspace traffic on Docker Compose

Leave the proxy as the only way out of a workspace on a Docker Compose deployment.
This is for rootful Docker on Linux with the Control Plane on the host network. It is off by default.

> [!WARNING]
> **The fence is off by default and stays opt-in.** Turning it on stops every direct non-HTTP connection to the outside from an existing deployment, so try it on a deployment you can afford to stop and keep the four lines ready to remove. It has been run on Docker Engine 20.10.24 and 28.5.2; the differences are under the limits below.

| What you do | What happens |
|---|---|
| Write four variables into `.env` and run `docker compose --profile egress up -d` | The `egress` service (the proxy) starts, and the Control Plane starts with the fence on. |
| Stop and start each workspace in the Console | Its network is recreated with no route out, and the proxy is attached to it. |

The fence only removes the other ways out. What the proxy lets through is still the mode: in log-only everything passes and is recorded, and [enforce](#3-switch-to-enforce) blocks what is not on the allowlist.
`docker restart` does not recreate the network; use the Console's stop and start.

```bash
# .env
AF_EGRESS_DOCKER_GATEWAY=af-egress
AF_EGRESS_PROXY_ADDR=af-egress:3128
AF_EGRESS_TOKEN=<openssl rand -hex 32>
COMPOSE_PROFILES=egress
```

| Variable | What to put in it |
|---|---|
| `AF_EGRESS_DOCKER_GATEWAY` | The proxy's container name. Setting it turns the fence on. |
| `AF_EGRESS_PROXY_ADDR` | The same name and the proxy's port. Workspaces get it as their proxy variables. The Control Plane refuses to start when the name differs. |
| `AF_EGRESS_TOKEN` | A secret the Control Plane and the proxy share, for the proxy's reports. |
| `COMPOSE_PROFILES` | `egress`, so that `docker compose up -d` also starts the proxy. If bundled Caddy handles HTTPS, use `COMPOSE_PROFILES=caddy,egress` to start both services. |

### Network restrictions and exceptions

- A program that ignores the proxy variables and connects to the outside directly fails, and the attempt is not recorded. The host's own listeners at the gateway address (below) and an explicit use of the proxy are not affected.
- The proxy accepts `CONNECT` for non-HTTP traffic as well. It evaluates the host name regardless of the port.
- In `enforce`, all ports on an allowed host are reachable through the proxy. For example, use `ProxyCommand nc -X connect -x af-egress:3128 %h %p` for Git over SSH to the built-in destination `github.com`.
- In `log-only`, the proxy allows all hosts and ports.
- In both modes, direct database connections and queries to external DNS servers fail because they do not use the proxy.
- In Docker Compose, host entries apply to all ports. In the AWS egress gateway, a host entry applies to HTTP(S) only. Other ports require a [TCP port entry](#allow-a-non-http-destination-aws-egress-gateway-only).
- In Docker Engine 20.10.24, the embedded resolver forwards queries for external DNS names. Internal containers also have a default route, so direct external connections time out instead of failing immediately. The network restrictions still apply.
- Neither behavior was observed in Docker Engine 28.5.2.
- The proxy refuses destinations on the workspace networks, so it never connects one workspace to another.
- The workspace still reaches whatever the host itself listens on at the network's gateway address.

> [!WARNING]
> Do not rely on these network restrictions to prevent data leakage through DNS queries.

### Proxy operations

| Item | What to do |
|---|---|
| The proxy's reports | The proxy reports to `PUBLIC_BASE_URL` and reads the mode and the allowlist from it, so `PUBLIC_BASE_URL` must be set. If containers cannot reach it, set `AF_EGRESS_INGEST_URL` and `AF_EGRESS_POLICY_URL` to an address they can. |
| Updating the proxy | Recreating the `egress` container detaches it from every workspace network. The Control Plane reattaches it within about 30 seconds, and writes no log line when it succeeds. |
| Changing the mode or the allowlist | The proxy polls the Control Plane, so a change takes up to 30 seconds to apply. |
| The Control Plane's log | `docker egress fence:` lines name a proxy container that is missing or cannot be attached. A workspace does not start while the proxy is missing. |
| Turning it off | Remove the four lines, run `docker compose up -d`, then stop and start each workspace. The `af-egress` container keeps running until you stop it (`docker compose stop egress`). |

While the proxy cannot reach the Control Plane it keeps the mode it last had; a proxy that has just started is in log-only unless `AF_EGRESS_ENFORCE=1` is in `.env`.

The Control Plane refuses to start with the fence on when `AF_EGRESS_PROXY_ADDR` is missing or names another host, or when it is not on the host network (the Mac overlay).

## Log retention and archiving

Where the egress gateway records connections (`EgressRoute=gateway` on AWS), a record of each connection tied to its workspace is kept as well.
The screen shows only the per-host counts; the per-connection records are read from `GET /api/admin/egress/events` (super_admin).

| Setting | Effect |
|---|---|
| `AF_EGRESS_EVENT_RETENTION_DAYS` | How many days per-connection records are kept. The default is 30; `0` keeps them forever. The per-host counts stay. |
| `AF_EGRESS_ARCHIVE_URL` | Where each past UTC day is saved before it is deleted: `s3://bucket/prefix`, `gs://bucket/prefix` or `file:///dir`. Empty by default (nothing saved). |

How to prepare the store depends on the target.

- **AWS**: use the data stack's `EgressArchive` parameter.
- **GKE**: `egress_archive = true` in `deploy/gcp/gke` creates a private bucket (`egress_archive_existing_bucket` for an existing one). The line for `cp.env` is the Terraform output `egress_archive_env`; it replaces the existing line rather than being appended.
- Give the Control Plane's Google service account `roles/storage.objectCreator` and `roles/storage.objectViewer` on **that bucket only**. Without the viewer role the Control Plane cannot verify a day it wrote, and the purge stops at that day.
- Objects in the GKE bucket never expire unless you set `egress_archive_retention_days`.

## Related

- [Configure MCP connections and OAuth](mcp.md): how MCP server registration meets the allowlist
- [Distribute an MCP server to everyone](../../admin/mcp-distribute.md): the tenant administrator's side
- [Choose where to deploy](../choose.md#choose-the-egress-route-on-aws): the egress route on AWS
- [Control outbound traffic with a gateway](../aws-ecs/egress-gateway.md): configuring the egress gateway
