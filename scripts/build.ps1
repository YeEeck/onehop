<#
.SYNOPSIS
    Build onehop on Windows, including the Linux cross-compiled artefacts.

.DESCRIPTION
    Windows has no make(1), so this mirrors the Makefile targets that matter for
    development on this machine.

.EXAMPLE
    ./scripts/build.ps1              # test + dist
    ./scripts/build.ps1 -Task dist   # only cross-compile
#>
[CmdletBinding()]
param(
    [ValidateSet('all', 'test', 'dist', 'build', 'bundle', 'integration')]
    [string]$Task = 'all'
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location $root

function Invoke-Go {
    param([string[]]$Arguments)
    & go @Arguments
    if ($LASTEXITCODE -ne 0) { throw "go $($Arguments -join ' ') failed" }
}

function Build-Linux {
    param([string]$Arch, [string]$Output, [string]$Tags = '')
    $env:CGO_ENABLED = '0'
    $env:GOOS = 'linux'
    $env:GOARCH = $Arch
    try {
        $arguments = @('build', '-trimpath', '-ldflags', '-s -w')
        if ($Tags) { $arguments += @('-tags', $Tags) }
        $arguments += @('-o', $Output, './cmd/onehop')
        Invoke-Go $arguments
        $size = [math]::Round((Get-Item $Output).Length / 1MB, 2)
        Write-Host "built $Output ($size MB)"
    }
    finally {
        Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
    }
}

switch ($Task) {
    'test' {
        Invoke-Go @('test', './...', '-count=1')
    }
    'integration' {
        if (-not $env:MIHOMO_TEST_BIN -and (Test-Path ./bin/mihomo.exe)) {
            $env:MIHOMO_TEST_BIN = (Resolve-Path ./bin/mihomo.exe).Path
        }
        Invoke-Go @('test', './internal/backend/mihomo/', '-count=1', '-v')
    }
    'build' {
        Invoke-Go @('build', '-trimpath', '-ldflags', '-s -w', '-o', 'onehop.exe', './cmd/onehop')
    }
    'dist' {
        New-Item -ItemType Directory -Force -Path dist | Out-Null
        Build-Linux -Arch 'amd64' -Output 'dist/onehop-linux-amd64'
        Build-Linux -Arch 'arm64' -Output 'dist/onehop-linux-arm64'
    }
    'bundle' {
        New-Item -ItemType Directory -Force -Path dist | Out-Null
        & ./scripts/fetch-core.ps1 -Version 'v1.19.35' -Arch amd64
        & ./scripts/fetch-core.ps1 -Version 'v1.19.35' -Arch arm64
        Build-Linux -Arch 'amd64' -Output 'dist/onehop-linux-amd64-bundled' -Tags 'onehop_bundled'
        Build-Linux -Arch 'arm64' -Output 'dist/onehop-linux-arm64-bundled' -Tags 'onehop_bundled'
    }
    'all' {
        Invoke-Go @('test', './...', '-count=1')
        New-Item -ItemType Directory -Force -Path dist | Out-Null
        Build-Linux -Arch 'amd64' -Output 'dist/onehop-linux-amd64'
        Build-Linux -Arch 'arm64' -Output 'dist/onehop-linux-arm64'
    }
}
