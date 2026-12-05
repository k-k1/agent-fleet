---
audience: "anyone who wants to test Google sign-in on preview URLs or from a local machine"
source_of_truth: "the \"Development OIDC IdP\" block of the Console's ⚙ Settings \"Preview subdomains\", and the Control Plane's development IdP"
---

# Try Google sign-in on a preview

English | [日本語](dev-signin.ja.md)

Google OAuth clients accept only pre-registered redirect URIs, whereas preview URLs change on every workspace start by default (unless "**Keep the URL stable**" is enabled). During development, the Control Plane provides a development OIDC IdP that stands in for Google sign-in. Update your app's `issuer`, `client id`, and `client secret` settings without changing application code or registering URLs in the Google Cloud console.

The workspace automatically injects the following environment variables on each start:

| Environment variable | Value |
|---|---|
| `AF_DEV_IDP_ISSUER` | Issuer URL |
| `AF_DEV_IDP_WELL_KNOWN` | Discovery URL |
| `AF_DEV_IDP_CLIENT_ID` | Client ID dedicated to your workspace |
| `AF_DEV_IDP_CLIENT_SECRET` | Client secret |

## Check availability

If **⚙ Settings** → "**Preview subdomains**" shows "**Development OIDC IdP (stands in for Google sign-in)**", the feature is available. There is no per-workspace toggle.

![Development OIDC IdP (stands in for Google sign-in): Issuer, Discovery URL and Client ID with a Copy button each, and "Issue a new secret…" on the Client secret row](../../assets/preview-devidp-en-light.webp)

- Available on deployments that issue preview subdomains unless an administrator disabled "**Serve the development OIDC IdP**" (enabled by default).
- The client secret is never shown in the UI; read `AF_DEV_IDP_CLIENT_SECRET` inside the container.
- Both `client id` and `client secret` persist across workspace restarts.

## Configure the app

"**App configuration examples**" generates snippets for Spring Boot, Auth.js, Go, Better Auth, and raw environment variables.

| Option | Behavior |
|---|---|
| Form | Choose the template style (for example, Spring Boot "**dev profile (recommended)**", "**One file with defaults**", or "**Environment only**"; Auth.js "**Auth.js v5**" or "**next-auth v4**"). |
| Port | Select from the list of exposed ports. |
| Include preview settings | Include configuration needed for preview URLs. |
| Values | Reference environment variables or embed static values (`client secret` always references its variable). |

Configure your app to use the development issuer only when the environment variables are present.

**Auth.js (NextAuth) v5**

```ts
// auth.ts
import NextAuth from "next-auth"
import Google from "next-auth/providers/google"

export const { handlers, auth } = NextAuth({
  providers: [
    Google(
      process.env.AF_DEV_IDP_ISSUER
        ? {
            issuer: process.env.AF_DEV_IDP_ISSUER,
            clientId: process.env.AF_DEV_IDP_CLIENT_ID,
            clientSecret: process.env.AF_DEV_IDP_CLIENT_SECRET,
          }
        : {},
    ),
  ],
})
```

For v4, use `GoogleProvider({ wellKnown: process.env.AF_DEV_IDP_WELL_KNOWN, clientId, clientSecret })`. Any generic OIDC provider accepts the same values.

**Spring Boot** (keep the `google` registration name and override only the provider):

```yaml
# application-devidp.yml  (activate with SPRING_PROFILES_ACTIVE=devidp, in the workspace only)
spring:
  security:
    oauth2:
      client:
        registration:
          google:
            client-id: ${AF_DEV_IDP_CLIENT_ID}
            client-secret: ${AF_DEV_IDP_CLIENT_SECRET}
            scope: openid,email,profile
        provider:
          google:
            issuer-uri: ${AF_DEV_IDP_ISSUER}
      resourceserver:
        jwt:
          issuer-uri: ${AF_DEV_IDP_ISSUER}   # only for a backend that verifies the ID token itself
```

Setting `server.forward-headers-strategy=framework` ensures Spring constructs callback URLs using the preview hostname.

> [!WARNING]
> **Never trust this issuer in production.** Any user able to sign in to the Console would pass authentication.
> Keep these settings in a dedicated profile or in environment variables present only inside the workspace. Every issued token includes `af_dev: true`, so backends can also reject it explicitly.

## Sign in

Triggering sign-in in your app authenticates you as your currently signed-in Console user without a password prompt.

| Console sign-in method | Claims passed to the app |
|---|---|
| Signed in with Google | Your real Google `sub` and email address, matching existing app users. |
| Any other method | Your Console email address and a stable `sub` of the form `af-…`. |

Colleagues opening a shared preview ([Use preview subdomains](subdomains.md#show-it-to-others)) sign in as themselves.

Only the following redirect destinations are accepted after sign-in. Any other URL—including stale URLs from before a restart when "**Keep the URL stable**" is off—renders an error page instead of redirecting:

- Ports of your current preview URL included in the exposed ports list
- Ports temporarily opened for yourself without being listed (while open, and only when you sign in)
- `http://localhost:<port>` and `http://127.0.0.1:<port>` (also usable inside the browser pane)

Set the app's public URL (such as `AUTH_URL`) from `AF_PREVIEW_URL_<port>` so the callback URL matches.

## Test with personas

To test role-based access such as `admin` or `viewer`, add virtual identities under "**Test personas**".

1. Enter a "**Handle**" and an optional "**Display name**", then click "**Add**".
2. When signing in to the app, a selection prompt appears where you can choose yourself or any persona.

- Persona email addresses use `<handle>@example.test` and `sub` starts with `persona:`, preventing collisions with real members.
- Up to 20 personas can be created per workspace. Handles must be 1–32 characters of lowercase letters, digits, `.`, `_`, and `-`, starting with a lowercase letter or digit.
- The selection prompt is valid once within 5 minutes. Canceling returns an `access_denied` error to the app.
- Requests with `prompt=none` pass through silently as your real account. Workspaces with no personas never show the selection prompt.

## Use it from an app on your own machine

Apps running on `http://localhost:<port>` on your local machine can authenticate against the same IdP, even while the workspace is stopped.

1. Read the three values in a workspace terminal: `printenv AF_DEV_IDP_ISSUER AF_DEV_IDP_CLIENT_ID AF_DEV_IDP_CLIENT_SECRET` (start the workspace briefly if needed, as the secret exists only inside the container).
2. Set those three environment variables on your local machine.
3. Configure the app callback URL to `http://localhost:<port>/<callback path>` (`127.0.0.1` and any port are accepted).
4. Stay signed in to the Console in the browser on that machine; no other login is required.

- Treat the client secret like a password and keep it out of Git, chat, and screenshots.
- While the workspace is stopped, only redirects to `localhost` and `127.0.0.1` are accepted. Preview URL redirects work only while the workspace is running.
- To share the same configuration between your local machine and workspace, choose the environment-variable snippet under "**App configuration examples**". For Spring Boot, isolate settings in the `devidp` profile (`SPRING_PROFILES_ACTIVE=devidp`) so production never references the development issuer.

## Rotate the secret

Click "**Issue a new secret…**" to regenerate both the client ID and client secret.

- The previous pair stops working immediately, including copies configured on your local machine.
- The new pair takes effect in the container on the next start; stop and start the workspace, and update both variables on your local machine.

## Behavior and limits

- Only authentication is replaced. No Google API access tokens (Calendar, Drive, etc.) are issued, and no `picture` claim is included.
- Tokens expire after 10 minutes; authorization codes expire after 60 seconds.
- Sign-in requests only accept `prompt` omitted or set to `none`, `response_mode` omitted or set to `query`, and do not support `max_age` at all (any `max_age` value, including `max_age=0`, returns `invalid_request`). Remove `prompt: "consent"` if copied from Google examples.
- Signing keys rotate every 30 days, and previous keys remain in the JWKS for 24 hours. Avoid pinning keys; let your OIDC library fetch them from the discovery URL.

## Troubleshooting

### The "Development OIDC IdP" block is missing or the issuer returns 404

The development IdP is disabled on the deployment or the environment has no preview domain configured. Contact your administrator.

### An error page appears after signing in

The redirect URL was rejected. Check the following based on your situation:

- **Immediately after clicking "Discard and mint a new one" while running**: `AF_PREVIEW_URL_<port>` inside the container keeps the previous value until the next start. Use the current URL shown under **⚙ Settings** → "**Preview subdomains**" (or in "**Preview**"), or restart the workspace before re-reading the environment variables.
- **Otherwise**: Confirm you are not using a stale URL from before a restart (when "**Keep the URL stable**" is off) or an unlisted port, and re-derive the app URL from `AF_PREVIEW_URL_<port>`.

## Related

- [Use preview subdomains](subdomains.md): preview URLs and exposed ports
- [See a web app you started](browser-pane.md): open apps in the browser pane
