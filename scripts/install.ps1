[CmdletBinding()]
param(
    [string]$Version = "",
    [string]$InstallDir = "",
    [string]$Repo = "",
    [switch]$FromSource,
    [switch]$NoPathUpdate
)

$ErrorActionPreference = "Stop"

# Ensure TLS 1.2 is enabled on Windows PowerShell 5.1.
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # Ignore on platforms where SecurityProtocol is managed automatically.
}

if ([string]::IsNullOrWhiteSpace($Version)) {
    if (-not [string]::IsNullOrWhiteSpace($env:PEBBLE_VERSION)) {
        $Version = $env:PEBBLE_VERSION
    } else {
        $Version = "latest"
    }
}

if ([string]::IsNullOrWhiteSpace($InstallDir)) {
    if (-not [string]::IsNullOrWhiteSpace($env:PEBBLE_INSTALL_DIR)) {
        $InstallDir = $env:PEBBLE_INSTALL_DIR
    } else {
        $InstallDir = Join-Path $env:LOCALAPPDATA "Programs\pebble\bin"
    }
}

if ([string]::IsNullOrWhiteSpace($Repo)) {
    if (-not [string]::IsNullOrWhiteSpace($env:PEBBLE_REPO)) {
        $Repo = $env:PEBBLE_REPO
    } else {
        $Repo = "zulandar/pebble"
    }
}

function Get-TargetArch {
    try {
        $osArch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
        switch ($osArch) {
            "x64"   { return "amd64" }
            "arm64" { return "arm64" }
        }
    } catch {
        # Fallback to environment variable on older PowerShell 5.1 hosts.
    }

    $procArch = ""
    if ($env:PROCESSOR_ARCHITECTURE) {
        $procArch = $env:PROCESSOR_ARCHITECTURE.ToUpperInvariant()
    }
    switch ($procArch) {
        "AMD64" { return "amd64" }
        "ARM64" { return "arm64" }
        default { throw "Unsupported Windows architecture '$procArch'. Only amd64 and arm64 are supported." }
    }
}

function Find-LocalRepoRoot {
    $candidates = @((Get-Location).Path)
    if (-not [string]::IsNullOrWhiteSpace($PSScriptRoot)) {
        $parent = Split-Path -Parent $PSScriptRoot
        if ($parent) {
            $candidates += $parent
        }
    }
    foreach ($dir in $candidates) {
        if ((Test-Path (Join-Path $dir "go.mod")) -and (Test-Path (Join-Path $dir "cmd\pb\main.go"))) {
            return $dir
        }
    }
    return $null
}

function Update-UserPath {
    param([string]$TargetDir)

    $normalizedTarget = $TargetDir.TrimEnd('\', '/')
    $currentUserPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $entries = @()
    if (-not [string]::IsNullOrEmpty($currentUserPath)) {
        $entries = $currentUserPath -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) }
    }

    $alreadyPresent = $false
    foreach ($entry in $entries) {
        if ($entry.Trim().TrimEnd('\', '/').Equals($normalizedTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
            $alreadyPresent = $true
            break
        }
    }

    if (-not $alreadyPresent) {
        $newEntries = @($entries) + @($TargetDir)
        $newUserPath = $newEntries -join ';'
        [Environment]::SetEnvironmentVariable("Path", $newUserPath, "User")
        Write-Host "Added '$TargetDir' to your User PATH (open a new terminal if 'pb' is not immediately found)."
    }

    # Also update current session PATH idempotently.
    $sessionEntries = @()
    if (-not [string]::IsNullOrEmpty($env:Path)) {
        $sessionEntries = $env:Path -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) }
    }
    $inSession = $false
    foreach ($entry in $sessionEntries) {
        if ($entry.Trim().TrimEnd('\', '/').Equals($normalizedTarget, [System.StringComparison]::OrdinalIgnoreCase)) {
            $inSession = $true
            break
        }
    }
    if (-not $inSession) {
        if ([string]::IsNullOrEmpty($env:Path)) {
            $env:Path = $TargetDir
        } else {
            $env:Path = "$env:Path;$TargetDir"
        }
    }
}

$tempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("pebble-install-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $tempDir -Force | Out-Null

try {
    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $destBin = Join-Path $InstallDir "pb.exe"

    if ($FromSource) {
        if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
            throw "Go toolchain ('go') is required for -FromSource installation. Install Go 1.23+ from https://go.dev/dl/."
        }

        $localRoot = Find-LocalRepoRoot
        $prevCgo = $env:CGO_ENABLED
        $prevGoBin = $env:GOBIN
        try {
            $env:CGO_ENABLED = "0"
            if ($localRoot) {
                Write-Host "Building pb.exe from local checkout at $localRoot..."
                $ver = "dev"
                $commit = "none"
                $dateStr = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
                if (Get-Command git -ErrorAction SilentlyContinue) {
                    try {
                        $tag = (& git -C $localRoot describe --tags --exact-match 2>$null)
                        if ($LASTEXITCODE -eq 0 -and -not [string]::IsNullOrWhiteSpace($tag)) {
                            $ver = $tag.Trim()
                        }
                    } catch {}
                    try {
                        $sha = (& git -C $localRoot rev-parse --short HEAD 2>$null)
                        if ($LASTEXITCODE -eq 0 -and -not [string]::IsNullOrWhiteSpace($sha)) {
                            $commit = $sha.Trim()
                        }
                    } catch {}
                }

                $module = "github.com/$Repo"
                $goModFirstLine = (Get-Content -Path (Join-Path $localRoot "go.mod") -TotalCount 1)
                if ($goModFirstLine -match '^module\s+(\S+)') {
                    $module = $Matches[1]
                }

                $ldflags = "-s -w -X $module/internal/version.Version=$ver -X $module/internal/version.Commit=$commit -X $module/internal/version.Date=$dateStr"
                $tmpOut = Join-Path $InstallDir "pb.exe.tmp"

                Push-Location $localRoot
                try {
                    & go build -ldflags $ldflags -o $tmpOut ./cmd/pb
                    if ($LASTEXITCODE -ne 0) {
                        throw "go build failed with exit code $LASTEXITCODE"
                    }
                } finally {
                    Pop-Location
                }
                Move-Item -Path $tmpOut -Destination $destBin -Force
            } else {
                $installRef = $Version
                if ([string]::IsNullOrWhiteSpace($installRef)) {
                    $installRef = "latest"
                }
                $pkg = "github.com/$Repo/cmd/pb@$installRef"
                Write-Host "Installing pb.exe via 'go install $pkg'..."
                $env:GOBIN = $InstallDir
                & go install $pkg
                if ($LASTEXITCODE -ne 0) {
                    throw "go install failed with exit code $LASTEXITCODE"
                }
            }
        } finally {
            $env:CGO_ENABLED = $prevCgo
            $env:GOBIN = $prevGoBin
        }
    } else {
        $arch = Get-TargetArch
        $headers = @{ "User-Agent" = "pebble-installer" }

        $resolvedTag = $Version
        if ($resolvedTag -eq "latest") {
            $apiUrl = "https://api.github.com/repos/$Repo/releases/latest"
            Write-Host "Resolving latest release for $Repo..."
            try {
                $release = Invoke-RestMethod -Uri $apiUrl -Headers $headers
                $resolvedTag = $release.tag_name
            } catch {
                throw "Failed to resolve latest GitHub release for '$Repo' ($($_.Exception.Message)). If no release is published yet, re-run with -FromSource to build locally with Go."
            }
            if ([string]::IsNullOrWhiteSpace($resolvedTag)) {
                throw "No GitHub release tag found for '$Repo'. Re-run with -FromSource to build locally with Go."
            }
        }

        $verNoV = $resolvedTag.TrimStart('v')
        $archiveName = "pebble_${verNoV}_windows_${arch}.zip"
        $baseUrl = "https://github.com/$Repo/releases/download/$resolvedTag"
        $archiveUrl = "$baseUrl/$archiveName"
        $checksumsUrl = "$baseUrl/checksums.txt"

        $zipPath = Join-Path $tempDir $archiveName
        $checksumsPath = Join-Path $tempDir "checksums.txt"

        Write-Host "Downloading $archiveName ($resolvedTag)..."
        try {
            Invoke-WebRequest -Uri $archiveUrl -OutFile $zipPath -Headers $headers -UseBasicParsing
            Invoke-WebRequest -Uri $checksumsUrl -OutFile $checksumsPath -Headers $headers -UseBasicParsing
        } catch {
            throw "Failed to download release artifacts from $baseUrl ($($_.Exception.Message)). Verify the release tag or re-run with -FromSource."
        }

        $expectedHash = $null
        foreach ($line in (Get-Content -Path $checksumsPath)) {
            if ($line -match '^([0-9a-fA-F]{64})\s+\*?(.+)$') {
                $fileCandidate = $Matches[2].Trim()
                if ($fileCandidate -eq $archiveName) {
                    $expectedHash = $Matches[1].ToLowerInvariant()
                    break
                }
            }
        }
        if ([string]::IsNullOrWhiteSpace($expectedHash)) {
            throw "Checksum entry for '$archiveName' not found in checksums.txt."
        }

        $actualHash = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw "SHA256 mismatch for ${archiveName}: expected $expectedHash, got $actualHash"
        }
        Write-Host "Verified SHA256 checksum ($actualHash)."

        $extractDir = Join-Path $tempDir "extract"
        Expand-Archive -Path $zipPath -DestinationPath $extractDir -Force

        $extractedBin = Join-Path $extractDir "pb.exe"
        if (-not (Test-Path $extractedBin)) {
            throw "Expected pb.exe inside $archiveName, but it was not found."
        }

        $tmpDest = Join-Path $InstallDir "pb.exe.tmp"
        Copy-Item -Path $extractedBin -Destination $tmpDest -Force
        Move-Item -Path $tmpDest -Destination $destBin -Force
    }

    if (-not $NoPathUpdate) {
        Update-UserPath -TargetDir $InstallDir
    }

    Write-Host ""
    Write-Host "Installed pb.exe to $destBin"
    & $destBin version
    Write-Host ""
    Write-Host "Next steps:"
    Write-Host "  pb init             # Initialize Pebble in a Git repository"
    Write-Host "  pb skill install    # Install the embedded agent SKILL.md"
} finally {
    if (Test-Path $tempDir) {
        Remove-Item -Path $tempDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
