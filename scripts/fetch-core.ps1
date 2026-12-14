<#
.SYNOPSIS
    Build a mihomo core from the Go module cache and store it gzipped, ready to
    be embedded into a bundled onehop build.

.DESCRIPTION
    "go install pkg@version" does not work for mihomo: its go.mod carries a
    replace directive, and module-aware installs reject a replaced module. So
    the source is fetched into the module cache, copied out, and built as the
    main module.
#>
[CmdletBinding()]
param(
    [string]$Version = 'v1.19.35',
    [ValidateSet('amd64', 'arm64')]
    [string]$Arch = 'amd64'
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
$coreDir = Join-Path $root 'internal/backend/mihomo/coreassets'
$output = Join-Path $coreDir "mihomo-linux-$Arch.gz"
$module = 'github.com/metacubex/mihomo'

if (Test-Path $output) {
    Write-Host "core already present: $output"
    return
}

$workdir = Join-Path ([System.IO.Path]::GetTempPath()) ("onehop-core-" + [guid]::NewGuid().ToString('n'))
New-Item -ItemType Directory -Force -Path $workdir | Out-Null

try {
    Push-Location $workdir
    & go mod init onehop-core-fetch 2>&1 | Out-Null

    Write-Host "resolving $module@$Version from the module proxy"
    $info = & go mod download -json "$module@$Version"
    if ($LASTEXITCODE -ne 0) { throw "go mod download failed" }

    $moddir = ($info | ConvertFrom-Json).Dir
    if (-not $moddir -or -not (Test-Path (Join-Path $moddir 'go.mod'))) {
        throw "failed to resolve $module@$Version (no module proxy access?)"
    }

    $source = Join-Path $workdir 'src'
    Copy-Item -Recurse -Force $moddir $source
    Get-ChildItem $source -Recurse -File | ForEach-Object { $_.IsReadOnly = $false }

    Write-Host "building mihomo $Version for linux/$Arch"
    Push-Location $source
    $env:CGO_ENABLED = '0'
    $env:GOOS = 'linux'
    $env:GOARCH = $Arch
    try {
        & go build -trimpath -ldflags '-s -w' -o (Join-Path $workdir 'mihomo') .
        if ($LASTEXITCODE -ne 0) { throw "go build failed" }
    }
    finally {
        Pop-Location
        Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
    }

    New-Item -ItemType Directory -Force -Path $coreDir | Out-Null
    $stream = [System.IO.File]::Create($output)
    try {
        $gzip = New-Object System.IO.Compression.GZipStream($stream, [System.IO.Compression.CompressionLevel]::Optimal)
        try {
            $bytes = [System.IO.File]::ReadAllBytes((Join-Path $workdir 'mihomo'))
            $gzip.Write($bytes, 0, $bytes.Length)
        }
        finally { $gzip.Dispose() }
    }
    finally { $stream.Dispose() }

    Write-Host ("wrote {0} ({1} MB)" -f $output, [math]::Round((Get-Item $output).Length / 1MB, 2))
}
finally {
    Pop-Location -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force $workdir -ErrorAction SilentlyContinue
}
