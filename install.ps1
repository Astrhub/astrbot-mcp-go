#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$Version = $env:ASTRBOT_MCP_VERSION,
    [string]$InstallDir = $env:ASTRBOT_MCP_INSTALL_DIR,
    [string]$Repo = $env:ASTRBOT_MCP_REPO,
    [string]$ConfigDir = $env:ASTRBOT_MCP_CONFIG_DIR,
    [string]$AstrBotDir = $env:ASTRBOT_DIR,
    [string]$Url = $env:ASTRBOT_URL,
    [string]$AutoStart = $env:ASTRBOT_AUTO_START,
    [string]$Mode = $env:ASTRBOT_CAPABILITY_MODE,
    [switch]$Configure,
    [switch]$NoConfig,
    [switch]$NoModifyPath,
    [switch]$Yes,
    [switch]$Help
)

$ErrorActionPreference = "Stop"
$InformationPreference = "Continue"
$IsExecutedFromIex = $null -eq $MyInvocation.MyCommand.Path
if (-not $Version) { $Version = "latest" }
if (-not $Repo) { $Repo = "Astrhub/astrbot-mcp-go" }
if (-not $InstallDir) {
    $InstallDir = if ($env:XDG_BIN_HOME) { $env:XDG_BIN_HOME } else { Join-Path $HOME ".local\bin" }
}
if (-not $ConfigDir) { $ConfigDir = Join-Path $HOME ".astrbot-mcp" }
if (-not $Url) { $Url = "http://127.0.0.1:6185" }
if (-not $AutoStart) { $AutoStart = "manual" }
if (-not $Mode) { $Mode = "audit" }
$ReleaseBaseUrl = $env:ASTRBOT_MCP_RELEASE_BASE_URL
if (-not $ReleaseBaseUrl) { $ReleaseBaseUrl = "https://github.com/$Repo/releases" }
$ConfigureRequested = $Configure -or $PSBoundParameters.ContainsKey("ConfigDir") -or $PSBoundParameters.ContainsKey("AstrBotDir") -or $PSBoundParameters.ContainsKey("Url") -or $PSBoundParameters.ContainsKey("AutoStart") -or $PSBoundParameters.ContainsKey("Mode") -or $env:ASTRBOT_MCP_CONFIG_DIR -or $env:ASTRBOT_DIR -or $env:ASTRBOT_URL -or $env:ASTRBOT_AUTO_START -or $env:ASTRBOT_CAPABILITY_MODE
if ($NoConfig) { $ConfigureRequested = $false }
$NoModifyPath = $NoModifyPath -or [bool]$env:ASTRBOT_MCP_NO_MODIFY_PATH
$null = $Yes

function Show-Usage {
    Write-Output @"
Usage: install.ps1 [options]

Install the latest astrbot-mcp release to `$HOME\.local\bin. Existing
installations use the CLI's native upgrade command. No prompts are shown.

  -Version TAG       Install a specific tag (default: latest)
  -InstallDir PATH   Override the installation directory
  -Repo OWNER/NAME   Override the GitHub repository
  -Configure         Write optional .astrbot-mcp configuration
  -NoConfig          Do not write configuration (default)
  -ConfigDir PATH    Configuration directory (implies -Configure)
  -AstrBotDir PATH   AstrBot source directory (implies -Configure)
  -Url URL           AstrBot URL (implies -Configure)
  -AutoStart POLICY  manual, lazy, or eager (implies -Configure)
  -Mode MODE         audit, dev, or full (implies -Configure)
  -NoModifyPath      Do not update the user PATH
  -Yes               Accepted for unattended-install compatibility
"@
}

function Stop-Install([string]$Message) {
    Write-Error $Message -ErrorAction Continue
    if ($IsExecutedFromIex) {
        $global:LASTEXITCODE = 1
        break
    }
    exit 1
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

function Initialize-Config([string]$Binary) {
    if (-not $ConfigureRequested) { return }
    $initArgs = @("init", "--dir", $ConfigDir, "--url", $Url, "--mode", $Mode, "--auto-start", $AutoStart)
    if ($AstrBotDir) { $initArgs += @("--astrbot-dir", $AstrBotDir) }
    & $Binary @initArgs
    if ($LASTEXITCODE -ne 0) { throw "astrbot-mcp init failed with exit code $LASTEXITCODE" }
}

function Add-InstallDirToPath([string]$Directory) {
    if ($NoModifyPath) { return }
    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $directories = @($userPath -split ';' | Where-Object { $_ })
    if ($directories -contains $Directory) { return }
    $newPath = (@($Directory) + $directories) -join ';'
    [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
    $env:Path = "$Directory;$env:Path"
    Write-Information "Added $Directory to the user PATH. Restart your shell to use it everywhere."
}

function Finish-Install([string]$Binary, [string]$Action, [string]$ExpectedVersion) {
    $installedVersion = [string](& $Binary version)
    if ($ExpectedVersion -ne "latest" -and $installedVersion -ne $ExpectedVersion) {
        throw "Installed version $installedVersion does not match requested tag $ExpectedVersion"
    }
    Write-Information "$Action astrbot-mcp $installedVersion at $Binary"
}

function Get-Architecture {
    try {
        $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
    }
    catch {
        $arch = $env:PROCESSOR_ARCHITECTURE
    }
    switch ($arch) {
        "X64" { return "amd64" }
        "AMD64" { return "amd64" }
        "Arm64" { return "arm64" }
        "ARM64" { return "arm64" }
        default { throw "Unsupported Windows CPU architecture: $arch" }
    }
}

function Install-NewBinary([string]$Binary, [string]$GoArch, [string]$RequestedVersion) {
    $resolvedVersion = $RequestedVersion
    if ($resolvedVersion -eq "latest") {
        $release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest" -Headers @{ "User-Agent" = "astrbot-mcp-installer" }
        $resolvedVersion = [string]$release.tag_name
        if (-not $resolvedVersion) { throw "Could not resolve the latest release tag" }
    }

    $archive = "astrbot-mcp_${resolvedVersion}_windows_${GoArch}.zip"
    $checksums = "astrbot-mcp_${resolvedVersion}_SHA256SUMS.txt"
    $workDir = Join-Path ([IO.Path]::GetTempPath()) ("astrbot-mcp-install-" + [Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Path $workDir | Out-Null
    try {
        Download-File "$ReleaseBaseUrl/download/$resolvedVersion/$archive" (Join-Path $workDir $archive)
        Download-File "$ReleaseBaseUrl/download/$resolvedVersion/$checksums" (Join-Path $workDir $checksums)

        $expected = $null
        foreach ($line in [IO.File]::ReadAllLines((Join-Path $workDir $checksums))) {
            $parts = $line.Trim() -split '\s+'
            if ($parts.Count -ge 2 -and $parts[1].TrimStart("*") -eq $archive) {
                $expected = $parts[0]
                break
            }
        }
        if (-not $expected) { throw "Checksum entry not found for $archive" }
        $actual = (Get-FileHash -Algorithm SHA256 (Join-Path $workDir $archive)).Hash
        if ($actual -ne $expected) { throw "SHA256 mismatch for $archive" }

        Expand-Archive -Path (Join-Path $workDir $archive) -DestinationPath $workDir
        $extracted = Join-Path $workDir "astrbot-mcp.exe"
        if (-not (Test-Path $extracted -PathType Leaf)) { throw "Archive did not contain astrbot-mcp.exe" }
        New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
        $tempBinary = Join-Path $InstallDir ".astrbot-mcp.tmp-$PID.exe"
        try {
            Copy-Item $extracted $tempBinary
            Move-Item -Force $tempBinary $Binary
        }
        finally {
            if (Test-Path $tempBinary) { Remove-Item -Force $tempBinary }
        }
        return $resolvedVersion
    }
    finally {
        if (Test-Path $workDir) { Remove-Item -Recurse -Force $workDir }
    }
}

function Invoke-AstrbotInstall {
    $targetVersion = $Version
    if ($targetVersion -ne "latest" -and -not $targetVersion.StartsWith("v")) { $targetVersion = "v$targetVersion" }
    if ($targetVersion -notmatch '^[A-Za-z0-9._-]+$') { throw "Invalid release tag: $targetVersion" }
    if ($AutoStart -notin @("manual", "lazy", "eager")) { throw "Invalid auto-start policy: $AutoStart" }
    if ($Mode -notin @("audit", "dev", "full")) { throw "Invalid capability mode: $Mode" }
    $goArch = Get-Architecture
    $binary = Join-Path $InstallDir "astrbot-mcp.exe"

    $action = "Installed"
    if (Test-Path $binary -PathType Leaf) {
        $action = "Updated"
        if ($targetVersion -eq "latest") {
            & $binary upgrade --repo $Repo
        }
        else {
            & $binary upgrade --repo $Repo --version $targetVersion
        }
        if ($LASTEXITCODE -ne 0) { throw "astrbot-mcp upgrade failed with exit code $LASTEXITCODE" }
    }
    else {
        $targetVersion = [string](Install-NewBinary $binary $goArch $targetVersion)
    }

    Initialize-Config $binary
    Add-InstallDirToPath $InstallDir
    Finish-Install $binary $action $targetVersion
}

if ($Help) {
    Show-Usage
    return
}
try {
    Invoke-AstrbotInstall
}
catch {
    Stop-Install $_.Exception.Message
}
