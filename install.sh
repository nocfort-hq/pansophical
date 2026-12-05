#!/bin/sh
# Copyright 2026 The Pansophical Authors
# SPDX-License-Identifier: Apache-2.0
#
# Installs pansophical and nocfort-adr from a GitHub release (decision note
# 0013). Read it before you run it: it downloads one archive and
# checksums.txt, stops if the SHA-256 does not match, checks the cosign
# signature when cosign is installed, and copies two files into
# ~/.local/bin. It never uses sudo and sends nothing anywhere.
#
#   PANSOPHICAL_VERSION       install this version, for example v0.1.0 (default: latest)
#   PANSOPHICAL_INSTALL_DIR   install here (default: ~/.local/bin)
#   PANSOPHICAL_BASE_URL      download from here instead of GitHub (tests, mirrors)
set -eu

repo="https://github.com/nocfort-hq/pansophical"
dest="${PANSOPHICAL_INSTALL_DIR:-$HOME/.local/bin}"

say() { printf '%s\n' "$*"; }
fail() { printf 'pansophical install: %s\n' "$*" >&2; exit 1; }

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail "this script is for macOS and Linux; on Windows use install.ps1" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "no release for this chip ($(uname -m)); build from source: $repo#install" ;;
esac

if [ -n "${PANSOPHICAL_BASE_URL:-}" ]; then
  base="${PANSOPHICAL_BASE_URL%/}"
elif [ -n "${PANSOPHICAL_VERSION:-}" ]; then
  v="${PANSOPHICAL_VERSION#v}"
  base="$repo/releases/download/v$v"
else
  base="$repo/releases/latest/download"
fi

if command -v curl >/dev/null 2>&1; then
  fetch() { curl -fsSL --proto '=https,http' -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q -O "$2" "$1"; }
else
  fail "needs curl or wget"
fi

if command -v sha256sum >/dev/null 2>&1; then
  sha256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
  sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
  fail "needs sha256sum or shasum to check the download"
fi

tmp="$(mktemp -d 2>/dev/null || mktemp -d -t pansophical)"
trap 'rm -rf "$tmp"' EXIT INT TERM

fetch "$base/checksums.txt" "$tmp/checksums.txt" || fail "could not download $base/checksums.txt"

# The checksum file names every archive, so it also tells us the version.
archive="$(grep -Eo "pansophical_[0-9][0-9A-Za-z.+-]*_${os}_${arch}\.tar\.gz" "$tmp/checksums.txt" | head -n 1 || true)"
[ -n "$archive" ] || fail "no archive for $os/$arch in $base/checksums.txt"
version="${archive#pansophical_}"
version="${version%_"${os}"_"${arch}".tar.gz}"
want="$(grep -E "^[0-9a-f]{64}  $archive\$" "$tmp/checksums.txt" | cut -d' ' -f1)"
[ -n "$want" ] || fail "no checksum line for $archive"

say "Downloading Pansophical $version for $os/$arch"
fetch "$base/$archive" "$tmp/$archive" || fail "could not download $base/$archive"
got="$(sha256 "$tmp/$archive")"
[ "$got" = "$want" ] || fail "checksum mismatch for $archive (got $got, want $want); nothing was installed"
say "  ok      SHA-256 matches checksums.txt"

identity="$repo/.github/workflows/release.yml@refs/tags/v$version"
if command -v cosign >/dev/null 2>&1; then
  fetch "$base/checksums.txt.sig" "$tmp/checksums.txt.sig" || fail "could not download the signature"
  fetch "$base/checksums.txt.pem" "$tmp/checksums.txt.pem" || fail "could not download the signing certificate"
  cosign verify-blob --certificate "$tmp/checksums.txt.pem" --signature "$tmp/checksums.txt.sig" \
    --certificate-identity "$identity" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    "$tmp/checksums.txt" >/dev/null 2>&1 || fail "cosign signature check failed; nothing was installed"
  say "  ok      cosign signature from the release workflow for v$version"
else
  say "  note    cosign is not installed, so the signature was not checked."
  say "          To check it by hand: $repo/blob/main/docs/install.md#check-a-download-by-hand"
fi

tar -xzf "$tmp/$archive" -C "$tmp" pansophical nocfort-adr || fail "could not unpack $archive"
mkdir -p "$dest" || fail "could not create $dest; set PANSOPHICAL_INSTALL_DIR to a folder you can write"
for bin in pansophical nocfort-adr; do
  # Copy then rename, so a running copy is never half-replaced.
  if ! { cp "$tmp/$bin" "$dest/.$bin.new" && chmod 755 "$dest/.$bin.new" && mv -f "$dest/.$bin.new" "$dest/$bin"; }; then
    fail "could not write $dest/$bin"
  fi
done
say "  ok      installed pansophical and nocfort-adr in $dest"

case ":$PATH:" in
  *":$dest:"*) run="pansophical" ;;
  *)
    run="$dest/pansophical"
    say ""
    say "$dest is not on your PATH. Add it, for example:"
    say "  echo 'export PATH=\"$dest:\$PATH\"' >> ~/.profile"
    ;;
esac

say ""
"$dest/pansophical" version
say ""
say "Next: $run init"
