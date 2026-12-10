"""Record real authenticated scanner coverage, never credentials or full requests."""
import json
from pathlib import Path
from urllib.parse import urlsplit

EXPECTED = {"GET /status": 200, "GET /metrics": 200, "POST /webhook": 202,
            "GET /livez": 200, "GET /readyz": 200}


def zap_started(zap, target):
    # This scanner has only its own API loopback and the isolated fixture as peers.
    zap.core.exclude_from_proxy(r"^(?!http://git-sync:8080(?:/|$)).*")
    Path("/zap/wrk/scanner.json").write_text(json.dumps({"version": zap.core.version}), encoding="utf-8")


def zap_pre_shutdown(zap):
    covered = set()
    for message in zap.core.messages(start=0, count=1000):
        request = message.get("requestHeader", "").splitlines()
        response = message.get("responseHeader", "").splitlines()
        if not request or not response:
            continue
        words, status = request[0].split(), response[0].split()
        if len(words) != 3 or len(status) < 2:
            continue
        url = urlsplit(words[1])
        # ZAP represents request-targets as absolute URIs in its message API.
        if url.netloc != "git-sync:8080":
            continue
        key = words[0] + " " + url.path
        if key in EXPECTED and status[1] == str(EXPECTED[key]):
            covered.add(key)
    result = {"covered": sorted(covered), "required": sorted(EXPECTED),
              "passive_scan_complete": str(zap.pscan.records_to_scan) == "0"}
    Path("/zap/wrk/coverage.json").write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
