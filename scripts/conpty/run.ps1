param(
  [string]$Binary = "",
  [string]$Go = "go"
)

$ErrorActionPreference = "Stop"
if ($env:OS -ne "Windows_NT") {
  throw "ConPTY acceptance is Windows-only."
}

$root = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
if ([string]::IsNullOrWhiteSpace($Binary)) {
  $Binary = Join-Path $root "icode.exe"
}
$Binary = (Resolve-Path $Binary).Path
$artifactRoot = Join-Path $PSScriptRoot ".artifacts"
New-Item -ItemType Directory -Force -Path $artifactRoot | Out-Null

Push-Location $PSScriptRoot
try {
  npm ci --no-audit --no-fund
  if ($LASTEXITCODE -ne 0) { throw "npm ci failed." }

  & $Go -C $root test ./internal/tui -run "TestReproWheelStreaming" -count=1
  if ($LASTEXITCODE -ne 0) { throw "split-wheel Go regressions failed." }

  $windowmon = Join-Path $artifactRoot "windowmon.exe"
  & $Go build -o $windowmon (Join-Path $PSScriptRoot "windowmon.go")
  if ($LASTEXITCODE -ne 0) { throw "window monitor build failed." }

  $env:ICODE_BIN = $Binary
  $env:ICODE_WINDOWMON = $windowmon
  $env:ICODE_CONPTY_SPLIT_GO = "1"
  node (Join-Path $PSScriptRoot "accept.js")
  if ($LASTEXITCODE -ne 0) { throw "ConPTY acceptance failed; see $artifactRoot." }
}
finally {
  Pop-Location
}
