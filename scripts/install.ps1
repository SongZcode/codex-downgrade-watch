# One-line Windows installer for codex-downgrade-watch
# Usage:
#   irm https://raw.githubusercontent.com/SongZcode/codex-downgrade-watch/main/scripts/install.ps1 | iex
# Optional env vars:
#   $env:CDW_AUTOSTART = "1"   # also register hidden Windows login autostart

$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$Repo = "SongZcode/codex-downgrade-watch"
$Asset = "codex-downgrade-watch-windows-amd64.exe"
$BaseUrl = "https://github.com/$Repo/releases/latest/download"

$TmpDir = Join-Path $env:TEMP ("cdw-install-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $TmpDir | Out-Null
try {
    $BinPath = Join-Path $TmpDir $Asset
    Write-Host "正在下载最新版 codex-downgrade-watch ($Asset)..." -ForegroundColor Cyan
    Invoke-WebRequest -Uri "$BaseUrl/$Asset" -OutFile $BinPath -UseBasicParsing

    try {
        $SumsResp = Invoke-WebRequest -Uri "$BaseUrl/SHA256SUMS.txt" -UseBasicParsing
        $SumsRaw = if ($SumsResp.Content -is [byte[]]) { [System.Text.Encoding]::UTF8.GetString($SumsResp.Content) } else { [string]$SumsResp.Content }
        $Line = ($SumsRaw -split "`r?`n") | Where-Object { $_ -match "\s+\*?$([regex]::Escape($Asset))\s*$" } | Select-Object -First 1
        if ($Line) {
            $WantHash = ($Line.Trim() -split "\s+")[0].ToLowerInvariant()
            $GotHash = (Get-FileHash -Path $BinPath -Algorithm SHA256).Hash.ToLowerInvariant()
            if ($GotHash -ne $WantHash) {
                throw "SHA256 校验失败（预期 $WantHash，实际 $GotHash），已中止安装。"
            }
            Write-Host "SHA256 校验通过 ($($GotHash.Substring(0,12))...)" -ForegroundColor Green
        }
    } catch {
        if ($_.Exception.Message -like "*SHA256 校验失败*") { throw }
    }

    $InstallArgs = @("install", "--daemon")
    if ($env:CDW_AUTOSTART -eq "1" -or $env:CDW_AUTOSTART -eq "true") {
        $InstallArgs += "--autostart"
    }
    Write-Host "正在安装并接入本机 Codex..." -ForegroundColor Cyan
    & $BinPath @InstallArgs
    if ($LASTEXITCODE -ne 0) {
        throw "安装程序返回错误码 $LASTEXITCODE"
    }
    Write-Host ""
    Write-Host "✅ 安装完成！请重启 Codex，发第一句话后即可收到「已生效」确认提示。" -ForegroundColor Green
    Write-Host "   随时运行 codex-downgrade-watch ui 打开状态看板，或 codex-downgrade-watch doctor 自检。" -ForegroundColor DarkGray
} finally {
    Remove-Item -Recurse -Force -Path $TmpDir -ErrorAction SilentlyContinue
}
