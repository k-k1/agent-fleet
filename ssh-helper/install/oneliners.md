# The install one-liners

The single place where the commands that the guide (#6560) and the Console (#6546) show are
written down. Both substitute `<CHANNEL_URL>` and nothing else, so the two cannot drift.

Every command fetches over https only, redirects included (`curl --proto-redir`; `curl.exe`
on Windows, which ships with Windows 10 1803 and later, because Windows PowerShell 5.1's own
download commands follow a redirect to http without a word). The delivery host's https is
what vouches for the first script you run: it carries the pinned key, so the host (and its
certificate) is the root of trust for a first install, and nothing in the script can improve
on that. Everything it then downloads is checked against that key.

`<CHANNEL_URL>` is the https URL that serves `install.sh`, `install.ps1`, `manifest.json`,
`manifest.json.sig` and `manifest.json.sshsig` of the current release, without a trailing
slash. For this project's own releases it is
`https://github.com/k-k1/agent-fleet-dist/releases/download/ssh-helper-channel`, the
`ssh-helper-channel` release of the public distribution repository (the release workflow prints
it); a tenant that mirrors the files uses its own (see ADR 0152, "Helper releases").

## macOS and Linux

```sh
( t=$(mktemp) && trap 'rm -f "$t"' EXIT && curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL -o "$t" <CHANNEL_URL>/install.sh && [ -s "$t" ] && sh "$t" )
```

Download, read, then run after confirming (one command: a failed or empty download stops it
before anything is shown or run, and the temporary directory is removed either way):

```sh
( d=$(mktemp -d) && trap 'rm -rf "$d"' EXIT && curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL -o "$d/install.sh" <CHANNEL_URL>/install.sh && [ -s "$d/install.sh" ] && ${PAGER:-less} "$d/install.sh" && printf 'Run it? [y/N] ' && read -r a && [ "$a" = y ] && sh "$d/install.sh" )
```

## Windows (Windows PowerShell 5.1 and PowerShell 7)

```powershell
& { $s = (curl.exe -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL <CHANNEL_URL>/install.ps1 | Out-String); if ($LASTEXITCODE -ne 0 -or -not $s.Trim()) { throw 'could not download the installer' }; & ([scriptblock]::Create($s)) }
```

To also put the install directory on your user `PATH`, add `-AddToPath`:

```powershell
& { param([switch]$AddToPath) $s = (curl.exe -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL <CHANNEL_URL>/install.ps1 | Out-String); if ($LASTEXITCODE -ne 0 -or -not $s.Trim()) { throw 'could not download the installer' }; & ([scriptblock]::Create($s)) -AddToPath:$AddToPath } -AddToPath
```

Download, read, then run after confirming (a failed or empty download stops it before
anything is shown or run, and the temporary file is removed either way):

```powershell
& { $f = Join-Path ([IO.Path]::GetTempPath()) ('install-' + [guid]::NewGuid() + '.ps1'); try { curl.exe -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL -o $f <CHANNEL_URL>/install.ps1; if ($LASTEXITCODE -ne 0 -or -not (Test-Path $f) -or (Get-Item $f).Length -eq 0) { throw 'could not download the installer' }; Get-Content $f; if ((Read-Host 'Run it? [y/N]') -eq 'y') { & ([scriptblock]::Create((Get-Content $f -Raw))) } } finally { Remove-Item $f -Force -ErrorAction SilentlyContinue } }
```

Each of the first commands downloads the whole installer first and runs it only when `curl` succeeded and
returned something: a 404, a refused redirect or a dropped connection stops it (piping `curl`
into `sh` would run what had arrived, and report the success of `sh`).

If the command says the signature does not match, a release may be being published at that
moment (the channel's files are replaced one after another); run it again after a minute.

## Upgrade

The same command. An existing `af-ssh-helper` is replaced; `af-ssh-helper update` does the
same from the installed helper.

## A release candidate

The channel only carries stable releases. To install a candidate, point the installer at its
own release and say so (`<RELEASE_URL>` is `.../download/ssh-helper-v<version>`):

```sh
( t=$(mktemp) && trap 'rm -f "$t"' EXIT && curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL -o "$t" <RELEASE_URL>/install.sh && [ -s "$t" ] && AF_SSH_HELPER_CHANNEL=<RELEASE_URL> AF_SSH_HELPER_ALLOW_PRERELEASE=1 sh "$t" )
```

## After the install

```
af-ssh-helper login <URL of your Agent Fleet>
```
