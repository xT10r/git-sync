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

Secrets support `GITSYNC_REPOSITORY_TOKEN_FILE`,
`GITSYNC_HTTP_AUTH_PASSWORD_FILE`, `GITSYNC_HTTP_AUTH_TOKEN_FILE` and
`GITSYNC_REPOSITORY_SSH_KEY_PASSPHRASE_FILE`.
Use either a direct environment value or its file alternative, not both.
Explicit CLI secrets override environment sources, including explicit empty
values; arguments can expose secrets in process listings. Prefer read-only
mounted secret files. Files must be regular, at most 64 KiB and contain one
nonempty line (trailing CR/LF allowed). Files are read at startup: restart after
rotation. Environment secret defaults are omitted from help output.

Remote repositories use HTTPS or SSH. Use a repository-scoped read-only token
with the Basic/Bearer mode required by the Git host, or a read-only SSH deploy key.
HTTPS URL credentials and SSH URL passwords are forbidden; SSH usernames in the
URL are allowed. Tokens require HTTPS; anonymous HTTP is also supported.
The service does not issue or refresh tokens/keys.

SSH accepts `ssh://git@host:2222/team/repo.git` and `git@host:team/repo.git`.
Mount the private key and a reviewed `known_hosts` file read-only; both files
must be regular, nonempty and at most 64 KiB. The private key may use OpenSSH/PEM
format; encrypted keys require the passphrase secret. These settings are read at
startup, so restart after key/host-pin rotation. Unknown or changed server keys
are rejected. Negotiation uses only supported algorithms for the configured
host pins; a single ED25519 pin works when the server also offers RSA.
Obtain host fingerprints from the provider/operator through a
trusted channel; an unverified ssh-keyscan result is not a trust decision.

```sh
docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  -v git-sync-data:/git \
  -v /srv/secrets/id_ed25519:/run/secrets/git-key:ro \
  -v /srv/secrets/known_hosts:/run/secrets/known_hosts:ro \
  -e GITSYNC_REPOSITORY_URL=git@git.example.org:team/config.git \
  -e GITSYNC_REPOSITORY_SSH_KEY_FILE=/run/secrets/git-key \
  -e GITSYNC_REPOSITORY_SSH_KNOWN_HOSTS_FILE=/run/secrets/known_hosts \
  git-sync:local
```

UID 65532 must be able to read the mounted key. No SSH executable or agent is
required. Local absolute paths and `file:///` URLs are a separate source
transport, used by offline fixtures; they are not a credential-file mode.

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

The webhook is a generic authenticated trigger, not a provider-specific signed
webhook receiver. It schedules work and does not wait for completion.

The first attempt is immediate. Errors trigger exponential backoff with bounded
jitter from the configured interval to five minutes (or the interval itself
when longer). Success resets network backoff. Local verification/repair runs
independently at the configured interval from the previous local completion,
using the latest completely fetched target or the last applied cached revision.
A stalled/failed fetch does not delay cached repair. Each operation has its own
timeout. Shutdown cancels both workers and waits for them.

Webhooks cannot shorten failed fetch/local retry deadlines. Healthy requests
coalesce and observe a minimum gap of min(interval, 1 second) from completion;
at most one fetch and one local operation run concurrently.

Metrics: `git_sync_attempts_total{outcome="applied|unchanged|error"}`,
`git_sync_duration_seconds`, `git_sync_last_success_timestamp_seconds`,
`git_sync_last_application_timestamp_seconds`, `git_sync_ready`.
Fetch failure can leave readiness true for the previous completed revision.
Alert on degraded status, remote staleness and disk usage as well.

Status separates desired_sha from applied sha, fetching from syncing, and
fetch_error from local_error. next_fetch_attempt describes network scheduling;
next_attempt describes local scheduling (zero while active/waiting for cache).
last_fetch_success is unknown/zero until the first successful fetch in this
process. last_local_success advances for cached repair. last_success advances
only when a successful fetch is confirmed by local reconciliation, so cached
repairs cannot conceal a remote outage. ready describes checked local data;
degraded can remain true while ready is true.

Additional metrics: git_sync_fetch_attempts_total{outcome="success|error"},
git_sync_fetch_duration_seconds, git_sync_last_fetch_success_timestamp_seconds,
git_sync_last_local_success_timestamp_seconds. Existing attempts/duration now
measure local work only, not combined network and application attempts. Update
dashboards accordingly; expected initial absence of cache is not an error.

## Event messages

Structured JSON logs distinguish a new applied revision (revision applied,
reason=revision_change) from same-SHA data repair (directory repaired,
reason=local_drift). Both count as applied local reconciliations; this counter
is not a count of unique commits. A no-op increases unchanged without rewriting
files or emitting an application event.

Failed fetch and local attempts increment their own error counters and emit
bounded WARN messages. The first successful attempt after each error emits
repository fetch recovered or directory synchronization recovered once.
Unchanged healthy polling does not emit INFO messages. Logs exclude credentials
and raw transport/filesystem errors. Timestamps use UTC; Prometheus timestamp
gauges have seconds resolution. Counters reset when the process restarts;
compare deltas within one process or use rate/increase in Prometheus.

## Storage and recovery

| Root entry | Purpose |
|---|---|
| `data/` | consumer files |
| `cache/` | bare Git object cache |
| `staging/` | prepared additions/modifications |
| `state.json` | last completed SHA and application time |
| `journal.json` | unfinished application's base/target SHAs |
| `.git-sync.json`, `.git-sync.lock` | identity and single-writer lock |

One process owns the entire root; consumers only read `data/`. Keep staging
and data on the same filesystem. Protect the cache, data and backups: they
contain private repository contents. Local changes inside data are overwritten
or removed on the next successful reconciliation; application-owned mutable
files belong outside data. Never modify cache, staging or service metadata.
Concurrent external writers during reconciliation are unsupported.

Each reconciliation inspects actual data, even when the remote SHA is unchanged.
Missing/modified tracked files, extra paths and file/directory obstructions are
reconciled against the selected tree. Root-scoped removal never follows a local
symlink outside data. Startup checks actual files before restoring readiness.
Readiness describes the last check, not a continuous filesystem watch.

Tracked file contents are hashed using bounded-memory streaming on every check;
large trees incur read IO even on an unchanged SHA. Choose the interval for the
storage workload. Correct files retain identity and are not copied again.
All files requiring replacement are staged before application.
Applied SHA advances only after all operations succeed. Preparation failure
preserves data; fetch failure preserves the desired cached target while the
independent local worker continues checking and repairing data. Application failure may leave mixed revisions and readiness
false. The local worker replays the journal offline before applying another target;
a concurrent fetch may already be loading a newer revision. Do not delete
the journal or cache to force readiness.

For corrupt storage: stop the writer, preserve the root for diagnosis, initialize
a new root, verify readiness/SHA/content and switch readers. Automatic rollback
and cache repair are unavailable. Staging may reach a full tree's size and the
Git cache has no enforced size limit.

Configuration errors exit 2; fatal startup/HTTP errors exit 1; help and graceful
SIGTERM exit 0. Sync errors keep the process alive for retries.

## Migration

Root format v2 refuses old snapshot roots without deleting them. Use a fresh
root, verify readiness/SHA/content, then switch readers from `current` to `data`.
Retain the old volume/image until migration is verified.
Status `published_at` became `applied_at`, metric outcome `published` became
`applied`, and `git_sync_last_publication_timestamp_seconds` became
`git_sync_last_application_timestamp_seconds`.

## Development and CI

The module and packages live in `src/`. Reusable workflows in
`.github/workflows/` separate tests, security and container checks from
orchestration and publication. Add stages as reusable workflows and connect
them to both CI and release gates. Generated reports and investigation notes
belong in ignored `.local/` or `build/`.

From `src/`:

```sh
mkdir -p ../build
go vet ./...
go test -race -coverprofile=../build/coverage.out ./...
go tool cover -html=../build/coverage.out -o ../build/coverage.html
go test -run '^$' -bench BenchmarkUnchangedMirror -benchmem ./internal/mirror
govulncheck ./...
```

Linux CI checks runtime fixtures and races. Windows checks shared components
and explicit unsupported startup. Container smoke checks data updates, HTTP
auth, non-root operation, restart and shutdown. Validate other OS/storage
combinations before deploying there.

## Release configuration

Tags matching `v*.*.*` trigger the gated release workflow. Configure
`DOCKER_USERNAME` and `DOCKER_PASSWORD` (a scoped Docker Hub access token)
for the existing `xt10r/git-sync` image destination before publishing. Changes
in this branch do not publish anything by themselves. The release loads the
same per-platform image archives that passed scans and combines them into a
multi-platform tag. Keep the image security/SBOM artifacts for traceability.

Pin updates and weekly security scans are configured in GitHub Actions and
Dependabot; ensure these features are enabled for the repository. A clean local
run does not prove that hosted workflows or production storage were exercised.
Certificate monitoring also runs daily and gates releases. It fails 90 days
before the additional root expires, when the official certificate changes, or
when freshness cannot be established. Reports explicitly mark revocation UNKNOWN;
see [certificate monitoring and rotation](../certs/README.md#monitoring-and-rotation).
Trust anchor changes require review and rebuilding/redeploying the image.

See [production rollout and recovery](production.md) for deployment checks.


## Regression coverage and allocation budgets

The normal Linux test job includes a 1000-file mixed update: 250 files preserved,
250 modified, 250 deleted, 250 moved, and 250 new files added. It checks the
complete resulting tree, exact replacement count, preserved inode/mtime, no-op,
and same-SHA repair. Another test replaces a 64 MiB file and verifies SHA-256 and
size. A 256-file interrupted update fails after 128 replacements, then recovers
the remaining files from its journal without an available source branch.
These are synthetic scale fixtures, not a maximum supported workload.

The reusable performance.yml workflow runs warm cached reconciliation benchmarks
for 1000 small files and a 64 MiB blob. CI/release fail if allocation exceeds
8 MiB/op or 2 MiB/op respectively, or either measurement is missing. Reports
include timings, bytes/op, allocations/op and Go version. The budget excludes
initial clone/fetch and does not constrain total RSS or remote repository size.

Runtime timings are recorded, without a hard ns/op gate on shared runners.
Reliable timing regression comparisons require a controlled runner and repeated
baseline measurements. Budget changes need investigation and review; do not
raise limits merely to make CI green. Memory soak and SSH stall diagnostics
remain separate local checks described in production operations.


## Viewing GitHub Actions reports

Open Actions, select a workflow run and view Summary. Test jobs publish package
results, passed/failed/error/skipped execution counts, package durations, total
statement coverage, build outcome and binary sizes/SHA-256. Counts include
repeats and subtests; unit and integration cases share the same Go test stream.
The summary runs after failures as well; missing or incomplete evidence is
explicitly reported, not presented as a successful empty run.

Download tests-ubuntu-latest or tests-windows-latest under the run's Artifacts
for tests.json, junit.xml, test-summary.json, coverage.out/HTML/text,
build-manifest.json and summary.md. Coverage HTML must be downloaded and opened
locally. JUnit XML is provided for consumers; GitHub does not automatically
create a dedicated test-results view from this file alone. CI binaries themselves
are not included in these report archives.

The performance job publishes its allocation gate table in Summary and raw
benchmark/JSON reports as performance-regressions. Certificate monitoring also
publishes a Summary section. Source security, Gitleaks, per-architecture container
security and SBOM reports are separate artifacts. SARIF files currently remain
downloadable artifacts; automatic upload to GitHub's Security/code-scanning view
is not configured.

Most reports are retained14days; secret-scan artifacts7days. GitHub job logs
also show build/test command output. Local previews are not hosted Actions runs;
the configured reporting must still be exercised after publishing the branch.
