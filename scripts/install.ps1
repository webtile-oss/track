# Install the webtile-track binary from a GitHub release on Windows, verifying its SHA-256 checksum
# first, then connect it to agent tools with "webtile-track setup".
#
# For installing multiple Webtile products together, use the unified installer instead:
#   irm https://webtile.sh/install.ps1 | iex
#
# Standalone usage, in Windows PowerShell 5.1 or PowerShell 7:
#   irm https://raw.githubusercontent.com/webtile-oss/track/main/scripts/install.ps1 | iex
#
# Environment variables:
#   VERSION      Release to install, with or without leading v. Default: latest release.
#   INSTALL_DIR  Destination folder. Default: $env:LOCALAPPDATA\Programs\webtile-track.
#   BASE_URL     Directory URL holding the release archive and checksums.txt.
#   NO_SETUP     Set to 1 to skip "webtile-track setup".
#   ALLOW_ROOT   Set to 1 to allow running as Administrator. Default: refused.
#   FORCE        Set to 1 to replace a webtile-track.exe owned by Scoop, or to overwrite an existing file
#                that is not webtile-track.
& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'

    $WebtileTrackRepository = 'webtile-oss/track'
    $LatestReleaseApi = "https://api.github.com/repos/$WebtileTrackRepository/releases/latest"
    $ReleaseBaseUrl = "https://github.com/$WebtileTrackRepository/releases/download"

    function Get-WebtileTrackArch {
        $raw = $env:PROCESSOR_ARCHITEW6432
        if ([string]::IsNullOrEmpty($raw)) { $raw = $env:PROCESSOR_ARCHITECTURE }
        if ([string]::IsNullOrEmpty($raw)) { $raw = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString() }
        switch ($raw.ToUpperInvariant()) {
            'AMD64' { return 'amd64' }
            'X64' { return 'amd64' }
            'ARM64' { return 'arm64' }
            default { throw "unsupported architecture: $raw" }
        }
    }

    function Get-WebtileTrackVersion {
        if (-not [string]::IsNullOrEmpty($env:VERSION)) {
            return $env:VERSION.TrimStart('v')
        }
        $release = Invoke-RestMethod -Uri $LatestReleaseApi -UseBasicParsing
        $tag = [string]$release.tag_name
        if ([string]::IsNullOrEmpty($tag)) { throw 'could not read the latest release version from the GitHub API' }
        return $tag.TrimStart('v')
    }

    function Get-WebtileTrackFile([string]$Url, [string]$Path, [bool]$HttpsOnly) {
        if ($HttpsOnly -and -not $Url.StartsWith('https://', [System.StringComparison]::OrdinalIgnoreCase)) {
            throw "refusing non-HTTPS URL: $Url"
        }
        try {
            Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $Path
        }
        catch {
            throw "download failed: $Url ($($_.Exception.Message))"
        }
    }

    function Get-ExpectedSha256([string]$ChecksumsPath, [string]$AssetName) {
        $found = @()
        foreach ($line in Get-Content -LiteralPath $ChecksumsPath) {
            if ($line -match '^([0-9a-fA-F]{64})\s+\*?(.+?)\s*$' -and $Matches[2] -eq $AssetName) {
                $found += $Matches[1].ToLowerInvariant()
            }
        }
        if ($found.Count -ne 1) { throw "checksums.txt has no unique entry for $AssetName" }
        return $found[0]
    }

    function Test-WebtileTrackOwnedBinary([string]$Path) {
        # Go binaries embed the module path, which install.sh checks for in the same way.
        $text = [System.Text.Encoding]::ASCII.GetString([System.IO.File]::ReadAllBytes($Path))
        return $text.Contains('github.com/webtile-oss/track')
    }

    function Test-WebtileTrackElevated {
        if ([System.Environment]::OSVersion.Platform -ne [System.PlatformID]::Win32NT) { return $false }
        $identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
        $principal = New-Object System.Security.Principal.WindowsPrincipal($identity)
        return $principal.IsInRole([System.Security.Principal.WindowsBuiltInRole]::Administrator)
    }

    function Add-WebtileTrackUserPath([string]$Folder) {
        if ([System.Environment]::OSVersion.Platform -ne [System.PlatformID]::Win32NT) { return $false }
        $wanted = $Folder.TrimEnd('\', '/')
        $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
        try {
            $raw = [string]$key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
            $entries = @($raw -split ';' | Where-Object { $_ -ne '' })
            foreach ($entry in $entries) {
                $expanded = [Environment]::ExpandEnvironmentVariables($entry)
                if (($entry.TrimEnd('\', '/') -ieq $wanted) -or ($expanded.TrimEnd('\', '/') -ieq $wanted)) { return $false }
            }
            $newPath = (@($entries) + $Folder) -join ';'
            $key.SetValue('Path', $newPath, [Microsoft.Win32.RegistryValueKind]::ExpandString)
        }
        finally {
            $key.Close()
        }
        [Environment]::SetEnvironmentVariable('WEBTILE_TRACK_PATH_REFRESH', '1', 'User')
        [Environment]::SetEnvironmentVariable('WEBTILE_TRACK_PATH_REFRESH', $null, 'User')
        return $true
    }

    function Install-WebtileTrackBinary([string]$Binary, [string]$Dest) {
        $old = "$Dest.old"
        if (Test-Path -LiteralPath $Dest -PathType Leaf) {
            Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
            if (Test-Path -LiteralPath $old) { throw "$old is in use; close webtile-track and run the install again" }
            Move-Item -LiteralPath $Dest -Destination $old -Force
        }
        try {
            Copy-Item -LiteralPath $Binary -Destination $Dest -Force
        }
        catch {
            if (Test-Path -LiteralPath $old -PathType Leaf) {
                Remove-Item -LiteralPath $Dest -Force -ErrorAction SilentlyContinue
                Move-Item -LiteralPath $old -Destination $Dest -Force
            }
            throw
        }
        Remove-Item -LiteralPath $old -Force -ErrorAction SilentlyContinue
    }

    function Invoke-WebtileTrackInstall {
        $arch = Get-WebtileTrackArch
        if (Test-WebtileTrackElevated) {
            if ($env:ALLOW_ROOT -ne '1') {
                throw 'refusing to run as Administrator; run it from your own account, or set ALLOW_ROOT=1'
            }
            Write-Warning 'running as Administrator because ALLOW_ROOT=1; the agents of this account will be configured'
        }

        $version = Get-WebtileTrackVersion
        $releaseArch = $arch
        if ($arch -eq 'arm64') {
            $releaseArch = 'amd64'
            Write-Output 'Windows ARM64 has no arm64 archive; installing the amd64 build, which runs under emulation.'
        }
        $asset = "webtile-track_${version}_windows_${releaseArch}.zip"
        $baseUrl = $env:BASE_URL
        $httpsOnly = [string]::IsNullOrEmpty($baseUrl)
        if ($httpsOnly) { $baseUrl = "$ReleaseBaseUrl/v$version" }
        $baseUrl = $baseUrl.TrimEnd('/')

        $installDir = $env:INSTALL_DIR
        if ([string]::IsNullOrEmpty($installDir)) {
            if ([string]::IsNullOrEmpty($env:LOCALAPPDATA)) { throw 'LOCALAPPDATA is not set; set INSTALL_DIR' }
            $installDir = Join-Path $env:LOCALAPPDATA 'Programs\webtile-track'
        }
        $dest = Join-Path $installDir 'webtile-track.exe'
        $onSessionPath = @($env:Path -split ';' | Where-Object { $_.TrimEnd('\', '/') -ieq $installDir.TrimEnd('\', '/') }).Count -gt 0

        $tmp = Join-Path ([IO.Path]::GetTempPath()) ('webtile-track-install-' + [guid]::NewGuid().ToString('N'))
        New-Item -ItemType Directory -Path $tmp | Out-Null
        try {
            $archive = Join-Path $tmp $asset
            $sums = Join-Path $tmp 'checksums.txt'
            Get-WebtileTrackFile "$baseUrl/$asset" $archive $httpsOnly
            Get-WebtileTrackFile "$baseUrl/checksums.txt" $sums $httpsOnly

            $expected = Get-ExpectedSha256 $sums $asset
            $actual = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant()
            if ($actual -ne $expected) { throw "SHA-256 mismatch for ${asset}: expected $expected, got $actual" }

            $extract = Join-Path $tmp 'extract'
            Expand-Archive -LiteralPath $archive -DestinationPath $extract -Force
            $binary = Join-Path $extract 'webtile-track.exe'
            if (-not (Test-Path -LiteralPath $binary -PathType Leaf)) { throw "archive $asset does not contain webtile-track.exe" }

            if (Test-Path -LiteralPath $dest -PathType Container) { throw "$dest is a folder; remove it or set INSTALL_DIR" }
            if ((Test-Path -LiteralPath $dest -PathType Leaf) -and ($dest -match '\\scoop\\') -and ($env:FORCE -ne '1')) {
                throw "$dest is owned by Scoop; upgrade with: scoop update webtile-track, or set FORCE=1"
            }
            if ((Test-Path -LiteralPath $dest -PathType Leaf) -and ($env:FORCE -ne '1') -and -not (Test-WebtileTrackOwnedBinary $dest)) {
                throw "$dest already exists and does not appear to be webtile-track; remove it or set FORCE=1 to overwrite"
            }
            New-Item -ItemType Directory -Force -Path $installDir | Out-Null
            Install-WebtileTrackBinary $binary $dest
        }
        finally {
            Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
        }

        Write-Output "installed webtile-track $version to $dest"

        $pathAdded = Add-WebtileTrackUserPath $installDir
        if ($pathAdded) {
            Write-Output "added $installDir to your user PATH; open a new terminal to use webtile-track elsewhere"
        }

        $setupStatus = 0
        if ($env:NO_SETUP -eq '1') {
            Write-Output 'setup skipped; run: webtile-track setup'
        }
        else {
            $setupArgs = @('setup')
            if ($env:ALLOW_ROOT -eq '1') {
                $setupArgs += '--allow-root'
            }
            & $dest @setupArgs
            $setupStatus = $LASTEXITCODE
        }
        if (-not $onSessionPath) {
            $env:Path = $env:Path + ';' + $installDir
        }
        if ($setupStatus -ne 0) { throw "webtile-track setup exited with status $setupStatus" }
    }

    Invoke-WebtileTrackInstall
}
