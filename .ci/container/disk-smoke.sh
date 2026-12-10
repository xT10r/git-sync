#!/usr/bin/env bash
set -euo pipefail
fixture="$RUNNER_TEMP/git-sync-disk-fixture"
name=git-sync-disk-smoke
token="$(openssl rand -hex 32)"
mkdir -p "$fixture" reports
git -C "$fixture" init -b main
git -C "$fixture" config user.name Fixture
git -C "$fixture" config user.email fixture@example.invalid
echo old > "$fixture/config"
git -C "$fixture" add config
git -C "$fixture" commit -m initial
chmod -R a+rX "$fixture"
docker run -d --name "$name" --read-only --cap-drop=ALL --security-opt=no-new-privileges   --tmpfs /git:rw,noexec,nosuid,size=1m,uid=65532,gid=65532,mode=0700   -v "$fixture:/fixture:ro" -p 127.0.0.1:18082:8080   -e GITSYNC_REPOSITORY_URL=/fixture -e GITSYNC_INTERVAL=100ms   -e GITSYNC_HTTP_SERVER_ADDR=0.0.0.0:8080 -e GITSYNC_HTTP_AUTH_TOKEN="$token" git-sync:smoke
cleanup() {
  docker logs "$name" > reports/container-disk-smoke.log 2>&1 || true
  cat reports/container-disk-smoke.log
  docker rm -f "$name"
}
trap cleanup EXIT
status() { curl --fail -s -H "Authorization: Bearer $token" http://127.0.0.1:18082/status; }
for ((attempt=0; attempt<100; attempt++)); do
  if status | jq -e '.ready and (.sha != "")' > /dev/null; then break; fi
  sleep 0.1
done
before="$(status)"
jq -e '.ready and (.sha != "")' <<< "$before"
sha="$(jq -r .sha <<< "$before")"
printf '%s\n' "$before" > reports/container-disk-before.json
echo new > "$fixture/config"
dd if=/dev/zero of="$fixture/large" bs=1M count=4
git -C "$fixture" add config large
git -C "$fixture" commit -m exceeds-staging-capacity
chmod -R a+rX "$fixture"
for ((attempt=0; attempt<100; attempt++)); do
  if status | jq -e '(.local_error // "") | contains("prepare")' >/dev/null; then break; fi
  sleep 0.1
done
status | tee reports/container-disk-after.json | jq -e --arg sha "$sha"   '.ready and .degraded and (.sha == $sha) and (.desired_sha != $sha) and (.local_error | contains("prepare"))'
pid="$(docker inspect -f '{{.State.Pid}}' "$name")"
test "$(sudo cat "/proc/$pid/root/git/data/config")" = old
# The new file must never become visible, even as a partial file.
sudo test ! -e "/proc/$pid/root/git/data/large"
docker stop --timeout 10 "$name"
test "$(docker inspect -f '{{.State.ExitCode}}' "$name")" = 0
