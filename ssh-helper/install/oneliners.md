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
slash. For this project's own releases the release workflow prints it (it is the
`ssh-helper-channel` release of the repository); a tenant that mirrors the files uses its own
(see ADR 0152, "Helper releases").

## macOS and Linux

```sh
curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL <CHANNEL_URL>/install.sh | sh
```

Download, read, run:

```sh
curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSLo install.sh <CHANNEL_URL>/install.sh
less install.sh
sh install.sh
```

## Windows (Windows PowerShell 5.1 and PowerShell 7)

```powershell
& ([scriptblock]::Create((curl.exe -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL <CHANNEL_URL>/install.ps1 | Out-String)))
```

To also put the install directory on your user `PATH`, add `-AddToPath`:

```powershell
& ([scriptblock]::Create((curl.exe -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL <CHANNEL_URL>/install.ps1 | Out-String))) -AddToPath
```

Download, read, run:

```powershell
curl.exe -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSLo install.ps1 <CHANNEL_URL>/install.ps1
Get-Content install.ps1
powershell -ExecutionPolicy Bypass -File .\install.ps1
```

If the command says the signature does not match, a release may be being published at that
moment (the channel's files are replaced one after another); run it again after a minute.

## Upgrade

The same command. An existing `af-ssh-helper` is replaced; `af-ssh-helper update` does the
same from the installed helper.

## A release candidate

The channel only carries stable releases. To install a candidate, point the installer at its
own release and say so (`<RELEASE_URL>` is `.../download/ssh-helper-v<version>`):

```sh
curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL <RELEASE_URL>/install.sh | AF_SSH_HELPER_CHANNEL=<RELEASE_URL> AF_SSH_HELPER_ALLOW_PRERELEASE=1 sh
```

## After the install

```
af-ssh-helper login <URL of your Agent Fleet>
```
