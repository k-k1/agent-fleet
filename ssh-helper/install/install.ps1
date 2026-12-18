<#
.SYNOPSIS
Installs af-ssh-helper for the current user (Windows PowerShell 5.1 and PowerShell 7). No administrator rights.

.DESCRIPTION
In order: downloads the release manifest and its signature from the channel, checks the
signature against the release key pinned below with ssh-keygen (the OpenSSH client that
Windows ships and that the helper needs anyway), picks the windows build for this CPU,
checks its size and sha256 from the manifest, and installs it into
$env:LOCALAPPDATA\af-ssh-helper\bin. Nothing else is written. Running it again upgrades.

The user PATH is changed only with -AddToPath (or AF_SSH_HELPER_ADD_TO_PATH=1); otherwise
the command to do it is printed.

Optional environment: AF_SSH_HELPER_DIR (install directory), AF_SSH_HELPER_CHANNEL (https URL
holding manifest.json and manifest.json.sshsig, for a mirror with the same signing key),
AF_SSH_HELPER_FILES (https URL to fetch the binary from instead of the manifest's url).

.PARAMETER AddToPath
Add the install directory to the user PATH.
#>
[CmdletBinding()]
param([switch]$AddToPath)

Set-StrictMode -Version 2.0

# Filled in when the release is published. The key is the only thing this script trusts.
$Key = '@@AF_SSH_HELPER_PUBKEY@@'
$DefaultChannel = '@@AF_SSH_HELPER_CHANNEL@@'

function Write-Step([string]$Message) { Write-Output $Message }
function Exit-Install([string]$Message) { throw "af-ssh-helper install: $Message" }

function Invoke-Download([string]$Url, [string]$OutFile) {
    try { Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $OutFile }
    catch { Exit-Install "could not download ${Url}: $($_.Exception.Message)" }
}

function Install-AfSshHelper([switch]$AddToPath) {
    $channel = if ($env:AF_SSH_HELPER_CHANNEL) { $env:AF_SSH_HELPER_CHANNEL } else { $DefaultChannel }
    $files = $env:AF_SSH_HELPER_FILES
    $dir = if ($env:AF_SSH_HELPER_DIR) { $env:AF_SSH_HELPER_DIR } else { Join-Path $env:LOCALAPPDATA 'af-ssh-helper\bin' }

    if ("$Key$channel" -like '*@@*') { Exit-Install 'this copy has no release key or channel filled in; use the installer published with a release' }
    foreach ($u in @($channel, $files)) {
        if ($u -and $u -notlike 'https://*') { Exit-Install "refusing a URL that is not https: $u" }
    }
    $channel = $channel.TrimEnd('/')

    # Windows PowerShell 5.1 offers TLS 1.0 by default, which GitHub and most mirrors refuse.
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    # The OS's own answer where there is one (a 32-bit or emulated PowerShell is told otherwise by
    # PROCESSOR_ARCHITECTURE); Windows PowerShell on an older .NET Framework only has the variable.
    $cpu = $null
    try { $cpu = [string][Runtime.InteropServices.RuntimeInformation]::OSArchitecture } catch { $cpu = $null }
    if (-not $cpu) { $cpu = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE } }
    if ($cpu -in 'X64', 'AMD64') { $arch = 'amd64' }
    elseif ($cpu -in 'Arm64', 'ARM64') { $arch = 'arm64' }
    else { Exit-Install "unsupported CPU '$cpu'" }
    $sshKeygen = Get-Command ssh-keygen -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $sshKeygen) { Exit-Install 'needs ssh-keygen (Settings > Apps > Optional features > OpenSSH Client) to check the signature; not installing without it' }

    Write-Step "af-ssh-helper: installing for windows/$arch into $dir"
    Write-Step "  channel: $channel"

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('af-ssh-helper.' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        $manifest = Join-Path $tmp 'manifest.json'
        $sig = Join-Path $tmp 'manifest.json.sshsig'
        Write-Step '  downloading the manifest and its signature'
        Invoke-Download "$channel/manifest.json" $manifest
        Invoke-Download "$channel/manifest.json.sshsig" $sig

        Write-Step '  checking the signature'
        $allowed = Join-Path $tmp 'allowed'
        [IO.File]::WriteAllText($allowed, "af-ssh-helper-release namespaces=`"af-ssh-helper-release@v1`" ssh-ed25519 $Key`n")
        # The manifest is written to ssh-keygen's stdin as bytes: any text encoding step would change
        # what was signed.
        $psi = New-Object System.Diagnostics.ProcessStartInfo
        $psi.FileName = $sshKeygen.Source
        $psi.Arguments = "-Y verify -f `"$allowed`" -I af-ssh-helper-release -n af-ssh-helper-release@v1 -s `"$sig`""
        $psi.UseShellExecute = $false
        $psi.CreateNoWindow = $true
        $psi.RedirectStandardInput = $true
        $psi.RedirectStandardOutput = $true
        $psi.RedirectStandardError = $true
        $p = [System.Diagnostics.Process]::Start($psi)
        $bytes = [IO.File]::ReadAllBytes($manifest)
        # Close the raw stream, not StandardInput: on .NET Framework closing the writer first emits a
        # byte order mark when the console encoding is UTF-8, after the manifest.
        $stdin = $p.StandardInput.BaseStream
        $stdin.Write($bytes, 0, $bytes.Length)
        $stdin.Flush()
        $stdin.Close()
        $why = $p.StandardError.ReadToEnd() + $p.StandardOutput.ReadToEnd()
        $p.WaitForExit()
        if ($p.ExitCode -ne 0) { Exit-Install "the manifest is not signed by the release key (or ssh-keygen is older than 8.1); nothing was installed. ssh-keygen said: $($why.Trim())" }

        # Signed, so now it may be read.
        $m = [IO.File]::ReadAllText($manifest) | ConvertFrom-Json
        $f = @($m.files | Where-Object { $_.os -eq 'windows' -and $_.arch -eq $arch }) | Select-Object -First 1
        if (-not $f) { Exit-Install "the release has no build for windows/$arch" }
        if ($f.name -notmatch '^af-ssh-helper_[A-Za-z0-9._-]+$') { Exit-Install "unexpected file name in the manifest: $($f.name)" }
        $url = if ($files) { $files.TrimEnd('/') + '/' + $f.name } else { $f.url }
        if ($url -notlike 'https://*') { Exit-Install "refusing a download URL that is not https: $url" }

        Write-Step "  downloading $($f.name) (version $($m.version))"
        $bin = Join-Path $tmp $f.name
        Invoke-Download $url $bin
        if ((Get-Item $bin).Length -ne [int64]$f.size) { Exit-Install "$($f.name) has the wrong size; nothing was installed" }
        if ((Get-FileHash -Algorithm SHA256 $bin).Hash.ToLowerInvariant() -ne $f.sha256) { Exit-Install "$($f.name) does not match the signed checksum; nothing was installed" }

        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        $target = Join-Path $dir 'af-ssh-helper.exe'
        # A running exe cannot be overwritten but can be renamed; the helper removes the .old
        # file on its next start, and so does the next run of this script.
        if (Test-Path $target) {
            Remove-Item "$target.old" -Force -ErrorAction SilentlyContinue
            Move-Item $target "$target.old" -Force
        }
        Copy-Item $bin "$target.new" -Force
        Move-Item "$target.new" $target -Force
        Remove-Item "$target.old" -Force -ErrorAction SilentlyContinue
        Write-Step "  installed $target"
    }
    finally {
        Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $onPath = @($userPath -split ';' | Where-Object { $_ }) -contains $dir.TrimEnd('\')
    if (-not $onPath) {
        if ($AddToPath -or $env:AF_SSH_HELPER_ADD_TO_PATH -eq '1') {
            [Environment]::SetEnvironmentVariable('Path', (($userPath, $dir | Where-Object { $_ }) -join ';'), 'User')
            Write-Step "  added $dir to your user PATH; open a new terminal to pick it up"
        }
        else {
            Write-Step ''
            Write-Step "$dir is not on your PATH. To add it for your user:"
            Write-Step "  [Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path','User') + ';$dir', 'User')"
            Write-Step '  (or run this installer again with -AddToPath)'
        }
    }
    Write-Step ''
    Write-Step 'Next: af-ssh-helper login <URL of your Agent Fleet>'
}

$savedEap = $ErrorActionPreference
$savedProgress = $ProgressPreference
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue' # 5.1 draws the progress bar slowly enough to dominate a download
try { Install-AfSshHelper -AddToPath:$AddToPath }
finally {
    $ErrorActionPreference = $savedEap
    $ProgressPreference = $savedProgress
}
