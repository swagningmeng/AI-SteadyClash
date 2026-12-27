[CmdletBinding()]
param(
    [string]$Core
)

$ErrorActionPreference = 'Stop'
$oldCGO = $env:CGO_ENABLED
$oldCore = $env:MIHOMO_EXE
Push-Location $PSScriptRoot
try {
    $GoTool = Join-Path $PSScriptRoot '.tools\go\bin\go.exe'
    if (-not (Test-Path -LiteralPath $GoTool -PathType Leaf)) {
        $GoTool = (Get-Command go.exe -CommandType Application -ErrorAction Stop).Source
    }
    $env:CGO_ENABLED = '0'
    if ($Core) {
        $env:MIHOMO_EXE = (Resolve-Path -LiteralPath $Core -ErrorAction Stop).Path
    }
    if (-not $env:MIHOMO_EXE -and (Test-Path -LiteralPath '.\dist\mihomo.exe' -PathType Leaf)) {
        $env:MIHOMO_EXE = (Resolve-Path -LiteralPath '.\dist\mihomo.exe').Path
    }
    if (-not $env:MIHOMO_EXE) {
        Write-Warning 'MIHOMO_EXE is unset. Real core integration tests will be skipped.'
    }

    & $GoTool version
    if ($LASTEXITCODE -ne 0) { throw 'Go version check failed' }
    & $GoTool mod download
    if ($LASTEXITCODE -ne 0) { throw 'Dependency download failed' }
    & $GoTool mod verify
    if ($LASTEXITCODE -ne 0) { throw 'Dependency verification failed' }
    & $GoTool run ./internal/tool/icon
    if ($LASTEXITCODE -ne 0) { throw 'Export icon failed' }
    & $GoTool run github.com/akavel/rsrc@v0.10.2 -arch amd64 -ico dist/AI-SteadyClash.ico -o cmd/ai-steadyclash/rsrc_windows_amd64.syso
    if ($LASTEXITCODE -ne 0) { throw 'Windows resource generation failed' }
    & $GoTool vet ./...
    if ($LASTEXITCODE -ne 0) { throw 'go vet failed' }
    & $GoTool test -count=1 ./...
    if ($LASTEXITCODE -ne 0) { throw 'Go tests failed' }

    $null = New-Item -ItemType Directory -Force -Path '.\dist'
    & $GoTool build -trimpath -ldflags '-s -w' -o '.\dist\steadyctl.exe' ./cmd/steadyctl
    if ($LASTEXITCODE -ne 0) { throw 'Build failed' }
    & $GoTool build -trimpath -ldflags '-s -w -H=windowsgui' -o '.\dist\AI-SteadyClash.exe' ./cmd/ai-steadyclash
    if ($LASTEXITCODE -ne 0) { throw 'Desktop build failed' }
    Get-FileHash -Algorithm SHA256 -LiteralPath '.\dist\AI-SteadyClash.exe','.\dist\steadyctl.exe'
}
finally {
    $env:MIHOMO_EXE = $oldCore
    $env:CGO_ENABLED = $oldCGO
    Pop-Location
}
