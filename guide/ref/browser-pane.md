---
audience: "members and agents who need to show a web app running in a workspace"
source_of_truth: "this page for preview behavior; user/preview/browser-pane for states and recovery; limits.md for numerical limits; the Console for UI labels"
---

# Browser pane

English | [日本語](browser-pane.ja.md)

The Console provides two ways to open a web app running in a workspace.

## Preview options

| Option | Behavior |
|---|---|
| **Browser pane** (**Open in pane**) | Chromium in the workspace opens `http://127.0.0.1:{port}{path}` directly and relays rendering and input to the Console pane. Use it for interactive apps and apps that require HMR, WebSocket, SSE, cookies, redirects, or absolute asset paths. |
| **Lightweight preview** | A low-cost HTTP proxy opens in a new tab. Use it to inspect a single HTTP response, such as JSON, a health endpoint, or a simple static page. HMR, WebSocket, and SSE are unavailable. Apps that depend on the root path, absolute asset paths, redirects, or cookie paths may fail. |

Use the browser pane for general app previews.

Each pane uses a temporary Chromium Page with its own browser context. Pages have isolated cookies and storage. See [product limits](limits.md#product-limits) for the number of concurrent Pages per workspace.

Port `7700` is reserved for the Agent and cannot be opened in a preview. See [opening a preview](../user/preview/browser-pane.md#open-it) for the port and path fields and the default button.

## Examples by setup

See [examples by setup](../user/preview/browser-pane.md#examples-by-setup) for Node / Vite, Spring Boot, API-only, and frontend plus API configurations.

## States and recovery

The pane can report `target-unreachable`, `disconnected`, or `crashed`. See [troubleshooting browser pane states](../user/preview/browser-pane.md#the-pane-shows-a-state-instead-of-the-page) for the meaning of each state and how to recover.

Reconnecting, reloading the Console, or stopping and restarting the workspace creates a new Page at the current port and path. Each new Page starts with empty cookies, storage, and form input.

## Lifecycle and resource limits

- A visible browser connection keeps the workspace running.
- Rendering pauses when the pane is hidden or the Console tab goes to the background. Chromium retains the Page for a [grace period](limits.md#product-limits) and then releases it. If you return before the grace period ends, the pane reuses the Page. After release, the pane creates a Page from the saved port and path.
- Removing the pane from the layout releases the Page. If the layout retains the pane, for example when closing the last pane returns it to an empty view, the grace period applies and the retained Page counts against the limit.
- Stopping the workspace discards the Page and preserves the port and path in the layout. After startup, visible panes recreate their Pages from those saved targets.
- The [product limits](limits.md#product-limits) cover Chromium processes, concurrent Pages, viewport size, and frame rate. Use another method to verify video or content that requires a high frame rate.

## Supported navigation and input

- Top-level navigation is restricted to loopback HTTP(S). The pane blocks redirects to external addresses.
- The Console drawer shows recent console messages and uncaught errors for the connected Page within the [message limit](limits.md#product-limits). It prioritizes `error` and `warn` messages. The drawer is temporary and provides no DevTools views for DOM, Network, Sources, or Storage.
- Uploads, downloads, clipboard access, drag and drop, audio, video, WebRTC, permission prompts, and multiple tabs are unavailable.
- At phone widths, the workspace action bar hides the **Preview** button. Use **⋯** at the right end to open the popover with the port and path fields and **Open in pane**. The toolbar, canvas taps, Japanese input, and Console drawer work as on desktop.

## Deployment support

Browser features are unavailable on the `kubernetes` workspace runtime (preview) and on `ecs` (Fargate). This includes the browser pane, Chromium attachments for agents, and headless Chromium. The `ecs-ec2`, `docker`, and `native` runtimes support these features. See [deployment targets](deploy-targets.md).

Chromium requires a sandbox. On Kubernetes, the Pod Security `restricted` level prevents the setuid `chrome-sandbox` helper from elevating privileges through NoNewPrivs. The default seccomp profile also blocks user namespaces. Fargate tasks cannot add `SYS_ADMIN`, and their default seccomp profile blocks the namespaces the setuid helper would create. Agent Fleet requires Chromium to run with its sandbox enabled.

When the workspace runtime lacks browser support, all members of the deployment see the following behavior, including while the workspace is stopped.

- **Open in pane** is disabled in **Preview**. The tooltip and the hint below the control explain why. Lightweight preview remains available.
- A port in the session list opens in a new tab through lightweight preview.
- A browser pane restored from a saved layout shows the reason and offers to open the same port and path in lightweight preview. A restored Chromium attachment pane shows only the reason, since it has no local port to open.
- Browser tools are absent from the agent's tool list. A call by name returns `browser_unavailable` with the same explanation.

## For agents working inside a workspace

The member operates the Console pane. Agents have no tool to open, control, or view it. Provide the exact port and path and direct the member to **Preview** → **Open in pane**.

Base visual verification reports on a page you have inspected directly. Operate a separate headless Chromium instance and identify how the UI was checked.

If `AF_BROWSER_UNAVAILABLE` is set, the workspace has neither a browser pane nor headless Chromium. Verify with tests and HTTP checks, direct the member to lightweight preview, and state that visual verification was unavailable. See [deployment support](#deployment-support).
