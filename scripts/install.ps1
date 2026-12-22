# One-line Windows installer for codex-downgrade-watch
# Usage:
#   irm https://raw.githubusercontent.com/SongZcode/codex-downgrade-watch/main/scripts/install.ps1 | iex
# Optional env vars:
#   $env:CDW_AUTOSTART = "1"   # also register hidden Windows login autostart

$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$Repo = "SongZcode/codex-downgrade-watch"
$Asset = "codex-downgrade-watch-windows-amd64.exe"
$ApiUrl = "https://api.github.com/repos/$Repo/releases/latest"

Write-Host "正在获取 codex-downgrade-watch 最新版本..." -ForegroundColor Cyan
$Rel = Invoke-RestMethod -Uri $ApiUrl -Headers @{ "User-Agent" = "codex-downgrade-watch-installer" }
$Tag = $Rel.tag_name
$BinAsset = $Rel.assets | Where-Object { $_.name -eq $Asset } | Select-Object -First 1
$SumAsset = $Rel.assets | Where-Object { $_.name -eq "SHA256SUMS.txt" } | Select-Object -First 1
if (-not $BinAsset) {
    throw "未在发布页 $Tag 中找到 $Asset"
}

$TmpDir = Join-Path $env:TEMP ("cdw-install-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Force -Path $TmpDir | Out-Null
try {
    $BinPath = Join-Path $TmpDir $Asset
    Write-Host "正在下载 $Tag ($Asset)..." -ForegroundColor Cyan
    Invoke-WebRequest -Uri $BinAsset.browser_download_url -OutFile $BinPath -UseBasicParsing

    if ($SumAsset) {
        $SumsRaw = (Invoke-WebRequest -Uri $SumAsset.browser_download_url -UseBasicParsing).Content
        $Line = ($SumsRaw -split "`n") | Where-Object { $_ -match "\s+\*?$([regex]::Escape($Asset))\s*$" } | Select-Object -First 1
        if ($Line) {
            $WantHash = ($Line.Trim() -split "\s+")[0].ToLowerInvariant()
            $GotHash = (Get-FileHash -Path $BinPath -Algorithm SHA256).Hash.ToLowerInvariant()
            if ($GotHash -ne $WantHash) {
                throw "SHA256 校验失败（预期 $WantHash，实际 $GotHash），已中止安装。"
            }
            Write-Host "SHA256 校验通过 ($($GotHash.Substring(0,12))...)" -ForegroundColor Green
        }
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
