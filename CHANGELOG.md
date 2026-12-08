# Breaking changes

## Unreleased

- The Go module is in `src/`; builds require Go 1.27.4.
- The mirror root uses `data/`, `cache/`, staging and journal recovery. Old
  snapshot roots are rejected. Create a fresh root, verify it, then switch
  readers from `current` to `data`.
- Updates are atomic per file, not across the directory. No snapshot retention
  or automatic rollback is provided.
- Reconciliation repairs local edits/deletions and removes extra files even
  when the remote SHA is unchanged. Network fetch and cached repair run
  independently; webhooks cannot bypass retry backoff.
- Enabled HTTP requires authentication. Repository credentials require HTTPS
  or SSH with a pinned host key. Secrets can be mounted as files.
- Status uses `applied_at` instead of `published_at`; metric outcome `applied`
  replaces `published`, and `git_sync_last_application_timestamp_seconds`
  replaces `git_sync_last_publication_timestamp_seconds`. Attempt/duration
  metrics now measure local work; fetch has separate metrics.
- Containers run as UID/GID 65532. Bind mounts must grant that user access.
- Windows runtime, Git symlinks, LFS and submodules are unsupported.

See [operations](docs/operations.md) and [deployment](docs/production.md).
