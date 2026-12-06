---
audience: "anyone who wants to preview and interact with a web app started in the workspace"
source_of_truth: "\"Preview\" in the Console's workspace bar, and the browser pane"
---

# See a web app you started

English | [日本語](browser-pane.ja.md)

Preview dev servers and web apps running inside the workspace without exposing external ports or recreating the container. Use the browser pane to interact with the UI directly, or use the lightweight preview to inspect a single HTTP response.

Agents have no tool to open or view your browser pane; verifying what appears in the pane is up to you.

## Choose how to open it

| Method | Button | Best for |
|---|---|---|
| Preview subdomain | "**Open in new tab**" | Serves the app at its own root so it behaves like a standard website. Available only on deployments that issue subdomains ([Use preview subdomains](subdomains.md)). |
| Browser pane | "**Open in pane**" | Interactive UI testing. HMR, WebSocket, SSE, cookies, redirects, and absolute-path assets work just like on local `localhost`. |
| Lightweight preview | "**Lightweight preview**" | One-off inspection of HTTP responses such as JSON or health checks. |

When in doubt, use a preview subdomain if available, or otherwise the browser pane. For the technical differences between the two paths, see [Browser pane — the usage contract](../../ref/browser-pane.md).

The lightweight preview serves under a `/preview/<port>/` subpath, which breaks apps that rely on root-relative paths such as `/static/...` or root-scoped cookies.

- Where a preview domain is configured, the lightweight preview also redirects to the preview subdomain.
- Without a preview domain, pages in the lightweight preview cannot persist their own cookies or web storage, and self-targeted WebSockets are rejected. Plain HTML and simple scripts work, but apps such as Vite or Next.js should be opened with "**Open in pane**".

## Open it

1. Start your dev server in a shell or through an agent, listening on `127.0.0.1` (or all interfaces) inside the workspace.
2. Open "**Preview**" in the workspace bar.
3. Enter the port number under "**Open a specific port**", and optionally add a path starting with `/`.
4. Click the primary button or press Enter to open with the default method, or click one of the adjacent buttons to pick another method.

![The Preview popover: port 5173 and path / under "Open a specific port", the Open in new tab, Open in pane and Lightweight preview buttons, and below them the :3000 and :8080 entries of "Preview URLs (this start)"](../../assets/preview-pop-en-light.webp)

- The default method is the preview subdomain if issued, otherwise the browser pane, and the lightweight preview where no browser pane is supported. Unavailable methods are disabled.
- Valid ports are `1`–`65535`, excluding `7700` (reserved by Agent Fleet). Hostnames and external URLs are not accepted.
- All preview methods require the workspace to be running.
- On mobile screens, open **⋯** at the right end of the workspace bar to access the same fields and buttons.

Additional entry points:

- **Session entry ports**: Listening ports appear on the session entry. Click to open with the default method, or use **⋯** (right-click or long-press) to choose a method.
- **Links in documents**: Clicking a URL such as `http://127.0.0.1:3000/` in a message or document opens it in the lightweight preview (or subdomain if issued). To open it in the browser pane instead, see [View documents and diagrams](../files/view.md#links-in-documents).

## Examples by setup

| Setup | Port and path | Recommended method |
|---|---|---|
| Node / Vite | `5173` and `/` | Browser pane, because HMR requires WebSocket. |
| Spring Boot | `8080` and `/` or `/actuator/health` | Browser pane for screens with redirects or cookies; lightweight preview for inspecting health JSON. |
| API only | `8080` and `/api/health` | Lightweight preview for checking JSON; browser pane if using SSE, cookies, or redirects. |
| Frontend and API (two ports) | `5173` and `8080` | Preview subdomain if available (each port gets its own URL); otherwise open `5173` in the browser pane, from which `fetch`, WebSocket, and SSE to `8080` work with standard CORS configuration. |

For Spring Boot to resolve links and redirects accurately, set `server.forward-headers-strategy=framework` (or `native`).

## Operate the browser pane

Inside the pane you can click, scroll, type text (including Japanese IME input), navigate back/forward, reload, and change the URL path. The "**Console**" button in the pane header opens the log drawer to view and copy page `error` and `warn` logs.

Touch devices such as tablets support the following gestures:

| Gesture | Action |
|---|---|
| Swipe | Scroll. |
| Tap | Click. |
| Long-press and drag | Select text or drag sliders. |
| Two-finger pinch | Zoom (reflows the page to the narrower viewport so text remains crisp at full size). |
| Double-tap | Toggle between fit-to-width and 100% scale. |

Tapping an input field does not open the on-screen keyboard automatically. Tap the field first, then tap the keyboard button at the bottom left of the pane.

## Notes

- Open pane count, display resolution, and frame rate are capped ([Limits and defaults](../../ref/limits.md#product-limits)). The browser pane is not intended for video playback or high-frame-rate views.
- Switching away from a pane or moving it to the background pauses rendering and preserves page state temporarily. Returning quickly restores the state; after a longer timeout, it reloads the same port and path.
- Stopping and starting the workspace, reloading the Console, or clicking "**Reconnect**" automatically reopens the same port and path, without preserving cookies or unsaved form input.
- The pane only opens workspace-local ports and is not a general-purpose browser or replacement for browser developer tools.

## Troubleshooting

### The pane shows a state instead of the page

| State | Meaning | Resolution |
|---|---|---|
| `target-unreachable` | Nothing is responding on that port and path yet (also shown while a dev server starts up). | Verify the port, path, and server status, then click "**Reload**" once running. If it persists, click "**Reconnect**". |
| `target-unreachable` (does not speak HTTP) | A process is listening on the port, but it is not an HTTP server. | Confirm the port does not belong to a database or debugger. |
| `target-unreachable` (running HTTPS) | The dev server is serving HTTPS. | Disable HTTPS on the dev server and click "**Reconnect**". |
| `disconnected` | Connection to the pane dropped. | Confirm the workspace is running and network connectivity is restored, then click "**Reconnect**". |
| `crashed` | The browser process inside the workspace crashed. | Click "**Reconnect**". If it recurs, check workspace memory usage and the target app. |

Opening the pane while the workspace is stopped or starting displays that status; reopen once the workspace is running.

### "Open in pane" cannot be pressed

Deployments running workspaces on Kubernetes (preview) or ECS Fargate do not include the browser pane because Chromium's sandbox cannot run inside restricted containers. The tooltip and hint explain this limitation.

- The lightweight preview remains available, and ports on session entries open in the lightweight preview as well.
- Any browser pane left over in a saved layout shows the reason along with a button to open the same page in the lightweight preview.

## Related

- [Use preview subdomains](subdomains.md): open the app at its own root URL and share it with others
- [Try Google sign-in on a preview](dev-signin.md): test sign-in on preview URLs
- [Operate a browser the agent opened](agent-browser.md): complete login or consent steps in an agent's browser
- [Browser pane — the usage contract](../../ref/browser-pane.md): detailed comparison of the two preview paths
