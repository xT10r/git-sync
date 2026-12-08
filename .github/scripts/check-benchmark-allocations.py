#!/usr/bin/env python3
"""Check warm reconciliation allocation budgets; preserve timing as evidence."""

import argparse
import json
import os
import re
from pathlib import Path

BUDGETS = {
    "BenchmarkCachedSmallFiles": 8 * 1024 * 1024,
    "BenchmarkCached64MiB": 2 * 1024 * 1024,
}
ROW = re.compile(
    r"^(Benchmark\w+)-\d+\s+\d+\s+([\d.]+) ns/op"
    r"(?:\s+[\d.]+ MB/s)?\s+(\d+) B/op\s+(\d+) allocs/op\s*$"
)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("report", type=Path)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    observations = {name: [] for name in BUDGETS}
    try:
        text = args.report.read_text(encoding="utf-8-sig")
    except OSError:
        text = ""
    for line in text.splitlines():
        match = ROW.match(line)
        if match and match[1] in observations:
            observations[match[1]].append(
                {
                    "ns_per_op": float(match[2]),
                    "bytes_per_op": int(match[3]),
                    "allocs_per_op": int(match[4]),
                }
            )
    violations = []
    for name, budget in BUDGETS.items():
        rows = observations[name]
        if not rows:
            violations.append(f"{name}: benchmark result missing")
        elif any(row["bytes_per_op"] > budget for row in rows):
            violations.append(f"{name}: allocation budget exceeded ({budget} B/op)")
    result = {
        "passed": not violations,
        "budgets_bytes_per_op": BUDGETS,
        "observations": observations,
        "violations": violations,
    }
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
    for name, rows in observations.items():
        if rows:
            print(f"{name}: max {max(row['bytes_per_op'] for row in rows)} B/op; budget {BUDGETS[name]} B/op")
    for violation in violations:
        print(violation)
    summary = ["### Performance regressions", "",
               f"Allocation gate: **{'FAIL' if violations else 'PASS'}**.", "",
               "| Benchmark | Max bytes/op | Budget bytes/op | Max ms/op |",
               "|---|---:|---:|---:|"]
    for name, rows in observations.items():
        actual = str(max(row["bytes_per_op"] for row in rows)) if rows else "missing"
        timing = f'{max(row["ns_per_op"] for row in rows) / 1e6:.3f}' if rows else "missing"
        summary.append(f"| {name} | {actual} | {BUDGETS[name]} | {timing} |")
    summary += ["", "Timing is informational; budgets cover warm reconciliation allocations, not total RSS.", ""]
    if os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a", encoding="utf-8") as stream:
            stream.write("\n".join(summary))
    return 1 if violations else 0


if __name__ == "__main__":
    raise SystemExit(main())
