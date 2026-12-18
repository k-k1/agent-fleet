# af-ssh-helper

The OpenSSH `ProxyCommand` for Workspace SSH (ADR 0152, preview). It runs on the developer's
device and relays the SSH byte stream; it does not implement SSH.

This is a prototype: it does not sign in yet, and the Control Plane relay it will talk to does
not exist. `ws` reaches the Workspace Agent's endpoint directly on a test machine, and `tcp`
reaches a forwarded port of the reference host (`scripts/workspace-ssh-reference`).

```
go build -o af-ssh-helper .                                  # this machine
GOOS=windows GOARCH=amd64 go build -o af-ssh-helper.exe .    # Windows
```

```
Host my-workspace
  User dev
  ProxyCommand af-ssh-helper tcp 127.0.0.1:2222
```

## Install and releases

Members install a released build with one command (the exact lines, with the channel URL
filled in, are in `install/oneliners.md`):

```
( t=$(mktemp) && trap 'rm -f "$t"' EXIT && curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL -o "$t" <CHANNEL_URL>/install.sh && [ -s "$t" ] && sh "$t" )   # macOS, Linux
& { $s = (curl.exe -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL <CHANNEL_URL>/install.ps1 | Out-String); if ($LASTEXITCODE -ne 0 -or -not $s.Trim()) { throw 'could not download the installer' }; & ([scriptblock]::Create($s)) }   # Windows
```

The installers check the release manifest against a pinned ed25519 key (with `ssh-keygen -Y
verify`, so OpenSSH 8.1 or newer is needed), then the file's size and sha256, and install into
`~/.local/bin` (`%LOCALAPPDATA%\af-ssh-helper\bin` on Windows) without administrator rights.
Running the command again upgrades. `release/` is the tool that builds and signs a release
(a module of its own); `.github/workflows/ssh-helper-release.yml` runs it for a tag
`ssh-helper-v<semver>`. Where the files live, what is trusted and how a tenant mirrors them:
ADR 0152, "Helper releases and installers". Tests: `cd release && go test ./...` serves a signed
release over local https and runs both installers against it.
