# Production rollout and recovery

## Before the first deployment

Run CI on the deployed revision and retain test, security and SBOM artifacts.
Runtime smoke checks cover amd64; validate arm64 runtime on the target host.

Exercise the actual provider and selected branch with a dedicated read-only
HTTPS token or SSH deploy key. Verify wrong/expired credentials and unknown SSH
host keys are rejected. Check credential and secret-file permissions on the target host.

Provision a dedicated local filesystem for the service, writable by UID/GID
65532, with case-sensitive names, working exclusive flock and atomic rename.
Staging and data must share that filesystem. Verify this on the target storage;
NFS/SMB and power-loss durability are not guaranteed. Readers mount only data
read-only; mutable application files live elsewhere.

## Start a container

Replace the sample repository and image digest with approved values. Provision
the secret directory so UID 65532 can traverse it and read the token (0600 owned
by that UID, or a narrowly scoped group). Never make private keys world-readable.

~~~sh
docker volume create git-sync-data
docker run -d --name config-mirror --restart unless-stopped \
  --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  -v git-sync-data:/git \
  -v /srv/git-sync-secrets:/run/secrets:ro \
  -e GITSYNC_REPOSITORY_URL=https://git.example.org/team/config.git \
  -e GITSYNC_REPOSITORY_BRANCH=main \
  -e GITSYNC_REPOSITORY_TOKEN_FILE=/run/secrets/repository-token \
  -e GITSYNC_LOCAL_PATH=/git/root \
  -e GITSYNC_INTERVAL=30s -e GITSYNC_TIMEOUT=2m \
  git-sync@sha256:REPLACE_WITH_APPROVED_DIGEST
~~~

HTTP stays disabled in this example. For monitoring, explicitly configure its
bind address and a separate control token file; expose it only through an
authenticated monitoring path/private network with TLS termination as needed.
The readyz/livez probes are unauthenticated. Do not expose the listener publicly.

Before switching readers, verify the exact applied SHA, readiness and representative
files. Updates across files are not atomic: if the consumer requires a consistent
multi-file transaction, this service does not meet that contract.

## Capacity and alerts

Measure representative repository sizes, file counts and update frequency on the
target host before setting memory/CPU limits and intervals. Each local check hashes
tracked contents with streaming reads; it still consumes read bandwidth.
go-git and manifests consume additional memory; blob streaming is not a process
memory bound. An in-memory tmpfs also consumes memory, not durable disk capacity.

Reserve space for Git history, data and staging (up to another full tree), plus
operational headroom. Cache size is unbounded; no automatic GC or quota exists.
Monitor filesystem free bytes/inodes and process memory; configure host/container
limits according to measurements. Reject untrusted oversized repositories
operationally; there is no built-in maximum checkout size.

Alert on ready=0, local/fetch errors, prolonged lack of fetch success, process
restarts and capacity exhaustion. A zero last-fetch-success value means no
successful fetch in this process. Cached repair can keep ready=1 during a remote
outage; it must not satisfy the remote-freshness alert. Choose alert thresholds
to accommodate the configured timeout and capped network backoff.

## Timeout and memory boundaries

Set a container memory limit and a lower `GOMEMLIMIT`. The container limit can
cause OOM termination; `GOMEMLIMIT` is a soft GC target, not a hard RSS limit.
Go object caches, manifests and pack indexes grow with repository size/history.
There is no built-in memory, checkout-size or disk-cache quota.

At most one fetch and one local application run concurrently. Cancellation is
cooperative: a blocked filesystem call or dependency can exceed its context
deadline. SSH handshake cancellation is not reliably bounded by `--sync-timeout`;
fix transport cancellation before relying on SSH deadlines for unattended use.
Do not abandon an active writer and start a replacement on the same root.

Shutdown waits for active operations. Configure a container stop grace period;
after it expires the runtime may kill the process. There is no application
watchdog. Monitor fetch freshness, operation duration and goroutines even when
cached data remains ready.

PID/thread limits do not cap Go goroutines. The HTTP server has IO timeouts but
no application connection-count cap; keep the listener private and limit public
connections at the proxy if exposing it.

## Failure, migration and rollback

On remote failure, preserve the root. Local repair uses the last completely fetched
target, without shortening fetch backoff. On staging exhaustion, free/expand
capacity: preparation leaves old data intact and retries. An application failure
can leave mixed files with readiness false; retain journal/cache and allow replay.

For corrupt cache/metadata or incompatible root formats: stop the writer, preserve
the old root and initialize a new root with the reviewed image/config. Verify
SHA/readiness/content before switching readers. Never run two writers on one root.

For backups, stop the service and copy/snapshot the entire root with ownership and
permissions preserved; restart afterward. Test restore into an isolated root and
verify content/SHA before using it. Encrypt/access-control backups containing
private repository contents. A Git remote does not back up the local configuration,
credential distribution or a revision removed by a force push.

For rollout rollback, retain the old image/config and root until reader cutover
has been validated. Roll back by stopping the new writer and switching readers
to the verified old root/image. Do not start an older root format on a migrated
root. Keeping an old image does not provide automatic data rollback.

Rotate credentials/SSH host pins via reviewed mounted files and restart. Review
certificate-monitoring failures; do not bypass a changed trust anchor. Replace
the reviewed certificate/hash, rebuild, rescan and redeploy; scratch containers
do not update their trust bundle while running. See [certificate policy](../certs/README.md).
