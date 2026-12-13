---
audience: "someone wiping the data of the native Agent Fleet, or removing it"
source_of_truth: "`af reset` in `deploy/native/af` (authoritative if the guide differs)"
---

# Reset or uninstall

English | [日本語](uninstall.ja.md)

Reset native workspace data or remove Agent Fleet from the host. The program and its data are stored separately and can be removed independently.

## Reset data

Stop the Control Plane before running `af reset`. The command exits with an error if the Control Plane is running.

| Command | Effect |
|---|---|
| `af reset` | Deletes the fixed user’s home and claude-config, including the Claude login. Preserves the database and rootfs. |
| `af reset --all` | Deletes all of `WS_DATA`, including the database, all homes, claude-config, and the extracted rootfs. |

```bash
./af reset          # dev user's data only (DB and rootfs are kept)
./af reset --all    # all of WS_DATA (full wipe incl. the extracted rootfs)
```

- The command prompts for confirmation before deleting data. Pass `--yes` to skip confirmation.
- For a manually extracted archive, run `./af reset` from the extracted directory. The installer places `af` at `~/.local/bin/af`, so you can run `af reset` from any directory.

## Uninstall

If you configured systemd user units, list their drop-ins before removing the unit files.

```bash
systemctl --user show -p DropInPaths agent-fleet.service agent-fleet-update.service
```

Use the reported paths to find the drop-ins you created for these units, including the [update pin](update.md#pin-a-version). A drop-in can be in a different directory from its unit file if `XDG_CONFIG_HOME` changed after installation.

If the command fails or omits a drop-in, check `systemd/user/agent-fleet.service.d/` and `systemd/user/agent-fleet-update.service.d/` under each configuration directory you used, including previous `XDG_CONFIG_HOME` locations. Keep shared drop-ins such as `systemd/user/service.d/*.conf` and files managed by your system administrator.

The service guide places `agent-fleet.service` in `~/.config/systemd/user/`. To remove the installer's update unit files, run the commands below with `XDG_CONFIG_HOME` set as it was when you ran `install.sh`.

```bash
# 1. If you set up the systemd user unit, stop and remove it first
systemctl --user disable --now agent-fleet 2>/dev/null
systemctl --user disable --now agent-fleet-update.timer 2>/dev/null   # auto-update timer
rm -f -- ~/.config/systemd/user/agent-fleet.service
U="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
rm -f -- "$U/agent-fleet-update.service" "$U/agent-fleet-update.timer"
```

Delete the unit-specific drop-in files you identified above, then reload the systemd user manager if it is reachable.

```bash
if systemctl --user show -p Version >/dev/null 2>&1; then
  systemctl --user daemon-reload
fi
```

```bash
# 2. Wipe all data (skip to keep it — data is separate from the program)
#    installed via install.sh:
af reset --all
#    extracted from a tar directly, in the extracted directory:
./af reset --all

# 3. Remove the program
#    installed via install.sh:
rm -f ~/.local/bin/af && rm -rf ~/.local/opt/agent-fleet
#    extracted from a tar directly: just delete the extracted directory
```

| Step | Notes |
|---|---|
| 1. Stop and remove the units | For a foreground process, stop `af start` with Ctrl-C. |
| 2. Wipe the data | Run `af reset --all` for an installer-managed package or `./af reset --all` from the extracted directory. Run this before removing the program, or use [Manual data removal](#manual-data-removal) afterward. Skip this step to retain the data. |
| 3. Remove the program | For a manually extracted archive, delete the extracted directory. |

### Manual data removal

If the `af` command has already been removed, delete the data directory manually. Restore write permission first to remove the write-protected Go module caches in workspace homes.

```bash
chmod -R u+w ~/.local/share/agent-fleet && rm -rf ~/.local/share/agent-fleet
```

If `WS_DATA` specifies a different path, use that path.

## Related

- [Install the native package](install.md)
- [Run Agent Fleet as a systemd service](service.md)
