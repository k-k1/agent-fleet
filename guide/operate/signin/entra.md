---
audience: "a deployment administrator who connects an IdP to the deployment (works on the host and edits `.env`)"
source_of_truth: "the Control Plane's sign-in settings, as it reads them from `.env` (where this page and the code disagree, the page is wrong)"
---

# Sign in with Microsoft Entra ID

English | [日本語](entra.ja.md)

Let people sign in to this deployment with a Microsoft Entra ID account. Register an app in Entra,
pin the issuer to the organisation's own directory, and put the values in `.env`.

## Overview

| Administrator action | Control Plane action |
|---|---|
| Register an app in the Entra admin center and create a secret. | |
| Put the issuer, client ID and secret in `.env` and restart. | Refuses to start when the issuer is a multi-tenant endpoint and no accepted tenant is listed. |
| | Reads the issuer's discovery document the first time the button is pressed (cached for 24 hours). |
| Track the secret's expiry. | |

## Register the app in the Entra admin center

Under **Microsoft Entra ID → App registrations → New registration**:

1. Enter a name (it appears on the consent screen). Under **Supported account types**, choose **Accounts in this organizational directory only** (single tenant). Choosing multi-tenant here causes the Control Plane to refuse to start.
2. Add the redirect URI on the **Web** platform with `https://<PUBLIC_DOMAIN>/oauth2/callback` ([Register the redirect URI](overview.md#register-the-redirect-uri)).
   - If it is registered as a **Single-page application**, the code cannot be exchanged with a client secret, and the failure appears only at the first sign-in.
3. Under **Certificates & secrets → New client secret**, create a secret and copy its **Value** immediately.
   - The value is shown once. The **Secret ID** beside it is not the secret.
   - Record the expiry date in a calendar or tracker. When the secret expires, every sign-in through this button fails at the token exchange while nothing looks wrong in Agent Fleet.
4. From the overview, note the **Directory (tenant) ID** and the **Application (client) ID**.
5. The standard OIDC permissions (`openid`, `email`, `profile`) are sufficient. In a directory that turns off user consent, an administrator grants consent once.

## Put it in .env

```sh
AF_OIDC_PROVIDERS=entra
AF_OIDC_ENTRA_ISSUER=https://login.microsoftonline.com/<directory-tenant-id>/v2.0
AF_OIDC_ENTRA_CLIENT_ID=<application-client-id>
AF_OIDC_ENTRA_CLIENT_SECRET=<the Value from step 3>
AF_OIDC_ENTRA_TRUST=issuer
AF_OIDC_ENTRA_LABEL_JA=Microsoft でサインイン
AF_OIDC_ENTRA_LABEL_EN=Sign in with Microsoft
```

| Key | Value |
|---|---|
| `AF_OIDC_PROVIDERS` | The list of IdP IDs. The ID names the other keys (`entra` gives `AF_OIDC_ENTRA_*`). |
| `AF_OIDC_<ID>_ISSUER` | The issuer, containing the directory's GUID. |
| `AF_OIDC_<ID>_TRUST` | Why the email address can be trusted. For Entra, `issuer`. |
| `AF_OIDC_<ID>_LABEL_JA`, `_LABEL_EN` | The button label. |

### IdP ID

An ID uses `a-z 0-9 - _`, up to 32 characters, and starts with a letter or digit. In key names `-` becomes `_` (`entra-id` gives `AF_OIDC_ENTRA_ID_*`). The ID also appears in tenants' lists of sign-in methods, so keep it short and stable.

### Trust rule

`_TRUST` has no default. The allowlist is written in email addresses, so the configuration must state why this IdP's addresses can be trusted. An IdP without `_TRUST` is not guessed at; it is left out at startup.

| Value | Meaning |
|---|---|
| `email_verified` | Take only addresses that the IdP itself reports as verified. |
| `issuer` | The issuer is pinned to one directory, so that directory's addresses are taken as correct. |

> [!WARNING]
> Entra does not send `email_verified`. With `email_verified`, every Entra sign-in is refused as unverified.

### Issuer

Pin the issuer to the directory's GUID. With a `/common/`, `/organizations/` or `/consumers/` issuer, anybody with a Microsoft account reaches the sign-in page. A personal Microsoft account can also change its own email address, which makes the allowlist meaningless.

If one of those issuers is used, list the accepted directory GUIDs in `AF_OIDC_<ID>_ALLOWED_TIDS`. Without them the Control Plane refuses to start.

Then restart the Control Plane and go through [Check that it worked](overview.md#check-that-it-worked).
A wrong issuer does not show at startup; it shows as an error the first time somebody presses the button.

### Settings you rarely need

| Key | Default | When to use it |
|---|---|---|
| `AF_OIDC_<ID>_SCOPES` | `openid email profile` | To change the requested scopes. |
| `AF_OIDC_<ID>_PROMPT` | `select_account` | `none` stops sending the parameter, for an IdP that rejects it. |
| `AF_OIDC_<ID>_ALLOWED_EMAILS`, `_ALLOWED_DOMAINS` | none | An allowlist for this IdP only. When set, it replaces the deployment-wide allowlist rather than adding to it. |
| `AF_OIDC_<ID>_PKCE` | on | `off` stops sending PKCE. Use it only when sign-in starts failing at the authorization step after an update. |

## One directory behind two app registrations

The same Entra directory may sit behind two app registrations (a deployment-wide button and a button a tenant registered, say).
Entra's `sub` differs per app registration. Without extra configuration, the same person becomes two accounts and two workspaces, depending on which button they press.

```sh
AF_OIDC_ENTRA_LINK_CLAIM=oid
```

- `oid` is the person's object ID in that directory. It is the same in every app registration, and the person cannot change it.
- A value that the person can claim (`email`, `upn`, `preferred_username` and the like) lets another method on the same issuer get into an existing account just by claiming it. Check this before specifying anything other than `oid`.
- What a tenant needs when it registers the same directory is described in [Approve a tenant's own sign-in](tenant-idp.md#when-the-deployment-uses-the-same-idp).

## Troubleshooting

### The Control Plane exits at startup over a multi-tenant endpoint

The issuer is `/common/`, `/organizations/` or `/consumers/` and `AF_OIDC_<ID>_ALLOWED_TIDS` is empty. Pin the issuer to
`https://login.microsoftonline.com/<directory-tenant-id>/v2.0`, or list the directories you accept.

### Entra shows a code starting with AADSTS

It is almost always one of two causes, both on the Entra side. Changing `.env` does not fix them.

- The client secret is invalid: the **Secret ID** was pasted instead of the **Value**, or the secret has expired.
- The redirect URI does not match: the platform type is wrong, or the URI differs by one character.

### The log says no email claim from id_token or userinfo

The account has no email address in the directory, and neither `preferred_username` nor `upn` looks like an address.
Add the `email` optional claim to the ID token in the app registration, or give the account an email address.

### The log says discovery …: issuer mismatch

The configured issuer differs from the one the IdP reports. Copy it from the discovery document instead of typing it.

### Everybody is refused after months of working

The client secret has expired. Create a new secret, replace `AF_OIDC_<ID>_CLIENT_SECRET` and restart.

## Related

- [Set up how people sign in](overview.md)
- [Sign in with another OIDC IdP](oidc.md)
- [Cannot sign in to Agent Fleet](../diagnose/cannot-login.md)
