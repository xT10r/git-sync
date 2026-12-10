# Security checks for git-sync

The CI and release workflows run source checks and exercise a disposable copy
of git-sync. Open the workflow run's **Summary** and **Artifacts** for results.

| Check | What it covers | Reports |
|---|---|---|
| CodeQL | Go source analysis. Blocks high and critical findings. | Code scanning for branches and PRs. `source-security-codeql` contains SARIF, including on tags. |
| govulncheck and gosec | Reachable Go advisories and static security rules. | `source-security-govulncheck`, `source-security-gosec` |
| Gitleaks and Dependency Review | Secrets in Git history and new high or critical dependency advisories in PRs. | `secret-scan` and the Dependency Review summary |
| Trivy | OS and Go components in both release images. Blocks high and critical findings. | `container-security-amd64`, `container-security-arm64` |
| ZAP API | Passive analysis of HTTP responses on an isolated fixture. Blocks medium and high findings. | `api-security-zap` contains reports and route coverage. |
| Runtime security | HTTP authorization, request limits and recovery. Also checks SSH cancellation, Git paths and resource use over repeated updates. | `runtime-security` contains test, fuzz and process reports. |

## API coverage

The [OpenAPI description](../.ci/security/openapi.json) lists the five routes.
The ZAP job uses a temporary Bearer token and an internal Docker network. Its
report gate requires successful responses on all five routes and checks the
fixture data and shutdown afterward. The runtime tests cover Basic and Bearer
authentication, denied requests without changes to fetch state, and service
recovery after a bounded load.

Review lower-severity findings in the full reports. Use the
[production guide](production.md#monitor-capacity-and-freshness) to measure
storage and memory with a representative repository.

## Run locally

Use Linux, Go, Git and Python 3. Docker is required for the ZAP check. Run from
the repository root and choose an empty directory for each ZAP report.

```sh
(cd src && go test -race -timeout=5m ./...)
python3 -m unittest discover -s .ci/security -p 'test_*.py'
python3 .ci/security/zap.py --reports .local/zap-run
```

[GitHub CodeQL setup](https://docs.github.com/en/code-security/how-tos/find-and-fix-code-vulnerabilities/configure-code-scanning/configuring-advanced-setup-for-code-scanning)
describes switching from default setup if it is already enabled.
[ZAP API profile](https://www.zaproxy.org/docs/docker/api-scan/) describes the
scanner's API coverage.
