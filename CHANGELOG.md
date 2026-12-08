# Changelog

## Unreleased (breaking)

- Publish test/build and allocation tables to GitHub job summaries. Preserve
  JUnit XML, execution counts, failure details and binary SHA-256 manifests
  alongside raw reports, including incomplete/failed runs.

- Add scale regressions for 1000-file mixed updates, 64 MiB blob replacement and
  interrupted 256-file recovery. Gate warm reconciliation allocation budgets
  in a reusable CI/release workflow and preserve benchmark reports.

- Distinguish revision application from same-SHA directory repair in structured
  logs, emit error-recovery transitions, and keep log delivery outside the status
  lock so a slow sink does not block status/trigger requests.

- Negotiate SSH server algorithms from the configured host pins; a server offering
  several keys now works with a single reviewed pin without enabling SHA-1.

- Separate network backoff from local cached repair. Webhooks no longer bypass
  retry deadlines; status and metrics distinguish remote freshness and local health.
- Exercise staging disk exhaustion in container CI and label release images with
  source/revision/version before scanning and preserving the exact image.

- Restore clean-copy reconciliation even for an unchanged remote SHA: repair
  local edits/deletions, remove extra paths and resolve local path obstructions.
  Validate restored readiness against data; keep correct files untouched.
- Support HTTPS tokens and SSH deploy keys with mandatory known_hosts checking,
  encrypted-key passphrases and startup secret files.
- Disable the optional HTTP listener by default in the container.

- Bundle the reviewed RSA Russian Trusted Root CA and monitor its expiry and
  official source daily; block releases on failed checks and rotate through review.

- Replace snapshots with incremental `data/` updates, staging and journal recovery.
  Individual files are replaced atomically; the tree is not.
- Refuse old root formats. Migrate to a fresh root and switch readers from
  `current` to `data`; update status/metrics described in operations.
- Add single-writer locking, retry backoff and readiness.
- Require authentication for enabled HTTP and HTTPS for repository credentials.
  Support startup secret files alongside environment variables.
- Move the Go module into `src/` and require Go 1.27.4.
- Split CI into reusable stages, collect test/coverage reports, add source,
  secret, dependency and container security gates.
- Run the static container as UID/GID 65532 with only the mirror volume writable.
- Remove unfinished legacy packages. Windows runtime, LFS, symlinks and
  submodules are unsupported.

## v1.0.0 — 2024-07-01

- Initial Git synchronization service with HTTP endpoints and container builds.