#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$Version = $env:ASTRBOT_MCP_VERSION,
    [string]$InstallDir = $env:ASTRBOT_MCP_INSTALL_DIR,
    [string]$GlobalDir = $env:ASTRBOT_MCP_GLOBAL_DIR,
    [string]$Language = $env:ASTRBOT_MCP_LANG,
    [string]$ConfigDir = $env:ASTRBOT_MCP_CONFIG_DIR,
    [string]$AstrBotDir = $env:ASTRBOT_DIR,
    [string]$Url = $env:ASTRBOT_URL,
    [string]$AutoStart = $env:ASTRBOT_AUTO_START,
    [string]$Mode = $env:ASTRBOT_CAPABILITY_MODE,
    [string]$Register = "ask",
    [switch]$Configure,
    [switch]$NoConfig,
    [switch]$Yes,
    [string]$Repo = $env:ASTRBOT_MCP_REPO
)

$ErrorActionPreference = "Stop"
if (-not $Repo) { $Repo = "Astrhub/astrbot-mcp-go" }
if (-not $Version) { $Version = "latest" }
if (-not $InstallDir) { $InstallDir = Join-Path $HOME ".astrbot-mcp\bin" }
if (-not $ConfigDir) { $ConfigDir = Join-Path $HOME ".astrbot-mcp" }
if (-not $GlobalDir) {
    $GlobalDir = if ($env:LOCALAPPDATA) { Join-Path $env:LOCALAPPDATA "Microsoft\WindowsApps" } else { Join-Path $HOME ".local/bin" }
}
if (-not $Url) { $Url = "http://127.0.0.1:6185" }
if (-not $AutoStart) { $AutoStart = "manual" }
if (-not $Mode) { $Mode = "audit" }
if (-not $Language) {
    $Language = if ($env:LANG -like "zh_*") { "zh-CN" } else { "en-US" }
}
$ReleaseBaseUrl = $env:ASTRBOT_MCP_RELEASE_BASE_URL
if (-not $ReleaseBaseUrl) { $ReleaseBaseUrl = "https://github.com/$Repo/releases" }
$InstallDirSpecified = $PSBoundParameters.ContainsKey("InstallDir") -or [bool]$env:ASTRBOT_MCP_INSTALL_DIR
$ConfigureMode = "ask"
if ($Configure -or $PSBoundParameters.ContainsKey("ConfigDir") -or $PSBoundParameters.ContainsKey("AstrBotDir") -or $PSBoundParameters.ContainsKey("Url") -or $PSBoundParameters.ContainsKey("AutoStart") -or $PSBoundParameters.ContainsKey("Mode") -or $env:ASTRBOT_MCP_CONFIG_DIR -or $env:ASTRBOT_DIR -or $env:ASTRBOT_URL -or $env:ASTRBOT_AUTO_START -or $env:ASTRBOT_CAPABILITY_MODE) {
    $ConfigureMode = "yes"
}
if ($NoConfig) { $ConfigureMode = "no" }
if ($Yes) {
    if ($ConfigureMode -eq "ask") { $ConfigureMode = "no" }
    if ($Register -eq "ask") { $Register = "all" }
}
$TempBinary = $null
$RegistrationFailed = $false

function Read-Text([string]$Zh, [string]$En, [string]$Default) {
    if ($script:Yes) { return $Default }
    $label = if ($script:Language -eq "zh-CN") { $Zh } else { $En }
    if ($Default) { $label = "$label [$Default]" }
    $value = Read-Host $label
    if ([string]::IsNullOrWhiteSpace($value)) { return $Default }
    return $value
}

function Read-Bool([string]$Zh, [string]$En, [bool]$Default = $false) {
    $defaultText = if ($Default) { "yes" } else { "no" }
    $answer = Read-Text $Zh $En $defaultText
    return $answer -match '^(?i:y|yes|是)$'
}

function Finish-Install([string]$Action, [string]$ExpectedVersion) {
    $installedVersion = [string](& (Join-Path $InstallDir "astrbot-mcp.exe") version)
    if ($ExpectedVersion -ne "latest" -and $installedVersion -ne $ExpectedVersion) {
        throw "Installed version $installedVersion does not match requested tag $ExpectedVersion"
    }
    if ($script:Language -eq "zh-CN") {
        if ($Action -eq "Installed") { $Action = "安装完成" }
        if ($Action -eq "Updated") { $Action = "更新完成" }
        Write-Output "${Action}：astrbot-mcp $installedVersion，位置：$(Join-Path $InstallDir 'astrbot-mcp.exe')"
    }
    else {
        Write-Output "$Action astrbot-mcp $installedVersion at $(Join-Path $InstallDir 'astrbot-mcp.exe')"
    }
    $pathDir = $script:InstallDir
    if ($script:Register -eq "all" -and -not $script:RegistrationFailed) { $pathDir = $script:GlobalDir }
    if (($env:Path -split ";") -notcontains $pathDir) {
        Write-Output ('Add it to PATH: $env:Path = "{0};$env:Path"' -f $pathDir)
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

function Initialize-Config {
    if ($script:ConfigureMode -ne "yes") { return }
    $initArgs = @("init", "--dir", $script:ConfigDir, "--url", $script:Url, "--mode", $script:Mode, "--auto-start", $script:AutoStart)
    if ($script:AstrBotDir) { $initArgs += @("--astrbot-dir", $script:AstrBotDir) }
    & (Join-Path $script:InstallDir "astrbot-mcp.exe") @initArgs
    if ($LASTEXITCODE -ne 0) { throw "astrbot-mcp init failed with exit code $LASTEXITCODE" }
}

function Register-GlobalCommand {
    if ($script:Register -eq "none") { return }
    $target = Join-Path $script:GlobalDir "astrbot-mcp.cmd"
    $exeTarget = Join-Path $script:GlobalDir "astrbot-mcp.exe"
    if ((Test-Path $target) -or (Test-Path $exeTarget)) {
        Write-Error "Global command already exists; it was not overwritten: $target" -ErrorAction Continue
        $script:RegistrationFailed = $true
        return
    }
    try {
        New-Item -ItemType Directory -Path $script:GlobalDir -Force | Out-Null
        $binary = Join-Path $script:InstallDir "astrbot-mcp.exe"
        $lines = @("@echo off", "`"$binary`" %*", "exit /b %ERRORLEVEL%")
        Set-Content -Path $target -Value $lines -Encoding ASCII
    }
    catch {
        Write-Error "Failed to register the global command at $target`: $($_.Exception.Message)" -ErrorAction Continue
        $script:RegistrationFailed = $true
    }
}

if ($Version -ne "latest" -and -not $Version.StartsWith("v")) {
    $Version = "v$Version"
}
if ($Version -notmatch '^[A-Za-z0-9._-]+$') {
    throw "Invalid release tag: $Version"
}
if ($Language -notin @("zh-CN", "en-US")) { throw "Unsupported language: $Language" }
if ($AutoStart -notin @("manual", "lazy", "eager")) { throw "Invalid auto-start policy: $AutoStart" }
if ($Mode -notin @("audit", "dev", "full")) { throw "Invalid capability mode: $Mode" }

$Arch = $env:PROCESSOR_ARCHITECTURE
switch ($Arch) {
    "AMD64" { $GoArch = "amd64" }
    "ARM64" { $GoArch = "arm64" }
    default { throw "Unsupported Windows CPU architecture: $Arch" }
}

if (-not $InstallDirSpecified) {
    $existingCommand = Get-Command "astrbot-mcp" -ErrorAction SilentlyContinue
    if ($existingCommand) { $InstallDir = Split-Path -Parent $existingCommand.Path }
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
    if ($Register -eq "ask" -and $ConfigureMode -eq "auto") {
        Finish-Install "Updated" $Version
        return
    }
    Initialize-Config
    Register-GlobalCommand
    Finish-Install "Updated" $Version
    if ($RegistrationFailed) { throw "Update completed, but global command registration was not completed." }
    return
}

if (-not $Yes -and -not [Environment]::UserInteractive) {
    throw "Interactive mode requires a terminal; use -Yes for unattended installation"
}
$Language = Read-Text "请选择语言：zh-CN 或 en-US" "Choose language: zh-CN or en-US" $Language
switch -CaseSensitive ($Language.ToLowerInvariant()) {
    "1" { $Language = "zh-CN" }
    "zh" { $Language = "zh-CN" }
    "zh-cn" { $Language = "zh-CN" }
    "2" { $Language = "en-US" }
    "en" { $Language = "en-US" }
    "en-us" { $Language = "en-US" }
    default { throw "Unsupported language: $Language" }
}
$InstallDir = Read-Text "请输入安装目录" "Installation directory" $InstallDir

if ($ConfigureMode -eq "ask") {
    $ConfigureMode = if (Read-Bool "是否配置环境变量？默认不配置" "Configure environment variables? Default: no" $false) { "yes" } else { "no" }
}
if ($ConfigureMode -eq "yes") {
    $ConfigDir = Read-Text "配置目录" "Configuration directory" $ConfigDir
    $AstrBotDir = Read-Text "AstrBot 源码目录（可留空）" "AstrBot source directory (optional)" $AstrBotDir
    $Url = Read-Text "AstrBot 地址" "AstrBot URL" $Url
    $AutoStart = Read-Text "自动启动策略：manual/lazy/eager" "Auto-start policy: manual/lazy/eager" $AutoStart
    $Mode = Read-Text "权限档位：audit/dev/full" "Capability mode: audit/dev/full" $Mode
}
if ($AutoStart -notin @("manual", "lazy", "eager")) { throw "Invalid auto-start policy: $AutoStart" }
if ($Mode -notin @("audit", "dev", "full")) { throw "Invalid capability mode: $Mode" }

if ($Register -eq "ask") {
    $Register = if (Read-Bool "是否注册全局命令？" "Register MCP globally?" $false) { "all" } else { "none" }
}
if ($Register -notin @("all", "none")) { throw "Register must be all or none" }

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
    foreach ($line in [IO.File]::ReadAllLines((Join-Path $WorkDir $Checksums))) {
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

    Initialize-Config
    Register-GlobalCommand
    Finish-Install "Installed" $Version
    if ($RegistrationFailed) { throw "Installation completed, but global command registration was not completed." }
}
finally {
    if ($TempBinary -and (Test-Path $TempBinary)) { Remove-Item -Force $TempBinary }
    if (Test-Path $WorkDir) { Remove-Item -Recurse -Force $WorkDir }
}
