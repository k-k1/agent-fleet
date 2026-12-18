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
AF_SSH_HELPER_FILES (https URL to fetch the binary from instead of the manifest's url),
AF_SSH_HELPER_ALLOW_PRERELEASE=1 (accept a release candidate; the channel only has stable ones),
AF_SSH_HELPER_ALLOW_DOWNGRADE=1 (install over a newer helper).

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

# PowerShell ends a statement whose command is missing or failed and carries on, which would
# turn a check that could not run into one that passed. So every check below is a function
# that returns $true only when it positively succeeded and answers $false for any error.

# Every hop is https. Windows PowerShell 5.1 follows a redirect to http without a word, and
# PowerShell 7 only refuses from 7.4, so redirects are followed here, one request at a time.
function Invoke-Download([string]$Url, [string]$OutFile) {
    try {
        for ($hop = 0; $hop -lt 10; $hop++) {
            if ($Url -notlike 'https://*') { throw "refusing a URL that is not https: $Url" }
            $req = [Net.HttpWebRequest]::Create($Url)
            $req.AllowAutoRedirect = $false
            $req.UserAgent = 'af-ssh-helper-install'
            $resp = $req.GetResponse()
            try {
                $code = [int]$resp.StatusCode
                if ($code -ge 300 -and $code -lt 400) {
                    $location = $resp.Headers['Location']
                    if (-not $location) { throw "redirect without a Location from $Url" }
                    $Url = (New-Object Uri ((New-Object Uri $Url), $location)).AbsoluteUri
                    continue
                }
                $in = $resp.GetResponseStream()
                $out = [IO.File]::Create($OutFile)
                try { $in.CopyTo($out) }
                finally { $out.Dispose(); $in.Dispose() }
                return
            }
            finally { $resp.Close() }
        }
        throw 'too many redirects'
    }
    catch { Exit-Install "could not download ${Url}: $($_.Exception.Message)" }
}

function Get-Sha256([string]$Path) {
    $stream = [IO.File]::OpenRead($Path)
    try {
        $sha = [Security.Cryptography.SHA256]::Create()
        try { return ([BitConverter]::ToString($sha.ComputeHash($stream)) -replace '-', '').ToLowerInvariant() }
        finally { $sha.Dispose() }
    }
    finally { $stream.Dispose() }
}

function Test-FileMatch([string]$Path, [int64]$Size, [string]$Sha256) {
    try { return (([IO.FileInfo]$Path).Length -eq $Size) -and ((Get-Sha256 $Path) -eq $Sha256) }
    catch { return $false }
}

# The version the installed helper reports, or $null when it cannot be told.
function Get-InstalledVersion([string]$Exe) {
    try {
        $text = (& $Exe version 2>$null) -join ' '
        if ($text -match '[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?') { return $Matches[0] }
    }
    catch { return $null }
    return $null
}

# True when version $A is older than $B (a pre-release is older than its release).
function Test-Older([string]$A, [string]$B) {
    $ca = [version]($A -replace '-.*$', '')
    $cb = [version]($B -replace '-.*$', '')
    if ($ca -ne $cb) { return ($ca -lt $cb) }
    return ($A -like '*-*' -and $B -notlike '*-*')
}

# True only when ssh-keygen says the manifest's signature is good. The manifest must reach its
# stdin byte for byte. Windows PowerShell's Process.StandardInput is a text writer that puts a
# UTF-8 byte order mark in front of the data (measured on a Windows runner: the signature then
# fails), so there the file is attached to the process; elsewhere the raw stream is written.
function Test-ManifestSignature([string]$SshKeygen, [string]$Allowed, [string]$Sig, [string]$Manifest, [string]$Tmp) {
    $script:SignatureDetail = ''
    try {
        $argLine = "-Y verify -f `"$Allowed`" -I af-ssh-helper-release -n af-ssh-helper-release@v1 -s `"$Sig`""
        if ($PSVersionTable.PSEdition -eq 'Desktop') {
            $out = Join-Path $Tmp 'out'
            $err = Join-Path $Tmp 'err'
            $p = Start-Process -FilePath $SshKeygen -ArgumentList $argLine -RedirectStandardInput $Manifest `
                -RedirectStandardOutput $out -RedirectStandardError $err -NoNewWindow -Wait -PassThru
            $p.WaitForExit()
            $why = [IO.File]::ReadAllText($err) + [IO.File]::ReadAllText($out)
        }
        else {
            $psi = New-Object System.Diagnostics.ProcessStartInfo
            $psi.FileName = $SshKeygen
            $psi.Arguments = $argLine
            $psi.UseShellExecute = $false
            $psi.RedirectStandardInput = $true
            $psi.RedirectStandardOutput = $true
            $psi.RedirectStandardError = $true
            $p = [System.Diagnostics.Process]::Start($psi)
            $bytes = [IO.File]::ReadAllBytes($Manifest)
            $stdin = $p.StandardInput.BaseStream
            $stdin.Write($bytes, 0, $bytes.Length)
            $stdin.Close()
            $why = $p.StandardError.ReadToEnd() + $p.StandardOutput.ReadToEnd()
            $p.WaitForExit()
        }
        $script:SignatureDetail = ("$why").Trim()
        return ($p.ExitCode -eq 0)
    }
    catch {
        $script:SignatureDetail = $_.Exception.Message
        return $false
    }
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
        if (-not (Test-ManifestSignature $sshKeygen.Source $allowed $sig $manifest $tmp)) {
            Exit-Install "the manifest is not signed by the release key (or ssh-keygen is older than 8.1); nothing was installed. ssh-keygen said: $script:SignatureDetail"
        }

        # Signed, so now it may be read.
        $m = [IO.File]::ReadAllText($manifest) | ConvertFrom-Json
        $f = @($m.files | Where-Object { $_.os -eq 'windows' -and $_.arch -eq $arch }) | Select-Object -First 1
        if (-not $f) { Exit-Install "the release has no build for windows/$arch" }
        if ($f.name -notmatch '^af-ssh-helper_[A-Za-z0-9._-]+$') { Exit-Install "unexpected file name in the manifest: $($f.name)" }
        if ($m.version -notmatch '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$') { Exit-Install "the manifest's version is not a semantic version: $($m.version)" }
        if ($f.sha256 -notmatch '^[0-9a-f]{64}$') { Exit-Install "the manifest's checksum for $($f.name) is not a sha256" }
        # The channel carries stable releases only, and an install must not go backwards: both
        # are signed facts, so a replayed old manifest is what the signature cannot tell.
        if ($m.version -like '*-*' -and $env:AF_SSH_HELPER_ALLOW_PRERELEASE -ne '1') {
            Exit-Install "$($m.version) is a pre-release; set AF_SSH_HELPER_ALLOW_PRERELEASE=1 to install it"
        }
        $installed = Join-Path $dir 'af-ssh-helper.exe'
        if ((Test-Path $installed) -and $env:AF_SSH_HELPER_ALLOW_DOWNGRADE -ne '1') {
            $have = Get-InstalledVersion $installed
            if ($have -and (Test-Older $m.version $have)) {
                Exit-Install "$installed is version $have, newer than $($m.version); set AF_SSH_HELPER_ALLOW_DOWNGRADE=1 to go back"
            }
        }
        $url = if ($files) { $files.TrimEnd('/') + '/' + $f.name } else { $f.url }
        if ($url -notlike 'https://*') { Exit-Install "refusing a download URL that is not https: $url" }

        Write-Step "  downloading $($f.name) (version $($m.version))"
        $bin = Join-Path $tmp $f.name
        Invoke-Download $url $bin
        if (-not (Test-FileMatch $bin ([int64]$f.size) $f.sha256)) { Exit-Install "$($f.name) does not match the signed size and checksum; nothing was installed" }

        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        $target = Join-Path $dir 'af-ssh-helper.exe'
        # A file of this run's own next to the target, finished before anything is touched. A
        # running exe cannot be overwritten but can be renamed; the helper removes the .old file
        # on its next start, and so does the next run of this script. If the last rename fails,
        # the old one is put back: a failed upgrade never leaves the helper off the path.
        $staged = "$target.new." + [Guid]::NewGuid().ToString('N')
        Copy-Item $bin $staged -Force
        try {
            $old = "$target.old"
            $moved = $false
            if (Test-Path $target) {
                Remove-Item $old -Force -ErrorAction SilentlyContinue
                Move-Item $target $old -Force
                $moved = $true
            }
            try { Move-Item $staged $target -Force }
            catch {
                if ($moved) { Move-Item $old $target -Force }
                throw
            }
        }
        finally { Remove-Item $staged -Force -ErrorAction SilentlyContinue }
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
    $script:Installed = $true
}

$savedEap = $ErrorActionPreference
$savedProgress = $ProgressPreference
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue' # 5.1 draws the progress bar slowly enough to dominate a download
$script:Installed = $false
try { Install-AfSshHelper -AddToPath:$AddToPath }
finally {
    $ErrorActionPreference = $savedEap
    $ProgressPreference = $savedProgress
}
# An error that ended the function without a throw must not read as success.
if (-not $script:Installed) { throw 'af-ssh-helper install: stopped before finishing; see the messages above' }
