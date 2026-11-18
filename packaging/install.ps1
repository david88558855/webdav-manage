<#
.SYNOPSIS
    dav 安装脚本（Windows x64）
.DESCRIPTION
    实际安装逻辑在 dav.exe 内部（dav install），本脚本只负责调用它。
    装到哪里由调用方指定，脚本不假设任何 agent 软件目录。
    安装后 SKILL.md 与 dav.exe 位于同一技能目录：
        <SkillDir>\
            SKILL.md
            dav.exe
    默认不修改用户 PATH；要改请加 -AddPath。
.EXAMPLE
    .\install.ps1 -SkillDir "$env:USERPROFILE\.dav"
    .\install.ps1 -SkillDir "D:\agent\skills\webdav"
    .\install.ps1 -SkillDir "$env:USERPROFILE\.dav" -AddPath
    .\install.ps1 -SkillDir "$env:USERPROFILE\.dav" -Uninstall
.EXAMPLE
    # 若提示「无法加载文件，未对文件进行数字签名」，先在当前窗口执行：
    Set-ExecutionPolicy -Scope Process -ExecutionPolicy Bypass
#>
param(
    [string]$SkillDir,
    [string]$BinDir,
    [switch]$NoPath,
    [switch]$AddPath,
    [switch]$DryRun,
    [switch]$Force,
    [switch]$Uninstall,
    [switch]$Purge
)

$ErrorActionPreference = 'Stop'

# $PSScriptRoot 在 PowerShell 3+ 才有；双击运行/被别处调用时用兜底方案
$here = if ($PSScriptRoot) { $PSScriptRoot } else { Split-Path -Parent $MyInvocation.MyCommand.Path }
$exe = Join-Path $here 'dav.exe'

if (-not (Test-Path -LiteralPath $exe)) {
    Write-Host "错误：安装包内找不到 dav.exe。请在解压后的目录里运行本脚本。" -ForegroundColor Red
    Write-Host "      当前目录：$here"
    exit 1
}

# 从网上下载的 zip 会给 exe 打上「来自其他计算机」标记，可能被拦截
try { Unblock-File -LiteralPath $exe -ErrorAction SilentlyContinue } catch { }

# 先确认能跑，避免把损坏/架构不符的文件装进去
& $exe --version > $null 2>&1
if ($LASTEXITCODE -ne 0) {
    Write-Host "错误：$exe 无法运行（文件损坏或架构不匹配，本包为 x64）。" -ForegroundColor Red
    exit 1
}

$argv = @()
if ($Uninstall) { $argv += 'uninstall' } else { $argv += 'install' }
if ($SkillDir) { $argv += @('--skill-dir', $SkillDir) }
if ($BinDir) { $argv += @('--bin-dir', $BinDir) }
if ($NoPath) { $argv += '--no-path' }
if ($AddPath) { $argv += '--add-path' }
if ($DryRun) { $argv += '--dry-run' }
if ($Force) { $argv += '--force' }
if ($Purge -and $Uninstall) { $argv += '--purge' }

& $exe @argv
exit $LASTEXITCODE
