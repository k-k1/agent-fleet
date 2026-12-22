# The install one-liners

The single place where the commands that the guide (#6560) and the Console (#6546) show are
written down. Both substitute `<CHANNEL_URL>` and nothing else, so the two cannot drift.

The delivery host's https is what vouches for the first script you run: it carries the pinned
key, so the host (and its certificate) is the root of trust for a first install, and nothing in
the script can improve on that. Everything the script then downloads is checked against that
key, and the installers refuse every redirect to http for those downloads.

The first download is where the two platforms differ:

- **macOS and Linux:** `curl --proto '=https'` refuses a redirect to http by itself (shown by a
  test), so `--proto-redir '=https'` is not repeated. `-q` comes first so that a `.curlrc` of
  yours cannot change the options.
- **Windows:** PowerShell 7.4 and later refuse a redirect from https to http, but Windows
  PowerShell 5.1's `irm` follows one without a word. With the short command on 5.1, a redirect
  to http sent by the delivery host (or by a mirror you use) would hand the first script over
  plain http, which nothing in that script can then detect. Where that matters, use the
  "download, read, then run" form: its `curl.exe` refuses the redirect.

`<CHANNEL_URL>` is the https URL that serves `install.sh`, `install.ps1`, `manifest.json`,
`manifest.json.sig` and `manifest.json.sshsig` of the current release, without a trailing
slash. For this project's own releases it is
`https://github.com/k-k1/agent-fleet-dist/releases/download/ssh-helper-channel`, the
`ssh-helper-channel` release of the public distribution repository (the release workflow prints
it); a tenant that mirrors the files uses its own (see ADR 0152, "Helper releases").

## macOS and Linux

```sh
curl -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL <CHANNEL_URL>/install.sh | sh
```

Piping into `sh` is safe because `install.sh` does nothing until the very end: the whole
installer is one function, and the only call to it is the last line, a brace group that `sh`
must read through its closing brace before it runs anything. A transfer that stops anywhere
earlier, even right after the word `main`, leaves `sh` with a syntax error, so nothing is
downloaded, written or run. A failed download (a 404, a refused redirect, a dropped connection)
leaves `sh` with nothing to run; `curl` prints the error, but the pipeline's own exit status is
`sh`'s, so read the message rather than `$?`.

`--retry 3 --retry-delay 2` makes `curl` try again after an HTTP 408, 429, 500, 502, 503 or 504 (not every 5xx, and the list differs a little between curl versions; the installer's own loop below retries all of them), and after a
DNS or connect timeout. It does not retry a connection that was reset; run the command again (it
is safe to run as often as you like), or use the download-first form below. **Do not add
`--max-time`, `--retry-all-errors` or other options that can end a transfer halfway to this
piped command.** `curl` cannot take back what it already wrote into the pipe: measured with curl
8.14, a transfer that timed out halfway and was retried sent the first part twice (243 lines
where the script has 200), with plain `--retry` as well as with `--retry-all-errors`, so `sh`
would read a duplicated start. With the options as written, every retry happens before the first
byte of the script. `--retry-all-errors` also needs curl 7.71 (June 2020), which the curl of Red
Hat Enterprise Linux 8 and its relatives does not have, and an unknown option fails the whole
command. The installer itself downloads into files, where a retry starts over, and retries those
(see below).

Download, read, then run after confirming (one command: a failed or empty download stops it
before anything is shown or run, and the temporary directory is removed either way):

```sh
( d=$(mktemp -d) && trap 'rm -rf "$d"' EXIT && curl -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL -o "$d/install.sh" <CHANNEL_URL>/install.sh && [ -s "$d/install.sh" ] && ${PAGER:-less} "$d/install.sh" && printf 'Run it? [y/N] ' && read -r a && [ "$a" = y ] && sh "$d/install.sh" )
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
`[Net.ServicePointManager]::SecurityProtocol = 'Tls12'` first.) On Windows PowerShell 5.1 a
redirect to http is followed; see the top of this page.

An option cannot be passed through `iex`. To also put the install directory on your user
`PATH`, run the script as a script block, which takes the parameter and leaves nothing set:

```powershell
& ([scriptblock]::Create((irm <CHANNEL_URL>/install.ps1))) -AddToPath
```

Or set `AF_SSH_HELPER_ADD_TO_PATH` to `1` in the window yourself before the short command
(`$env:AF_SSH_HELPER_ADD_TO_PATH = '1'`). It stays set in that window, and it is read on every
later run, until you remove it with `Remove-Item Env:AF_SSH_HELPER_ADD_TO_PATH`.

Download, read, then run after confirming (a failed or empty download stops it before
anything is shown or run, and the temporary file is removed either way):

```powershell
& { $f = Join-Path ([IO.Path]::GetTempPath()) ('install-' + [guid]::NewGuid() + '.ps1'); try { curl.exe -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL -o $f <CHANNEL_URL>/install.ps1; if ($LASTEXITCODE -ne 0 -or -not (Test-Path $f) -or (Get-Item $f).Length -eq 0) { throw 'could not download the installer' }; Get-Content $f; if ((Read-Host 'Run it? [y/N]') -eq 'y') { & ([scriptblock]::Create((Get-Content $f -Raw))) } } finally { Remove-Item $f -Force -ErrorAction SilentlyContinue } }
```

(`curl.exe` ships with Windows 10 1803 and later. Unlike Windows PowerShell 5.1's own `irm`, it
refuses a redirect to http.)

## Downloads inside the installer

Both installers download the manifest, its signature and the binary themselves. Each download
is tried up to four times, waiting 2, 4 and 6 seconds, when the connection breaks, stalls or is
cut halfway, or the server answers 408, 429 or a 5xx. One attempt may take 300 seconds in all
(the headers, every redirect and the whole body), so a server that stops sending cannot hold the
install forever. A 404, a refused redirect to http, a certificate that is not trusted and every
failed check (signature, size, sha256) are final and never retried. A failed run says how many
attempts were made and names the URL it asked for, not where a redirect led.
`AF_SSH_HELPER_RETRY_DELAY` changes the first wait and `AF_SSH_HELPER_DOWNLOAD_TIMEOUT` the time
limit of an attempt (both in seconds, plain decimal numbers of at most 3 and 4 digits, a leading
zero is ignored: `08` is 8; anything else is ignored).

If the command says the signature does not match, a release may be being published at that
moment (the channel's files are replaced one after another); run it again after a minute.

## Upgrade

The same command. An existing `af-ssh-helper` is replaced; `af-ssh-helper update` does the
same from the installed helper.

## A release candidate

The channel only carries stable releases. To install a candidate, point the installer at its
own release and say so (`<RELEASE_URL>` is `.../download/ssh-helper-v<version>`):

```sh
( t=$(mktemp) && trap 'rm -f "$t"' EXIT && curl -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL -o "$t" <RELEASE_URL>/install.sh && [ -s "$t" ] && AF_SSH_HELPER_CHANNEL=<RELEASE_URL> AF_SSH_HELPER_ALLOW_PRERELEASE=1 sh "$t" )
```

## After the install

```
af-ssh-helper login <URL of your Agent Fleet>
```

That is the form once `af-ssh-helper` is on your `PATH`. The installers do not change `PATH`
unless asked, so when the install directory is not on it, or another `af-ssh-helper` comes first
on it, the command under their "Next:" line names the helper by its full path. The Console cannot see your `PATH`, so it always names the helper by its path in
the default install directory (with a different `AF_SSH_HELPER_DIR`, the command the installer
prints under "Next:" is the one to follow), and it writes the address of the Console, `<ORIGIN>`, in single
quotes. The Console's sign-in boxes are these two commands, and `sshInstall.test.ts` fails when
they differ.

### macOS and Linux

```sh
"$HOME/.local/bin/af-ssh-helper" login '<ORIGIN>'
```

### Windows (Windows PowerShell 5.1 and PowerShell 7)

```powershell
& "$env:LOCALAPPDATA\af-ssh-helper\bin\af-ssh-helper.exe" login '<ORIGIN>'
```

## When you belong to several tenants

With two or more memberships the Console adds the active tenant's slug, `<TENANT>`, in single
quotes, so the sign-in is for the tenant you are looking at. The helper keeps one device per tenant
of an address; signing in to another tenant is the same command with its slug. `--tenant` needs a
helper release that has it, so the Console shows this form next to the install command above.

```sh
"$HOME/.local/bin/af-ssh-helper" login '<ORIGIN>' --tenant '<TENANT>'
```

```powershell
& "$env:LOCALAPPDATA\af-ssh-helper\bin\af-ssh-helper.exe" login '<ORIGIN>' --tenant '<TENANT>'
```
