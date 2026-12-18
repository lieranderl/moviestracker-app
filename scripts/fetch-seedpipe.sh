#!/usr/bin/env bash
# Downloads the pinned seedpipe archive (its HLS build), refuses it unless
# its SHA-256 matches internal/seedpipe/seedpipe.lock, and installs its
# program to dest and its HLS worker beside it (seedpipe-hls-worker, .exe on
# Windows).
#
#   fetch-seedpipe.sh [dest] [licenses-dir]    seedpipe for this machine
#   SP_TARGET=linux/arm64 fetch-seedpipe.sh dest …   for another platform
#
# With licenses-dir, seedpipe's LICENSE (Apache-2.0), NOTICE and
# THIRD-PARTY-LICENSES.txt from the same archive go there too.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
lock="$here/../internal/seedpipe/seedpipe.lock"
version="$(awk '$1 == "version" {print $2}' "$lock")"
dest="${1:-$here/../bin/seedpipe}"
licenses="${2:-}"

target="${SP_TARGET:-}"
if [ -z "$target" ]; then
  case "$(uname -s)" in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    MINGW* | MSYS* | CYGWIN*) os=windows ;;
    *) echo "unsupported OS: $(uname -s)" >&2; exit 1 ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) echo "unsupported CPU: $(uname -m)" >&2; exit 1 ;;
  esac
  target="$os/$arch"
fi
case "$target" in
  darwin/*) platform=macos-universal ext=tar.gz program=seedpipe worker=seedpipe-hls-worker ;;
  linux/amd64) platform=linux-x86_64 ext=tar.gz program=seedpipe worker=seedpipe-hls-worker ;;
  linux/arm64) platform=linux-aarch64 ext=tar.gz program=seedpipe worker=seedpipe-hls-worker ;;
  windows/amd64) platform=windows-x86_64 ext=zip program=seedpipe.exe worker=seedpipe-hls-worker.exe ;;
  windows/arm64) platform=windows-arm64 ext=zip program=seedpipe.exe worker=seedpipe-hls-worker.exe ;;
  *) echo "no seedpipe build for $target" >&2; exit 1 ;;
esac
asset="seedpipe-$version-$platform-hls.$ext"
want="$(awk -v a="$asset" '$1 == a {print $2}' "$lock")"
[ -n "$want" ] || { echo "no pinned checksum for $asset" >&2; exit 1; }

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
echo "Downloading seedpipe ${version} ${asset}…"
curl -fsSL --retry 3 -o "$work/$asset" "https://github.com/lieranderl/seedpipe/releases/download/v$version/$asset"

if command -v sha256sum >/dev/null; then
  got="$(sha256sum "$work/$asset" | awk '{print $1}')"
else
  got="$(shasum -a 256 "$work/$asset" | awk '{print $1}')"
fi
if [ "$got" != "$want" ]; then
  echo "checksum mismatch for $asset: got $got, want $want" >&2
  exit 1
fi

mkdir -p "$work/x"
if [ "$ext" = zip ] && command -v unzip >/dev/null; then
  unzip -q "$work/$asset" -d "$work/x"
elif [ "$ext" = zip ] && [ -x /c/Windows/System32/tar.exe ]; then
  # Some Windows runners lack unzip; Windows' own tar (bsdtar) reads zip.
  /c/Windows/System32/tar.exe -xf "$(cygpath -w "$work/$asset")" -C "$(cygpath -w "$work/x")"
elif [ "$ext" = zip ]; then
  echo "unzip is needed to unpack $asset" >&2
  exit 1
else
  tar -xzf "$work/$asset" -C "$work/x"
fi
src="$work/x/seedpipe-$version-$platform-hls"
mkdir -p "$(dirname "$dest")"
install -m 0755 "$src/$program" "$dest"
install -m 0755 "$src/$worker" "$(dirname "$dest")/$worker"
if [ -n "$licenses" ]; then
  mkdir -p "$licenses"
  install -m 0644 "$src/LICENSE" "$licenses/seedpipe-LICENSE"
  install -m 0644 "$src/NOTICE" "$licenses/seedpipe-NOTICE"
  install -m 0644 "$src/THIRD-PARTY-LICENSES.txt" "$licenses/seedpipe-THIRD-PARTY-LICENSES.txt"
fi
echo "Installed $dest and $(dirname "$dest")/$worker ($version)"
