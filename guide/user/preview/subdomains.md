---
audience: "anyone who wants to open their app at a root URL or share a preview with others"
source_of_truth: "the Console's ⚙ Settings \"Preview subdomains\" and \"Preview\" in the workspace bar"
---

# Use preview subdomains

English | [日本語](subdomains.ja.md)

By default, every time your workspace starts, a preview URL is issued for each configured port. Because the app is served at its own root, it behaves like a standard website and can be shared with teammates in your tenant or external viewers. Available only on deployments configured with a preview domain.

For configured exposed ports, the container receives `AF_PREVIEW_URL_<port>` so applications can read their own public URL from the environment.

## Open a URL

Open "**Preview**" in the workspace bar to view the per-port URLs under "**Preview URLs (this start)**". Click a URL to open it in a new tab, or click "**Copy**" to copy it.

```
https://k7f2q9x1w3ub5nzt0abc-3000.pv.example.com/   → port 3000 (React, Next.js, etc.)
https://k7f2q9x1w3ub5nzt0abc-8080.pv.example.com/   → port 8080 (Spring Boot, etc.)
```

- **URLs rotate on each start by default.** While the workspace is stopped, the URLs are unreachable; on restart with "**Keep the URL stable**" off (default), new URLs are issued and previous raw URLs return 404, so links pasted into external notes go stale.
- **Sign-in is required by default.** First access redirects through Console sign-in and back.
- Multiple ports (such as `3000` and `8080`) can be open simultaneously.

## Configuration

Configure preview settings under **⚙ Settings** → "**Preview subdomains**". This tab appears only on deployments that issue preview subdomains.

![⚙ Settings, Preview subdomains: two current URLs, exposed ports "3000, 8080", the on/off switches for Keep the URL stable, Show it to your tenant, Open without signing in and Allow calls between ports, and "Discard and mint a new one"](../../assets/preview-settings-en-light.webp)

| Setting | Description |
|---|---|
| Current URL | URLs issued for the current start. While stopped, displays that none are issued along with the base domain. |
| Exposed ports | Comma-separated list of up to 8 ports allowed to open subdomains. Default is `3000, 8080`. |
| "**Keep the URL stable**" | Off by default (new URLs per start). Enable only when registering a redirect URI with an external IdP; when on, the same raw URL resumes across restarts. The string remains random either way. |
| "**Show it to your tenant**" | See [Show it to others](#show-it-to-others). |
| "**Open without signing in**" | See [Show it to others](#show-it-to-others). |
| "**Allow calls between ports**" | Off by default. Enable only when an app on port `3000` calls port `8080` directly (see [Application configuration](#application-configuration)). |
| Re-issue URLs | Click "**Discard and mint a new one**" to invalidate current URLs immediately and generate new ones. |

## Open an unlisted port

Listening ports not listed under "**Exposed ports**" (such as Vite on `5173` or a temporary server on `4000`) can still be opened on a subdomain without changing settings. URLs opened this way are accessible **only to you**.

- Click the port on the session entry or use "**Open a specific port**" under "**Preview**". Use **⋯** beside it to select the browser pane or lightweight preview instead.
- Unlisted ports are excluded from public access and tenant sharing.
- The temporary URL closes when the server stops, the workspace stops or restarts, or URLs are re-issued.
- Up to 16 temporary ports can be open concurrently per workspace. Exceeding this limit triggers a "too many ports are temporarily open" message; stop an unused server or add the port to "**Exposed ports**".
- The port must speak plain HTTP; databases, SSH, and HTTPS-only dev servers are rejected with the reason.
- `AF_PREVIEW_URL_<port>` is not set for unlisted ports.

When an app needs to know its own URL, or needs to be shared or signed in to, add it to the list using "**Expose this port…**" in the menu.

## Application configuration

- **Do not hardcode `http://localhost:8080` as the API target**: To the viewer's browser, `localhost` refers to their local machine. Proxy `/api` to `8080` via your dev server (Vite `server.proxy` or Next.js `rewrites()`) so the same configuration works locally and on previews.
- **Keep the proxy target as `http://127.0.0.1:8080`**: Changing the target to the preview URL strips the browser's preview auth cookie from server-side requests, causing all API calls to return HTTP 401 (`preview requires sign-in`).
- **Cross-port calls**: If port `3000` calls `8080` directly from the browser, enable "**Allow calls between ports**". Note that any third-party page knowing the URL can then also call it through your browser.
- **Spring Boot**: Set `server.forward-headers-strategy=framework`.
- **Next.js**: Configure `allowedDevOrigins`. Otherwise, cross-origin requests to `/_next/*` are blocked (logged as `⚠ Blocked cross-origin request to Next.js dev resource`), leaving only the layout shell rendered. Use a wildcard since subdomains rotate per start:

  ```ts
  // next.config.ts
  allowedDevOrigins: ["127.0.0.1", "*.pv.example.com"],  // the domain is AF_PREVIEW_DOMAIN
  ```

- **Vite**: HMR works without configuring `hmr` or `allowedHosts`. However, load balancers drop idle WebSockets after a timeout (60 seconds in some environments). Vite sends pings every 30 seconds to keep connections alive; increasing `server.ws.timeout` beyond the idle limit causes dropped connections to reload the entire page.
- **Environment variables**: `AF_PREVIEW_URL_3000`, `AF_PREVIEW_URL_8080`, and `AF_PREVIEW_DOMAIN` are injected into the container. Pass these to apps that read their public URL from the environment, such as `NEXTAUTH_URL`.

## Show it to others

Choose the sharing level based on your audience; each option below grants broader access.

| Audience | Configuration | Behavior and caveats |
|---|---|---|
| Only you | Default (all sharing options off). | Only you can access the URL. |
| Teammates in your tenant | Turn on "**Show it to your tenant**". | Viewers sign in to the Console. Remains enabled across stop/start, so turn it off manually when finished. |
| People outside your tenant | Turn on "**Open without signing in**". | Anyone with the URL can access it. Always resets to off on stop/restart (under default settings the URL rotates too, though when "**Keep the URL stable**" is on, the same raw URL resumes working after restart). |

When sharing with teammates in your tenant:

- Copy the link using "**Share**" under "**Preview**". This share link continues working across workspace restarts, whereas raw URLs return 404 after a restart by default.
- Shared previews appear in teammates' "**Preview**" popover under "**Shared with you**". While your workspace is stopped, it shows as stopped and cannot be opened; teammates cannot start your workspace.
- While a teammate is actively viewing the preview, your workspace does not auto-stop and running costs accrue to your account. If they only leave the tab idle, auto-stop eventually triggers.

If you shared a raw URL with an unintended recipient and want to revoke the URL itself—not just turn off public access, especially when "**Keep the URL stable**" is enabled—click "**Discard and mint a new one**":

- All open tabs for both you and anyone you shared with immediately return 404. This cannot be undone.
- The running container is not recreated, so `AF_PREVIEW_URL_*` inside the container retains the old value until the next start.
- Pressing it while stopped does not immediately mint or display a new URL on screen, but it discards any reserved fixed URL so the next start mints a new URL.

## Related

- [See a web app you started](browser-pane.md): browser pane and lightweight preview
- [Try Google sign-in on a preview](dev-signin.md): test sign-in on preview URLs
