package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// `irm <url>/install.ps1 | iex` runs the installer inside the member's own PowerShell session.
// These tests drive a session the way a prompt does: one runspace that outlives the commands
// sent to it, each command its own pipeline, so an error ends that command and not the session.
// (A script run with -File or -Command is one pipeline, and would hide a leak or a dead session.)

// psDriver is the head of the script that plays the prompt. Step runs Code in the session and
// prints what came back, one line per output object, tagged with the label.
const psDriver = `param([string]$InstallerPath)
$ErrorActionPreference = 'Stop'
$origUserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$rs = [runspacefactory]::CreateRunspace()
$rs.Open()
$rs.SessionStateProxy.SetVariable('installerText', [IO.File]::ReadAllText($InstallerPath))
$ps = [powershell]::Create()
$ps.Runspace = $rs
function Step([string]$Label, [string]$Code) {
    $ps.Commands.Clear()
    $ps.Streams.ClearStreams()
    [void]$ps.AddScript($Code)
    try {
        foreach ($o in @($ps.Invoke())) { Write-Output ("[$Label] OUT: " + (("$o") -replace "\r?\n", ' | ')) }
        foreach ($e in $ps.Streams.Error) { Write-Output ("[$Label] ERR: " + (("$e") -replace "\r?\n", ' | ')) }
        Write-Output "[$Label] RETURNED: ok"
    }
    catch {
        $m = $_.Exception.Message
        if ($_.Exception.InnerException) { $m = $_.Exception.InnerException.Message }
        Write-Output ("[$Label] THROWN: " + ($m -replace "\r?\n", ' | '))
    }
}
try {
`

// psSnapshot describes the parts of a session that a script could leave changed. The names of
// the global variables are compared, not their values, and the automatic ones that PowerShell
// itself sets as a side effect of an error are left out.
const psSnapshot = `& {
    $strict = try { $null = $zzNotDefinedAnywhere; 'lax' } catch { 'strict' }
    $exit = Get-Variable -Name LASTEXITCODE -Scope Global -ErrorAction SilentlyContinue
    $skip = '_', '?', 'StackTrace', 'Error', 'PSItem', 'input', 'LASTEXITCODE'
    $vars = Get-Variable -Scope Global | ForEach-Object Name | Where-Object { $skip -notcontains $_ } | Sort-Object
    @(
        ('variables=' + ($vars -join ',')),
        ('functions=' + ((Get-ChildItem Function: | ForEach-Object Name | Sort-Object) -join ',')),
        ('aliases=' + ((Get-Alias | ForEach-Object Name | Sort-Object) -join ',')),
        ('location=' + (Get-Location).Path),
        ('preferences=' + "$ErrorActionPreference/$ProgressPreference/$WarningPreference/$VerbosePreference/$InformationPreference/$DebugPreference/$ConfirmPreference/$WhatIfPreference"),
        ('strictmode=' + $strict),
        ('exitcode=' + $(if ($exit) { "$($exit.Value)" } else { '<unset>' })),
        ('tls=' + [Net.ServicePointManager]::SecurityProtocol)
    ) -join "` + "`n" + `"
}`

type psStep struct{ label, code string }

// runPSSession plays steps in one PowerShell session against the installer text, in an
// environment where the install directory and the temp directory are the test's own.
func runPSSession(t *testing.T, shell string, f *fixture, installer string, env []string, steps ...psStep) string {
	t.Helper()
	home := t.TempDir()
	tmpdir := filepath.Join(home, "tmp")
	os.MkdirAll(tmpdir, 0o755)
	inst := filepath.Join(home, "install.ps1")
	if err := os.WriteFile(inst, []byte(installer), 0o644); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	sb.WriteString(psDriver)
	for _, s := range steps {
		fmt.Fprintf(&sb, "Step '%s' @'\n%s\n'@\n", s.label, s.code)
	}
	// Whatever the steps did to the user's PATH (a no-op outside Windows) is put back.
	sb.WriteString("}\nfinally { if ($env:OS -eq 'Windows_NT') { [Environment]::SetEnvironmentVariable('Path', $origUserPath, 'User') }; $rs.Dispose() }\n'[end] OUT: the driver ran to its end'\n")
	driver := filepath.Join(home, "driver.ps1")
	if err := os.WriteFile(driver, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(shell, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-File", driver, inst)
	var base []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(e), "PSMODULEPATH=") {
			base = append(base, e)
		}
	}
	c.Env = append(base, "TMPDIR="+tmpdir, "TEMP="+tmpdir, "TMP="+tmpdir,
		"SSL_CERT_FILE="+f.caFile, "CURL_CA_BUNDLE="+f.caFile, "AF_SSH_HELPER_RETRY_DELAY=0")
	c.Env = append(c.Env, env...)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Run(); err != nil {
		t.Fatalf("the session driver failed: %v\n%s", err, out.String())
	}
	return out.String()
}

// psLine returns the text after "[label] KIND: " of the first such line.
func psLine(out, label, kind string) (string, bool) {
	prefix := "[" + label + "] " + kind + ": "
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, prefix) {
			return strings.TrimPrefix(l, prefix), true
		}
	}
	return "", false
}

func needLine(t *testing.T, out, label, kind string) string {
	t.Helper()
	v, ok := psLine(out, label, kind)
	if !ok {
		t.Fatalf("no %q line for step %s in:\n%s", kind, label, out)
	}
	return v
}

// sameSnapshot fails when the session after a step differs from the one before it, naming what
// was added to or removed from each list.
func sameSnapshot(t *testing.T, out, before, after string) {
	t.Helper()
	a, b := needLine(t, out, before, "OUT"), needLine(t, out, after, "OUT")
	if a == b {
		return
	}
	as, bs := strings.Split(a, " | "), strings.Split(b, " | ")
	for i := range as {
		if i >= len(bs) || as[i] == bs[i] {
			continue
		}
		name, was, _ := strings.Cut(as[i], "=")
		_, now, _ := strings.Cut(bs[i], "=")
		in := func(list, item string) bool {
			for _, x := range strings.Split(list, ",") {
				if x == item {
					return true
				}
			}
			return false
		}
		var added, removed []string
		for _, x := range strings.Split(now, ",") {
			if !in(was, x) {
				added = append(added, x)
			}
		}
		for _, x := range strings.Split(was, ",") {
			if !in(now, x) {
				removed = append(removed, x)
			}
		}
		t.Errorf("the session's %s changed between %s and %s: was %.80q, now %.80q; added %v, removed %v", name, before, after, was, now, added, removed)
	}
}

func TestInstallPSThroughIexLeavesTheSessionAlone(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		installer := installerText(t, "install.ps1", f)
		dir := filepath.Join(t.TempDir(), "bin")
		out := runPSSession(t, shell, f, installer, []string{"AF_SSH_HELPER_DIR=" + dir},
			psStep{"snap0", psSnapshot},
			psStep{"install", "iex $installerText"},
			psStep{"snap1", psSnapshot},
			// A failure: the channel is not https, which the installer refuses before any request.
			psStep{"fail", "$env:AF_SSH_HELPER_CHANNEL = 'http://127.0.0.1:1/ch'; iex $installerText"},
			psStep{"unset", "Remove-Item Env:AF_SSH_HELPER_CHANNEL"},
			psStep{"alive", "'the session is still here'"},
			psStep{"snap2", psSnapshot},
		)
		needLine(t, out, "install", "RETURNED")
		if _, err := os.Stat(filepath.Join(dir, "af-ssh-helper.exe")); err != nil {
			t.Errorf("the install through iex did not install: %v\n%s", err, out)
		}
		if v, ok := psLine(out, "fail", "THROWN"); !ok || !strings.Contains(v, "not https") {
			t.Errorf("a failure through iex was not reported as an error (%q, %v):\n%s", v, ok, out)
		}
		if v, _ := psLine(out, "alive", "OUT"); v != "the session is still here" {
			t.Errorf("the session did not survive the failure:\n%s", out)
		}
		needLine(t, out, "end", "OUT")
		sameSnapshot(t, out, "snap0", "snap1")
		sameSnapshot(t, out, "snap0", "snap2")
	})
}

// Reading the installed helper's version runs it, which sets $LASTEXITCODE in the global scope;
// a refusal in that same run must put it back, set or not.
func TestInstallPSThroughIexRestoresLastExitCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in helper is a shell script")
	}
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		installer := installerText(t, "install.ps1", f)
		dir := filepath.Join(t.TempDir(), "bin")
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "af-ssh-helper.exe"), []byte("#!/bin/sh\necho 'af-ssh-helper 9.0.0'\n"), 0o755)
		out := runPSSession(t, shell, f, installer, []string{"AF_SSH_HELPER_DIR=" + dir},
			psStep{"unset0", psSnapshot},
			psStep{"refused1", "iex $installerText"},
			psStep{"unset1", psSnapshot},
			psStep{"preset", "$global:LASTEXITCODE = 42"},
			psStep{"snap42", psSnapshot},
			psStep{"refused2", "iex $installerText"},
			psStep{"after42", psSnapshot},
		)
		for _, l := range []string{"refused1", "refused2"} {
			if v, ok := psLine(out, l, "THROWN"); !ok || !strings.Contains(v, "newer than") {
				t.Errorf("%s: the downgrade was not refused through iex (%q):\n%s", l, v, out)
			}
		}
		if v := needLine(t, out, "unset1", "OUT"); !strings.Contains(v, "exitcode=<unset>") {
			t.Errorf("$LASTEXITCODE appeared in the session: %s", v)
		}
		if v := needLine(t, out, "after42", "OUT"); !strings.Contains(v, "exitcode=42") {
			t.Errorf("$LASTEXITCODE was not put back to 42: %s", v)
		}
		sameSnapshot(t, out, "unset0", "unset1")
		sameSnapshot(t, out, "snap42", "after42")
	})
}

// -AddToPath cannot be passed through iex, so the environment variable does the same, and the
// script block form takes the parameter. A run with neither prints the command instead.
func TestInstallPSAddToPathThroughIexAndScriptBlock(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		installer := installerText(t, "install.ps1", f)
		cases := []struct {
			name, code string
			added      bool
		}{
			{"neither", "iex $installerText", false},
			{"env", "$env:AF_SSH_HELPER_ADD_TO_PATH = '1'; try { iex $installerText } finally { Remove-Item Env:AF_SSH_HELPER_ADD_TO_PATH }", true},
			{"scriptblock", "& ([scriptblock]::Create($installerText)) -AddToPath", true},
			{"scriptblock without the switch", "& ([scriptblock]::Create($installerText))", false},
		}
		for _, c := range cases {
			// A new directory each time: one that is already on the PATH prints neither message.
			dir := filepath.Join(t.TempDir(), "bin")
			out := runPSSession(t, shell, f, installer, []string{"AF_SSH_HELPER_DIR=" + dir}, psStep{"run", c.code})
			if v, ok := psLine(out, "run", "THROWN"); ok {
				t.Fatalf("%s: failed: %s\n%s", c.name, v, out)
			}
			added := strings.Contains(out, "to your user PATH; open a new terminal")
			// Not "...PATH.\n": the output lines end in CRLF on Windows.
			hint := strings.Contains(out, "For this PowerShell window only:")
			if added != c.added || hint == c.added {
				t.Errorf("%s: added=%v hint=%v, want added=%v:\n%s", c.name, added, hint, c.added, out)
			}
		}
	})
}

// A transfer that stops anywhere before the end of the script leaves iex with something it
// cannot parse, so nothing runs: nothing requested, nothing written.
func TestInstallPSCutAnywhereRunsNothing(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		script := installerText(t, "install.ps1", f)
		// The block ends at the last "}" line and takes its arguments after it: a prefix that
		// reaches the closing brace is a whole script.
		closeAt := strings.LastIndex(script, "\n}") + 2
		if closeAt < 2 || !strings.HasSuffix(strings.TrimSpace(script), "} @args") {
			t.Fatal("install.ps1 must end with the block's closing brace and @args")
		}
		cuts := t.TempDir()
		offsets := cutOffsets(script, closeAt)
		for i, n := range offsets {
			if err := os.WriteFile(filepath.Join(cuts, fmt.Sprintf("cut-%05d.ps1", i)), []byte(script[:n]), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		dir := filepath.Join(t.TempDir(), "bin")
		code := fmt.Sprintf("$n = 0; foreach ($c in Get-ChildItem -LiteralPath '%s' -File) { $n++; try { iex ([IO.File]::ReadAllText($c.FullName)) } catch { } }; \"cut $n prefixes\"", cuts)
		installed := "Test-Path -LiteralPath (Join-Path $env:AF_SSH_HELPER_DIR 'af-ssh-helper.exe')"
		hits := f.hits.Load()
		out := runPSSession(t, shell, f, script, []string{"AF_SSH_HELPER_DIR=" + dir},
			psStep{"cuts", code},
			psStep{"installed", installed})
		// Anything else a cut printed is reported by the checks below; the count line is the
		// last thing the step prints.
		if !strings.Contains(out, fmt.Sprintf("[cuts] OUT: cut %d prefixes", len(offsets))) {
			t.Fatalf("the cuts did not all run:\n%s", out)
		}
		if got := f.hits.Load() - hits; got != 0 {
			t.Errorf("the cut scripts made %d request(s) to the channel", got)
		}
		if v := needLine(t, out, "installed", "OUT"); v != "False" {
			t.Errorf("a cut script installed something (%s)", v)
		}
		if _, err := os.Stat(dir); err == nil {
			t.Error("a cut script created the install directory")
		}
		// Positive control with the same harness: the whole script does install.
		out = runPSSession(t, shell, f, script, []string{"AF_SSH_HELPER_DIR=" + dir},
			psStep{"whole", "iex $installerText"},
			psStep{"installed", installed})
		if v := needLine(t, out, "installed", "OUT"); v != "True" || f.hits.Load() == hits {
			t.Errorf("the whole script did not install, so the cuts prove nothing (%s):\n%s", v, out)
		}
		t.Logf("%d cuts, none acted", len(offsets))
	})
}
