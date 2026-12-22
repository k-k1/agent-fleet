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
AF_SSH_HELPER_ALLOW_DOWNGRADE=1 (install over a newer helper),
AF_SSH_HELPER_RETRY_DELAY (seconds before the first retry of a download, default 2; each further
retry waits that much longer; up to 3 digits), AF_SSH_HELPER_DOWNLOAD_TIMEOUT (seconds one download
attempt may take, in all, default 300; up to 4 digits).

Run it as `irm <channel>/install.ps1 | iex`, or, to pass -AddToPath, as
`& ([scriptblock]::Create((irm <channel>/install.ps1))) -AddToPath`, or from a saved file. It is
written to run in the caller's session: it never calls exit, and leaves no variable, function,
preference or strict mode behind. A failure is a thrown error, not the end of the session.

.PARAMETER AddToPath
Add the install directory to the user PATH.
#>

& {
    param([switch]$AddToPath)

    Set-StrictMode -Version 2.0

    # State the functions below share. A $script: variable would land in the caller's global
    # scope when this runs through iex.
    $state = @{ Installed = $false; SignatureDetail = '' }

    # Filled in when the release is published. The key is the only thing this script trusts.
    $Key = '@@AF_SSH_HELPER_PUBKEY@@'
    $DefaultChannel = '@@AF_SSH_HELPER_CHANNEL@@'

    function Write-Step([string]$Message) { Write-Output $Message }
    # A path or URL goes into a printed command only when it stays on one line and reads as it is:
    # no control or format character (direction marks included) and no line separator. The format
    # characters are listed by number, not as \p{Cf}: the older Unicode tables of Windows
    # PowerShell 5.1 let U+00AD, U+0890, U+0891 and U+08E2 through. .NET matches UTF-16 units, so
    # those above U+FFFF are surrogate pairs. Get-Shown is the same text for a message.
    $Unshowable = '[\p{Cc}\u00AD\u0600-\u0605\u061C\u06DD\u070F\u0890\u0891\u08E2\u180E\u200B-\u200F\u2028-\u202E\u2060-\u2064\u2066-\u206F\uFEFF\uFFF9-\uFFFB]|\uD804[\uDCBD\uDCCD]|\uD80D[\uDC30-\uDC3F]|\uD82F[\uDCA0-\uDCA3]|\uD834[\uDD73-\uDD7A]|\uDB40[\uDC01\uDC20-\uDC7F]'
    function Test-Pasteable([string]$Text) { return -not ($Text -match $Unshowable) }
    function Get-Shown([string]$Text) { return $Text -replace $Unshowable, '?' }
    function Exit-Install([string]$Message) { throw "af-ssh-helper install: $Message" }

    # PowerShell ends a statement whose command is missing or failed and carries on, which would
    # turn a check that could not run into one that passed. So every check below is a function
    # that returns $true only when it positively succeeded and answers $false for any error.

    # A setting that is a plain number of at most $Digits digits, else $Default: a longer one would
    # overflow the conversion and break the retry it configures.
    function Get-SmallNumber([string]$Text, [int]$Digits, [int]$Default) {
        if ($Text -match ('^[0-9]{1,' + $Digits + '}$')) { return [int]$Text }
        return $Default
    }

    # One download attempt, no retry; throws on any failure. Every hop is https. Windows
    # PowerShell 5.1 follows a redirect to http without a word, and PowerShell 7 only refuses from
    # 7.4, so redirects are followed here, one request at a time. The whole attempt (every hop and
    # the body) may take $TimeoutSeconds: a server that sends the headers and then stops, or one
    # that sends a byte at a time, ends in a timeout. The messages never carry a URL: a redirect
    # target is a signed temporary address, and Invoke-Download names the one that was asked for.
    function Invoke-DownloadOnce([string]$Url, [string]$OutFile, [int]$TimeoutSeconds) {
        $clock = [Diagnostics.Stopwatch]::StartNew()
        $budget = [int64]$TimeoutSeconds * 1000
        for ($hop = 0; $hop -lt 10; $hop++) {
            if ($Url -notlike 'https://*') { throw 'refusing a URL that is not https' }
            $left = $budget - $clock.ElapsedMilliseconds
            if ($left -le 0) { throw (New-Object System.TimeoutException 'the download took too long') }
            $req = [Net.HttpWebRequest]::Create($Url)
            $req.AllowAutoRedirect = $false
            $req.UserAgent = 'af-ssh-helper-install'
            $req.Timeout = [int][Math]::Min($left, 2000000000)
            $req.ReadWriteTimeout = [int][Math]::Min($left, 2000000000)
            $resp = $req.GetResponse()
            try {
                $code = [int]$resp.StatusCode
                if ($code -ge 300 -and $code -lt 400) {
                    $location = $resp.Headers['Location']
                    if (-not $location) { throw 'redirect without a Location' }
                    $Url = (New-Object Uri ((New-Object Uri $Url), $location)).AbsoluteUri
                    continue
                }
                $in = $resp.GetResponseStream()
                try {
                    try { $out = [IO.File]::Create($OutFile) }
                    catch { throw "could not write ${OutFile}: $($_.Exception.Message)" }
                    try {
                        $buffer = New-Object byte[] 81920
                        while ($true) {
                            # A read that waits is given up on when the budget is spent; the
                            # stream's own timeouts are not relied on (.NET ignores some of them).
                            $task = $in.ReadAsync($buffer, 0, $buffer.Length)
                            $left = $budget - $clock.ElapsedMilliseconds
                            if ($left -le 0 -or -not $task.Wait([int][Math]::Min($left, 2000000000))) {
                                $req.Abort()
                                throw (New-Object System.TimeoutException 'the download took too long')
                            }
                            $n = $task.Result
                            if ($n -le 0) { break }
                            try { $out.Write($buffer, 0, $n) }
                            catch { throw "could not write ${OutFile}: $($_.Exception.Message)" }
                        }
                    }
                    finally { $out.Dispose() }
                }
                finally { $in.Dispose() }
                return
            }
            finally { $resp.Close() }
        }
        throw 'too many redirects'
    }

    # The message of the exception at the bottom of the chain. GetResponse() reaches here wrapped
    # in a MethodInvocationException whose own text ("Exception calling GetResponse with 0
    # argument(s)") says nothing about what went wrong.
    function Get-InnermostMessage($Err) {
        while ($Err.InnerException) { $Err = $Err.InnerException }
        return $Err.Message
    }

    # True when a failed download is worth another attempt. Answered by the server: only 408,
    # 429 and 5xx. Otherwise a broken connection (a socket error or an IOException under the
    # exception, which is how a reset, a refused connection, a cut body and a read timeout
    # arrive), a timeout, or a WebException whose status names a transport failure. Final:
    # every other HTTP status, a certificate or TLS protocol refusal (an AuthenticationException
    # with no socket error beneath it; .NET does not always report it as TrustFailure), a URL
    # this script refused and a failure to write the file. The exceptions are looked at down the
    # whole chain, because the .NET one is wrapped by the call that raised it. A response is
    # closed here, before the caller counts attempts: Windows PowerShell lets two connections per
    # host be open, and an unclosed one would stall the next attempt.
    function Test-TransientDownloadError($Err) {
        for ($e = $Err; $e; $e = $e.InnerException) {
            if ($e -is [Net.WebException] -and $e.Response) {
                $status = [int]$e.Response.StatusCode
                $e.Response.Close()
                return ($status -eq 408 -or $status -eq 429 -or $status -ge 500)
            }
        }
        $transportStatus = 'ConnectFailure', 'ConnectionClosed', 'KeepAliveFailure', 'NameResolutionFailure',
            'PipelineFailure', 'ProxyNameResolutionFailure', 'ReceiveFailure', 'SendFailure', 'Timeout'
        for ($e = $Err; $e; $e = $e.InnerException) {
            if ($e -is [Net.Sockets.SocketException] -or $e -is [IO.IOException] -or $e -is [TimeoutException]) { return $true }
            if ($e -is [Net.WebException] -and $transportStatus -contains [string]$e.Status) { return $true }
        }
        return $false
    }

    # Downloads $Url into $OutFile, up to 4 attempts in all with a longer wait before each retry
    # (AF_SSH_HELPER_RETRY_DELAY seconds, default 2, times the number of attempts so far; each
    # attempt may take AF_SSH_HELPER_DOWNLOAD_TIMEOUT seconds, default 300). The failure names the
    # URL that was asked for, not where a redirect led: that is a signed temporary address a
    # kilobyte long, and no help to the person reading the error.
    function Invoke-Download([string]$Url, [string]$OutFile) {
        $delay = Get-SmallNumber $env:AF_SSH_HELPER_RETRY_DELAY 3 2
        $timeout = Get-SmallNumber $env:AF_SSH_HELPER_DOWNLOAD_TIMEOUT 4 300
        if ($timeout -lt 1) { $timeout = 300 }
        $attempt = 0
        while ($true) {
            $attempt++
            try { Invoke-DownloadOnce $Url $OutFile $timeout; return }
            catch {
                $err = $_.Exception
                $why = Get-InnermostMessage $err
                $transient = Test-TransientDownloadError $err
                if ($transient -and $attempt -lt 4) {
                    $wait = $delay * $attempt
                    Write-Step "  could not download ${Url} ($why); trying again in ${wait}s"
                    Start-Sleep -Seconds $wait
                    continue
                }
                $tries = if ($attempt -eq 1) { '1 attempt' } else { "$attempt attempts" }
                Exit-Install "could not download ${Url}: $why ($tries)"
            }
        }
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

    # The version the installed helper reports, or $null when it cannot be told: the call has to
    # succeed and its first line has to be "af-ssh-helper <semver>".
    function Get-InstalledVersion([string]$Exe) {
        try {
            $lines = @(& $Exe version 2>$null)
            if ($LASTEXITCODE -ne 0 -or $lines.Count -eq 0) { return $null }
            if ("$($lines[0])" -match '^af-ssh-helper ([0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?)( .*)?$') { return $Matches[1] }
        }
        catch { return $null }
        return $null
    }

    # True when the installed file can be started at all; its exit status and output do not
    # matter. Windows can refuse to start a file that was written without trouble: Defender's
    # attack surface reduction rule "Use advanced protection against ransomware" blocks an
    # executable with no reputation, which every new unsigned release is, and the start then fails
    # with "Access is denied" (a thrown error under $ErrorActionPreference = 'Stop').
    function Test-HelperStart([string]$Exe) {
        try { $null = & $Exe version 2>$null; return $true }
        catch { return $false }
    }

    # True when pre-release $A sorts before pre-release $B (semver 2.0.0 section 11: identifiers one
    # by one, numbers numerically and below names, a shorter list below a longer one).
    function Test-PreOlder([string]$A, [string]$B) {
        $x = $A -split '\.'
        $y = $B -split '\.'
        for ($i = 0; $i -lt [Math]::Min($x.Count, $y.Count); $i++) {
            if ($x[$i] -ceq $y[$i]) { continue }
            $xNumber = $x[$i] -match '^[0-9]+$'
            $yNumber = $y[$i] -match '^[0-9]+$'
            if ($xNumber -and $yNumber) { return ([decimal]$x[$i] -lt [decimal]$y[$i]) }
            if ($xNumber) { return $true }
            if ($yNumber) { return $false }
            return ([string]::CompareOrdinal($x[$i], $y[$i]) -lt 0)
        }
        return ($x.Count -lt $y.Count)
    }

    # True when version $A is older than $B.
    function Test-Older([string]$A, [string]$B) {
        $ca = [version]($A -replace '-.*$', '')
        $cb = [version]($B -replace '-.*$', '')
        if ($ca -ne $cb) { return ($ca -lt $cb) }
        $preA = if ($A -like '*-*') { $A.Substring($A.IndexOf('-') + 1) } else { $null }
        $preB = if ($B -like '*-*') { $B.Substring($B.IndexOf('-') + 1) } else { $null }
        if ($preA -and $preB) { return (Test-PreOlder $preA $preB) }
        return ([bool]$preA -and -not $preB)
    }

    # Puts the verified build in place, one install at a time per directory: the version check and
    # the replacement are one step, or a slower older install that compared first would overwrite a
    # newer one that finished meanwhile. Returns the path of the installed file.
    function Install-Build([string]$Bin, [string]$Dir, [string]$Version) {
        $sha = [Security.Cryptography.SHA256]::Create()
        $full = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Dir).TrimEnd('\', '/')
        $key = [BitConverter]::ToString($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($full.ToLowerInvariant()))) -replace '-', ''
        $sha.Dispose()
        $mutex = New-Object System.Threading.Mutex($false, "af-ssh-helper-install-$key")
        $held = $false
        try {
            try { $held = $mutex.WaitOne([TimeSpan]::FromSeconds(60)) }
            catch [System.Threading.AbandonedMutexException] { $held = $true }
            if (-not $held) { Exit-Install "another install into $(Get-Shown $Dir) has been running for a minute" }

            New-Item -ItemType Directory -Force -Path $Dir | Out-Null
            $target = Join-Path $Dir 'af-ssh-helper.exe'
            # A run that stopped between moving the current file aside and moving the new one in
            # leaves only the .old file: put it back first, so the version check below sees it.
            if (-not (Test-Path $target) -and (Test-Path "$target.old")) { Move-Item "$target.old" $target -Force }
            # An install must not go backwards, and an unknown installed version is not assumed to
            # be old: a replayed old manifest still verifies, so this is the only check against it.
            if ((Test-Path $target) -and $env:AF_SSH_HELPER_ALLOW_DOWNGRADE -ne '1') {
                $have = Get-InstalledVersion $target
                if (-not $have) { Exit-Install "cannot tell which version $(Get-Shown $target) is; set AF_SSH_HELPER_ALLOW_DOWNGRADE=1 to replace it anyway" }
                if (Test-Older $Version $have) { Exit-Install "$(Get-Shown $target) is version $have, newer than $Version; set AF_SSH_HELPER_ALLOW_DOWNGRADE=1 to go back" }
            }
            # A file of this run's own next to the target, finished before anything is touched. A
            # running exe cannot be overwritten but can be renamed; the helper removes the .old file
            # on its next start, and so does the next run of this script. If the last rename fails,
            # the old one is put back: a failed upgrade never leaves the helper off the path.
            $staged = "$target.new." + [Guid]::NewGuid().ToString('N')
            Copy-Item $Bin $staged -Force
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
            return $target
        }
        finally {
            if ($held) { $mutex.ReleaseMutex() }
            $mutex.Dispose()
        }
    }

    # True only when ssh-keygen says the manifest's signature is good. The manifest must reach its
    # stdin byte for byte. Windows PowerShell's Process.StandardInput is a text writer that puts a
    # UTF-8 byte order mark in front of the data (measured on a Windows runner: the signature then
    # fails), so there the file is attached to the process; elsewhere the raw stream is written.
    function Test-ManifestSignature([string]$SshKeygen, [string]$Allowed, [string]$Sig, [string]$Manifest, [string]$Tmp) {
        $state.SignatureDetail = ''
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
            $state.SignatureDetail = ("$why").Trim()
            return ($p.ExitCode -eq 0)
        }
        catch {
            $state.SignatureDetail = $_.Exception.Message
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

        Write-Step "af-ssh-helper: installing for windows/$arch into $(Get-Shown $dir)"
        Write-Step "  channel: $(Get-Shown $channel)"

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
                Exit-Install "the manifest is not signed by the release key (or ssh-keygen is older than 8.1); nothing was installed. ssh-keygen said: $($state.SignatureDetail)"
            }

            # Signed, so now it may be read.
            $m = [IO.File]::ReadAllText($manifest) | ConvertFrom-Json
            $f = @($m.files | Where-Object { $_.os -eq 'windows' -and $_.arch -eq $arch }) | Select-Object -First 1
            if (-not $f) { Exit-Install "the release has no build for windows/$arch" }
            if ($f.name -notmatch '^af-ssh-helper_[A-Za-z0-9._-]+$') { Exit-Install "unexpected file name in the manifest: $($f.name)" }
            if ($m.version -notmatch '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$') { Exit-Install "the manifest's version is not a semantic version: $($m.version)" }
            if ($f.sha256 -notmatch '^[0-9a-f]{64}$') { Exit-Install "the manifest's checksum for $($f.name) is not a sha256" }
            # The channel carries stable releases only (the signed version says which this is).
            if ($m.version -like '*-*' -and $env:AF_SSH_HELPER_ALLOW_PRERELEASE -ne '1') {
                Exit-Install "$($m.version) is a pre-release; set AF_SSH_HELPER_ALLOW_PRERELEASE=1 to install it"
            }
            $url = if ($files) { $files.TrimEnd('/') + '/' + $f.name } else { $f.url }
            if ($url -notlike 'https://*') { Exit-Install "refusing a download URL that is not https: $url" }

            Write-Step "  downloading $($f.name) (version $($m.version))"
            $bin = Join-Path $tmp $f.name
            Invoke-Download $url $bin
            if (-not (Test-FileMatch $bin ([int64]$f.size) $f.sha256)) { Exit-Install "$($f.name) does not match the signed size and checksum; nothing was installed" }

            $target = Install-Build $bin $dir $m.version
            Write-Step "  installed $(Get-Shown $target)"
            # Only said, never undone: the file is the verified one, and the install's status is
            # that of the install, not of what this machine lets run.
            if (-not (Test-HelperStart $target)) {
                Write-Step '  the file was installed but could not be started. On Windows this usually means the Defender rule "Use advanced protection against ransomware" (or another security product) blocked it; see https://agent-fleet.org/docs/user/troubleshooting/ssh/'
            }
        }
        finally {
            Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue
        }

        # A path inside a single-quoted PowerShell string. PowerShell also ends such a string at the
        # typographic quotes (U+2018 to U+201B), so every one of them is doubled with the plain one.
        $quoteChars = '[\u0027\u2018\u2019\u201A\u201B]'
        $quotedDir = $dir -replace $quoteChars, '$0$0'
        $quotedTarget = $target -replace $quoteChars, '$0$0'
        # Two different questions. Whether a command named without a path works is answered by the
        # PATH this window has now; the user's stored PATH only says what a window opened from now
        # on will have, and a window that was open before the folder was added lacks it.
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        $windowPath = [Environment]::GetEnvironmentVariable('PATH', 'Process')
        $wanted = $dir.TrimEnd('\', '/')
        $onUserPath = @($userPath -split ';' | Where-Object { $_ } | ForEach-Object { $_.TrimEnd('\', '/') }) -contains $wanted
        $onPath = @($windowPath -split [IO.Path]::PathSeparator | Where-Object { $_ } | ForEach-Object { $_.TrimEnd('\', '/') }) -contains $wanted
        $shownDir = Get-Shown $dir
        $pasteable = Test-Pasteable $dir
        if (-not $onPath) {
            Write-Step ''
            if ($onUserPath) {
                Write-Step "$shownDir is on your user PATH, but this PowerShell window was opened before that and does not have it."
                if ($pasteable) {
                    Write-Step 'For this window only:'
                    Write-Step ''
                    Write-Step "  `$env:Path += ';$quotedDir'"
                    Write-Step ''
                    Write-Step 'Or open a new window.'
                }
            }
            elseif ($AddToPath -or $env:AF_SSH_HELPER_ADD_TO_PATH -eq '1') {
                [Environment]::SetEnvironmentVariable('Path', (($userPath, $dir | Where-Object { $_ }) -join ';'), 'User')
                Write-Step "  added $shownDir to your user PATH; open a new terminal to pick it up"
            }
            else {
                # Only printed, never run: the caller's session is not changed from here. -AddToPath
                # cannot be passed under `irm | iex`, so the hint names the variable that can.
                Write-Step "$shownDir is not on your PATH."
                if ($pasteable) {
                    Write-Step 'For this PowerShell window only:'
                    Write-Step ''
                    Write-Step "  `$env:Path += ';$quotedDir'"
                    Write-Step ''
                    Write-Step 'To add it for your user for good (then open a new window):'
                    Write-Step ''
                    Write-Step "  [Environment]::SetEnvironmentVariable('Path', [Environment]::GetEnvironmentVariable('Path','User') + ';$quotedDir', 'User')"
                    # The URL is the member's own setting: quoted like the paths, or left out.
                    $installer = "$channel/install.ps1"
                    if (Test-Pasteable $installer) {
                        $quotedInstaller = $installer -replace $quoteChars, '$0$0'
                        Write-Step ''
                        Write-Step 'Or run the installer again with AF_SSH_HELPER_ADD_TO_PATH=1 set:'
                        Write-Step ''
                        Write-Step "  `$env:AF_SSH_HELPER_ADD_TO_PATH='1'; irm '$quotedInstaller' | iex"
                    }
                }
            }
        }
        # The bare name is printed only when this window resolves that very name to the file just
        # installed: an older install earlier on the PATH would run otherwise.
        $found = Get-Command -Name 'af-ssh-helper' -ErrorAction SilentlyContinue | Select-Object -First 1
        $byName = $false
        if ($found -and $found.CommandType -eq 'Application') {
            $byName = [string]::Equals([IO.Path]::GetFullPath($found.Source), [IO.Path]::GetFullPath($target), [StringComparison]::OrdinalIgnoreCase)
        }
        # A command is alone on its line, between blank lines, so it can be selected and pasted.
        if ($onPath -and $found -and -not $byName) {
            Write-Step ''
            Write-Step "Another af-ssh-helper comes first in this window: $(Get-Shown $found.Source)"
        }
        Write-Step ''
        Write-Step 'Next: sign in this computer'
        Write-Step ''
        if ($byName) {
            Write-Step '  af-ssh-helper login <URL of your Agent Fleet>'
        }
        elseif ($pasteable) {
            Write-Step "  & '$quotedTarget' login <URL of your Agent Fleet>"
        }
        else {
            Write-Step 'No command is shown: the folder name holds a character that cannot be pasted.'
            Write-Step 'To get one, run the installer again with AF_SSH_HELPER_DIR set to another folder.'
        }
        Write-Step ''
        $state.Installed = $true
    }

    # What this run changes outside its own scope, put back whatever happens: the process-wide
    # TLS setting, and $LASTEXITCODE (running the installed helper to read its version sets it
    # in the global scope). Variables, functions, preferences and strict mode are all local to
    # this script block.
    $savedProtocol = [Net.ServicePointManager]::SecurityProtocol
    $hadExitCode = [bool](Get-Variable -Name LASTEXITCODE -Scope Global -ErrorAction SilentlyContinue)
    $savedExitCode = if ($hadExitCode) { $global:LASTEXITCODE } else { $null }
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # 5.1 draws the progress bar slowly enough to dominate a download
    try { Install-AfSshHelper -AddToPath:$AddToPath }
    finally {
        [Net.ServicePointManager]::SecurityProtocol = $savedProtocol
        if ($hadExitCode) { $global:LASTEXITCODE = $savedExitCode }
        else { Remove-Variable -Name LASTEXITCODE -Scope Global -ErrorAction SilentlyContinue }
    }
    # An error that ended the function without a throw must not read as success.
    if (-not $state.Installed) { throw 'af-ssh-helper install: stopped before finishing; see the messages above' }
} @args
