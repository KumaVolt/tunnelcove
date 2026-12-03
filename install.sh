#!/bin/sh
# Install the Tunnelcove CLI.
#   curl -fsSL https://tunnelcove.com/install | sh
# Options (environment variables):
#   TUNNELCOVE_VERSION      release tag to install, e.g. v0.1.0 (default: latest)
#   TUNNELCOVE_DOWNLOAD_BASE  download from <this URL>/<version>/ instead of tunnelcove.com/download (mirrors, testing)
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
  *) fail "unsupported OS $(uname -s). On Windows, run this in PowerShell: irm https://tunnelcove.com/install | iex" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  arm64 | aarch64) arch=arm64 ;;
  *) fail "unsupported CPU $(uname -m)" ;;
esac

# tunnelcove.com/download/<version>/<file> redirects to the GitHub release.
base="${TUNNELCOVE_DOWNLOAD_BASE:-https://tunnelcove.com/download}/$version"
file="tunnelcove_${os}_${arch}.tar.gz"

command -v curl >/dev/null 2>&1 || fail "curl is required"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

say "Downloading $file ..."
code="$(curl -sSL -o "$tmp/$file" -w '%{http_code}' "$base/$file")" || fail "download failed: $base/$file (check your internet connection)"
case "$code" in
  200) ;;
  404) fail "no release of tunnelcove for $os/$arch is published yet (version: $version). See https://tunnelcove.com/docs#install, or try again later." ;;
  *) fail "download failed with HTTP $code: $base/$file" ;;
esac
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
  *)
    case "${SHELL##*/}" in
      zsh) rc="~/.zshrc" ;;
      bash) if [ "$(uname -s)" = Darwin ]; then rc="~/.bash_profile"; else rc="~/.bashrc"; fi ;;
      fish) rc="" ;;
      *) rc="~/.profile" ;;
    esac
    if [ -n "$rc" ]; then
      say "Add $dir to your PATH: echo 'export PATH=\"$dir:\$PATH\"' >> $rc"
      say "Then open a new terminal."
    else
      say "Add $dir to your PATH: fish_add_path $dir"
    fi ;;
esac
say ""
say "Next: copy your token from https://tunnelcove.com/account and run"
say "  tunnelcove login <token>"
say "  tunnelcove http 3000"
