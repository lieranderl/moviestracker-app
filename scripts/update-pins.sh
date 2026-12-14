#!/usr/bin/env bash
# Moves the TorrServer and GStreamer pins to their latest stable upstream
# releases, once those are at least a week old (like Dependabot's cooldown):
#
#   scripts/torrserver.lock        TorrServer's version and the SHA-256 GitHub
#                                  publishes for each file, and its licence's
#   macos/install-gstreamer.sh     GStreamer's version, SHA-256 and size
#   internal/gstinstall/windows.lock
#                                  GStreamer's packages for Windows: their
#                                  version, sizes, SHA-256 and addresses
#
# It prints one line per pin it moved ("TorrServer MatriX.145 → MatriX.146")
# and nothing when all are current. .github/workflows/pins.yml opens a pull
# request with the result; CI then builds and tests with the new versions.
#
# Needs curl and jq. GH_TOKEN, when set, is sent to GitHub's API.
# Tests replace upstream with PINS_GITHUB_API, PINS_GITHUB_RAW,
# PINS_GSTREAMER and PINS_PYPI, the repository with PINS_ROOT, and the time with PINS_NOW.
set -euo pipefail

root="${PINS_ROOT:-$(cd "$(dirname "$0")/.." && pwd)}"
github_api="${PINS_GITHUB_API:-https://api.github.com}"
github_raw="${PINS_GITHUB_RAW:-https://raw.githubusercontent.com}"
gstreamer="${PINS_GSTREAMER:-https://gstreamer.freedesktop.org/data/pkg/osx}"
pypi="${PINS_PYPI:-https://pypi.org/pypi}"
now="${PINS_NOW:-$(date +%s)}"
min_age=$((7 * 24 * 3600))

lock="$root/scripts/torrserver.lock"
gst_script="$root/macos/install-gstreamer.sh"
gst_windows="$root/internal/gstinstall/windows.lock"

fail() {
  echo "update-pins: $*" >&2
  exit 1
}

fetch() {
  curl -fsSL --retry 3 --connect-timeout 20 "$@"
}

sha256() {
  if command -v sha256sum >/dev/null; then
    sha256sum | awk '{print $1}'
  else
    shasum -a 256 | awk '{print $1}'
  fi
}

# is_newer <candidate> <pinned>: whether dotted version candidate ("145",
# "1.28.10") comes after pinned, comparing numbers, not text.
is_newer() {
  [ "$1" != "$2" ] &&
    [ "$(printf '%s\n%s\n' "$2" "$1" | sort -t. -k1,1n -k2,2n -k3,3n -k4,4n | tail -1)" = "$1" ]
}

# old enough <unix time>: whether a release published then has waited a week.
old_enough() {
  [ $((now - $1)) -ge "$min_age" ]
}

# TorrServer's pinned builds (TorrServer-gst-*) come from its MatriX series.
# Upstream may mark a release of another series latest (Silo.2 has no
# GStreamer builds), so the newest stable MatriX release is chosen from the
# list, and a newer one outside it is only reported, for a person to look at.
update_torrserver() {
  local auth=() releases rel tag published pinned newest
  [ -n "${GH_TOKEN:-}" ] && auth=(-H "Authorization: Bearer $GH_TOKEN")
  # ${auth[@]+…}: macOS's bash 3.2 calls an empty array unbound under set -u.
  releases="$(fetch ${auth[@]+"${auth[@]}"} -H "Accept: application/vnd.github+json" "$github_api/repos/YouROK/TorrServer/releases?per_page=100")"
  pinned="$(awk '$1 == "version" {print $2}' "$lock")"
  newest="$(jq -r '[.[] | select((.prerelease or .draft) | not)] | max_by(.published_at) | .tag_name // empty' <<<"$releases")"
  rel="$(jq -c '[.[] | select((.prerelease or .draft) | not) | select(.tag_name | test("^MatriX\\.[0-9]+(\\.[0-9]+)*$"))]
    | max_by(.tag_name | ltrimstr("MatriX.") | split(".") | map(tonumber)) // empty' <<<"$releases")"
  [ -n "$rel" ] || fail "TorrServer has no stable MatriX.<number> release: pin it by hand"
  tag="$(jq -r '.tag_name' <<<"$rel")"
  published="$(jq -r '.published_at | fromdateiso8601' <<<"$rel")"
  if [ -n "$newest" ] && [[ ! "$newest" =~ ^MatriX\. ]]; then
    echo "update-pins: TorrServer's newest release is $newest, outside the MatriX series; staying on MatriX (pin it by hand to move)" >&2
  fi
  # No downgrades, should the pin be newer than every listed release.
  is_newer "${tag#MatriX.}" "${pinned#MatriX.}" || return 0
  old_enough "$published" || return 0

  # Every pinned file must be in the release, with GitHub's digest.
  local next="$lock.next" name digest
  cp "$lock" "$next"
  while read -r name; do
    digest="$(jq -r --arg n "$name" '.assets[] | select(.name == $n) | .digest // empty' <<<"$rel")"
    [[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]] || { rm -f "$next"; fail "TorrServer $tag has no SHA-256 for $name"; }
    set_value "$next" "$name" "${digest#sha256:}"
  done < <(awk '$1 ~ /^TorrServer-/ {print $1}' "$lock")
  set_value "$next" LICENSE "$(fetch "$github_raw/YouROK/TorrServer/$tag/LICENSE" | sha256)"
  set_value "$next" version "$tag"
  mv "$next" "$lock"
  echo "TorrServer $pinned → $tag"
}

# set_value <file> <key> <value>: the second word of the line starting with key.
set_value() {
  awk -v k="$2" -v v="$3" '$1 == k {$0 = k " " v} {print}' "$1" >"$1.tmp" && mv "$1.tmp" "$1"
}

# GStreamer's even minor versions are stable (1.28.x); odd ones (1.29.x) are
# development releases.
update_gstreamer() {
  local pinned latest pkg headers published sum size
  pinned="$(sed -n 's/^gst_version="\(.*\)"$/\1/p' "$gst_script")"
  latest="$(fetch "$gstreamer/" | grep -oE 'href="1\.[0-9]*[02468]\.[0-9]+/"' | sed -E 's/href="(.*)\/"/\1/' | sort -t. -k1,1n -k2,2n -k3,3n | tail -1)"
  [ -n "$latest" ] || fail "no GStreamer versions at $gstreamer/"
  is_newer "$latest" "$pinned" || return 0

  pkg="gstreamer-1.0-$latest-universal.pkg"
  headers="$(fetch -I "$gstreamer/$latest/$pkg" | tr -d '\r')"
  published="$(awk -F': ' 'tolower($1) == "last-modified" {print $2}' <<<"$headers" | jq -R 'strptime("%a, %d %b %Y %H:%M:%S GMT") | mktime')"
  size="$(awk -F': ' 'tolower($1) == "content-length" {print $2}' <<<"$headers")"
  [[ "$size" =~ ^[0-9]+$ ]] || fail "GStreamer $latest: no size for $pkg"
  old_enough "$published" || return 0
  sum="$(fetch "$gstreamer/$latest/$pkg.sha256sum" | awk -v p="$pkg" '$2 == p || $2 == "*" p {print $1}')"
  [[ "$sum" =~ ^[0-9a-f]{64}$ ]] || fail "GStreamer $latest: no SHA-256 for $pkg"

  sed -e "s/^gst_version=\".*\"$/gst_version=\"$latest\"/" \
    -e "s/^gst_sha256=\".*\"$/gst_sha256=\"$sum\"/" \
    -e "s/^gst_size=.*$/gst_size=$size/" "$gst_script" >"$gst_script.next"
  chmod +x "$gst_script.next"
  mv "$gst_script.next" "$gst_script"
  echo "GStreamer $pinned → $latest"
}

# The Windows app unpacks GStreamer's own Python packages from PyPI. They are
# uploaded one by one, the Mac's first, so the newest stable version is taken
# that has a Windows file in every package, the youngest a week old.
update_gstreamer_windows() {
  local pinned latest lines packages=() name
  pinned="$(awk '$1 == "version" {print $2}' "$gst_windows")"
  while read -r name; do packages+=("$name"); done < <(awk 'NF == 4 && $1 != "#" {print $1}' "$gst_windows")
  [ "${#packages[@]}" -gt 0 ] || fail "$gst_windows names no packages"
  # One line per version and package: version, name, size, SHA-256, address.
  lines="$(for name in "${packages[@]}"; do
    fetch "$pypi/$name/json" | jq -r --arg name "$name" --argjson before "$((now - min_age))" '
      .releases | to_entries[] | .key as $v
      | select($v | test("^1\\.[0-9]*[02468]\\.[0-9]+$"))
      | .value[] | select(.filename == "\($name)-\($v)-cp39-abi3-win_amd64.whl" and (.yanked | not))
      | select((.upload_time_iso_8601 | sub("\\.[0-9]+"; "") | fromdateiso8601) <= $before)
      | [$v, $name, .size, .digests.sha256, .url] | join(" ")'
  done)"
  latest="$(awk -v want="${#packages[@]}" '{n[$1]++} END {for (v in n) if (n[v] == want) print v}' <<<"$lines" | sort -t. -k1,1n -k2,2n -k3,3n | tail -1)"
  [ -n "$latest" ] || fail "no GStreamer version has all its Windows packages at $pypi"
  is_newer "$latest" "$pinned" || return 0
  awk -v v="$latest" '$1 == v && ($3 !~ /^[0-9]+$/ || $4 !~ /^[0-9a-f]+$/ || length($4) != 64 || $5 !~ /^https:\/\/files\.pythonhosted\.org\//) {bad = 1} END {exit bad}' <<<"$lines" ||
    fail "GStreamer $latest: PyPI gives no size, SHA-256 or address for a Windows package"
  {
    sed -n '/^#/p' "$gst_windows"
    echo "version $latest"
    awk -v v="$latest" '$1 == v {print $2, $3, $4, $5}' <<<"$lines"
  } >"$gst_windows.next"
  mv "$gst_windows.next" "$gst_windows"
  echo "GStreamer for Windows $pinned → $latest"
}

update_torrserver
update_gstreamer
update_gstreamer_windows
