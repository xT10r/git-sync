#!/usr/bin/env python3
"""Render Go test/build evidence as JUnit, JSON and a GitHub job summary."""

import argparse
import hashlib
import html
import json
import os
import re
import xml.etree.ElementTree as ET
from collections import Counter
from pathlib import Path


def clean(value):
    return re.sub(r"[\x00-\x08\x0b\x0c\x0e-\x1f]", "\ufffd", str(value))


def cell(value):
    return "<code>" + html.escape(clean(value)).replace("|", "&#124;") + "</code>"


def load_tests(path):
    packages, active, repeats = {}, {}, Counter()
    diagnostics = []
    if not path.exists():
        return {}, ["Test event report is unavailable."]
    for line in path.read_text(encoding="utf-8-sig").splitlines():
        if not line.strip():
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            diagnostics.append("An incomplete or malformed JSON event was encountered.")
            continue
        if not isinstance(event, dict):
            diagnostics.append("A malformed JSON event was encountered.")
            continue
        action = event.get("Action", "")
        if action.startswith("build-"):
            if action == "build-fail":
                diagnostics.append("Go reported a package build failure.")
            continue
        name = event.get("Package") or "unknown"
        package = packages.setdefault(name, {"status": "incomplete", "elapsed": 0, "cases": [], "output": ""})
        action, test = event.get("Action"), event.get("Test")
        if action == "start":
            package["status"] = "incomplete"
        key = (name, test)
        if test and action in {"run", "pass", "fail", "skip"} and key not in active:
            repeats[key] += 1
            case = {"name": test, "run": repeats[key], "status": "incomplete", "elapsed": 0, "output": ""}
            package["cases"].append(case)
            active[key] = case
        if action in {"output", "build-output"}:
            text = clean(event.get("Output", ""))
            package["output"] = (package["output"] + text)[-65536:]
            if key in active:
                active[key]["output"] = (active[key]["output"] + text)[-65536:]
        if action in {"pass", "fail", "skip"}:
            target = active.pop(key, None) if test else package
            if target is not None:
                target["status"], target["elapsed"] = action, event.get("Elapsed", 0)
    for case in active.values():
        case["status"] = "error"
        case["output"] += "\nTest execution did not produce a final result."
    for package in packages.values():
        if package["status"] == "incomplete":
            diagnostics.append("A package did not produce a final result.")
        if package["status"] == "fail" and not any(c["status"] in {"fail", "error"} for c in package["cases"]):
            package["cases"].append({"name": "package failure", "run": 1, "status": "error", "elapsed": 0, "output": package["output"]})
    if not packages:
        diagnostics.append("No package results were recorded.")
    return packages, list(dict.fromkeys(diagnostics))


def junit(packages, diagnostics, output):
    root = ET.Element("testsuites")
    for name, package in sorted(packages.items()):
        cases = package["cases"]
        counts = Counter(c["status"] for c in cases)
        suite = ET.SubElement(root, "testsuite", name=clean(name), tests=str(len(cases)),
                              failures=str(counts["fail"]), errors=str(counts["error"]),
                              skipped=str(counts["skip"]), time=str(package["elapsed"]))
        for case in cases:
            label = case["name"] + (f" [run {case['run']}]" if case["run"] > 1 else "")
            node = ET.SubElement(suite, "testcase", name=clean(label), classname=clean(name), time=str(case["elapsed"]))
            tag = {"fail": "failure", "error": "error", "skip": "skipped"}.get(case["status"])
            if tag:
                ET.SubElement(node, tag, message=clean(case["status"])).text = clean(case["output"])
    if diagnostics:
        suite = ET.SubElement(root, "testsuite", name="report integrity", tests="1", errors="1")
        case = ET.SubElement(suite, "testcase", name="complete test evidence")
        ET.SubElement(case, "error", message="incomplete report").text = "\n".join(diagnostics)
    for key in ["tests", "failures", "errors", "skipped"]:
        root.set(key, str(sum(int(suite.get(key, "0")) for suite in root)))
    root.set("time", str(sum(float(suite.get("time", "0")) for suite in root)))
    ET.indent(root)
    ET.ElementTree(root).write(output, encoding="utf-8", xml_declaration=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--reports", type=Path, required=True)
    parser.add_argument("--build-dir", type=Path, required=True)
    parser.add_argument("--runner", default=os.environ.get("RUNNER_OS", "local"))
    parser.add_argument("--tests-outcome", required=True)
    parser.add_argument("--build-outcome", required=True)
    args = parser.parse_args()
    args.reports.mkdir(parents=True, exist_ok=True)
    packages, diagnostics = load_tests(args.reports / "tests.json")
    junit(packages, diagnostics, args.reports / "junit.xml")
    counts = Counter(c["status"] for p in packages.values() for c in p["cases"])
    expected = ["git-sync", "git-sync-linux-arm64", "git-sync-darwin-arm64", "git-sync-windows-amd64.exe"]
    binaries = []
    for name in expected:
        file = args.build_dir / name
        if file.is_file():
            digest = hashlib.sha256()
            with file.open("rb") as stream:
                for block in iter(lambda: stream.read(1024 * 1024), b""):
                    digest.update(block)
            binaries.append({"file": name, "bytes": file.stat().st_size, "sha256": digest.hexdigest()})
    missing = sorted(set(expected) - {b["file"] for b in binaries})
    manifest = {"outcome": args.build_outcome, "runner": args.runner, "binaries": binaries, "missing": missing}
    (args.reports / "build-manifest.json").write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
    result = {"runner": args.runner, "tests_outcome": args.tests_outcome, "counts": {name: counts[name] for name in ["pass", "fail", "error", "skip"]},
              "packages": {name: {"status": p["status"], "elapsed": p["elapsed"]} for name, p in packages.items()},
              "diagnostics": diagnostics}
    (args.reports / "test-summary.json").write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
    md = [f"### Tests and build — {cell(args.runner)}", "",
          f"Test step: **{cell(args.tests_outcome)}**. Build step: **{cell(args.build_outcome)}**.", "",
          "| Passed | Failed | Errors | Skipped |", "|---:|---:|---:|---:|",
          f"| {counts['pass']} | {counts['fail']} | {counts['error']} | {counts['skip']} |", "",
          "Counts include repeated executions and subtests; unit/integration tests are reported together.", "",
          "| Package | Result | Seconds |", "|---|---|---:|"]
    for name, p in sorted(packages.items()):
        md.append(f"| {cell(name)} | {cell(p['status'])} | {p['elapsed']:.3f} |")
    coverage = args.reports / "coverage.txt"
    if coverage.exists():
        match = re.search(r"total:.*?([\d.]+)%", coverage.read_text(encoding="utf-8-sig"))
        if match:
            md += ["", f"Total statement coverage: **{match[1]}%**."]
    if diagnostics:
        md += ["", "Report integrity: **incomplete**.", *["- " + html.escape(d) for d in diagnostics]]
    failures = [(name, c) for name, p in packages.items() for c in p["cases"] if c["status"] in {"fail", "error"}]
    for name, case in failures[:20]:
        md += ["", f"<details><summary>{html.escape(clean(name + ' / ' + case['name']))}</summary>", "",
               "<pre>" + html.escape(clean(case["output"][-4096:])) + "</pre>", "", "</details>"]
    md += ["", "| Binary | Bytes | SHA-256 |", "|---|---:|---|"]
    for binary in binaries:
        md.append(f"| {cell(binary['file'])} | {binary['bytes']} | {cell(binary['sha256'])} |")
    if missing:
        md += ["", "Not built: " + ", ".join(cell(name) for name in missing) + "."]
    md += ["", "Download JUnit XML, full Go JSON, coverage HTML/text and build manifest from the run's test artifacts.", ""]
    text = "\n".join(md)
    (args.reports / "summary.md").write_text(text, encoding="utf-8")
    if os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a", encoding="utf-8") as stream:
            stream.write(text)
    inconsistent = diagnostics or counts["fail"] or counts["error"] or any(p["status"] not in {"pass", "skip"} for p in packages.values())
    return int((args.tests_outcome == "success" and bool(inconsistent)) or
               (args.build_outcome == "success" and bool(missing)))


if __name__ == "__main__":
    raise SystemExit(main())
