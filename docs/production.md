# Production rollout and recovery

## Deploy

Choose a verified release image by digest. Use a read-only repository token or
SSH deploy key. Test access to the selected branch and confirm that the container
user can read the mounted credentials.

Use a case-sensitive local filesystem with exclusive flock and atomic rename.
Keep `data/` and `staging/` on the same filesystem. The image runs as
`65532:65532`. Give this user write access to the mirror root. Give consumers
read-only access to `data/`. NFS, SMB and power-loss durability are unverified.

```sh
docker volume create git-sync-data
docker run -d --name config-mirror --restart unless-stopped \
  --read-only --cap-drop=ALL --security-opt=no-new-privileges \
  -v git-sync-data:/git \
  -v /srv/git-sync-secrets:/run/secrets:ro \
  -e GITSYNC_REPOSITORY_URL=https://git.example.org/team/config.git \
  -e GITSYNC_REPOSITORY_TOKEN_FILE=/run/secrets/repository-token \
  -e GITSYNC_LOCAL_PATH=/git/root \
  xt10r/git-sync@sha256:REPLACE_WITH_APPROVED_DIGEST
```

Replace the URL and digest. Verify the applied SHA and representative files
before switching consumers. Updates are atomic per file. Readers may see mixed
revisions during an update. For monitoring, configure the
[HTTP listener](operations.md#http) on a private network.

## Monitor capacity and freshness

- Reserve space for Git history, current data and staging. Staging can hold a
  full tree. The cache has no automatic cleanup or quota.
- Measure disk reads, memory and duration against a representative repository.
  Reconciliation reads and hashes files even when the remote SHA is unchanged.
  Set a container memory limit and a lower `GOMEMLIMIT`, which is a soft GC target.
- Alert on low disk space or inodes, restarts, readiness failures and stale
  fetches. Cached data can stay ready during a Git outage. Use
  `git_sync_last_fetch_success_timestamp_seconds` to track remote freshness.
- Set a stop grace period for shutdown. The service cancels operations and waits
  for both workers. Blocked filesystem calls can delay exit.

## Recover

| Symptom | Action |
|---|---|
| Git is unreachable | Keep the root. Cached repair continues while fetch retries. |
| Staging runs out of space | Free or extend storage. Failed preparation preserves current data. |
| An update stops midway | Keep the cache and journal. Restart on the same root to replay the update. |
| Cache or metadata is corrupt | Stop the writer and preserve the old root. Initialize a fresh root, verify its SHA and files, then switch readers. |

For a backup, stop the writer and snapshot the entire root with permissions
intact. Test restoration in a separate root. Keep configuration and credentials
in their own backup process.

For rollback, keep the old image, configuration and root until cutover is
verified. Stop the new writer before switching readers back. Use one writer per
root. Restart the service after rotating tokens, keys or host pins.
[Container CA rotation](../certs/README.md#monitoring-and-rotation)
