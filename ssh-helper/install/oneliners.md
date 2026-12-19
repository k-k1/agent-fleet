# The install one-liners

The single place where the commands that the guide (#6560) and the Console (#6546) show are
written down. Both substitute `<CHANNEL_URL>` and nothing else, so the two cannot drift.

Every command fetches over https only (`curl --proto '=https' --tlsv1.2`; PowerShell's `irm`
on Windows). The delivery host's https is what vouches for the first script you run: it carries
the pinned key, so the host (and its certificate) is the root of trust for a first install, and
nothing in the script can improve on that. Everything the script then downloads is checked
against that key.

`--proto-redir '=https'` is not used on the first download. A redirect can only come from the
host that already vouches for the script, so refusing one adds nothing that the host's https
does not already give; the installer itself still refuses every redirect to http for what it
downloads next.

`<CHANNEL_URL>` is the https URL that serves `install.sh`, `install.ps1`, `manifest.json`,
`manifest.json.sig` and `manifest.json.sshsig` of the current release, without a trailing
slash. For this project's own releases it is
`https://github.com/k-k1/agent-fleet-dist/releases/download/ssh-helper-channel`, the
`ssh-helper-channel` release of the public distribution repository (the release workflow prints
it); a tenant that mirrors the files uses its own (see ADR 0152, "Helper releases").

## macOS and Linux

```sh
curl --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL <CHANNEL_URL>/install.sh | sh
```

Piping into `sh` is safe because `install.sh` does nothing until its last line: the whole
installer is one function, and the only call to it is the final line. A transfer that stops
anywhere earlier leaves `sh` with half a definition, which it refuses, so nothing is downloaded,
written or run. A failed download (a 404, a refused redirect, a dropped connection) leaves `sh`
with nothing to run; `curl` prints the error, but the pipeline's own exit status is `sh`'s, so
read the message rather than `$?`.

`--retry 3 --retry-delay 2` makes `curl` try again after a timeout or an HTTP 408, 429 or 5xx.
It does not retry a connection that was reset; run the command again (it is safe to run as often
as you like), or use the download-first form below. `--retry-all-errors` is left out on purpose:
it needs curl 7.71 (June 2020), which the curl of Red Hat Enterprise Linux 8 and its relatives
does not have, and an unknown option fails the whole command. Worse, into a pipe it is not
safe: measured with curl 8.14, a transfer that broke halfway and was retried sent the first part
twice (243 lines where the script has 200), so `sh` would read a duplicated start. The installer
itself downloads into files and retries those (see below).

Download, read, then run after confirming (one command: a failed or empty download stops it
before anything is shown or run, and the temporary directory is removed either way):

```sh
( d=$(mktemp -d) && trap 'rm -rf "$d"' EXIT && curl --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL -o "$d/install.sh" <CHANNEL_URL>/install.sh && [ -s "$d/install.sh" ] && ${PAGER:-less} "$d/install.sh" && printf 'Run it? [y/N] ' && read -r a && [ "$a" = y ] && sh "$d/install.sh" )
```

## Windows (Windows PowerShell 5.1 and PowerShell 7)

```powershell
irm <CHANNEL_URL>/install.ps1 | iex
```

`iex` runs the script in your own PowerShell session, so `install.ps1` is written for that: it
never calls `exit` (that would close your window), keeps all its variables, functions,
preferences and strict mode inside one script block, and puts back what is not scoped (the TLS
setting and `$LASTEXITCODE`). A failure is an error message and your prompt comes back. A
download that fails or is cut short leaves `iex` with nothing, or with an incomplete script
that it refuses to parse; either way nothing is installed. If the command fails to connect,
run it again: it is safe to repeat. (On a Windows 10 that has never been updated, Windows
PowerShell may offer only old TLS versions; run
`[Net.ServicePointManager]::SecurityProtocol = 'Tls12'` first.)

An option cannot be passed through `iex`. To also put the install directory on your user
`PATH`, set the environment variable for the one command:

```powershell
$env:AF_SSH_HELPER_ADD_TO_PATH = '1'; irm <CHANNEL_URL>/install.ps1 | iex; Remove-Item Env:AF_SSH_HELPER_ADD_TO_PATH
```

or run the script as a script block, which takes the parameter:

```powershell
& ([scriptblock]::Create((irm <CHANNEL_URL>/install.ps1))) -AddToPath
```

Download, read, then run after confirming (a failed or empty download stops it before
anything is shown or run, and the temporary file is removed either way):

```powershell
& { $f = Join-Path ([IO.Path]::GetTempPath()) ('install-' + [guid]::NewGuid() + '.ps1'); try { curl.exe -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL -o $f <CHANNEL_URL>/install.ps1; if ($LASTEXITCODE -ne 0 -or -not (Test-Path $f) -or (Get-Item $f).Length -eq 0) { throw 'could not download the installer' }; Get-Content $f; if ((Read-Host 'Run it? [y/N]') -eq 'y') { & ([scriptblock]::Create((Get-Content $f -Raw))) } } finally { Remove-Item $f -Force -ErrorAction SilentlyContinue } }
```

(`curl.exe` ships with Windows 10 1803 and later. Windows PowerShell 5.1's own `irm` follows a
redirect to http without a word; as above, only the delivery host can send one.)

## Downloads inside the installer

Both installers download the manifest, its signature and the binary themselves. Each download
is tried up to four times, waiting 2, 4 and 6 seconds, when the connection breaks or times out
or the server answers 408, 429 or a 5xx. A 404, a refused redirect to http, a certificate that
is not trusted and every failed check (signature, size, sha256) are final and never retried.
A failed run says how many attempts were made and names the URL it asked for, not where a
redirect led. `AF_SSH_HELPER_RETRY_DELAY` changes the first wait (in seconds).

If the command says the signature does not match, a release may be being published at that
moment (the channel's files are replaced one after another); run it again after a minute.

## Upgrade

The same command. An existing `af-ssh-helper` is replaced; `af-ssh-helper update` does the
same from the installed helper.

## A release candidate

The channel only carries stable releases. To install a candidate, point the installer at its
own release and say so (`<RELEASE_URL>` is `.../download/ssh-helper-v<version>`):

```sh
( t=$(mktemp) && trap 'rm -f "$t"' EXIT && curl --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL -o "$t" <RELEASE_URL>/install.sh && [ -s "$t" ] && AF_SSH_HELPER_CHANNEL=<RELEASE_URL> AF_SSH_HELPER_ALLOW_PRERELEASE=1 sh "$t" )
```

## After the install

```
af-ssh-helper login <URL of your Agent Fleet>
```
