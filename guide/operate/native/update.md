---
audience: "someone moving an Agent Fleet that runs from the native package to a new version"
source_of_truth: "`af update` in `deploy/native/af` and the update timer in the distribution repo's `install.sh` (authoritative if the guide differs)"
---

# Update the native package

English | [日本語](update.ja.md)

Stage a new version of the native package and apply it by restarting Agent Fleet. Updates preserve the data in `WS_DATA` and download a new workspace rootfs on the next start if required.

## Stage a new version

`af update` downloads the latest release or the version pinned by `AF_VERSION`. It verifies the SHA-256 checksum, stages the release alongside the current version, and updates the `~/.local/bin/af` symlink. The running Control Plane and its agent sessions continue until you restart.

```bash
af update --check   # report whether a newer release exists (no download)
af update           # download + verify + stage the latest (or AF_VERSION-pinned)
```

- Pass `--yes` to skip the download confirmation.
- `af update` requires the installer layout with its `~/.local/bin/af` symlink. For a manually extracted package, use [Replace it from a tar](#replace-it-from-a-tar).

### Automatic staging

The installer enables a **user timer** (`agent-fleet-update.timer`) that runs `af update` daily to stage releases. Applying a staged release requires a restart.

- The timer requires `systemctl` and access to the systemd user bus. On successful setup, the installer prints `auto-update: daily 'af update' timer enabled`.
- If the installer omits the message, run `af update` manually. For example, this applies when systemd is disabled in WSL. See [systemd troubleshooting](service.md#troubleshooting).
- Set `AF_NO_AUTOUPDATE=1` at install time to skip timer setup.

To disable the timer or check its next run, use the following commands.

```bash
systemctl --user disable --now agent-fleet-update.timer   # stop auto-staging
systemctl --user list-timers agent-fleet-update.timer     # when it next runs
```

## Switch to the staged version

Restart the main service from the Console or a shell to apply the staged version.

| Interface | Action |
|---|---|
| The Console | When a new version is staged, **Restart to apply** appears in **Agent Fleet updates** under **Settings → Toolchains**. The Console shows how many sessions are running and asks for confirmation before restarting. |
| A shell | `systemctl --user restart agent-fleet`. For a foreground process, press Ctrl-C and run `af start` again. |

![Agent Fleet updates. The running version is v0.43.0, Staged shows v0.44.0 with a "restart to apply" badge, and the Apply update row has the Restart to apply button](../../assets/native-update-en-light.webp)

> [!WARNING]
> Restarting stops the Control Plane and the workspaces it supervises, and running agent sessions are interrupted (under systemd the whole unit cgroup is stopped).
> Start the restart manually when the interruption is acceptable.

## Pin a version

Pin the daily timer with a systemd drop-in on `agent-fleet-update.service`, so the setting survives rerunning `install.sh`:

```bash
systemctl --user edit agent-fleet-update.service   # add the two lines below, then save
```

```ini
[Service]
Environment=AF_VERSION=x.y.z
```

Write the version without the leading `v` (`0.43.0`, not `v0.43.0`), and pin the version you are running now: pinning an older one makes the timer switch the `af` link back to it, which is a downgrade and is not supported. Check the result with `systemctl --user show agent-fleet-update.service -p Environment`. The drop-in is stored in `${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/agent-fleet-update.service.d/`.

`af update` uses the pinned version as its target and skips the update when the `af` link already points to that version.

> [!WARNING]
> Do not edit `agent-fleet-update.service` itself. Whenever it sets up auto-update, the installer rewrites that file and discards the change; the drop-in directory is never touched.

> [!NOTE]
> The pin applies to the daily timer only. `agent-fleet.service` runs whatever the `af` symlink points to, and rerunning `install.sh` without `AF_VERSION` points the link at the latest release. To stay on one version, also pass `AF_VERSION=x.y.z` when you rerun the installer and when you run `af update` from a shell.

## Replace it from a tar

For a manually extracted package, extract the new archive and run its `af` executable.

```bash
tar xzf agent-fleet-native-<v'>-linux-<arch>.tar.gz   # extract the new version
cd agent-fleet-native-<v'>-linux-<arch> && ./af start
```

- The new package uses the existing data in `WS_DATA`, which is stored outside the package.
- DB migrations run automatically at startup and only go forward. **Downgrades are not supported**. Back up `WS_DATA` as a tar archive before updating.
- Releases with the same rootfs version reuse the existing rootfs.
- Delete the old package directory when it is no longer needed.

## Update an offline host

Transfer the update files to the offline host.

| Option | Behavior |
|---|---|
| Use the variant with the rootfs bundled | The `-bundle` tar built with `--bundle-rootfs` contains the rootfs and starts without downloading it. |
| Pass a rootfs tar | With the regular variant, pass a rootfs tar fetched on another host with `./af start --rootfs <tar.zst>`. The same SHA-256 verification applies. |

- With either option, only the first automatic installation of the agent CLIs requires network access.
- For fully offline CLI use, build a Docker target from the repository’s Dockerfile with `BAKE_AGENT_CLIS=1`. The CLI licenses prohibit redistribution of images that bundle the CLIs.

## Related

- [Install the native package](install.md)
- [Run Agent Fleet as a systemd service](service.md)
- [Choose your toolchains](../../user/workspace/toolchains.md#update-agent-fleet)
