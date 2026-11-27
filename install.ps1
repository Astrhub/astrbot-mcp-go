#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$Version = $env:ASTRBOT_MCP_VERSION,
    [string]$InstallDir = $env:ASTRBOT_MCP_INSTALL_DIR,
    [string]$Repo = $env:ASTRBOT_MCP_REPO
)

$ErrorActionPreference = "Stop"
if (-not $Repo) { $Repo = "Astrhub/astrbot-mcp-go" }
if (-not $Version) { $Version = "latest" }
if (-not $InstallDir) { $InstallDir = Join-Path $HOME ".astrbot-mcp\bin" }
$ReleaseBaseUrl = $env:ASTRBOT_MCP_RELEASE_BASE_URL
if (-not $ReleaseBaseUrl) { $ReleaseBaseUrl = "https://github.com/$Repo/releases" }
$InstallDirSpecified = $PSBoundParameters.ContainsKey("InstallDir") -or [bool]$env:ASTRBOT_MCP_INSTALL_DIR
$TempBinary = $null

function Finish-Install([string]$Action) {
    $installedVersion = [string](& (Join-Path $InstallDir "astrbot-mcp.exe") version)
    if ($script:Version -ne "latest" -and $installedVersion -ne $script:Version) {
        throw "Installed version $installedVersion does not match requested tag $script:Version"
    }
    Write-Output "$Action astrbot-mcp $installedVersion at $(Join-Path $InstallDir 'astrbot-mcp.exe')"
    if (($env:Path -split ";") -notcontains $InstallDir) {
        Write-Output ('Add it to PATH: $env:Path = "{0};$env:Path"' -f $InstallDir)
    }
}

function Download-File([string]$Uri, [string]$OutFile) {
    for ($attempt = 1; $attempt -le 3; $attempt++) {
        try {
            Invoke-WebRequest -Uri $Uri -OutFile $OutFile -Headers @{ "User-Agent" = "astrbot-mcp-installer" }
            return
        }
        catch {
            if ($attempt -eq 3) { throw }
            Start-Sleep -Seconds $attempt
        }
    }
}

if ($Version -ne "latest" -and -not $Version.StartsWith("v")) {
    $Version = "v$Version"
}
if ($Version -notmatch '^[A-Za-z0-9._-]+$') {
    throw "Invalid release tag: $Version"
}

$Arch = $env:PROCESSOR_ARCHITECTURE
switch ($Arch) {
    "AMD64" { $GoArch = "amd64" }
    "ARM64" { $GoArch = "arm64" }
    default { throw "Unsupported Windows CPU architecture: $Arch" }
}

if (-not $InstallDirSpecified) {
    $existingCommand = Get-Command "astrbot-mcp" -ErrorAction SilentlyContinue
    if ($existingCommand) {
        $InstallDir = Split-Path -Parent $existingCommand.Path
    }
}
$ExistingBinary = Join-Path $InstallDir "astrbot-mcp.exe"
if (Test-Path $ExistingBinary -PathType Leaf) {
    if ($Version -eq "latest") {
        & $ExistingBinary upgrade --repo $Repo
    }
    else {
        & $ExistingBinary upgrade --repo $Repo --version $Version
    }
    if ($LASTEXITCODE -ne 0) { throw "astrbot-mcp upgrade failed with exit code $LASTEXITCODE" }
    Finish-Install "Updated"
    return
}

if ($Version -eq "latest") {
    $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers @{ "User-Agent" = "astrbot-mcp-installer" }
    $Version = [string]$release.tag_name
    if (-not $Version) { throw "Could not resolve the latest release tag" }
}

$Archive = "astrbot-mcp_${Version}_windows_${GoArch}.zip"
$Checksums = "astrbot-mcp_${Version}_SHA256SUMS.txt"
$WorkDir = Join-Path ([IO.Path]::GetTempPath()) ("astrbot-mcp-install-" + [Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $WorkDir | Out-Null

try {
    Download-File "$ReleaseBaseUrl/download/$Version/$Archive" (Join-Path $WorkDir $Archive)
    Download-File "$ReleaseBaseUrl/download/$Version/$Checksums" (Join-Path $WorkDir $Checksums)

    $Expected = $null
    foreach ($line in [IO.File]::ReadLines((Join-Path $WorkDir $Checksums))) {
        $parts = $line.Trim() -split '\s+'
        if ($parts.Count -ge 2 -and $parts[1].TrimStart("*") -eq $Archive) {
            $Expected = $parts[0]
            break
        }
    }
    if (-not $Expected) { throw "Checksum entry not found for $Archive" }
    $Actual = (Get-FileHash -Algorithm SHA256 (Join-Path $WorkDir $Archive)).Hash
    if ($Actual -ne $Expected) { throw "SHA256 mismatch for $Archive" }

    Expand-Archive -Path (Join-Path $WorkDir $Archive) -DestinationPath $WorkDir
    $ExtractedBinary = Join-Path $WorkDir "astrbot-mcp.exe"
    if (-not (Test-Path $ExtractedBinary -PathType Leaf)) { throw "Archive did not contain astrbot-mcp.exe" }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $TempBinary = Join-Path $InstallDir ".astrbot-mcp.tmp-$PID.exe"
    Copy-Item $ExtractedBinary $TempBinary
    Move-Item -Force $TempBinary $ExistingBinary
    $TempBinary = $null
    Finish-Install "Installed"
}
finally {
    if ($TempBinary -and (Test-Path $TempBinary)) { Remove-Item -Force $TempBinary }
    if (Test-Path $WorkDir) { Remove-Item -Recurse -Force $WorkDir }
}
