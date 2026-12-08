# Git-Sync

Mirror one Git branch into a local directory. A local worker stages changed
files and replaces them in `data/`. Consumers read that directory; the service
needs no Git executable at runtime. Each successful reconciliation restores
locally changed/deleted files and removes extra entries inside the owned data
directory, including when the remote commit has not changed. Network fetch has
its own backoff; local repair continues from the cache during remote outages.

## Build and test

Requires Go 1.27.4. The Go module lives in `src/`:

```sh
cd src
mkdir -p ../build
go build -trimpath -o ../build/git-sync ./cmd/
go vet ./...
go test -race -coverprofile=../build/coverage.out ./...
```

Runtime supports Linux, macOS and FreeBSD on local filesystems with
case-sensitive paths, flock and atomic rename. Windows builds shared components but refuses runtime startup.
Integration test fixtures require Git.

## Run

```sh
./build/git-sync --repo-url=https://git.example.org/team/config.git \
  --local-path=/srv/git-sync/config
```

The root must be absent, empty or owned by this service for the same repository
and branch. Consumers read `/srv/git-sync/config/data`. HTTP is disabled unless
a bind address and authentication are configured.

```sh
docker build -t git-sync:local .
docker volume create git-sync-data
docker run --rm --read-only --cap-drop=ALL \
  --security-opt=no-new-privileges \
  -v git-sync-data:/git \
  -e GITSYNC_REPOSITORY_URL=https://git.example.org/team/config.git \
  -e GITSYNC_LOCAL_PATH=/git/root \
  git-sync:local
```

The image runs as UID/GID `65532:65532`. New Docker named volumes inherit
the image directory ownership; provision bind mounts for that UID. Only the
mirror root needs write access. Changing host system files requires explicit
mount permissions and is outside this service's contract.

## Operational limits

Each replaced regular file is complete, but updates across multiple files are
not atomic. Readers can observe mixed revisions. Fetch/preparation failures leave
data intact. Interrupted application is replayed from a journal and Git cache.

LFS, submodules and Git symlinks are unsupported. There is no snapshot
history, automatic rollback, cache size limit or automatic cache repair. Local
changes are repaired on the next successful reconciliation; concurrent external
writers during reconciliation are unsupported.
NFS/SMB and power-loss durability are not guaranteed. Monitor free disk space.

See [configuration and operations](docs/operations.md),
[production rollout](docs/production.md),
[security and CI policy](SECURITY.md), and [breaking changes](CHANGELOG.md).
