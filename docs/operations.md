# Configuration and operations

## Configuration

CLI flags override environment, then defaults. No config file is read.

| Flag | Environment | Default |
|---|---|---|
| `--repo-url` | `GITSYNC_REPOSITORY_URL` | required |
| `--repo-branch` | `GITSYNC_REPOSITORY_BRANCH` | `main` |
| `--local-path` | `GITSYNC_LOCAL_PATH` | required; `/git` in image |
| `--repo-user` | `GITSYNC_REPOSITORY_USER` | empty; Basic token uses `git` when omitted |
| `--repo-token` | `GITSYNC_REPOSITORY_TOKEN` | empty |
| `--repo-auth-mode` | `GITSYNC_REPOSITORY_AUTH_MODE` | HTTPS: `basic`; also `bearer` |
| `--repo-ssh-key-file` | `GITSYNC_REPOSITORY_SSH_KEY_FILE` | required for SSH |
| `--repo-ssh-known-hosts-file` | `GITSYNC_REPOSITORY_SSH_KNOWN_HOSTS_FILE` | required for SSH |
| `--repo-ssh-key-passphrase` | `GITSYNC_REPOSITORY_SSH_KEY_PASSPHRASE` | empty; encrypted SSH keys only |
| `--sync-interval` | `GITSYNC_INTERVAL` | `30s` |
| `--sync-timeout` | `GITSYNC_TIMEOUT` | `2m` |
| `--http-server-addr` | `GITSYNC_HTTP_SERVER_ADDR` | disabled in both binary and image |
| `--http-auth-username` | `GITSYNC_HTTP_AUTH_USERNAME` | empty |
| `--http-auth-password` | `GITSYNC_HTTP_AUTH_PASSWORD` | empty |
| `--http-auth-token` | `GITSYNC_HTTP_AUTH_TOKEN` | empty |

For mounted secrets, add `_FILE` to the environment variable for the repository
token, SSH passphrase, HTTP password or HTTP token. Set only one source per
secret. Use readable regular files up to 64 KiB with one nonempty line. The
service reads them at startup. Restart after rotation.

Use HTTPS for repository tokens. Select the Basic or Bearer mode required by
your Git provider. Keep credentials out of URLs and process arguments.

For SSH, use `ssh://git@host:2222/team/repo.git` or `git@host:team/repo.git`.
Mount the private key and verified `known_hosts` file read-only. The service
rejects unknown or changed host keys. Set a passphrase for encrypted keys.
Absolute local paths and file URLs also work as Git sources.

## HTTP

Enabling HTTP requires a Bearer token or a complete Basic username/password pair.
Basic and Bearer cannot be combined. There is no built-in TLS: isolate the
listener and terminate TLS at a proxy for remote access.

| Endpoint | Method | Authentication | Result |
|---|---|---|---|
| `/livez` | GET | public | process responds |
| `/readyz` | GET | public | 200 for completed data without pending application; otherwise 503 |
| `/status` | GET | required | applied SHA/time, ready/degraded/syncing, safe error stage, next attempt |
| `/metrics` | GET | required | Prometheus |
| `/webhook` | POST | required | 202 accepted/coalesced; 503 during shutdown |

`POST /webhook` schedules synchronization. It returns before synchronization
finishes and uses the API credentials, with no provider signature check.

The API rejects duplicate authorization headers and browser cross-origin writes.
Authenticated request bodies are limited to 64 KiB. The listener admits up to
128 connections and 16 concurrent handlers. Excess handlers receive `429` with
`Retry-After`. Headers have a 5-second read timeout. Request reads have 10 seconds.

## Synchronization

The first attempt starts immediately. Fetch failures use exponential backoff
with jitter. The backoff starts at the configured interval and caps at five
minutes or the interval if longer. Local repair runs independently from the
latest complete fetch or the last applied cached revision.

Webhook requests coalesce and respect retry deadlines. The service runs at
most one fetch and one reconciliation at a time. Each has its own timeout.
Canceling an SSH fetch closes its connection, including during the handshake.

## Status, metrics and logs

`/status` distinguishes desired/applied SHA, fetching/syncing, fetch/local errors
and the next retry deadlines. `ready` describes the last verified local tree;
`degraded` can remain true while `ready` is true during a remote outage.

| Metric | Meaning |
|---|---|
| `git_sync_attempts_total{outcome="applied\|unchanged\|error"}` | local reconciliations |
| `git_sync_duration_seconds` | local operation duration |
| `git_sync_fetch_attempts_total{outcome="success\|error"}` | fetch attempts |
| `git_sync_fetch_duration_seconds` | fetch duration |
| `git_sync_last_success_timestamp_seconds` | successful fetch confirmed by local reconciliation |
| `git_sync_last_fetch_success_timestamp_seconds` | last successful fetch in this process; initially zero |
| `git_sync_last_local_success_timestamp_seconds` | last successful local check, including cached repair |
| `git_sync_last_application_timestamp_seconds` | last data change |
| `git_sync_ready` | completed, verified local data |

Cached repair cannot advance remote-success timestamps. Alert on remote
staleness, local errors, readiness and disk usage. Counters reset at restart;
use Prometheus `rate`/`increase` or compare deltas within one process.

JSON logs distinguish `revision applied` (`revision_change`) from
`directory repaired` (`local_drift`). Both increment `applied`; this is not a
count of unique commits. No-ops increment `unchanged` without INFO events.
Fetch/local failures emit bounded WARN messages and separate error counters;
first recovery emits one recovery event. Logs omit credentials and raw transport
errors. Timestamps are UTC; metric timestamp gauges have seconds resolution.

## Storage and recovery

| Root entry | Purpose |
|---|---|
| `data/` | consumer files |
| `cache/` | bare Git object cache |
| `staging/` | prepared additions/modifications |
| `state.json` | last completed SHA and application time |
| `journal.json` | unfinished application's base/target SHAs |
| `.git-sync.json`, `.git-sync.lock` | identity and single-writer lock |

Use one writer per root. Reconciliation restores missing or changed tracked
files and removes extra paths in `data/`. Keep writable consumer files outside
that directory. Readiness reflects the last verification.

Fetch and staging failures preserve the applied files. Once application starts,
an interrupted update can leave mixed revisions. The journal records the base
and target SHAs for replay. See [recovery](production.md#recover).

Configuration errors exit `2`, fatal startup or HTTP errors exit `1`, and
graceful shutdown exits `0`. Fetch and reconciliation errors retry in place.

## CI

The [CI workflow](../.github/workflows/test.yml) runs on pushes, pull requests
and a weekly schedule. Open the run's **Summary** to see the gate results and
download reports.

Changes limited to the listed Markdown guides or changelog run a whitespace
check and Gitleaks. Pull requests also run Dependency Review. Other changes,
scheduled and manual runs, and tag releases run the full set of checks.

| Check | What to look for |
|---|---|
| Tests | Linux race checks, Windows shared components and at least 75% Linux coverage |
| Performance | Warm reconciliation allocation budgets for large blobs and many files |
| Container | AMD64 runtime smoke checks, both image architectures scanned, SBOMs |
| Security | [Scanner and runtime reports](security-testing.md) |
| Certificates | [Trust root validity and source checks](../certs/README.md#monitoring-and-rotation) |

## Publish or resume a release

1. Add a nonempty `## X.Y.Z` section to [CHANGELOG.md](../CHANGELOG.md) in a PR to
   `main`. Its contents become the release notes.
2. After merge and successful CI, push tag `vX.Y.Z` on the verified commit.
3. Check the **Release** workflow. It publishes the scanned images to
   `xt10r/git-sync` using `DOCKER_USERNAME` and `DOCKER_PASSWORD`. It then attaches
   the built archives and checksums to the GitHub Release.

If publication fails after verification, run **Resume verified release** on
`main` with the same tag and original run ID. It checks the completed jobs and
reuses the original artifacts. Scanned image archives expire after one day.
