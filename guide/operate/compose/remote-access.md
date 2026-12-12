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
| Create a Google OAuth client in Personal mode | Google lets only the account that created the client through its sign-in |
| Write that name and the client into `.env` | The Control Plane signs you in with Google and checks your address against the allowlist |

The bundled Caddy is not used: Tailscale terminates TLS. The Control Plane still listens on loopback only.

## Serve or Funnel

| | Serve | Funnel |
|---|---|---|
| Who can reach the Console | Devices in your tailnet (and users you share the machine with) | Anyone on the internet |
| What protects it | Your tailnet, then the Google sign-in | The Google sign-in alone |
| Use it when | You open the Console from your own devices. **Start here** | Something outside your tailnet has to reach it, such as a remote MCP client calling `/mcp` from a hosted assistant |
| Ports | Any | 443, 8443 or 10000 only |

Both use the same name, so you can switch later without changing `.env` or the OAuth client.

## Before you start

- A Linux host that runs the Docker Compose deployment ([Deploy with Docker Compose](install.md)); stop at its step 3 and come back here
- Tailscale installed on the host and logged in to your tailnet, and on each device you will open the Console from
- In the Tailscale admin console, **MagicDNS** and **HTTPS certificates** turned on. For Funnel, the tailnet policy has to allow Funnel for the host; `tailscale funnel` tells you when it does not
- To run `tailscale serve` without `sudo`, run `sudo tailscale set --operator=$USER` once

## 1. Create the Google OAuth client

1. Open Google Auth Platform's Personal mode onboarding: `https://console.cloud.google.com/auth/overview/personal`
2. Sign in with **the Google account you will sign in to Agent Fleet with**. Pick or create the project (by default it creates one named `personal-mode-app`)
3. Choose **Web application**, and add `https://<machine>.<tailnet>.ts.net/oauth2/callback` under **Authorized redirect URIs**
4. Create it, and copy the **client ID** and **client secret** on the spot. The secret is not shown again

What Personal mode means:

- No consent screen to configure, no app verification, no seven-day expiry for test users
- **Only the account that created the client can sign in.** Any other account, even an owner of the project, is refused by Google with `client_user_mismatch`
- **The choice is permanent.** A Personal mode project cannot become an Internal or External app. If you later want other people to sign in, create a separate project with an ordinary client ([Sign in with Google](../signin/google.md))
- A Google Workspace account may be held back by its organisation's policy. A personal Google account is the simplest

If other people will use this deployment from the start, skip Personal mode and follow [Sign in with Google](../signin/google.md) with the same redirect URI.

## 2. Write `.env`

```sh
PUBLIC_DOMAIN=<machine>.<tailnet>.ts.net
PUBLIC_BASE_URL=https://<machine>.<tailnet>.ts.net
AUTH=oauth
GOOGLE_OAUTH_CLIENT_ID=<client-id>.apps.googleusercontent.com
GOOGLE_OAUTH_CLIENT_SECRET=<client-secret>
AF_OAUTH_ALLOWED_EMAILS=<you>@gmail.com
SUPER_ADMIN_EMAILS=<you>@gmail.com
AF_TRUSTED_PROXY_HOPS=1
```

- Use the same address in both email keys, and make it the account that created the client
- Empty `AF_OAUTH_ALLOWED_DOMAINS`, which `.env.example` fills in. A domain there lets every address in it through the allowlist
- `AF_TRUSTED_PROXY_HOPS=1` is right: Tailscale is the one proxy in front of the Control Plane and replaces any `X-Forwarded-For` the client sent
- Leave `AF_PREVIEW_DOMAIN` unset. Tailscale gives the host one name, and preview subdomains need a wildcard name and certificate. The Console's own preview path still works

## 3. Start the Control Plane and Tailscale

Start only the Control Plane, without the bundled Caddy:

```sh
docker compose up -d cp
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
3. Start a workspace and a session, to see that the workspace reaches the Control Plane through the same name

Then continue with [Deploy with Docker Compose](install.md#4-sign-in-as-the-first-administrator) from step 4.

## When it goes wrong

### Google shows `client_user_mismatch`

You signed in with a different Google account from the one that created the Personal mode client. Use that account, or create the client again while signed in as the account you want.

### Google shows `redirect_uri_mismatch`

The URI on the client differs from `<PUBLIC_BASE_URL>/oauth2/callback`. Google compares the whole string, including the tailnet's name.

### The name does not open on one device

With Serve, a device reaches the Console only through the tailnet. Check that Tailscale is running and logged in on it, and that MagicDNS is in use (the name resolves to a `100.x.y.z` address).
With Funnel, the same device opens the Console anyway, but over the internet: Funnel's public address answers the name when MagicDNS is not in use.

### Workspaces cannot reach the Control Plane

Workspaces call the Control Plane at `PUBLIC_BASE_URL`, through the host's Tailscale. If the Console works from the browser but workspaces fail, use [Restore workspace access to the Control Plane](workspace-listener.md).

## Stop exposing it

```sh
tailscale serve reset     # clears Funnel too
```

If you are retiring the deployment, also delete the OAuth client in Google Auth Platform → **Clients**.

## Related

- [Deploy with Docker Compose](install.md)
- [Sign in with Google](../signin/google.md)
- [Set up how people sign in](../signin/overview.md)
- [Restore workspace access to the Control Plane](workspace-listener.md)
