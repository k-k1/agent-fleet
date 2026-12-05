---
audience: "someone who wants the native Agent Fleet to keep running after the terminal closes"
source_of_truth: "`deploy/native/af` and the distribution repo's `install.sh` (authoritative if the guide differs)"
---

# Run Agent Fleet as a systemd service

English | [日本語](service.ja.md)

Configure `af start` as a systemd user service. The service restarts on failure and starts at each login. WSL2 enables systemd by default.

## 1. Create the user service unit

Create `~/.config/systemd/user/agent-fleet.service`:

```ini
[Unit]
Description=Agent Fleet (native)

[Service]
ExecStart=%h/.local/bin/af start
Restart=on-failure
# Lets the Console's "restart to apply" button (auto-update, below) find this
# unit; %N expands to the unit name (agent-fleet).
Environment=AF_SYSTEMD_UNIT=%N

[Install]
WantedBy=default.target
```

- `%h` is your home directory. The example uses the installer’s `~/.local/bin/af` symlink.
- If you extracted the archive manually, set `ExecStart` to the extracted executable, for example `ExecStart=%h/agent-fleet-native-<v>-linux-<arch>/af start`. Use `readlink -f "$(command -v af)"` to resolve its path.
- `AF_SYSTEMD_UNIT` lets the Console's "**Restart to apply**" find this unit ([Update the native package](update.md#switch-to-the-staged-version)).
- Environment variables for read-aloud, images or borrowed engines go into `[Service]` as `Environment=` entries, for example `Environment=AF_VOICEVOX_URL=...`.

## 2. Enable and start the service

Stop the foreground `af start` first if it is still running. Otherwise the service fails to bind port 8099.

```bash
systemctl --user daemon-reload && systemctl --user enable --now agent-fleet
systemctl --user status agent-fleet          # expect: Active: active (running)
```

## 3. Keep the service running after logout

Enable linger to keep the service running after the WSL session closes.

```bash
loginctl enable-linger "$USER"
```

## Read the logs

```bash
journalctl --user -u agent-fleet -f
```

## Troubleshooting

| Symptom | Resolution |
|---|---|
| `systemctl --user` reports `Failed to connect to bus` | User systemd is not running. On WSL2, set `systemd=true` under `[boot]` in `/etc/wsl.conf`, then `wsl.exe --shutdown` and reopen WSL. |
| The service fails right after it starts | Check whether a foreground `af start` is using port 8099. |
| The `ExecStart` command is not found | If you extracted the tar by hand, use the path printed by `readlink -f "$(command -v af)"`. |

## Related

- [Install the native package](install.md)
- [Update the native package](update.md)
- [Reset or uninstall](uninstall.md)
