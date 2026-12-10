"""Fail closed on missing/failed scans; retain lower-severity findings in reports."""
import argparse
import json
import math
import os
from pathlib import Path
import sys


def codeql(directory):
    files = list(Path(directory).glob("*.sarif"))
    if not files:
        raise ValueError("CodeQL SARIF report is missing")
    findings = blocked = 0
    for path in files:
        document = json.loads(path.read_text(encoding="utf-8"))
        runs = document.get("runs")
        if not isinstance(runs, list) or not runs:
            raise ValueError("CodeQL report has no analysis runs")
        for run in runs:
            if any(invocation.get("executionSuccessful") is False for invocation in run.get("invocations", [])):
                raise ValueError("CodeQL reported an unsuccessful analysis")
            rules = {rule["id"]: rule for rule in run["tool"]["driver"].get("rules", [])}
            for result in run.get("results", []):
                findings += 1
                rule = rules.get(result.get("ruleId"), {})
                severity = rule.get("properties", {}).get("security-severity")
                if severity is None:
                    raise ValueError("CodeQL finding has no security severity; review required")
                severity = float(severity)
                if not math.isfinite(severity) or not 0 <= severity <= 10:
                    raise ValueError("CodeQL security severity is invalid")
                blocked += severity >= 7.0
    if blocked:
        raise ValueError(f"CodeQL: {blocked} high/critical finding(s), {findings} total")
    return {"scanner": "CodeQL", "findings": findings, "high_critical": blocked}


def zap(directory):
    directory = Path(directory)
    coverage = json.loads((directory / "coverage.json").read_text(encoding="utf-8"))
    required = {"GET /status", "GET /metrics", "POST /webhook", "GET /livez", "GET /readyz"}
    if coverage.get("passive_scan_complete") is not True or not required.issubset(set(coverage.get("covered", []))):
        raise ValueError("ZAP scan incomplete or missing authenticated endpoint coverage")
    fixture = json.loads((directory / "fixture.json").read_text(encoding="utf-8"))
    if any(fixture.get(key) is not True for key in ("ready", "contents_unchanged", "clean_shutdown")):
        raise ValueError("ZAP fixture health/content/shutdown checks did not pass")
    document = json.loads((directory / "report_json.json").read_text(encoding="utf-8"))
    sites = document.get("site")
    if not isinstance(sites, list) or not sites:
        raise ValueError("ZAP report has no scanned sites")
    findings = blocked = 0
    for site in sites:
        if site.get("@name") != "http://git-sync:8080":
            raise ValueError("ZAP report contains a site outside the fixture")
        for alert in site.get("alerts", []):
            findings += 1
            risk = int(alert["riskcode"])
            if risk not in (0, 1, 2, 3):
                raise ValueError("ZAP risk code is invalid")
            blocked += risk >= 2
    if blocked:
        raise ValueError(f"ZAP: {blocked} medium/high finding(s), {findings} total")
    return {"scanner": "ZAP API", "findings": findings, "medium_high": blocked,
            "covered": sorted(required)}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scanner", choices=("codeql", "zap"))
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    try:
        result = (codeql if args.scanner == "codeql" else zap)(args.directory)
        print(json.dumps(result, indent=2))
        if os.environ.get("GITHUB_STEP_SUMMARY"):
            with open(os.environ["GITHUB_STEP_SUMMARY"], "a", encoding="utf-8") as summary:
                summary.write(f"### {result['scanner']}\n\nGate passed. Findings retained in artifacts: {result['findings']}.\n\n")
    except (ValueError, KeyError, TypeError, OSError) as error:
        print(f"Security gate failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
