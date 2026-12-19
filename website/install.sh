#!/bin/sh
# Installs the latest relayx release for Linux or macOS.
#
#   curl -fsSL https://saurabhraghuvanshii.github.io/relayx/install.sh | sh
#
# It downloads the binary for this machine from GitHub releases, checks its
# SHA-256 against checksums.txt, and puts it in /usr/local/bin when that folder
# is writable, otherwise in ~/.local/bin. Set RELAYX_INSTALL_DIR to choose.
set -eu

repo="https://github.com/saurabhraghuvanshii/relayx/releases/latest/download"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) echo "relayx: this script is for Linux and macOS. On Windows, download the zip from https://github.com/saurabhraghuvanshii/relayx/releases" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "relayx: no release for $(uname -m). Build it with Go: go install github.com/saurabhraghuvanshii/relayx/cmd/relayx@latest" >&2; exit 1 ;;
esac

name="relayx_${os}_${arch}.tar.gz"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

echo "Downloading relayx for $os/$arch..."
curl -fsSL "$repo/$name" -o "$tmp/$name"
curl -fsSL "$repo/checksums.txt" -o "$tmp/checksums.txt"

want="$(grep " $name\$" "$tmp/checksums.txt" | cut -d' ' -f1)"
if command -v sha256sum >/dev/null 2>&1; then
  got="$(sha256sum "$tmp/$name" | cut -d' ' -f1)"
else
  got="$(shasum -a 256 "$tmp/$name" | cut -d' ' -f1)"
fi
if [ -z "$want" ] || [ "$want" != "$got" ]; then
  echo "relayx: the download does not match checksums.txt. Nothing was installed; try again." >&2
  exit 1
fi
tar -xzf "$tmp/$name" -C "$tmp" relayx

dir="${RELAYX_INSTALL_DIR:-}"
if [ -z "$dir" ]; then
  if [ -w /usr/local/bin ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
fi
mkdir -p "$dir"
mv "$tmp/relayx" "$dir/relayx"
chmod +x "$dir/relayx"

echo "Installed $("$dir/relayx" version) to $dir/relayx"
case ":$PATH:" in
  *":$dir:"*) echo "Next: cd into your project and run: relayx init" ;;
  *) echo "Add $dir to your PATH, then run relayx init in your project:"
     echo "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.profile && . ~/.profile" ;;
esac
