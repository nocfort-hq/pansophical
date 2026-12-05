# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
#
# Installs pansophical and nocfort-adr from a GitHub release on Windows
# (decision note 0013). Read it before you run it: it downloads one archive
# and checksums.txt, stops if the SHA-256 does not match, checks the cosign
# signature when cosign is installed, and copies two files into
# %LOCALAPPDATA%\Programs\pansophical. It needs no administrator rights and
# sends nothing anywhere.
#
#   PANSOPHICAL_VERSION       install this version, for example v0.1.0 (default: latest)
#   PANSOPHICAL_INSTALL_DIR   install here
#   PANSOPHICAL_BASE_URL      download from here instead of GitHub (tests, mirrors)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version 3.0

$repo = 'https://github.com/nocfort-hq/pansophical'
$dest = $env:PANSOPHICAL_INSTALL_DIR
if (-not $dest) { $dest = Join-Path $env:LOCALAPPDATA 'Programs\pansophical' }

function Exit-Install([string]$message) {
    Write-Error "pansophical install: $message" -ErrorAction Continue
    exit 1
}

switch ($env:PROCESSOR_ARCHITECTURE) {
    'AMD64' { $arch = 'amd64' }
    'ARM64' { $arch = 'arm64' }
    default { Exit-Install "no release for this chip ($env:PROCESSOR_ARCHITECTURE); build from source: $repo#install" }
}

if ($env:PANSOPHICAL_BASE_URL) {
    $base = $env:PANSOPHICAL_BASE_URL.TrimEnd('/')
} elseif ($env:PANSOPHICAL_VERSION) {
    $base = "$repo/releases/download/v$($env:PANSOPHICAL_VERSION.TrimStart('v'))"
} else {
    $base = "$repo/releases/latest/download"
}

$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("pansophical-" + [System.Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    $ProgressPreference = 'SilentlyContinue'
    $sums = Join-Path $tmp 'checksums.txt'
    try { Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt" -OutFile $sums }
    catch { Exit-Install "could not download $base/checksums.txt" }

    # The checksum file names every archive, so it also tells us the version.
    $pattern = '^([0-9a-f]{64})  (pansophical_([0-9][0-9A-Za-z.+-]*)_windows_' + $arch + '\.zip)$'
    $line = Get-Content $sums | Where-Object { $_ -match $pattern } | Select-Object -First 1
    if (-not $line) { Exit-Install "no archive for windows/$arch in $base/checksums.txt" }
    $null = $line -match $pattern
    $want, $archive, $version = $Matches[1], $Matches[2], $Matches[3]

    Write-Output "Downloading Pansophical $version for windows/$arch"
    $zip = Join-Path $tmp $archive
    try { Invoke-WebRequest -UseBasicParsing -Uri "$base/$archive" -OutFile $zip }
    catch { Exit-Install "could not download $base/$archive" }
    $got = (Get-FileHash -Algorithm SHA256 -Path $zip).Hash.ToLowerInvariant()
    if ($got -ne $want) { Exit-Install "checksum mismatch for $archive (got $got, want $want); nothing was installed" }
    Write-Output '  ok      SHA-256 matches checksums.txt'

    $identity = "$repo/.github/workflows/release.yml@refs/tags/v$version"
    if (Get-Command cosign -ErrorAction SilentlyContinue) {
        Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt.sig" -OutFile "$sums.sig"
        Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt.pem" -OutFile "$sums.pem"
        & cosign verify-blob --certificate "$sums.pem" --signature "$sums.sig" `
            --certificate-identity $identity `
            --certificate-oidc-issuer https://token.actions.githubusercontent.com $sums *> $null
        if ($LASTEXITCODE -ne 0) { Exit-Install 'cosign signature check failed; nothing was installed' }
        Write-Output "  ok      cosign signature from the release workflow for v$version"
    } else {
        Write-Output '  note    cosign is not installed, so the signature was not checked.'
        Write-Output "          To check it by hand: $repo/blob/main/docs/install.md#check-a-download-by-hand"
    }

    $unpacked = Join-Path $tmp 'unpacked'
    Expand-Archive -Path $zip -DestinationPath $unpacked
    New-Item -ItemType Directory -Force -Path $dest | Out-Null
    foreach ($bin in 'pansophical.exe', 'nocfort-adr.exe') {
        Copy-Item -Force -Path (Join-Path $unpacked $bin) -Destination (Join-Path $dest $bin)
    }
    Write-Output "  ok      installed pansophical and nocfort-adr in $dest"

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $onPath = ($env:Path -split ';') -contains $dest
    if (-not $onPath) {
        if (-not (($userPath -split ';') -contains $dest)) {
            [Environment]::SetEnvironmentVariable('Path', ("$userPath;$dest").TrimStart(';'), 'User')
            Write-Output "  ok      added $dest to your user PATH (open a new terminal to use it)"
        }
        $env:Path = "$env:Path;$dest"
    }

    Write-Output ''
    & (Join-Path $dest 'pansophical.exe') version
    Write-Output ''
    Write-Output 'Next: pansophical init'
} finally {
    Remove-Item -Recurse -Force -Path $tmp -ErrorAction SilentlyContinue
}
