param(
    [string]$Magick = "magick",
    [string]$Windres = "windres",
    [switch]$SkipWindowsResource
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
$assets = Join-Path $root "desktop\assets"
$icons = Join-Path $assets "icons"
$cmdAssets = Join-Path $root "cmd\assets"

if (-not (Get-Command $Magick -ErrorAction SilentlyContinue)) {
    throw "ImageMagick was not found: $Magick"
}

New-Item -ItemType Directory -Force -Path $icons | Out-Null
New-Item -ItemType Directory -Force -Path $cmdAssets | Out-Null
Push-Location $assets
try {
    $sizes = @(1024, 512, 256, 128, 64, 48, 32, 24, 16)
    foreach ($size in $sizes) {
        & $Magick -background none icon.svg -resize "${size}x${size}" -depth 8 "icons\icode-$size.png"
        if ($LASTEXITCODE -ne 0) { throw "ImageMagick failed at ${size}px" }
    }

    & $Magick "icons\icode-1024.png" -define icon:auto-resize=256,128,64,48,32,24,16 icon.ico
    if ($LASTEXITCODE -ne 0) { throw "ICO generation failed" }
    Copy-Item "icons\icode-512.png" "icon.png" -Force
    # Tray payloads consumed by //go:embed in cmd/icon_asset.go: the Windows
    # systray wants an .ico (multi-size, so it stays sharp at every DPI), the
    # macOS / Linux backends want a PNG.
    Copy-Item "icons\icode-256.png" (Join-Path $cmdAssets "icode-icon-256.png") -Force
    Copy-Item "icon.ico" (Join-Path $cmdAssets "icode.ico") -Force

    if (-not $SkipWindowsResource) {
        if (-not (Get-Command $Windres -ErrorAction SilentlyContinue)) {
            throw "windres was not found: $Windres (use -SkipWindowsResource to keep the checked-in .syso)"
        }
        $windresPath = (Get-Command $Windres).Source
        $env:PATH = "$(Split-Path -Parent $windresPath);$env:PATH"
        & $Windres -i icon.rc -O coff -o (Join-Path $root "rsrc_windows_amd64.syso")
        if ($LASTEXITCODE -ne 0) { throw "Windows resource generation failed" }
    }
}
finally {
    Pop-Location
}

Write-Host "Icon assets generated successfully."
