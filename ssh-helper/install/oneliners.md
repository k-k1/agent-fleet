# The install one-liners

The single place where the commands that the guide (#6560) and the Console (#6546) show are
written down. Both substitute `<CHANNEL_URL>` and nothing else, so the two cannot drift.

`<CHANNEL_URL>` is the https URL that serves `install.sh`, `install.ps1`, `manifest.json`,
`manifest.json.sig` and `manifest.json.sshsig` of the current release, without a trailing
slash. For this project's own releases the release workflow prints it (it is the
`ssh-helper-channel` release of the repository); a tenant that mirrors the files uses its own
(see ADR 0152, "Helper releases").

## macOS and Linux

```sh
curl -fsSL <CHANNEL_URL>/install.sh | sh
```

Download, read, run:

```sh
curl -fsSLo install.sh <CHANNEL_URL>/install.sh
less install.sh
sh install.sh
```

## Windows (Windows PowerShell 5.1 and PowerShell 7)

```powershell
& ([scriptblock]::Create((Invoke-RestMethod -UseBasicParsing <CHANNEL_URL>/install.ps1)))
```

To also put the install directory on your user `PATH`, add `-AddToPath`:

```powershell
& ([scriptblock]::Create((Invoke-RestMethod -UseBasicParsing <CHANNEL_URL>/install.ps1))) -AddToPath
```

Download, read, run:

```powershell
Invoke-WebRequest -UseBasicParsing <CHANNEL_URL>/install.ps1 -OutFile install.ps1
Get-Content install.ps1
powershell -ExecutionPolicy Bypass -File .\install.ps1
```

## Upgrade

The same command. An existing `af-ssh-helper` is replaced; `af-ssh-helper update` does the
same from the installed helper.

## After the install

```
af-ssh-helper login <URL of your Agent Fleet>
```
