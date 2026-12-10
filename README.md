# Git-Sync

Mirror one Git branch into a local directory. Consumers read files from `data/`.
The service fetches changes and repairs the local copy independently, so cached
repair can continue during a Git outage.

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

The image runs as UID/GID `65532:65532`. Give this user write access to the
mirror root when using a bind mount.

## Operational limits

Updates are atomic per file. Readers may see mixed revisions during an update.
The service replays interrupted updates from its journal. Git LFS, submodules,
symlinks and automatic rollback are unsupported.

- [Configuration and operations](docs/operations.md)
- [Production rollout and recovery](docs/production.md)
- [Security policy](SECURITY.md) and [CI security checks](docs/security-testing.md)
- [Release history](CHANGELOG.md)
