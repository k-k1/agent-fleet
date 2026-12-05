---
audience: "Whoever installs a deployment on a host that cannot reach the outside network"
source_of_truth: "`deploy/compose/release.sh`, `load-images.sh` and `control-plane drawio-preseed` (where they disagree, the scripts and the code win)"
---

# Install on a restricted network

English | [日本語](air-gapped.ja.md)

Install Agent Fleet on a host without direct internet access by preparing the images, TLS certificates, agent CLIs, and diagram icons in advance.

## Prerequisites

> [!IMPORTANT]
> This procedure applies to restricted internal networks. The deployment can start, but agents require access to their model endpoints. Fully disconnected networks are outside its scope.

## Prepare the container images

Images are distributed through GHCR, and releases carry no image tarball. On a host that cannot reach a registry, choose one:

| Method | Requirements and behavior |
|---|---|
| Internal registry mirror | Mirror `ghcr.io/k-k1/agent-fleet/*` and point `REGISTRY` at the mirror. This keeps `docker compose pull` available without external registry access and reduces maintenance. |
| Archive import | Use this method when there is no internal registry. Each upgrade requires a build, copy, and import. |

For an archive import, export the images on a machine with network access.

```bash
VERSION=<version> deploy/compose/release.sh --save
#   -> deploy/compose/dist/agent-fleet-images-<version>.tar.gz  (docker save, gzip)
```

Copy the archive and release bundle to the target host. Import the archive and start the deployment on that host.

```bash
deploy/compose/load-images.sh agent-fleet-images-<version>.tar.gz
docker compose up -d
```

Imported images are named `agent-fleet/{control-plane,workspace}:<version>` (override with `REGISTRY=`). Set `REGISTRY=agent-fleet` in the target's `.env` to match.

## Configure TLS

Let's Encrypt is out of reach from a closed network. Switch to `tls internal` (self-signed) as described in [Choose the tenant and provisioning model](../install-decisions.md#whether-to-use-tls-internal), or use a certificate from your internal CA.

## Bake in the agent CLIs

The default workspace image is the lean variant. It installs the agent CLIs when the container starts, using the versions pinned in the image’s `versions.json`. The installation fails without access to the external network.

1. Build an image with the CLIs baked in (`BAKE_AGENT_CLIS=1`).
2. Pass `CLAUDE_INSTALL=0` through `WS_ENV` so Claude is not fetched at start.

## Prepopulate the diagram icon cache

The bundled drawio viewer renders `.drawio` diagrams offline, but vendor icons (AWS, GCP, Azure, Kubernetes, rack equipment and so on) are not bundled.
The Control Plane fetches and caches icons when they are first used. If the fetch fails, the viewer renders only shapes, colors, and labels. It displays no warning.

Populate the cache in advance to display icons offline.

1. On a machine with network access, clone the drawio repository once (`v31.1.8`).
2. Copy `drawio/src/main/webapp/stencils` to the target environment.
3. On the Control Plane's host, run `control-plane drawio-preseed --from <directory>`.

```sh
control-plane drawio-preseed --from /path/to/stencils        # default bundle: 49 sets, 17.0 MB
control-plane drawio-preseed --from /path/to/stencils --all  # everything: 203 sets, 40.8 MB
```

- The default bundle covers cloud and infrastructure diagrams and general drawing. `--list` shows beforehand what is in it and what is not.
- Each file is checked against the bundled manifest's SHA-256 before it is stored, so the contents are guaranteed even when the transport is not trusted.
- The cache is content-addressed with no index file. Archive the populated cache directory as a tar file to reuse it on another host.

## Related

- [Upgrade](upgrade.md)
- [Update the native package](../native/update.md#carry-it-in-by-hand): bring the native package onto a host that cannot reach the internet
- [Install Agent Fleet](../install.md)
