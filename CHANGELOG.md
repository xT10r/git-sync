# Changelog

## 2.0.0

### Service

- Reconcile the selected branch into `data/`, repairing local edits, deletions
  and extra files even when the remote commit is unchanged.
- Fetch with retry backoff independently of cached repair; recover interrupted
  file updates through staging and a journal.
- Support HTTPS tokens and SSH with pinned host keys, including secret files.
- Expose authenticated HTTP endpoints, health checks and Prometheus metrics.

### Breaking changes

- Move the Go module to `src/`; require Go 1.27.4.
- Replace snapshot roots with `data/` and `cache/`. Create a fresh mirror root
  and switch readers from `current` to `data` after verification.
- Apply updates atomically per file. Directory snapshots and automatic rollback
  are unavailable.
- Require authentication when HTTP is enabled. Repository credentials require
  HTTPS or SSH with a pinned host key.
- Replace status `published_at` with `applied_at`, metric outcome `published`
  with `applied`, and `git_sync_last_publication_timestamp_seconds` with
  `git_sync_last_application_timestamp_seconds`. Fetch has separate metrics.
- Run containers as UID/GID 65532; writable mounts must grant that user access.
- Windows runtime, Git symlinks, LFS and submodules are unsupported.

### Build and verification

- Publish test and coverage summaries in GitHub Actions with downloadable reports.
- Check allocation budgets, source vulnerabilities, secrets and certificates.
- Automate dependency update PRs with Dependabot and review new dependencies
  for high/critical vulnerabilities.
- Scan container OS packages and application dependencies separately; publish SBOMs.
- Build release archives separately, reuse scanned container images and take
  release notes from the matching changelog section.

## 1.0.0

Released on 2024-07-01.

- Initial service for synchronizing a local directory with a remote Git repository
  at configurable intervals.
- HTTP server with Basic authentication and custom token authentication.
- Builds for Linux, Windows and macOS; English log messages.
