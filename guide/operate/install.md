---
audience: "someone standing a deployment up for the first time"
source_of_truth: "deploy/compose/.env.example for what each variable means (authoritative if the guide differs)"
---

# Install Agent Fleet

English | [日本語](install.ja.md)

Configure and start a Docker Compose deployment, sign in as the first administrator, and add members. See [Prepare a Docker Compose deployment](compose/prepare.md) for planning and [Deploy with Docker Compose](compose/install.md) for the commands.

Run commands from `deploy/compose/`. The variables below are for the Compose `.env` file. For other targets, see [Choose where to deploy](choose.md), [Prepare an ECS deployment](aws-ecs/prepare.md), [Prepare a Kubernetes deployment](kubernetes/prepare.md), and [Deployment decisions](../ref/deploy-decisions.md).

The Control Plane uses `AF_MASTER_KEY` to encrypt stored credentials. The sign-in page shows enabled methods, and the Control Plane prepares each member’s workspace when they sign in. For TLS, enable bundled Caddy or use your own proxy or tunnel. See [TLS certificate options](install-decisions.md#tls-certificate-options).

## Prerequisites

| Requirement | Notes |
|---|---|
| A Linux host running Docker Engine and `docker compose` | One host is enough. |
| The Console's DNS name and a TLS endpoint | For bundled Caddy with Let's Encrypt, point the DNS A or AAAA record at this host. For a one-person deployment without public DNS, see [Tailscale access](compose/remote-access.md). |
| A client at the sign-in IdP | In step 3, create a Google OAuth 2.0 web client or an OIDC app with Entra ID, Okta, Keycloak, Auth0, Cognito, or GitLab. |
| Agent seats | Each member brings their own later, so you do not need them now. |

## 1. Prepare the configuration file

Copy `deploy/compose/.env.example` to `.env` and edit it.

- `.env` is not tracked by git, and all the configuration goes there.
- `.env.example` describes each variable and how to set it.

Configure the following values first.

| Variable | What goes in |
|---|---|
| `PUBLIC_DOMAIN`, `PUBLIC_BASE_URL` | The public URL |
| The IdP's client ID and secret | Step 3 |
| `AF_OAUTH_ALLOWED_DOMAINS` and the like | The sign-in allowlist |
| `SUPER_ADMIN_EMAILS` | The first deployment administrator's address |
| `DATA_DIR` | Where the data goes. Its absolute path is hard to change later, so decide it now |
| `AF_MASTER_KEY`, `AF_COOKIE_SECRET` | Step 2 |
| `DOCKER_GID` | The host's docker group GID. How to find it is in [Deploy with Docker Compose](compose/install.md#manual-installation). |

An incorrect `DOCKER_GID` causes a permission error on the Docker socket after startup ([Diagnose deployment problems](diagnose/checklist.md#docker-host-requirements)).

## 2. Generate the secrets

`.env` has two secrets you generate yourself.

| Secret | Role |
|---|---|
| `AF_MASTER_KEY` | The root key that encrypts every credential |
| `AF_COOKIE_SECRET` | The key that signs sign-in session cookies |

Make both **at least 32 random bytes**. Never use a passphrase.

```
head -c 32 /dev/urandom | base64
```

- A shorter value, or one that only repeats a pattern, still starts, but logs a `WARNING` and shows a warning banner in the administration screen. A later release will refuse to start with it.
- See [Handle the deployment keys](secure/deployment-keys.md) for requirements and the effects of changing a key.

> [!IMPORTANT]
> **The moment you generate `AF_MASTER_KEY`, record it in a password vault or secret manager, kept apart from the data.**
> The key goes into neither `DATA_DIR` nor any backup. Lose it and the stored credentials and every backup become permanently undecryptable.
> A restore needs the same key.

## 3. Configure the sign-in IdP

Use [Set up how people sign in](signin/overview.md) to register and verify your IdP before configuring provisioning.

At the IdP, register exactly one **authorized redirect URI**, however many IdPs you enable:

```
https://<PUBLIC_DOMAIN>/oauth2/callback
```

Unless it matches `<PUBLIC_BASE_URL>/oauth2/callback` exactly, sign-in fails with "redirect URI mismatch".

Each IdP fills different keys in `.env`:

| IdP | Keys in `.env` |
|---|---|
| Google | `GOOGLE_OAUTH_CLIENT_ID`, `GOOGLE_OAUTH_CLIENT_SECRET`. Not listed in `AF_OIDC_PROVIDERS`. |
| Entra ID, Okta, Keycloak, Auth0, Cognito, GitLab | `AF_OIDC_PROVIDERS=<id>`, plus `AF_OIDC_<ID>_ISSUER`, `_CLIENT_ID`, `_CLIENT_SECRET`, `_TRUST` |
| GitHub | `AF_GITHUB_ALLOWED_ORGS` (required, and also what turns the button on), `GITHUB_OAUTH_CLIENT_ID`, `_SECRET`, and `AF_GITHUB_ALLOWED_DOMAINS` |

Check these provider requirements.

- **`AF_OIDC_<ID>_TRUST` has no default.** It states why this IdP's email address may be believed, and an IdP without it is disabled at start-up. Entra ID never returns `email_verified`, so give it `issuer`.
- **Pin the Entra ID issuer to your own tenant GUID.** On a `/common/` or `/organizations/` endpoint the Control Plane refuses to start unless `AF_OIDC_<ID>_ALLOWED_TIDS` names the tenants you accept.
- **If the GitHub organization restricts third-party apps, the organization must also approve the OAuth App.** Until it does, everyone is refused even though the settings look right.

When enabling multiple IdPs, check the following.

- List them, as in `AF_OIDC_PROVIDERS=entra,okta`, and the sign-in page shows a button for each.
- An IdP with incomplete settings is only disabled, with a warning in the log, so one mistake does not lock everyone out.
- The Control Plane refuses to start only when no IdP at all is usable.

### When you use an authentication gateway in front

- Sign-in done by the Control Plane itself over OAuth / OIDC is recommended (`AUTH=oauth`). `AUTH` has no default, so always set it.
- If you already have an authentication gateway, such as oauth2-proxy or the ALB's OIDC, you can choose `AUTH=proxy`. People are identified by the email address in the header the gateway adds.
- An IdP that speaks only SAML (HENNGE One, TrustLogin, CloudGate and the like) is bridged with oauth2-proxy or Keycloak and used with `AUTH=proxy`.

### Integration OAuth apps

The GitHub and Bitbucket "Connect with OAuth" apps for cloning repositories are not per deployment: a tenant administrator registers them per tenant, in the Console.

- `GITHUB_OAUTH_CLIENT_ID` in `.env` is the sign-in app.
- `BITBUCKET_OAUTH_KEY` and `_SECRET` are not read.
- Pasting a token works without them, so you can skip them at install time. The steps are in [Choose the OAuth apps for integrations](../admin/access/oauth-apps.md).

## 4. Choose the tenant and provisioning model

Use [Choose the tenant and provisioning model](install-decisions.md) to review the TLS, provisioning, and tenant settings before startup.

- Whether to use `tls internal`
- Whether `AF_PROVISION` is `invite` or `auto`
- One tenant, or several

## 5. Start Agent Fleet

1. Create `DATA_DIR`.
2. Start it with `docker compose up -d`. Add `--build` to build locally instead of using the prebuilt image.
3. Follow the Control Plane's log, and check that `/healthz` on its loopback port answers `ok`.

The commands are in [Deploy with Docker Compose](compose/install.md).

## 6. Sign in as the first administrator

Open `https://<PUBLIC_DOMAIN>` in a browser and sign in with an account listed in `SUPER_ADMIN_EMAILS`.

- That address becomes the deployment administrator (`super_admin`) on its first sign-in.
- A deployment administrator sees the shield icon **Admin** in the Console, from which the whole deployment is managed.
- A `SUPER_ADMIN_EMAILS` account reaches **Admin** without being a member of any tenant, so starting with `AF_PROVISION=invite` is no problem.

> [!WARNING]
> **Fill in at least one allowlist.**
> With `AF_OAUTH_ALLOWED_EMAILS`, `_DOMAINS` and `_EMAILS_FILE` all empty and nobody invited to a tenant yet, every sign-in is refused.
> Right after installing, nobody is invited, so not even the first administrator gets in.

## 7. Add members

The `default` tenant is created during startup. New installations use invite-only provisioning (`AF_PROVISION=invite`) by default.

1. In the Console account menu, open **Tenant settings**. If there is a tenant picker, select **Default** (slug `default`).
2. Open **Members** under **Operations** and scroll to **Add member** below the roster.
3. Enter the address the person signs in with in the **email** field, make sure the role is `member`, and press **Add**.

Send the member the Console URL. With a deployment-wide sign-in method, they can sign in with that address without being on the deployment's or the provider's email or domain allowlist. Requirements such as GitHub organization membership and Entra tenant restrictions still apply.

- With `AF_PROVISION=auto`, people on the allowlist can join the default tenant by signing in.
- After starting their workspace, each member **logs in with their own agent seat** in the Console. The operator never sets up a member's credentials for them.
- See [Add a member](../admin/members/add.md) for invite rules and troubleshooting.

### Names a tenant slug cannot take

A tenant's directory and a default-tenant member's home sit directly under the data directory (`WS_DATA`), next to the Control Plane's own files. So a tenant or member whose name would collide cannot be created.

| What you create | The name it collides with | Error |
|---|---|---|
| A tenant | A name the deployment uses (`git`, `shared`, `caddy`, `drawio-stencils`, `guide-staged`, the database and key files) | `tenant_slug_reserved` |
| A tenant | The user key of a default-tenant member (the email address made safe, for example `alice-example-com`) | `tenant_slug_conflict` |
| A default-tenant member | A name the deployment uses | `user_key_reserved` |
| A default-tenant member | A tenant's slug | `user_key_conflict` |

- Invite somebody who cannot be added to the default tenant into another tenant.
- Names stored before this check are left as they are, and logged at Control Plane start as `data root name collision`.

## Delete a tenant

**Admin** → open the tenant → **Delete tenant** at the bottom of "Limits & idle". Only a deployment administrator can delete one.

Only a tenant that is **already empty** can be deleted. Clear it in this order:

1. Delete the internal git repositories.
2. Remove the members.
3. Destroy their workspaces.
4. Delete the tenant.

- Deletion is refused while a member, a workspace or an internal git repository is left. The database row can be the only handle on a home, an EBS volume or a repository; deleting it first would leave those billing with nothing pointing at them.
- Delete the internal git repositories while a member is still on the roster. The screen that deletes them is reached only as a member, so once the last one is removed nobody can get there.
- The audit log, cloud cost and occupancy are kept; their tenant column simply goes blank.
- The `golden snapshot (system)` tenant is not listed and cannot be deleted. It belongs to the deployment and is recreated automatically.

## Troubleshooting

| Symptom | Where to look |
|---|---|
| "redirect URI mismatch" at sign-in | Whether the URI registered at the IdP matches `<PUBLIC_BASE_URL>/oauth2/callback` exactly (step 3) |
| Sign-in is always refused | Whether the allowlists are all empty (set in step 1; why, in the warning in step 6) |
| Permission denied on the docker socket after start-up | `DOCKER_GID` (step 1) |
| `/healthz` does not answer `ok`, or the Control Plane does not come up | "CP does not start" in [Diagnose deployment problems](diagnose/checklist.md#symptoms). |

## Related

- [Choose the tenant and provisioning model](install-decisions.md)
- [Set up how people sign in](signin/overview.md)
- [Back up and restore](run/backup-restore.md), [Upgrade](run/upgrade.md), [Use idle stop and force-stop](run/idle-stop.md).
- [Understand the threat model and residual risks](secure/threat-model.md)
