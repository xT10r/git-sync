# Additional container trust roots

`russian-trusted-root-ca.crt` is the public **Russian Trusted Root CA** RSA
certificate, added to the standard CA bundle in the builder and copied into
`/etc/ssl/certs/ca-certificates.crt` in the final scratch image. It is trusted
for all outbound HTTPS connections using the image's default system trust store.
The existing public CA bundle is retained. No private keys are included.

- Official download: https://gu-st.ru/content/Other/doc/russian_trusted_root_ca.cer
- Official distribution page: https://www.gosuslugi.ru/crt
- Retrieved: 2026-12-08
- Subject/issuer: `CN=Russian Trusted Root CA, O=The Ministry of Digital Development and Communications, C=RU`
- Validity (UTC): 2022-03-01 21:04:15 through 2032-02-27 21:04:15
- Public key: RSA
- Certificate DER SHA-256: `D26D2D0231B7C39F92CC738512BA54103519E4405D68B5BD703E9788CA8ECF31`
- Repository PEM file SHA-256: `aa800ef345422d6158c6fafe1c06c429dbda21c3df4bb1ccb45a920ec1111399`

The downloaded certificate is normalized to PEM with LF line endings. Builds
check its file hash and validate trust/expiry with OpenSSL. To rotate it,
download from the official source, review identity, CA constraints, validity and
fingerprint, and update this file, the Dockerfile file hash and the reviewed DER
fingerprint in `.github/scripts/check-certificates.sh` together.
Intermediate CAs are not installed as independent trust anchors; HTTPS servers
must send their intermediate chain.

This enables trust in RSA certificates issued under this root. It does not add
GOST signature algorithms or GOST TLS cipher suites to Go's standard library.
See [Go TLS](https://pkg.go.dev/crypto/tls) and
[Go X.509](https://pkg.go.dev/crypto/x509).

## Monitoring and rotation

The reusable `.github/workflows/certificates.yml` job runs on CI/release and daily
at 05:41 UTC (08:41 Moscow), and supports manual workflow dispatch. It checks:

- the reviewed DER fingerprint and self-signature/current validity;
- at least 90 days of remaining validity (a project policy);
- the official HTTPS download against the local certificate, comparing DER so
  PEM formatting differences do not trigger a rotation.

An expiring certificate, changed source, invalid response or unavailable source
fails the job and blocks release. The job publishes a GitHub Summary and report
artifact; Actions notifications depend on the maintainer's GitHub settings.
Schedules execute from the default branch once the workflow is merged/enabled.

**Revocation status remains UNKNOWN.** This root has no OCSP URI or CRL
Distribution Point. Matching the official download does not prove that the root
has not been distrusted. Maintainers must review issuer announcements and remove
or replace the root if necessary. Go's standard verifier also
[does not check revocation](https://pkg.go.dev/crypto/x509#Certificate.Verify).
This job does not implement revocation checks for remote Git server certificates.

The job never overwrites a trust anchor automatically. Rotation requires a
reviewed change to the certificate, fingerprints and documentation, followed by
an image rebuild and redeployment. A running scratch image does not refresh its
bundle. The standard CA bundle is supplied by the Go builder image; Dependabot
tracks the builder version, while deploying rebuilt images remains necessary.
