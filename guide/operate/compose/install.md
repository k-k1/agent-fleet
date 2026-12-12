---
audience: "someone standing up a deployment with Docker Compose (IT / SRE with a shell on the host)"
source_of_truth: "`docker-compose.yml`, `.env.example` and the scripts in `deploy/compose/` (authoritative if the guide differs)"
---

# Deploy with Docker Compose

English | [日本語](install.ja.md)

Deploy Agent Fleet to one Linux host with Docker Compose and sign in as the first administrator. See [Install Agent Fleet](../install.md) for configuration decisions and [Prepare a Docker Compose deployment](prepare.md) for planning.

Run commands from `deploy/compose/` or from the extracted release directory. Configure the secrets, `DOCKER_GID`, public URL, and IdP in `.env`. Pull or build the workspace image so the Control Plane can use `docker run` to create a workspace per member.

`docker compose up -d` starts the Control Plane (`cp`). Keep `COMPOSE_PROFILES=caddy` in `.env` when bundled Caddy handles TLS. If a proxy or tunnel handles TLS, set `COMPOSE_PROFILES=` and route it to the Control Plane. An account listed in `SUPER_ADMIN_EMAILS` can then sign in as deployment administrator and add members.

## Deployment files

| File | Purpose |
|---|---|
| `docker-compose.yml` | The `cp` (Control Plane) and `caddy` (automatic TLS) services |
| `Caddyfile` | Reverse proxy and Let's Encrypt (ACME). The `tls internal` self-signed fallback is here too. |
| `.env.example` | All configuration. Copy it to `.env`. |
| `backup.sh`, `restore.sh` | Backup and restore ([Back up and restore](../run/backup-restore.md)) |
| `load-images.sh` | Imports images from a local tar. Only for hosts that cannot reach a registry ([Install into a closed network](../run/air-gapped.md)). |
| `release.sh` | Builds a versioned release bundle. For maintainers. |
| `docker-compose.macos.yml` | The overlay for a Mac ([Run on an Apple Silicon Mac](macos.md)). |

Released images are published to GHCR.

- They are `ghcr.io/k-k1/agent-fleet/control-plane:<version>` and `ghcr.io/k-k1/agent-fleet/workspace:<version>`.
- `REGISTRY` and `VERSION` in `.env` resolve them. The packages are public, so pulling needs no registry login.
- To pull from an internal mirror, point `REGISTRY` at it

## Prerequisites

| What you need | Notes |
|---|---|
| A Linux host with Docker (Engine and `docker compose`) | An Apple Silicon Mac works for one person ([Run on an Apple Silicon Mac](macos.md)). |
| A DNS name for the Console | With bundled Caddy and Let's Encrypt, point the A / AAAA record at this host. For internal deployments, configure `tls internal` in the `Caddyfile`. For one person with no public name, use Tailscale instead ([Reach a one-person deployment over Tailscale](remote-access.md)). |
| An IdP client for sign-in | A Google OAuth 2.0 web client, or an OIDC app at Entra ID, Okta, Keycloak, Auth0, Cognito or GitLab. You register one redirect URI however many you use. |
| Agent seats | Each member signs in with their own seat from the Console after the first launch. Company Team / Enterprise seats are recommended over personal Pro / Max. |
| (For `agy`) a CPU that exposes RDRAND | "The Antigravity CLI and RDRAND" below |

An IdP that only speaks SAML (HENNGE One, TrustLogin, CloudGate …) goes behind oauth2-proxy or Keycloak, with `AUTH=proxy`.

### The Antigravity CLI and RDRAND

`agy` (the Antigravity CLI) is a FIPS build that aborts at startup without the CPU's RDRAND instruction. Check with `grep -w rdrand /proc/cpuinfo`.

- Where the kernel has withdrawn the instruction (seen on AMD Ryzen Embedded, whose RDRAND returns a constant), the Agent masks it out of OpenSSL's CPU detection and runs agy anyway. Its randomness then comes from the kernel rather than the CPU, and the Console's agy card says so
- A deployment that requires the FIPS module's own entropy path sets `AF_AGY_RDRAND_MASK=0`. `agy` is then hidden from the agent selector.

## 1. Start from a published release

A published release needs no build. GHCR hosts the Control Plane and workspace images, and the bundle carries the Compose files. The optional Caddy service uses `caddy:2-alpine`.
Run `install-compose.sh` from the [distribution repository](https://github.com/k-k1/agent-fleet-dist) on the deployment host.

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh | bash
```

| Step | Behavior |
|---|---|
| Fetch | Downloads the latest bundle (or the one named in `AF_VERSION`), checks it against the release's `SHA256SUMS`, and extracts it into `./agent-fleet-<version>/`. |
| Input | Prompts for values in the terminal, including where TLS terminates. |
| Pull | Pulls `cp`, and `caddy` when selected. It pulls the workspace image separately because `docker compose pull` does not include it. |
| Prepare | Creates `.env` from `.env.example` with mode 600 and keeps the comments. Generates `AF_MASTER_KEY` and `AF_COOKIE_SECRET`, fills `DOCKER_GID` from the host, and creates `DATA_DIR` owned by 1000:1000. It asks for `sudo` only for that directory. |
| Start | Offers `docker compose up -d` and waits for the local Control Plane's `/healthz` to answer `ok`. |

After startup, open `https://<PUBLIC_DOMAIN>` from a browser and sign in. This checks the TLS route and the IdP callback too. For an external proxy or tunnel, point it to `CP_ADDR` (default `127.0.0.1:8099`) and set `AF_TRUSTED_PROXY_HOPS` to the number of proxies on the path.

The installer uses the following inputs to populate `.env`.

| Question | Key |
|---|---|
| The Console's DNS name | `PUBLIC_DOMAIN`, `PUBLIC_BASE_URL` |
| Where HTTPS terminates | `COMPOSE_PROFILES=caddy` for bundled Caddy (default), or `COMPOSE_PROFILES=` for an external proxy or tunnel |
| The sign-in provider: `google`, `oidc` (Entra ID, Okta, Keycloak …) or `none`, then its client ID and secret (read without echo) | `GOOGLE_OAUTH_*`, or `AF_OIDC_PROVIDERS` and `AF_OIDC_<ID>_*` |
| The first administrator | `SUPER_ADMIN_EMAILS` |
| Who may sign in: addresses or domains (default: the administrator) | `AF_OAUTH_ALLOWED_EMAILS`, `AF_OAUTH_ALLOWED_DOMAINS` |
| Whether others are admitted by invitation or automatically (default `invite`) | `AF_PROVISION` |
| The data directory (default from `.env.example`) | `DATA_DIR` |

- The helper prints `AF_MASTER_KEY` **once**, when it generates it, and waits for you to put it in a password vault. It is in neither `DATA_DIR` nor the backups ([Handle the deployment keys](../secure/deployment-keys.md)).
- **It never overwrites an existing `.env`.** Run it again on a configured directory and nothing in `.env` changes.
- GitHub as a sign-in provider, and any other key, are not asked: choose `none` or edit `.env` afterwards. `.env.example` explains each variable.
- Register `https://<PUBLIC_DOMAIN>/oauth2/callback` at the IdP ([step 3](#3-configure-the-sign-in-provider)); the helper prints it when it asks for the provider.
- On a Mac the helper only fetches, because the Mac setup has its own values ([Run on an Apple Silicon Mac](macos.md)).

### Non-interactive installation

To run the helper from another script, such as the EC2 installer, set `AF_INSTALL_*` variables or use `AF_INSTALL_ANSWERS` to point to a file with one `AF_INSTALL_*=value` entry per line. The file is parsed line by line as data, without sourcing it, and can use CRLF endings. An environment variable takes precedence even when it is empty.

- Supplying any answer disables prompts, even an empty one (`AF_INSTALL_HEALTH_TIMEOUT` alone does not count). A missing or invalid value, or an empty required one, causes exit status 2 before any network access or download.
- Supply values containing spaces, quotes, `$`, or backslashes directly in `.env`. The answer parser rejects these characters.
- Validation requires the sign-in allowlist to cover every administrator. Supplied `AF_MASTER_KEY` and `AF_COOKIE_SECRET` values must be at least 32 bytes (43 Base64 characters or 64 hexadecimal digits).
- If the destination for a pinned `AF_VERSION` already contains `.env`, the helper skips the answers. On macOS or with `AF_SKIP_CONFIG=1`, it does not read the answer file.

| Variable | Fills | Notes |
|---|---|---|
| `AF_INSTALL_DOMAIN` | `PUBLIC_DOMAIN`, `PUBLIC_BASE_URL` | Required |
| `AF_INSTALL_TLS` | `COMPOSE_PROFILES` | `caddy` (default) or `external`. The latter requires a release bundle with the Caddy profile. |
| `AF_INSTALL_IDP` | | Required: `google`, `oidc` or `none` |
| `AF_INSTALL_GOOGLE_CLIENT_ID`, `AF_INSTALL_GOOGLE_CLIENT_SECRET` | `GOOGLE_OAUTH_CLIENT_ID`, `_SECRET` | Required with `google` |
| `AF_INSTALL_OIDC_ID`, `_ISSUER`, `_CLIENT_ID`, `_CLIENT_SECRET`, `_TRUST` | `AF_OIDC_PROVIDERS`, `AF_OIDC_<ID>_ISSUER`, `_CLIENT_ID`, `_CLIENT_SECRET`, `_TRUST` | Required with `oidc`. `_ID` is a short lowercase name such as `entra`; `_TRUST` is `email_verified` or `issuer`. |
| `AF_INSTALL_ADMIN` | `SUPER_ADMIN_EMAILS` | Required. Comma-separated. |
| `AF_INSTALL_ALLOWED` | `AF_OAUTH_ALLOWED_EMAILS`, `_DOMAINS` | Addresses, or domains as `example.com` or `@example.com`. Default: the administrator addresses. |
| `AF_INSTALL_PROVISION` | `AF_PROVISION` | `invite` (default) or `auto` |
| `AF_INSTALL_DATA_DIR` | `DATA_DIR` | A plain absolute path (no `..`, `:` or empty components), not under `/tmp` and not resolving into it through a symlink |
| `AF_INSTALL_DOCKER_GID` | `DOCKER_GID` | Default: the host's `docker` group, else the group of `/var/run/docker.sock` |
| `AF_INSTALL_MASTER_KEY`, `AF_INSTALL_COOKIE_SECRET` | `AF_MASTER_KEY`, `AF_COOKIE_SECRET` | The installer generates the keys by default. It prints a generated master key to stderr once and continues without waiting. It does not print supplied values. |
| `AF_INSTALL_UP` | | `1` runs `docker compose up -d` and waits for `/healthz` (`AF_INSTALL_HEALTH_TIMEOUT` seconds, 1–3600, default 120). Default `0`. Not honoured with `AF_INSTALL_IDP=none` (there is no way to sign in yet), when `DATA_DIR` could not be created, or when a `.env` already exists. If startup or the readiness wait fails, the installer exits with status 1. |

`AF_VERSION`, `AF_DEST`, `AF_SKIP_PULL=1` and `AF_SKIP_CONFIG=1` (fetch only, write no `.env`) also apply. With no answers and no terminal, the helper downloads the release and prints manual setup instructions.

```bash
AF_INSTALL_ANSWERS=./answers.env AF_INSTALL_UP=1 \
  bash <(curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh)
```

### Manual installation

Use the extracted directory to install manually or adjust the configuration generated by the installer.

Create `DATA_DIR` so that the user the Control Plane runs as (uid 1000, `user: "1000:1000"` in `docker-compose.yml`) can write it. An ordinary user cannot create the default `/srv/agent-fleet/data`, so 4) below creates it with `sudo` and hands it to 1000:1000.

```bash
cd agent-fleet-<version>
cp .env.example .env
# 1) generate secrets and put them in .env:
head -c 32 /dev/urandom | base64   # -> AF_MASTER_KEY   (store a copy in a vault!)
head -c 32 /dev/urandom | base64   # -> AF_COOKIE_SECRET
# 2) set DOCKER_GID to the host docker group:
getent group docker | cut -d: -f3  # -> DOCKER_GID
# 3) fill in PUBLIC_DOMAIN / PUBLIC_BASE_URL / your IdP (GOOGLE_OAUTH_* and/or
#    AF_OIDC_*) / AF_OAUTH_ALLOWED_DOMAINS / SUPER_ADMIN_EMAILS / DATA_DIR in .env
#    Clear COMPOSE_PROFILES if your proxy or tunnel handles TLS.
# 4) create DATA_DIR owned by uid 1000, the user the CP runs as (the default
#    /srv/agent-fleet/data needs sudo):
DATA_DIR="$(grep -E '^DATA_DIR=' .env | cut -d= -f2)"
sudo mkdir -p "$DATA_DIR" && sudo chown 1000:1000 "$DATA_DIR"

# 5) pull the images (leave REGISTRY, VERSION and WS_IMAGE at the values the bundle ships with):
docker compose pull                                        # cp, plus caddy if enabled
docker pull "$(grep -E '^WS_IMAGE=' .env | cut -d= -f2)"   # workspace (see below)

docker compose up -d
docker compose logs -f cp
```

- Store `AF_MASTER_KEY` in a password vault the moment you generate it. It is in neither `DATA_DIR` nor the backups ([Handle the deployment keys](../secure/deployment-keys.md)).
- A wrong `DOCKER_GID` gives "permission denied" on the docker socket
- `.env.example` itself explains each variable. What to choose is in steps 1–4 of [Install Agent Fleet](../install.md).

The workspace image is **not a compose service**. The Control Plane starts it per member with `docker run`, so `docker compose pull` does not fetch it.

- You need not pull it up front: the first workspace start pulls it on demand.
- Pulling it up front spares whoever presses Start first a wait of several minutes.

## 2. Build from source (for contributors)

From a checkout of the repository, build the images instead of pulling them. Work in `deploy/compose/`, do 1) to 4) of [the steps by hand](#manual-installation) (`cp .env.example .env`, secrets, `DOCKER_GID`, the values, `DATA_DIR`), and keep the template's `VERSION=dev` and `WS_IMAGE=agent-fleet/workspace:dev`. Then:

```bash
# Compose builds only the CP; the CP launches workspaces from WS_IMAGE.
docker build -t agent-fleet/workspace:dev ../../workspace

docker compose up -d --build
docker compose logs -f cp
```

## 3. Configure the sign-in provider

The `.env` keys and what to create on the IdP's side are on each IdP's page.

| IdP | Page |
|---|---|
| Google | [Sign in with Google](../signin/google.md) |
| Microsoft Entra ID | [Sign in with Microsoft Entra ID](../signin/entra.md) |
| GitHub | [Sign in with GitHub](../signin/github.md) |
| Okta, Keycloak, Auth0, Cognito, GitLab | [Sign in with another OIDC IdP](../signin/oidc.md) |

Whichever IdP you use, the redirect URI you register is this one:

```
https://<PUBLIC_DOMAIN>/oauth2/callback
```

GitHub's and Bitbucket's "Connect via OAuth" for cloning repositories is not in `.env`: a tenant administrator registers it in the Console ([Choose the OAuth apps for integrations](../../admin/access/oauth-apps.md)).

## 4. Sign in as the first administrator

1. Open `https://<PUBLIC_DOMAIN>`.
2. Sign in with an account you listed in `SUPER_ADMIN_EMAILS`.

- `SUPER_ADMIN_EMAILS` is read once at startup and is the only source of truth. Removing an address and restarting also takes the deployment administrator role away.
- How to decide tenants, members and each tenant's sign-in page (`<PUBLIC_BASE_URL>/login/<slug>`) is in [Choose the tenant and provisioning model](../install-decisions.md)
- How to remove someone is in [Revoke access and hand over super_admin](../secure/offboarding.md)

## 5. Add your first members

New installations use invite-only provisioning (`AF_PROVISION=invite`) by default. Use the `default` tenant created at startup.

1. In the Console account menu, open **Tenant settings**. If there is a tenant picker, select **Default** (slug `default`).
2. Open **Members** under **Operations** and scroll to **Add member** below the roster.
3. Enter the address the person signs in with in the **email** field, make sure the role is `member`, and press **Add**.

Send the member the Console URL. With a deployment-wide sign-in method, they can sign in with that address without being on the deployment's or the provider's email or domain allowlist. Requirements such as GitHub organization membership and Entra tenant restrictions still apply.

See [Add a member](../../admin/members/add.md) for invite rules and troubleshooting.

## Troubleshooting

| Symptom | Where to look |
|---|---|
| The Control Plane does not start | `docker compose logs cp`. Does `curl -s http://127.0.0.1:8099/healthz` print `ok`? |
| "permission denied" on the docker socket | Does `DOCKER_GID` match `getent group docker`? |
| Every sign-in is refused | Every allowlist is empty and nobody has been invited yet ([Troubleshoot sign-in](../diagnose/cannot-login.md)). |
| Workspaces cannot reach the public URL | [Restore workspace access to the Control Plane](workspace-listener.md) |

Other symptoms are in [Diagnose deployment problems](../diagnose/checklist.md).

## Related

- [Prepare a Docker Compose deployment](prepare.md)
- [Install Agent Fleet](../install.md)
- [Run on an Apple Silicon Mac](macos.md)
- [Restore workspace access to the Control Plane](workspace-listener.md)
- [Back up and restore](../run/backup-restore.md), [Upgrade](../run/upgrade.md).
- [Deploy on a single EC2 instance](../aws-ec2-single.md)
