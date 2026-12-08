# Security

## Deployment boundary

Run the latest reviewed release as a dedicated non-root user. The image uses
UID/GID 65532 and a static binary on `scratch`, with CA certificates and licenses.
The trust bundle includes the additional RSA Russian Trusted Root CA; see
[its source, fingerprint and limitations](certs/README.md).
Mount only the mirror root writable, use a read-only root filesystem, drop
capabilities and enable `no-new-privileges`. These are local hardening choices,
not guarantees against particular CVEs. See Docker's
[runtime security options](https://docs.docker.com/engine/containers/run/).

The operator controls repository URL, branch, storage and credentials. Repository
contents are untrusted data and are never executed by this service. Consumers
executing mirrored files establish an additional trust boundary. Symlinks and
submodules are rejected. Local data drift is repaired at reconciliation; application-owned mutable data
must remain outside the mirror. Protect cache/metadata and avoid concurrent
external writers during reconciliation.

Use a repository-scoped read-only token. Keep credentials out of URLs, image
layers, build arguments, logs and Git. Prefer runtime secret files; restart to
rotate. HTTP Git credentials require HTTPS. SSH uses a mounted private key and pinned
known_hosts; unknown/changed host keys fail. Key passphrases support mounted
secret files. No SSH agent fallback or insecure host-key bypass is configured. HTTP control endpoints require Basic or
Bearer auth; probes remain public. Isolate the listener and terminate TLS for
remote access. The generic webhook does not verify provider signatures.

## Security gates

CI checks reachable Go vulnerabilities with govulncheck, source patterns with
gosec, secrets with Gitleaks and the built image with Trivy. Reports distinguish
OS packages from application dependencies. A `scratch` image usually has no OS
package inventory; its Go standard library and embedded modules still require
scanning. The image SBOM inventories components, not their safety.

Review full reports, including lower severity findings. Gates block high/critical
image findings and source/dependency/secret failures. Scanners can miss logic
defects; unavailable feeds cannot establish safety. Go's
[vulnerability documentation](https://go.dev/doc/security/vuln/) explains
reachability analysis and its limits.

Pull-request checks receive no publication credentials. Releases depend on
checks and container smoke, including staging exhaustion and cached repair
during remote outages. A successful local repair does not clear a fetch error. Update scanner/action pins with Go and dependencies;
scheduled scans detect newly disclosed advisories. Do not suppress findings
merely to restore green CI. Triage against exact artifacts, advisories,
affected components, exposure and remediation.

## Reporting

Do not put active secrets or exploitable private details in public issues.
Use private vulnerability reporting if enabled; otherwise ask the maintainer
for a private contact without disclosing details. No response-time guarantee or
claim of audited existing deployments is made. Production validation must cover
the actual image, storage permissions, network controls and filesystem semantics.