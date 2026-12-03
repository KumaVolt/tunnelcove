#!/bin/sh
# Install the Tunnelcove CLI.
#   curl -fsSL https://tunnelcove.com/install.sh | sh
# Options (environment variables):
#   TUNNELCOVE_VERSION      release tag to install, e.g. v0.1.0 (default: latest)
#   TUNNELCOVE_DOWNLOAD_BASE  download from this URL instead of GitHub (mirrors, testing)
#   TUNNELCOVE_INSTALL_DIR  where to put the binary (default: /usr/local/bin if
#                           writable, else ~/.local/bin)
set -eu

repo="KumaVolt/tunnelcove"
version="${TUNNELCOVE_VERSION:-latest}"

say() { printf '%s\n' "$*"; }
fail() { printf 'tunnelcove install: %s\n' "$*" >&2; exit 1; }

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail "unsupported OS $(uname -s). On Windows, download the .zip from https://github.com/$repo/releases" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "unsupported CPU $(uname -m)" ;;
esac

if [ "$version" = latest ]; then
  base="https://github.com/$repo/releases/latest/download"
else
  base="https://github.com/$repo/releases/download/$version"
fi
base="${TUNNELCOVE_DOWNLOAD_BASE:-$base}"
file="tunnelcove_${os}_${arch}.tar.gz"

command -v curl >/dev/null 2>&1 || fail "curl is required"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

say "Downloading $file ..."
curl -fsSL -o "$tmp/$file" "$base/$file" || fail "download failed: $base/$file"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt" || fail "could not download checksums.txt"

want="$(grep " $file\$" "$tmp/checksums.txt" | cut -d' ' -f1)"
[ -n "$want" ] || fail "$file is not listed in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then
  got="$(sha256sum "$tmp/$file" | cut -d' ' -f1)"
else
  got="$(shasum -a 256 "$tmp/$file" | cut -d' ' -f1)"
fi
[ "$want" = "$got" ] || fail "checksum mismatch for $file"

tar -xzf "$tmp/$file" -C "$tmp" tunnelcove

dir="${TUNNELCOVE_INSTALL_DIR:-}"
if [ -z "$dir" ]; then
  if [ -w /usr/local/bin ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
fi
mkdir -p "$dir"
install -m 0755 "$tmp/tunnelcove" "$dir/tunnelcove"

say "Installed $("$dir/tunnelcove" version) to $dir/tunnelcove"
case ":$PATH:" in
  *":$dir:"*) ;;
  *) say "Add $dir to your PATH, for example: echo 'export PATH=\"$dir:\$PATH\"' >> ~/.profile" ;;
esac
say ""
say "Next: copy your token from https://tunnelcove.com/account and run"
say "  tunnelcove login <token>"
say "  tunnelcove http 3000"
