# Production rollout and recovery

## Before the first deployment

A green local test is insufficient for rollout. Run the hosted CI/release gates
on the exact revision. Retain test/coverage, security, certificate, image-inspect
and SBOM artifacts. Container runtime smoke covers amd64; arm64 builds/scans do
not establish arm64 runtime behavior. Verify the target architecture separately.

Exercise the actual provider and selected branch with a dedicated read-only
HTTPS token or SSH deploy key. Verify wrong/expired credentials and unknown SSH
host keys are rejected. Tokens, host fingerprints and secret-file permissions
are operator inputs. Local HTTPS/SSH protocol fixtures do not validate a live
GitLab, GitHub, GitFlic or GitVerse account.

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

Use both a container memory limit and a lower Go GOMEMLIMIT: the former bounds
container memory and can cause OOM termination; the latter is a soft GC target,
not a hard RSS limit. The local 64 MiB fixture completed under 512 MiB container
memory, GOMEMLIMIT=384MiB and one CPU; this is a measured starting point for that
fixture, not a supported maximum repository size. Go object caches, manifests and
pack indexes grow with the workload/history, and the disk cache has no quota.

At most one fetch and one local application run concurrently. Cancellation is
cooperative: it is not safe to abandon an active writer and start a replacement.
A stuck filesystem syscall or uncooperative dependency can exceed its context
deadline. In particular, the current go-git SSH handshake did not return on a
100 ms operation deadline until the stalled peer closed the connection. This
confirmed limitation requires a transport-level cancellation fix before relying
on SSH timeouts for unattended production operation. Normal SSH authentication
and Git transfer were verified separately.

A canceled shutdown waits for active operations. The local container has a 15s
stop grace period, after which Docker can kill the whole process. There is no
automatic watchdog that kills a stalled operation/process. Monitor remote
freshness, duration and goroutines; readiness can remain true for cached data.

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

These steps require evidence from the deployment environment. They are not a
record that a production host, hosted CI or live provider has already passed them.
