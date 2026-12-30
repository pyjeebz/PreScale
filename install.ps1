# Installs PreScale for the current user on Windows. It never asks for administrator rights.
#
#   irm https://prescale.dev/install.ps1 | iex
#
# Settings, all optional, as environment variables:
#   PRESCALE_VERSION       the release to install, such as v0.1.0 (default: the newest)
#   PRESCALE_INSTALL_DIR   where to put it (default: %LOCALAPPDATA%\Programs\prescale)
#   PRESCALE_NO_PATH       set to 1 to leave your PATH alone
#   PRESCALE_RELEASES_URL  where releases are, for a mirror or a test

# Everything is in a function, so that a download cut off half way does nothing. It never
# calls exit, because that would close the window it was pasted into.
function Install-PreScale {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # the progress bar makes old PowerShells very slow

    if ($PSVersionTable.PSVersion.Major -ge 6 -and -not $IsWindows) {
        throw 'prescale: this installer is for Windows. On Linux and macOS, use install.sh.'
    }
    # The processor of the machine, even when this PowerShell is made for another one.
    $machine = (Get-ItemProperty 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment').PROCESSOR_ARCHITECTURE
    $arch = switch ($machine) {
        'AMD64' { 'amd64' }
        'ARM64' { 'arm64' }
        default { throw "prescale: there is no build for $machine processors, only for AMD64 and ARM64." }
    }

    $dir = $env:PRESCALE_INSTALL_DIR
    if (-not $dir) { $dir = Join-Path $env:LOCALAPPDATA 'Programs\prescale' }
    $releases = $env:PRESCALE_RELEASES_URL
    if (-not $releases) { $releases = 'https://github.com/pyjeebz/PreScale/releases' }
    $version = $env:PRESCALE_VERSION
    if ($version) {
        $version = 'v' + ($version -replace '^v', '')
        $url = "$releases/download/$version"
        $missing = "Is there a release called ${version}? See $releases"
        $what = $version
    } else {
        $url = "$releases/latest/download"
        $missing = "Can this machine reach GitHub? See $releases"
        $what = '(newest release)'
    }
    $file = "prescale_windows_$arch.zip"

    # Windows PowerShell 5.1 may not offer TLS 1.2 by itself, and GitHub needs it.
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('prescale-' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        Write-Host "downloading PreScale $what for windows/$arch"
        foreach ($name in 'checksums.txt', $file) {
            try {
                Invoke-WebRequest -UseBasicParsing -Uri "$url/$name" -OutFile (Join-Path $tmp $name)
            } catch {
                throw "prescale: couldn't download $url/$name ($($_.Exception.Message)) $missing"
            }
        }

        $want = Get-Content (Join-Path $tmp 'checksums.txt') |
            ForEach-Object { , ($_ -split '\s+') } |
            Where-Object { $_[1] -eq $file } |
            ForEach-Object { $_[0] } |
            Select-Object -First 1
        if (-not $want) { throw "prescale: checksums.txt doesn't list $file, so the download can't be checked. Nothing was installed." }
        # Not Get-FileHash and Expand-Archive: Windows PowerShell can't find those when it was
        # started by a program that PowerShell 7 started.
        $sha256 = [Security.Cryptography.SHA256]::Create()
        $got = [BitConverter]::ToString($sha256.ComputeHash([IO.File]::ReadAllBytes((Join-Path $tmp $file)))) -replace '-', ''
        if ($got -ne $want) { throw "prescale: the checksum of $file is wrong. Nothing was installed.`n  want $want`n  got  $got" }

        Add-Type -AssemblyName System.IO.Compression.FileSystem
        [IO.Compression.ZipFile]::ExtractToDirectory((Join-Path $tmp $file), (Join-Path $tmp 'files'))
        $new = Join-Path $tmp 'files\prescale.exe'
        if (-not (Test-Path $new)) { throw "prescale: $file doesn't hold prescale.exe. Nothing was installed." }
        $says = & $new version
        if ($LASTEXITCODE -ne 0) { throw "prescale: the downloaded program doesn't run on this machine. Nothing was installed." }

        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        $target = Join-Path $dir 'prescale.exe'
        # Leftovers from the last update, if nothing uses them any more.
        Get-ChildItem -Path $dir -Filter 'prescale-old-*.exe' | Remove-Item -Force -ErrorAction SilentlyContinue
        if (Test-Path $target) {
            # A coding agent may be running the old one. Windows doesn't let go of it then, but
            # it can be renamed.
            $old = Join-Path $dir ('prescale-old-' + [Guid]::NewGuid().ToString('N') + '.exe')
            Move-Item -Path $target -Destination $old
            try {
                Move-Item -Path $new -Destination $target
            } catch {
                Move-Item -Path $old -Destination $target
                throw
            }
            Remove-Item -Path $old -Force -ErrorAction SilentlyContinue
        } else {
            Move-Item -Path $new -Destination $target
        }
        Write-Host "installed $says in $dir"
    } finally {
        Remove-Item -Path $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }

    if ($env:PRESCALE_NO_PATH -ne '1' -and (Add-PreScaleToPath $dir)) {
        Write-Host "added $dir to your PATH. Terminals that are already open, other than this one, need a restart."
    }
    if (($env:Path -split ';') -notcontains $dir) {
        if ($env:PRESCALE_NO_PATH -eq '1') {
            Write-Host "note: $dir isn't on your PATH, so start it as $target"
            return
        }
        $env:Path = "$env:Path;$dir"
    }
    $found = (Get-Command prescale -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1).Source
    if ($found -and $found -ne $target) { Write-Host "note: another prescale comes first on your PATH: $found" }
}

# Adds a folder to the user's PATH for good, and says whether it had to. It reads and writes
# the registry itself: [Environment]::SetEnvironmentVariable would replace entries such as
# %USERPROFILE%\bin by what they stand for today.
function Add-PreScaleToPath([string]$Dir) {
    # Only tests set PRESCALE_TEST_KEY, so that they don't touch a real PATH.
    $name = if ($env:PRESCALE_TEST_KEY) { $env:PRESCALE_TEST_KEY } else { 'Environment' }
    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey($name)
    try {
        $path = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
        $entries = @($path -split ';' | Where-Object { $_ })
        $known = $entries | ForEach-Object { [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\') }
        if ($known -contains $Dir.TrimEnd('\')) { return $false }
        $key.SetValue('Path', (($entries + $Dir) -join ';'), 'ExpandString')
    } finally {
        $key.Close()
    }
    # Setting any variable this way tells running programs, such as Explorer, to look again.
    [Environment]::SetEnvironmentVariable('PRESCALE_INSTALLED', $null, 'User')
    return $true
}

Install-PreScale
