---
audience: "someone whose Docker Compose deployment's workspaces can no longer reach the Control Plane"
source_of_truth: "how the Control Plane handles `AF_CP_INTERNAL_LISTEN` and `AF_CP_INTERNAL_URL` (`control-plane/main.go`, `workspace_listener.go`) and `deploy/compose/.env.example`"
---

# Restore workspace access to the Control Plane

English | [日本語](workspace-listener.ja.md)

Configure an internal Control Plane listener when workspaces cannot reach `PUBLIC_BASE_URL` but the Linux host can. This procedure applies to Docker Compose deployments that use rootful Docker.

The listener opens a second port for workspace traffic on the Docker bridge address. After the Control Plane is restarted and each workspace is stopped and started, the workspace Agent uses the internal listener for its Control Plane requests.

## Symptoms

The Agent contacts the Control Plane to fetch documentation, branch rules, the tenant MCP registry, AWS and Google Cloud profiles, memos, and schedules. Git operations can also go through the Control Plane.

By default, requests to `PUBLIC_BASE_URL` pass through Docker bridge NAT and the service that handles the public URL.

- If a tunnel daemon or reverse proxy stops accepting connections from Docker bridges, all of these requests fail at once.
- The Control Plane remains healthy and reachable from the host and browser.
- For example, if a tunnel daemon binds its `:443` socket to a single host interface, requests from containers can receive an immediate TCP reset.

## Configure the internal listener

1. Look up the docker0 gateway address (normally `172.17.0.1`).
2. Write the two variables into `.env`.
3. Bring the Control Plane up again with `docker compose up -d`. It reads both from `.env`.
4. Stop and start each workspace in the Console. The setting reaches a workspace at its next start.

```bash
# the docker0 gateway address (normally 172.17.0.1):
docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}'
# .env
AF_CP_INTERNAL_LISTEN=172.17.0.1:8098
AF_CP_INTERNAL_URL=http://host.docker.internal:8098
```

| Variable | Value |
|---|---|
| `AF_CP_INTERNAL_LISTEN` | Where the Control Plane opens the second port: the docker0 address and a port |
| `AF_CP_INTERNAL_URL` | The URL workspaces call the Control Plane at |

> [!WARNING]
> **Bind the docker0 address, never `0.0.0.0` or `:8098`.**
> The docker0 address is local to the host, so every per-user network reaches it (the packet is delivered to the host, not forwarded between bridges), while no LAN or tailnet interface carries it.
> A wildcard bind puts the listener on the LAN too; the Control Plane then logs a `WARNING` at start.

## Listener routes and headers

- The listener exposes Agent routes. Each route requires a bearer token scoped to the membership.
- Console, admin API, sign-in, and egress proxy routes return HTTP 404.
- The listener drops the identity header and all forwarding headers.
- Links for users, `af-curl`, and `af-shot` continue to use `PUBLIC_BASE_URL`.

## Host network configuration

| Item | Configuration |
|---|---|
| `host.docker.internal` | When `AF_CP_INTERNAL_URL` names it, the Control Plane starts each workspace with `--add-host host.docker.internal:host-gateway` (Docker Engine 20.10 or later). `host-gateway` is docker0's address; if the daemon sets `host-gateway-ip`, bind that address instead. Any other host in the URL is left to DNS. |
| The host firewall | If the INPUT policy drops (ufw's default), admit TCP to that address and port from the Docker networks |
| The egress proxy | With `AF_EGRESS_PROXY_ADDR` set, the host of `AF_CP_INTERNAL_URL` is added to the workspaces' `NO_PROXY`. It is on the built-in egress allowlist too. |
| Reach from the LAN | Linux accepts a packet for that address on any interface, so a LAN machine that deliberately routes the docker0 range through this host could reach it. A firewall that admits the port only from the Docker bridges closes that too. |

- The listener is disabled by default. Its address depends on the host’s Docker and firewall configuration. When the listener is unset, the Control Plane serves only its original port.
- The Control Plane exits if the bind address is unavailable at startup, for example if docker0 has not been created.

## Unsupported environments

| Environment | Limitation |
|---|---|
| Docker Desktop | `host-gateway` maps to the desktop machine, not to the engine where the Control Plane listens |
| Rootless Docker | Not supported. docker0 lives in RootlessKit's namespace, while from Docker Engine 29.5 `network_mode: host` is the real host's, where that address does not exist and the Control Plane fails to bind. |

The macOS overlay (`docker-compose.macos.yml`) enables the listener by default ([Run on an Apple Silicon Mac](macos.md)).

## Troubleshooting

| Symptom | Resolution |
|---|---|
| The Control Plane exits after you set it | Check that `AF_CP_INTERNAL_LISTEN` exists on the host. Verify docker0 is present and check whether `host-gateway-ip` uses a different address. |
| The log says `AF_CP_INTERNAL_URL is set without AF_CP_INTERNAL_LISTEN` | `AF_CP_INTERNAL_LISTEN` is missing. Workspaces are sent to an address this Control Plane does not serve. |
| It still does not reach after you set it | Stop and start the affected workspace. Check that the host firewall allows traffic to the port. |

## Related

- [Deploy with Docker Compose](install.md)
- [Find the cause from the symptom](../diagnose/checklist.md)
- [Control outbound traffic](../secure/egress.md)
