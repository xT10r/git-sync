#!/usr/bin/env bash
set -euo pipefail
fixture="$RUNNER_TEMP/git-sync-fixture"
root="$RUNNER_TEMP/git-sync-root"
smoke_token="$(openssl rand -hex 32)"
printf -v authorization 'Authorization: Bearer %s' "$smoke_token"
mkdir -p "$fixture" "$root" reports
git -C "$fixture" init -b main
git -C "$fixture" config user.name Fixture
git -C "$fixture" config user.email fixture@example.invalid
echo one > "$fixture/config"
echo stable > "$fixture/unchanged"
git -C "$fixture" add config unchanged
git -C "$fixture" commit -m initial
chmod -R a+rX "$fixture"
sudo chown 65532:65532 "$root"
docker run -d --name git-sync-smoke --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  -v "$fixture:/fixture:ro" -v "$root:/git" \
  -p 127.0.0.1:18080:8080 \
  -e GITSYNC_REPOSITORY_URL=/fixture \
  -e GITSYNC_HTTP_SERVER_ADDR=0.0.0.0:8080 \
  -e GITSYNC_HTTP_AUTH_TOKEN="$smoke_token" \
  -e GITSYNC_INTERVAL=100ms git-sync:smoke
cleanup() {
  docker logs git-sync-smoke > reports/container-smoke.log 2>&1 || true
  cat reports/container-smoke.log
  docker rm -f git-sync-smoke
}
trap cleanup EXIT
test "$(docker inspect -f '{{.Config.User}}' git-sync-smoke)" = 65532:65532
pid="$(docker inspect -f '{{.State.Pid}}' git-sync-smoke)"
test "$(sudo awk '/^Uid:/ { print $3 }' "/proc/$pid/status")" = 65532
# The application must not create its mirror in the read-only system filesystem.
if docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  -v "$fixture:/fixture:ro" -e GITSYNC_REPOSITORY_URL=/fixture \
  -e GITSYNC_HTTP_SERVER_ADDR= -e GITSYNC_LOCAL_PATH=/etc/forbidden git-sync:smoke > "$RUNNER_TEMP/denied-write.log" 2>&1; then
  echo 'unexpected write access to system filesystem' >&2
  exit 1
fi
grep -Eq 'read-only file system|permission denied' "$RUNNER_TEMP/denied-write.log"
grep -F '/etc/forbidden' "$RUNNER_TEMP/denied-write.log"
wait_content() {
  for ((attempt = 0; attempt < 100; attempt++)); do
    if [[ "$(cat "$root/data/config" 2>/dev/null || true)" == "$1" ]]; then return; fi
    sleep 0.1
  done
  return 1
}
wait_ready() {
  for ((attempt = 0; attempt < 100; attempt++)); do
    if curl --fail --silent http://127.0.0.1:18080/readyz >/dev/null; then return; fi
    sleep 0.1
  done
  return 1
}
wait_content one
wait_ready

# Reproduce local deletion/extra-file drift without advancing the remote SHA.
docker pause git-sync-smoke >/dev/null
sudo rm -- "$root/data/config"
printf 'local-only\n' | sudo tee "$root/data/extra" >/dev/null
docker unpause git-sync-smoke >/dev/null
wait_content one
wait_ready
test ! -e "$root/data/extra"
test "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18080/status)" = 401
curl --fail -X POST -H "$authorization" http://127.0.0.1:18080/webhook
unchanged_inode="$(stat -c %i "$root/data/unchanged")"
echo two > "$fixture/config"
git -C "$fixture" add config
git -C "$fixture" commit -m update
chmod -R a+rX "$fixture"
wait_content two
wait_ready
test "$(stat -c %i "$root/data/unchanged")" = "$unchanged_inode"
test ! -e "$root/snapshots"
test ! -e "$root/current"
test ! -e "$root/journal.json"
staging_entries="$(sudo ls -A "$root/staging")"
test -z "$staging_entries"
git -C "$fixture" update-ref -d refs/heads/main
for ((attempt = 0; attempt < 100; attempt++)); do
  if curl --fail -s -H "$authorization" http://127.0.0.1:18080/status | grep -q '"degraded":true'; then break; fi
  sleep 0.1
done
curl --fail -s -H "$authorization" http://127.0.0.1:18080/status | grep -q '"degraded":true'
test "$(cat "$root/data/config")" = two
before="$(curl --fail -s -H "$authorization" http://127.0.0.1:18080/status)"
printf '%s\n' "$before" > reports/container-outage-before.json
fetch_success="$(jq -r .last_fetch_success <<< "$before")"
local_success="$(jq -r .last_local_success <<< "$before")"
docker pause git-sync-smoke >/dev/null
sudo rm -- "$root/data/config"
printf 'corrupt\n' | sudo tee "$root/data/unchanged" >/dev/null
printf 'extra\n' | sudo tee "$root/data/extra" >/dev/null
docker unpause git-sync-smoke >/dev/null
curl --fail -X POST -H "$authorization" http://127.0.0.1:18080/webhook
wait_content two
wait_ready
for ((attempt = 0; attempt < 100; attempt++)); do
  [[ "$(cat "$root/data/unchanged")" == stable && ! -e "$root/data/extra" ]] && break
  sleep 0.1
done
test "$(cat "$root/data/unchanged")" = stable
test ! -e "$root/data/extra"
after="$(curl --fail -s -H "$authorization" http://127.0.0.1:18080/status)"
printf '%s\n' "$after" > reports/container-outage-after.json
jq -e --arg fetch "$fetch_success" --arg local "$local_success" \
  '.ready and .degraded and (.fetch_error != "") and (.last_fetch_success == $fetch) and (.last_local_success > $local)' <<< "$after"
# The corrupted file legitimately received a new inode during cached repair.
unchanged_inode="$(stat -c %i "$root/data/unchanged")"
docker stop --timeout 10 git-sync-smoke
test "$(docker inspect -f '{{.State.ExitCode}}' git-sync-smoke)" = 0
docker start git-sync-smoke
wait_ready
test "$(cat "$root/data/config")" = two
test "$(stat -c %i "$root/data/unchanged")" = "$unchanged_inode"
test ! -e "$root/snapshots"
test ! -e "$root/current"
docker stop --timeout 10 git-sync-smoke
test "$(docker inspect -f '{{.State.ExitCode}}' git-sync-smoke)" = 0
