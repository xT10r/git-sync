#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../.."

report_dir="${1:-reports/certificates}"
mkdir -p "$report_dir"
report="$report_dir/report.txt"
cert=certs/russian-trusted-root-ca.crt
source_url=https://gu-st.ru/content/Other/doc/russian_trusted_root_ca.cer
expected_der_sha256=d26d2d0231b7c39f92cc738512ba54103519e4405d68b5bd703e9788ca8ecf31
min_days="${CERTIFICATE_MIN_VALID_DAYS:-90}"
failures=0

note() { printf '%s\n' "$*" | tee -a "$report"; }
fail() {
  failures=$((failures + 1))
  note "FAIL: $*"
  printf '::error title=Certificate monitor::%s\n' "$*" >&2
}
fingerprint() {
  openssl x509 -in "$1" -outform DER | sha256sum | awk '{print $1}'
}

: > "$report"
note "Checked at: $(date -u '+%Y-%m-%dT%H:%M:%SZ')"
note "Certificate: $cert"
note "Official source: $source_url"
# An operator policy, not a requirement imposed by the CA.
if [[ ! "$min_days" =~ ^[1-9][0-9]{0,4}$ ]]; then
  fail "CERTIFICATE_MIN_VALID_DAYS must be a positive integer up to 99999"
  exit 1
fi
note "Minimum remaining validity: $min_days days"

if ! openssl x509 -in "$cert" -noout -subject -issuer -dates -serial >> "$report" 2>&1; then
  fail "Cannot parse the repository certificate"
  exit 1
fi
local_sha256="$(fingerprint "$cert")"
note "Repository DER SHA-256: $local_sha256"
if [[ "$local_sha256" != "$expected_der_sha256" ]]; then
  fail "Repository certificate differs from the reviewed DER fingerprint"
fi
if ! openssl verify -check_ss_sig -CAfile "$cert" "$cert" >> "$report" 2>&1; then
  fail "Certificate validity or self-signature verification failed"
fi
if ! openssl x509 -in "$cert" -noout -checkend "$((10#$min_days * 86400))" >> "$report" 2>&1; then
  fail "Certificate expires within $min_days days; review and rotate the trust root"
fi

# A root can be distrusted by policy even if it is still published and unexpired.
# Neither this comparison nor OpenSSL chain verification establishes non-revocation.
openssl x509 -in "$cert" -noout -text > "$report_dir/certificate-details.txt"
ocsp_uri="$(openssl x509 -in "$cert" -noout -ocsp_uri)"
if [[ -z "$ocsp_uri" ]] && ! grep -q 'CRL Distribution Points' "$report_dir/certificate-details.txt"; then
  note "Revocation: UNKNOWN (root advertises no OCSP or CRL distribution point)"
else
  note "Revocation: UNKNOWN (online revocation validation is not implemented)"
fi
note "Root distrust announcements require maintainer review; no automatic trust replacement."

download="$report_dir/official-certificate.download"
if ! curl --fail --silent --show-error --location --max-redirs 3 \
  --proto '=https' --proto-redir '=https' --tlsv1.2 \
  --connect-timeout 10 --max-time 30 --retry 2 --retry-max-time 90 \
  --max-filesize 65536 --output "$download" "$source_url"; then
  fail "Official source unavailable; freshness could not be verified"
elif openssl x509 -in "$download" -out "$report_dir/official-certificate.crt" 2>/dev/null \
  || openssl x509 -inform DER -in "$download" -out "$report_dir/official-certificate.crt" 2>/dev/null; then
  remote_sha256="$(fingerprint "$report_dir/official-certificate.crt")"
  note "Official DER SHA-256: $remote_sha256"
  if [[ "$remote_sha256" != "$local_sha256" ]]; then
    fail "Official certificate changed; review the issuer announcement and update the pinned root"
  else
    note "PASS: official certificate matches the repository (DER comparison)"
  fi
else
  fail "Official source did not return a parseable certificate"
fi

if ((failures > 0)); then
  note "Result: FAILED ($failures checks)"
  exit 1
fi
note "Result: PASS (pin, validity, expiry margin, official source); revocation remains UNKNOWN"