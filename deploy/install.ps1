# Andon (andon) Windows installer
# Usage: irm https://raw.githubusercontent.com/AwayerCode/Andon/main/deploy/install.ps1 | iex
# Optional environment variables:
#   ANDON_VERSION        Target version (e.g. v0.5.0 or 0.5.0); defaults to latest GitHub Release
#   ANDON_BINDIR         Install directory; defaults to $env:LOCALAPPDATA\Programs\andon\bin
#   ANDON_REPO           GitHub repository (owner/name); defaults to AwayerCode/Andon
#   ANDON_DOWNLOAD_BASE  Override download base URL (for mirrors or offline testing)

& {
    $ErrorActionPreference = 'Stop'
    Set-StrictMode -Version Latest

    try {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    } catch {
        # Ignore on platforms where SecurityProtocol does not need explicit TLS 1.2 configuration
    }

    function Get-AndonArch {
        $rawArch = $null
        try {
            $rawArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
        } catch {
            $rawArch = $null
        }
        if ([string]::IsNullOrWhiteSpace($rawArch)) {
            if (-not [string]::IsNullOrWhiteSpace($env:PROCESSOR_ARCHITEW6432)) {
                $rawArch = $env:PROCESSOR_ARCHITEW6432
            } else {
                $rawArch = $env:PROCESSOR_ARCHITECTURE
            }
        }
        if ([string]::IsNullOrWhiteSpace($rawArch)) {
            throw 'Could not determine Windows CPU architecture.'
        }

        switch ($rawArch.ToUpperInvariant()) {
            'X64'   { return 'amd64' }
            'AMD64' { return 'amd64' }
            'ARM64' { return 'arm64' }
            default { throw "Unsupported Windows CPU architecture: $rawArch (supported: amd64, arm64)" }
        }
    }

    function Resolve-AndonVersion {
        param(
            [Parameter(Mandatory = $true)][string]$Repo,
            [string]$VersionInput
        )

        $ver = $null
        if (-not [string]::IsNullOrWhiteSpace($VersionInput)) {
            $ver = $VersionInput.Trim()
        } else {
            # Primary: resolve latest release via GitHub web redirect (no REST API rate-limit quota).
            $latestUrl = "https://github.com/$Repo/releases/latest"
            try {
                $req = [System.Net.HttpWebRequest]::Create($latestUrl)
                $req.Method = 'HEAD'
                $req.UserAgent = 'andon-installer'
                $req.AllowAutoRedirect = $false
                $resp = $null
                try {
                    $resp = $req.GetResponse()
                    $loc = $resp.Headers['Location']
                } catch [System.Net.WebException] {
                    if ($null -ne $_.Exception.Response) {
                        $resp = $_.Exception.Response
                        $loc = $resp.Headers['Location']
                    }
                } finally {
                    if ($null -ne $resp) { $resp.Close() }
                }
                if (-not [string]::IsNullOrWhiteSpace($loc) -and $loc -match '/releases/tag/([^/?#]+)') {
                    $ver = [System.Uri]::UnescapeDataString($Matches[1]).Trim()
                }
            } catch {
                $ver = $null
            }

            if ([string]::IsNullOrWhiteSpace($ver)) {
                $apiUrl = "https://api.github.com/repos/$Repo/releases/latest"
                $headers = @{
                    'Accept'     = 'application/vnd.github+json'
                    'User-Agent' = 'andon-installer'
                }
                $token = if (-not [string]::IsNullOrWhiteSpace($env:GH_TOKEN)) { $env:GH_TOKEN.Trim() } elseif (-not [string]::IsNullOrWhiteSpace($env:GITHUB_TOKEN)) { $env:GITHUB_TOKEN.Trim() } else { '' }
                if (-not [string]::IsNullOrWhiteSpace($token)) {
                    $headers['Authorization'] = "Bearer $token"
                }
                $release = Invoke-RestMethod -Uri $apiUrl -Headers $headers -UseBasicParsing
                if ($null -eq $release -or [string]::IsNullOrWhiteSpace([string]$release.tag_name)) {
                    throw "Could not determine latest release tag from $apiUrl"
                }
                $ver = ([string]$release.tag_name).Trim()
            }
        }

        if ($ver -match '[\s/\\]' -or $ver.Contains('..')) {
            throw "Invalid ANDON_VERSION: $ver"
        }
        if (-not $ver.StartsWith('v')) {
            $ver = "v$ver"
        }
        return $ver
    }

    function Get-RemoteFile {
        param(
            [Parameter(Mandatory = $true)][string]$Uri,
            [Parameter(Mandatory = $true)][string]$OutFile
        )

        if ($Uri.StartsWith('file://', [System.StringComparison]::OrdinalIgnoreCase)) {
            $localPath = ([System.Uri]$Uri).LocalPath
            if (-not (Test-Path -LiteralPath $localPath -PathType Leaf)) {
                throw "Local file not found: $localPath"
            }
            Copy-Item -LiteralPath $localPath -Destination $OutFile -Force
            return
        }

        $headers = @{ 'User-Agent' = 'andon-installer' }
        Invoke-WebRequest -Uri $Uri -OutFile $OutFile -Headers $headers -UseBasicParsing
    }

    function Get-ExpectedSha256 {
        param(
            [Parameter(Mandatory = $true)][string]$SumsPath,
            [Parameter(Mandatory = $true)][string]$TargetName
        )

        $lines = Get-Content -LiteralPath $SumsPath
        foreach ($line in $lines) {
            if ($line -match '^\s*([0-9a-fA-F]{64})\s+\*?(.+?)\s*$') {
                $hash = $Matches[1]
                $file = $Matches[2]
                if ($file -eq $TargetName) {
                    return $hash.ToLowerInvariant()
                }
            }
        }
        throw "Checksum entry for $TargetName not found in SHA256SUMS."
    }

    function Add-ToUserPath {
        param(
            [Parameter(Mandatory = $true)][string]$Dir
        )

        $normTarget = $Dir.Trim().TrimEnd('\', '/')

        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        $userEntries = @()
        if (-not [string]::IsNullOrEmpty($userPath)) {
            $userEntries = @($userPath -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
        }

        $inUserPath = $false
        foreach ($entry in $userEntries) {
            if ($entry.Trim().TrimEnd('\', '/').Equals($normTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
                $inUserPath = $true
                break
            }
        }

        if (-not $inUserPath) {
            if ($userEntries.Count -gt 0) {
                $newUserPath = ($userEntries + $normTarget) -join ';'
            } else {
                $newUserPath = $normTarget
            }
            [Environment]::SetEnvironmentVariable('Path', $newUserPath, 'User')
            Write-Host "Added $normTarget to User PATH."
        }

        $procEntries = @()
        if (-not [string]::IsNullOrEmpty($env:PATH)) {
            $procEntries = @($env:PATH -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
        }

        $inProcPath = $false
        foreach ($entry in $procEntries) {
            if ($entry.Trim().TrimEnd('\', '/').Equals($normTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
                $inProcPath = $true
                break
            }
        }

        if (-not $inProcPath) {
            if ($procEntries.Count -gt 0) {
                $env:PATH = ($procEntries + $normTarget) -join ';'
            } else {
                $env:PATH = $normTarget
            }
        }
    }

    $repo = if (-not [string]::IsNullOrWhiteSpace($env:ANDON_REPO)) { $env:ANDON_REPO.Trim() } else { 'AwayerCode/Andon' }
    if (-not [string]::IsNullOrWhiteSpace($env:ANDON_BINDIR)) {
        $binDir = $env:ANDON_BINDIR.Trim()
    } else {
        if ([string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) {
            throw 'LOCALAPPDATA is not set; specify ANDON_BINDIR to choose an install directory.'
        }
        $binDir = Join-Path $env:LOCALAPPDATA 'Programs\andon\bin'
    }

    $arch = Get-AndonArch
    $version = Resolve-AndonVersion -Repo $repo -VersionInput $env:ANDON_VERSION

    if (-not [string]::IsNullOrWhiteSpace($env:ANDON_DOWNLOAD_BASE)) {
        $baseUrl = $env:ANDON_DOWNLOAD_BASE.Trim().TrimEnd('/')
    } else {
        $baseUrl = "https://github.com/$repo/releases/download/$version"
    }

    $archiveName = "andon_${version}_windows_${arch}.zip"
    $archiveUrl = "$baseUrl/$archiveName"
    $sumsUrl = "$baseUrl/SHA256SUMS"

    $tempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("andon-install-" + [System.Guid]::NewGuid().ToString('N'))
    $stagedBin = $null

    try {
        New-Item -ItemType Directory -Path $tempDir -Force | Out-Null
        $archivePath = Join-Path $tempDir $archiveName
        $sumsPath = Join-Path $tempDir 'SHA256SUMS'
        $extractDir = Join-Path $tempDir 'extract'

        Write-Host "Installing andon $version (windows/$arch)..."
        Get-RemoteFile -Uri $archiveUrl -OutFile $archivePath
        Get-RemoteFile -Uri $sumsUrl -OutFile $sumsPath

        $expectedSha = Get-ExpectedSha256 -SumsPath $sumsPath -TargetName $archiveName
        $actualSha = (Get-FileHash -LiteralPath $archivePath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualSha -ne $expectedSha) {
            throw "SHA256 checksum mismatch for $archiveName (expected: $expectedSha, actual: $actualSha); aborting without modifying existing andon.exe."
        }
        Write-Host "SHA256 checksum verified: $actualSha"

        Expand-Archive -LiteralPath $archivePath -DestinationPath $extractDir -Force
        $extractedBin = Join-Path $extractDir 'andon.exe'
        if (-not (Test-Path -LiteralPath $extractedBin -PathType Leaf)) {
            throw "Archive $archiveName does not contain expected andon.exe binary."
        }

        New-Item -ItemType Directory -Path $binDir -Force | Out-Null
        $targetBin = Join-Path $binDir 'andon.exe'
        $stagedBin = Join-Path $binDir ('.andon.exe.tmp.' + [System.Guid]::NewGuid().ToString('N'))

        Copy-Item -LiteralPath $extractedBin -Destination $stagedBin -Force
        Move-Item -LiteralPath $stagedBin -Destination $targetBin -Force
        $stagedBin = $null

        Add-ToUserPath -Dir $binDir

        Write-Host "Installed andon to $targetBin"
        & $targetBin version

        Write-Host ''
        Write-Host 'Next steps in a target Git repository:'
        Write-Host '  andon init'
        Write-Host '  andon doctor'
        Write-Host 'If upgrading an existing repository, refresh project-level skills with:'
        Write-Host '  andon skill install --force'
    } finally {
        if ($null -ne $stagedBin -and (Test-Path -LiteralPath $stagedBin)) {
            Remove-Item -LiteralPath $stagedBin -Force -ErrorAction SilentlyContinue
        }
        if (Test-Path -LiteralPath $tempDir) {
            Remove-Item -LiteralPath $tempDir -Recurse -Force -ErrorAction SilentlyContinue
        }
    }
}
