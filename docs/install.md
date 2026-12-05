# Install

Every release has static binaries for macOS, Linux and Windows on Intel and Arm. Each one also includes `nocfort-adr`, the standalone verifier. A release carries a SHA-256 checksum file, a cosign signature on that file, an SBOM for each archive and build provenance.

## One line

macOS and Linux:

```sh
curl -fsSL https://github.com/nocfort-hq/pansophical/releases/latest/download/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://github.com/nocfort-hq/pansophical/releases/latest/download/install.ps1 | iex
```

The script finds your OS and chip, downloads the archive and `checksums.txt`, and stops if the checksum doesn't match. If `cosign` is installed, it also checks the signature. It installs to `~/.local/bin` (Windows: `%LOCALAPPDATA%\Programs\pansophical`) and never uses `sudo` or administrator rights. On macOS and Linux it tells you if that folder isn't on your `PATH`; on Windows it adds the folder to your user `PATH`. It ends by printing the version and the next step, `pansophical init`.

| Variable | What it does |
| --- | --- |
| `PANSOPHICAL_VERSION` | Install this version, for example `v0.1.0` |
| `PANSOPHICAL_INSTALL_DIR` | Install here instead |
| `PANSOPHICAL_BASE_URL` | Download from this address instead of GitHub (a mirror, or a test) |

Read the script first if you like: it is short on purpose.

## Package managers

| Method | Command |
| --- | --- |
| Homebrew (macOS, Linux) | `brew install nocfort-hq/tap/pansophical` |
| Scoop (Windows) | `scoop bucket add nocfort https://github.com/nocfort-hq/scoop-bucket` then `scoop install pansophical` |
| Container | `docker run --rm ghcr.io/nocfort-hq/pansophical:0.1.0 version` |
| Go | `go install github.com/nocfort-hq/pansophical/cmd/pansophical@latest` |

The container is a distroless, non-root image for amd64 and arm64, signed with cosign. It records to `/recordings` (mount a volume there) and is the image to use for sidecars ([Run as a sidecar](sidecar.md)). To check its signature:

```sh
cosign verify ghcr.io/nocfort-hq/pansophical:0.1.0 \
  --certificate-identity "https://github.com/nocfort-hq/pansophical/.github/workflows/release.yml@refs/tags/v0.1.0" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Release candidates (`-rc.N`) are published on GitHub only: they never reach Homebrew, Scoop or the container's `latest` tag.

## From source

You need Go 1.27 or later.

```sh
git clone https://github.com/nocfort-hq/pansophical
cd pansophical
go build -o pansophical ./cmd/pansophical
go build -o nocfort-adr ./nocfort-adr/cmd/nocfort-adr
./pansophical version
```

## Check a download by hand

Security teams that don't pipe scripts into a shell can download from the [releases page](https://github.com/nocfort-hq/pansophical/releases) and check it themselves:

```sh
# 1. The archive matches the checksum file
sha256sum --ignore-missing -c checksums.txt

# 2. The checksum file was signed by the release workflow for this tag
cosign verify-blob \
  --certificate checksums.txt.pem --signature checksums.txt.sig \
  --certificate-identity "https://github.com/nocfort-hq/pansophical/.github/workflows/release.yml@refs/tags/v0.1.0" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  checksums.txt

# 3. The archive was built by this repository's workflow (build provenance)
gh attestation verify pansophical_0.1.0_linux_amd64.tar.gz --repo nocfort-hq/pansophical
```

## Upgrade and uninstall

- **After installing:** run `pansophical init`. It makes your keys and checks the recordings folder ([quickstart](quickstart.md)).
- **Upgrade:** run the install line again, or `brew upgrade pansophical` / `scoop update pansophical`. Recordings and keys are not touched.
- **Uninstall:** delete the binary (`~/.local/bin/pansophical` and `nocfort-adr`), or `brew uninstall pansophical` / `scoop uninstall pansophical`. Your recordings and keys stay in `~/.pansophical/` until you delete that folder. Keep `keys/recording.key` for as long as you keep recordings: without it, they can't be read.
