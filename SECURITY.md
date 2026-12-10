# Security

Run the container as UID/GID `65532:65532`. Mount only the mirror root writable.
Mount credentials read-only and give them access to the selected repository only.
[Deployment guide](docs/production.md) · [Configuration](docs/operations.md)

The operator controls the Git source, branch and storage. Git-synced files are data
to the service. If a consumer runs or renders those files, that consumer must
validate them. Keep mirror files, cache and backups private.

The control API requires Basic or Bearer authentication. Health probes are public
when HTTP is enabled. Keep the listener private and terminate TLS at a proxy for
remote access. See [HTTP settings](docs/operations.md#http).

[Security checks and reports](docs/security-testing.md) explains the CI gates.
[Container trust roots](certs/README.md) describes the extra CA in the shipped image.

## Report a vulnerability

Use GitHub private vulnerability reporting when available. Otherwise, ask the
maintainer for a private contact. Include the affected version or image digest
and a short description of the impact. Keep credentials and private details
out of public issues.
