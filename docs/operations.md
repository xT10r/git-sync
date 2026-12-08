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

## Development and CI

The Go module is in `src/`. Git is required for integration fixtures:

```sh
cd src
mkdir -p ../build
go vet ./...
go test -race -coverprofile=../build/coverage.out ./...
go tool cover -html=../build/coverage.out -o ../build/coverage.html
go test -tags=performance -run '^TestCachedAllocationBudgets$' -benchtime=3x ./internal/mirror
```

| Workflow | Checks |
|---|---|
| `common.yml` | Linux tests/race, Windows shared components, builds, reports |
| `performance.yml` | warm allocation budgets: 2 MiB/op for 64 MiB, 8 MiB/op for 1000 small files |
| `security.yml` | govulncheck, gosec, full-history Gitleaks |
| `container.yml` | amd64 smoke, disk exhaustion, per-architecture Trivy and SBOM |
| `certificates.yml` | trust-root fingerprint, expiry and official source |
| `test.yml` | CI orchestration, including weekly security checks |
| `release.yml` | gated release publication |

Reusable workflows live in `.github/workflows/`; shared smoke/certificate
scripts are in `.ci/`. Add new gates to both CI and release. Linux tests also
cover 1000-file mixed updates, 64 MiB replacement and offline journal recovery.
Allocation tests reuse the benchmarks without race/coverage instrumentation.
Timing is informational on shared runners; allocation budgets do not bound RSS.

Dependabot checks Go modules, GitHub Actions and Docker base images weekly once
`.github/dependabot.yml` reaches `main`. Minor/patch updates are grouped per
ecosystem; major updates stay separate. Dependabot branches run CI on PR
events; `main` is checked again after merging. Enable Dependency graph, Dependabot
alerts and security updates in repository Settings > Advanced Security.
A Dependency Review check on PRs fails on newly introduced high/critical
dependency advisories and writes an Actions summary. It does not submit an approving review or merge dependency PRs.

### Reports

Open Actions, select a run and view Summary. SHA-pinned `dorny/test-reporter`
reads Go JSON directly. Summary mode requires no write permissions and works
for fork PRs. Repeated runs are grouped by test name; the original `go test`
exit status remains authoritative if an earlier repetition fails.

The source variant of `vladopajic/go-test-coverage` checks Linux total coverage
against 75%, without source exclusions. Windows produces raw coverage and HTML.
Reporting runs after failures; failed tests/checks still fail the producing job.

Artifacts `tests-ubuntu-latest` and `tests-windows-latest` contain Go JSON,
coverage profile/HTML/text, Go version and `SHA256SUMS`; Linux also provides
`coverage-breakdown.json`. Summary shows test failures, coverage, binary sizes,
hashes and build outcome. Download coverage HTML to view it locally.
`performance-regressions` contains allocation-test JSON and benchmark text.

Security, certificate and SBOM reports are separate artifacts. SARIF is available
for download; code-scanning upload is not configured. Artifacts are retained for
14 days, except secret scans (7 days). Local investigation output belongs in
ignored `.local/`, not the repository.

### Releases

Tags matching `v*.*.*` trigger release gates. Configure `DOCKER_USERNAME` and
`DOCKER_PASSWORD` as a scoped Docker Hub token for `xt10r/git-sync`. Release
publication uses separate archive build, image publication and GitHub Release
jobs. Both CI and releases run the archive build and Linux binary smoke check.
Publication downloads those archives and the scanned per-platform container
images without rebuilding. Retain SBOM and security artifacts for traceability.

Prepare each release in a PR to `main`, including a nonempty `## X.Y.Z` section
in `CHANGELOG.md`. After merging and a successful CI run, create and push the
separate `vX.Y.Z` tag on that verified commit. The tag must match the changelog
version; its section body becomes the release description. Merging a PR alone
does not publish a release or create a tag. Only stable version tags are
accepted for publication. Missing notes or failed gates block publication. Docker images
are published before the GitHub Release; a later failure can leave images
published without a release.

To resume failed publication without moving a tag, run `Resume verified release`
on `main` with the existing tag and original Release run ID. It requires all
original verification jobs to have passed and their artifacts to remain available.
Scanned image archives expire after one day. Recovery reuses those artifacts
and the original release notes; it does not rebuild or retag source commits.

Certificate checks also run daily and fail 90 days before expiry, on official
source changes or unavailable checks. Revocation remains UNKNOWN. Rotation
requires review and rebuilding/redeploying the image; see
[certificate policy](../certs/README.md#monitoring-and-rotation).
See [deployment and recovery](production.md) for storage and runtime requirements.
