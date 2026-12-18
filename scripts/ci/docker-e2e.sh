#!/usr/bin/env bash
# Single-quoted scripts below run in the container and expand there.
# shellcheck disable=SC2016

# Builds the image and runs it with compose.yaml as a Linux server or NAS
# would, then checks it end to end: health, the bundled seedpipe on loopback
# and no TorrServer in the image, working GStreamer, non-root processes, only
# port 8095 published, first-run setup with the code from the log,
# persistence across a restart, graceful shutdown, TorrServer's old variables
# ignored, the torrents of an earlier release's TorrServer brought into
# seedpipe on the first start after the upgrade, and the licences.
#
#   scripts/ci/docker-e2e.sh           (make docker-smoke)
#
# It needs Docker with Compose and port 8095 free, and removes what it made.
set -euo pipefail
# Under pipefail, "cmd | grep -q x" can fail after a match: grep -q stops
# reading, cmd dies of SIGPIPE. Checks use "cmd | grep x >/dev/null".

root="$(cd "$(dirname "$0")/../.." && pwd)"
image="${IMAGE:-moviestracker:e2e}"
key="e2e-shared-tmdb-key-$$"
jacred_key="e2e-shared-jacred-key-$$"
base=http://127.0.0.1:8095
work="$(mktemp -d)"
project=moviestracker-e2e
compose=(docker compose --project-name "$project" -f "$root/compose.yaml" -f "$work/override.yaml")
cat > "$work/override.yaml" <<EOF
services:
  moviestracker:
    image: $image
    container_name: $project
EOF
cleanup() {
  "${compose[@]}" down --volumes >/dev/null 2>&1 || true
  docker rm -f "$project-external" "$project-upgrade" >/dev/null 2>&1 || true
  docker volume rm "$project-upgrade" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

step() { printf '\n==> %s\n' "$*"; }
fail() {
  printf 'FAIL: %s\n' "$*" >&2
  docker logs --tail 80 "$project" >&2 2>&1 || true
  exit 1
}
in_container() { docker exec "$project" "$@"; }
health() { docker inspect -f '{{.State.Health.Status}}' "$project" 2>/dev/null || true; }
wait_healthy() {
  for _ in $(seq 1 90); do
    [ "$(health)" = healthy ] && return 0
    sleep 1
  done
  fail "the container did not become healthy (health: $(health))"
}
location() { curl -sS -o /dev/null -w '%{redirect_url}' "$base$1"; }
# commands lists the command lines of the processes in container $1.
commands() {
  docker exec "$1" bash -c 'for p in /proc/[0-9]*; do tr "\0" " " <"$p/cmdline" 2>/dev/null; echo; done'
}
# seedpipe_port is the API port of the seedpipe Moviestracker runs in
# container $1, once it runs.
seedpipe_port() { commands "$1" | sed -n 's|^/usr/local/bin/seedpipe serve --listen 127\.0\.0\.1:\([0-9]*\).*|\1|p' | sed -n 1p; }
wait_seedpipe() {
  for _ in $(seq 1 60); do
    [ -n "$(seedpipe_port "$1")" ] && return 0
    sleep 1
  done
  fail "seedpipe is not running in $1"
}
# no_torrserver fails when a TorrServer runs in container $1.
no_torrserver() {
  if commands "$1" | grep '^/usr/local/bin/torrserver' >/dev/null; then
    fail "TorrServer runs in $1, but seedpipe is the only torrent engine"
  fi
}

step "Build the image (the shared TMDB and JacRed keys as build secrets)"
if [ -z "${IMAGE:-}" ]; then
  MT_SHARED_TMDB_KEY="$key" MT_SHARED_JACRED_KEY="$jacred_key" docker build \
    --secret id=tmdb_key,env=MT_SHARED_TMDB_KEY --secret id=jacred_key,env=MT_SHARED_JACRED_KEY \
    --build-arg VERSION=v0.0.0-e2e -t "$image" "$root"
  docker run --rm --entrypoint grep "$image" -q "$key" /usr/local/bin/moviestracker ||
    fail "the binary lacks the shared TMDB key it was built with"
  docker run --rm --entrypoint grep "$image" -q "$jacred_key" /usr/local/bin/moviestracker ||
    fail "the binary lacks the shared JacRed key it was built with"
  docker history --no-trunc "$image" | grep "$jacred_key" >/dev/null && fail "the image history holds the shared JacRed key"
  [ "$(docker run --rm "$image" --version)" = "moviestracker v0.0.0-e2e" ] || fail "the image does not know its version"
  docker history --no-trunc "$image" | grep "$key" >/dev/null && fail "the image history holds the shared TMDB key"
fi

step "The image carries the pinned seedpipe, and no TorrServer"
docker run --rm --entrypoint test "$image" ! -e /usr/local/bin/torrserver ||
  fail "the image still carries /usr/local/bin/torrserver"
[ "$(docker run --rm --entrypoint /usr/local/bin/seedpipe "$image" --version | awk '{print $2}')" = "$(awk '$1 == "version" {print $2}' "$root/internal/seedpipe/seedpipe.lock")" ] ||
  fail "/usr/local/bin/seedpipe is not the pinned seedpipe"
docker run --rm --entrypoint /usr/local/bin/seedpipe-hls-worker "$image" --check >/dev/null ||
  fail "seedpipe's HLS worker cannot run with the image's GStreamer"

step "Licences travel with the image"
for f in LICENSE NOTICE GSTREAMER.txt seedpipe-LICENSE seedpipe-NOTICE seedpipe-THIRD-PARTY-LICENSES.txt; do
  docker run --rm --entrypoint test "$image" -s "/usr/share/doc/moviestracker/$f" || fail "no /usr/share/doc/moviestracker/$f"
done
for pkg in libgstreamer1.0-0 gstreamer1.0-plugins-good gstreamer1.0-plugins-bad gstreamer1.0-plugins-ugly gstreamer1.0-libav; do
  docker run --rm --entrypoint test "$image" -s "/usr/share/doc/$pkg/copyright" || fail "no copyright file for $pkg"
done
docker run --rm --entrypoint grep "$image" -q "GNU AFFERO GENERAL PUBLIC LICENSE" /usr/share/doc/moviestracker/LICENSE ||
  fail "the image's LICENSE is not the AGPL"
for f in TorrServer-LICENSE TorrServer-SOURCE.txt; do
  docker run --rm --entrypoint test "$image" ! -e "/usr/share/doc/moviestracker/$f" || fail "the image still carries $f"
done

step "Start with compose.yaml"
"${compose[@]}" up -d
wait_healthy
[ "$(in_container moviestracker --health && echo ok)" = ok ] || fail "moviestracker --health fails"
published="$(docker port "$project" | sed 's/ ->.*//' | sort -u | tr '\n' ' ')"
[ "$published" = "8095/tcp " ] || fail "published ports: $published (want 8095/tcp only)"

step "Moviestracker runs the bundled seedpipe on loopback and no TorrServer, all as uid 1000"
wait_seedpipe "$project"
no_torrserver "$project"
port="$(seedpipe_port "$project")"
# /proc/net/tcp: local address:port in hex, state 0A is LISTEN.
hexport="$(printf '%04X' "$port")"
listen="$(in_container cat /proc/net/tcp /proc/net/tcp6 | awk -v p=":$hexport" '$4 == "0A" && $2 ~ p"$" {print $2}')"
[ "$listen" = "0100007F:$hexport" ] || fail "seedpipe's API listens on ${listen:-nothing}, not only 127.0.0.1"
uids="$(in_container bash -c 'for p in /proc/[0-9]*; do awk "/^Uid:/{print \$2}" "$p/status"; done' | sort -u | tr '\n' ' ')"
[ "$uids" = "1000 " ] || fail "processes run as uid(s) $uids, not only 1000"
in_container bash -c 'tr "\0" " " </proc/1/cmdline' | grep '^/usr/bin/tini' >/dev/null || fail "PID 1 is not tini"

step "The image's GStreamer converts MKV with AC3 for the browser"
in_container bash -c '
  set -e
  gst-launch-1.0 -q videotestsrc num-buffers=60 ! video/x-raw,width=320,height=240,framerate=30/1 ! x264enc tune=zerolatency ! h264parse ! \
    matroskamux name=m ! filesink location=/tmp/e2e.mkv audiotestsrc num-buffers=60 ! audioconvert ! avenc_ac3 ! ac3parse ! m.
  timeout 60 gst-launch-1.0 -q filesrc location=/tmp/e2e.mkv ! matroskademux name=d \
    d.video_0 ! queue ! h264parse ! avdec_h264 ! videoconvert ! x264enc tune=zerolatency ! fakesink sync=false \
    d.audio_0 ! queue ! ac3parse ! avdec_ac3 ! audioconvert ! audioresample ! avenc_aac ! fakesink sync=false
  for e in avdec_h265 avdec_dca avdec_eac3 avdec_truehd; do gst-inspect-1.0 --exists "$e"; done
  rm -f /tmp/e2e.mkv' || fail "GStreamer cannot convert MKV with AC3 to H.264 and AAC"

step "First-run setup from another device, with the code from the log"
[ "$(location /movies)" = "$base/setup" ] || fail "a fresh container does not send visitors to setup"
code="$(docker logs "$project" 2>&1 | sed -n 's/.*setup_code=\([A-Z0-9-]*\).*/\1/p' | tail -n 1)"
[ -n "$code" ] || fail "the log shows no setup code"
password="$(openssl rand -hex 16)"
curl -fsS -X POST "$base/api/setup" -H 'Content-Type: application/json' -H 'Datastar-Request: true' \
  --data "{\"accepted\":true,\"username\":\"e2e\",\"password\":\"$password\",\"setupCode\":\"$code\"}" >/dev/null
[ "$(location /setup)" = "$base/login" ] || fail "setup did not create the administrator"

step "Other apps is gone: nothing listens on 8090 or 8091, and its page is not found"
jar="$work/cookies"
action() { curl -fsS -b "$jar" -c "$jar" -X POST "$base$1" -H 'Content-Type: application/json' -H 'Datastar-Request: true' --data "$2"; }
# As on the sign-in page: accept the disclaimer, then sign in.
action /api/consent '{"accepted":true}' >/dev/null
action /api/login "{\"username\":\"e2e\",\"password\":\"$password\"}" >/dev/null
grep -q datastar_session "$jar" || fail "the administrator could not sign in"
[ "$(curl -s -o /dev/null -w '%{http_code}' -b "$jar" "$base/settings/apps")" = 404 ] || fail "/settings/apps is still there"
# /proc/net/tcp: local port 8090 is 1F9A, 8091 is 1F9B; state 0A is LISTEN.
gateway_listen="$(in_container cat /proc/net/tcp /proc/net/tcp6 | awk '$4 == "0A" && $2 ~ /:1F9[AB]$/ {print $2}')"
[ -z "$gateway_listen" ] || fail "something listens on the old ports for other apps: $gateway_listen"

step "Stopping is graceful and quick"
started=$(date +%s)
"${compose[@]}" stop
took=$(( $(date +%s) - started ))
[ "$took" -lt 25 ] || fail "stopping took ${took}s"
[ "$(docker inspect -f '{{.State.ExitCode}}' "$project")" = 0 ] || fail "exit code $(docker inspect -f '{{.State.ExitCode}}' "$project")"
docker logs "$project" 2>&1 | grep "server stopped cleanly" >/dev/null || fail "the server did not stop cleanly"

step "Accounts, settings and seedpipe's state persist in the volume"
"${compose[@]}" up -d
wait_healthy
[ "$(location /setup)" = "$base/login" ] || fail "the restart lost the administrator"
in_container test -s /data/seedpipe/config.json || fail "seedpipe's settings are not in the volume"
wait_seedpipe "$project"
no_torrserver "$project"
"${compose[@]}" down
"${compose[@]}" up -d
wait_healthy
[ "$(location /setup)" = "$base/login" ] || fail "down and up again lost the administrator"
"${compose[@]}" down --volumes

step "TorrServer's variables are ignored with a warning, and seedpipe runs"
docker run -d --name "$project-external" -e TORRSERVER_URL=http://192.0.2.1:8090 -e MT_ENGINE=torrserver "$image" >/dev/null
for _ in $(seq 1 60); do
  docker logs "$project-external" 2>&1 | grep "Moviestracker running" >/dev/null && break
  sleep 1
done
if ! docker logs "$project-external" 2>&1 | grep 'environment variables are ignored: MT_ENGINE, TORRSERVER_URL' >/dev/null ||
  ! docker logs "$project-external" 2>&1 | grep 'torrents were not brought over' >/dev/null; then
  docker logs --tail 40 "$project-external" >&2 2>&1 || true
  fail "TorrServer's variables were not named as ignored"
fi
wait_seedpipe "$project-external"
no_torrserver "$project-external"
docker rm -f "$project-external" >/dev/null

step "The first start after an upgrade brings the earlier TorrServer's torrents into seedpipe"
# A /data as an earlier release left it: TorrServer's database, with one
# torrent, in /data/engine. The Go toolchain the Dockerfile builds with writes
# it (scripts/ci/torrserver-db), as this user so the work folder stays ours.
golang="$(sed -n 's/^FROM --platform=\$BUILDPLATFORM \(golang:[^ ]*\) AS build$/\1/p' "$root/Dockerfile")"
[ -n "$golang" ] || fail "cannot find the Go image in the Dockerfile"
mkdir -p "$work/fixture"
hash="$(docker run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp -e GOCACHE=/tmp/go-build -e GOMODCACHE=/tmp/go-mod -e GOFLAGS=-buildvcs=false \
  -v "$root:/src:ro" -v "$work/fixture:/out" -w /src "$golang" go run ./scripts/ci/torrserver-db /out/config.db)"
[[ "$hash" =~ ^[0-9a-f]{40}$ ]] || fail "the TorrServer database was not written: $hash"
docker volume create "$project-upgrade" >/dev/null
docker run --rm -u 0 -v "$project-upgrade:/data" -v "$work/fixture:/fixture:ro" --entrypoint bash "$image" -c \
  'install -d -o 1000 -g 1000 -m 0700 /data/engine && install -o 1000 -g 1000 -m 0600 /fixture/config.db /data/engine/config.db'
docker run -d --name "$project-upgrade" -v "$project-upgrade:/data" "$image" >/dev/null
for _ in $(seq 1 90); do
  docker logs "$project-upgrade" 2>&1 | grep "torrents brought over from TorrServer" >/dev/null && break
  sleep 1
done
if ! docker logs "$project-upgrade" 2>&1 | grep "torrents brought over from TorrServer" >/dev/null ||
  ! docker exec "$project-upgrade" grep -q "$hash" /data/torrserver-import.json; then
  docker logs --tail 60 "$project-upgrade" >&2 2>&1 || true
  fail "the earlier TorrServer's torrent was not brought into seedpipe"
fi
wait_seedpipe "$project-upgrade"
no_torrserver "$project-upgrade"
docker rm -f "$project-upgrade" >/dev/null
docker volume rm "$project-upgrade" >/dev/null

step "A data folder it cannot write is explained"
if docker run --rm --tmpfs /data:uid=0,mode=0755 "$image" >"$work/denied.log" 2>&1; then
  fail "it started with a data folder it cannot write"
fi
grep -q "chown -R 1000:1000 /data" "$work/denied.log" || { cat "$work/denied.log"; fail "the error does not say how to fix the folder"; }

printf '\nThe Docker image works: health, seedpipe with GStreamer, setup, persistence, shutdown, the upgrade from TorrServer, licences.\n'
