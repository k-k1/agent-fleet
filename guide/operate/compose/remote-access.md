---
audience: "someone running a Docker Compose deployment for themselves on a machine with no public DNS name, who wants to reach it from their other devices"
source_of_truth: "`deploy/compose/docker-compose.yml` and `.env.example` for the Control Plane side; Tailscale's Serve and Funnel documentation and Google Auth Platform's Personal mode page for theirs"
---

# Reach a one-person deployment over Tailscale

English | [日本語](remote-access.ja.md)

Run a Docker Compose deployment on a home server or a spare PC and open the Console from your phone or laptop elsewhere,
with no public DNS record, no open port and no certificate of your own.
Tailscale gives the host an HTTPS name, and a Google OAuth client in Personal mode lets only your own Google account sign in.

> [!WARNING]
> **Never put Serve or Funnel in front of the [native package](../native/install.md), [WSL](../wsl.md), or anything running `AUTH=dev`.** That mode has no
> sign-in: every request is the deployment administrator, and on native and WSL the workspaces run as your OS user
> with no container isolation. Through Funnel, anyone on the internet would get a shell on the machine. This page is for
> Docker Compose with `AUTH=oauth` only.

## How it works

| What you do | What happens |
|---|---|
| Put the host in your tailnet and turn on Serve (or Funnel) | Tailscale serves `https://<machine>.<tailnet>.ts.net` with its own certificate and passes requests to the Control Plane on `127.0.0.1:8099` |
| Create a Google OAuth client in Personal mode | Google lets only the account that set the project up in Personal mode through its sign-in |
| Write that name and the client into `.env` | The Control Plane signs you in with Google and checks your address against the allowlist |

The bundled Caddy is switched off: its only job is TLS for a public name, and Tailscale terminates TLS here. The Console's listener stays on loopback only; workspaces get a second listener on the docker0 address (step 2).

## Serve or Funnel

| | Serve | Funnel |
|---|---|---|
| Who can reach the Console | Devices in your tailnet (and users you share the machine with) | Anyone on the internet |
| What protects it | Your tailnet, then the Google sign-in | The Google sign-in alone |
| Use it when | You open the Console from your own devices. **Start here** | Something outside your tailnet has to reach it, such as a remote MCP client calling `/mcp` from a hosted assistant |
| Ports | Any | 443, 8443 or 10000 only |

Both use the same name, so you can switch later without changing `.env` or the OAuth client.

## Before you start

- A Linux host with rootful Docker Engine 20.10 or later and `docker compose`, as in the prerequisites of [Deploy with Docker Compose](install.md#prerequisites). A public DNS record is not needed
- **Port 443 of this machine's Tailscale name free**: `tailscale serve status` shows nothing on it. Funnel publishes the whole port, including anything you already serve there privately, and turning the Console off later removes everything on the port
- Tailscale installed on the host and logged in to your tailnet, and on each device you will open the Console from
- In the Tailscale admin console, **MagicDNS** and **HTTPS certificates** turned on. For Funnel, the tailnet policy has to allow Funnel for the host; `tailscale funnel` tells you when it does not
- To run `tailscale serve` without `sudo`, run `sudo tailscale set --operator=$USER` once

## 1. Create the Google OAuth client

1. Open Google Auth Platform's Personal mode onboarding: `https://console.cloud.google.com/auth/overview/personal`
2. Sign in with **the Google account you will sign in to Agent Fleet with**. Pick or create the project (by default it creates one named `personal-mode-app`)
3. Choose **Web application**, and add `https://<machine>.<tailnet>.ts.net/oauth2/callback` under **Authorized redirect URIs**
4. Accept the terms and press **Continue**. Copy the **client ID** and **client secret** on the spot. The secret is not shown again

What Personal mode means:

- No consent screen to configure, no app verification, no seven-day expiry for test users
- **Only the account that set the project up in Personal mode can sign in.** Any other account, even an owner of the project, is refused by Google with `client_user_mismatch`. Another client you add to the same project later still lets only that account in
- **The choice is permanent.** A Personal mode project cannot become an Internal or External app. If you later want other people to sign in, create a separate project with an ordinary client ([Sign in with Google](../signin/google.md))
- A Google Workspace account may be held back by its organisation's policy. A personal Google account is the simplest

If other people will use this deployment from the start, skip Personal mode and follow [Sign in with Google](../signin/google.md) with the same redirect URI.

## 2. Prepare the deployment

Follow [Start from a published release](install.md#1-start-from-a-published-release) with these answers, and **decline its offer to start**: the override below has to be in place before the first start, or Caddy starts with it.

| Question | Answer |
|---|---|
| The Console's DNS name | `<machine>.<tailnet>.ts.net` |
| The sign-in provider | `google`, with the client ID and secret from step 1 |
| The first administrator, and who may sign in | Your address: the account from step 1 |

With [Manual installation](install.md#manual-installation), do its steps 1–5 and stop before `docker compose up -d`. Either way the installer's own keys (`AF_MASTER_KEY`, `AF_COOKIE_SECRET`, `DOCKER_GID`, `DATA_DIR`) stay as generated.

In the deployment directory (next to `docker-compose.yml`), create `docker-compose.override.yml` so that Caddy starts only when asked for by name:

```yaml
services:
  caddy:
    profiles: ["caddy"]
```

Compose reads this file on its own, so a plain `docker compose up -d`, and `update.sh` after a release, leave Caddy off. If you set `COMPOSE_FILE`, list the override in it too.

- The override is not in the backups. When you restore onto another host, copy or recreate it there before the first start
- Moving an existing deployment that ran Caddy: remove its container with `docker compose rm -sf caddy`. `backup.sh` restarts a Caddy container that still exists, profile or not

Then check these keys in `.env`:

```sh
PUBLIC_DOMAIN=<machine>.<tailnet>.ts.net
PUBLIC_BASE_URL=https://<machine>.<tailnet>.ts.net
AUTH=oauth
GOOGLE_OAUTH_CLIENT_ID=<client-id>.apps.googleusercontent.com
GOOGLE_OAUTH_CLIENT_SECRET=<client-secret>
AF_OAUTH_ALLOWED_EMAILS=<you>@gmail.com
AF_OAUTH_ALLOWED_DOMAINS=
SUPER_ADMIN_EMAILS=<you>@gmail.com
AF_TRUSTED_PROXY_HOPS=1
AF_CP_INTERNAL_LISTEN=172.17.0.1:8098
AF_CP_INTERNAL_URL=http://host.docker.internal:8098
```

- Use the same address in both email keys
- `AF_OAUTH_ALLOWED_DOMAINS` is empty: a domain there lets every address in it through the allowlist
- `AF_TRUSTED_PROXY_HOPS=1` is right: Tailscale is the one proxy in front of the Control Plane and replaces any `X-Forwarded-For` the client sent
- The two `AF_CP_INTERNAL_*` keys let workspaces call the Control Plane on the host instead of through Tailscale, which may not accept traffic from Docker's bridge. Use the address `host-gateway` resolves to: docker0's gateway (`docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}'`), or the daemon's `host-gateway-ip` if it sets one. Never `0.0.0.0` ([Restore workspace access to the Control Plane](workspace-listener.md))
- Leave `AF_PREVIEW_DOMAIN` unset. Tailscale gives the host one name, and preview subdomains need a wildcard name and certificate. The Console's own preview path still works

## 3. Start the Control Plane and Tailscale

Check that the override is read. This must list `cp` and no `caddy`; if `caddy` appears, fix the override (or `COMPOSE_PROFILES`) before going on:

```sh
docker compose config --services
```

Then start the deployment. Only the Control Plane starts:

```sh
docker compose up -d
```

Then expose it on your tailnet:

```sh
tailscale serve --bg http://127.0.0.1:8099
tailscale serve status
```

For Funnel instead, run `tailscale funnel --bg http://127.0.0.1:8099`.

## 4. Check that it works

1. On a device in your tailnet, open `https://<machine>.<tailnet>.ts.net`
2. Sign in with Google using the account from step 1. You land in the Console as the deployment administrator
3. Add your own address to the `default` tenant as a member, as in [Add your first members](install.md#5-add-your-first-members). Invite-only provisioning lets nobody, not even you, start a workspace before that
4. Start a workspace and a session. In the session's terminal, `curl -s -o /dev/null -w '%{http_code}\n' http://host.docker.internal:8098/internal/docs` prints `401`: the workspace reaches the internal listener, which refuses the request only because it carries no token
5. With Funnel, also open the name from a device outside your tailnet (a phone on mobile data with Tailscale off) and check that you reach the Google sign-in

A remote MCP client calling `/mcp` through Funnel needs the settings in [Sign remote MCP clients in with OAuth](../secure/mcp.md#sign-remote-mcp-clients-in-with-oauth) as well.

## When it goes wrong

### Google shows `client_user_mismatch`

You signed in with a different Google account from the one that set the Personal mode project up. Use that account, or set up a new project in Personal mode while signed in as the account you want.

### Google shows `redirect_uri_mismatch`

The URI on the client differs from `<PUBLIC_BASE_URL>/oauth2/callback`. Google compares the whole string, including the tailnet's name.

### The name does not open on one device

With Serve, a device reaches the Console only through the tailnet. Check that Tailscale is running and logged in on it, and that MagicDNS is in use (the name resolves to a `100.x.y.z` address).
With Funnel, the same device opens the Console anyway, but over the internet: Funnel's public address answers the name when MagicDNS is not in use.

### Workspaces cannot reach the Control Plane

Check that the two `AF_CP_INTERNAL_*` keys from step 2 are set and that you stopped and started the workspace after setting them ([Restore workspace access to the Control Plane](workspace-listener.md)).

## Stop exposing it

```sh
tailscale serve --https=443 off     # with Funnel: tailscale funnel --https=443 off
```

This removes everything served on port 443 of the machine's Tailscale name, which is why the port had to be free. If you are retiring the deployment, also delete the OAuth client in Google Auth Platform → **Clients**.

## Related

- [Deploy with Docker Compose](install.md)
- [Sign in with Google](../signin/google.md)
- [Set up how people sign in](../signin/overview.md)
- [Restore workspace access to the Control Plane](workspace-listener.md)
