import json
from pathlib import Path
import tempfile
import unittest

from report_gate import codeql, zap


class ReportGateTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)

    def write(self, name, value):
        (self.root / name).write_text(json.dumps(value), encoding="utf-8")

    def sarif(self, severity=None, success=True):
        rules, results = [], []
        if severity is not None:
            rules = [{"id": "fixture", "properties": {"security-severity": severity}}]
            results = [{"ruleId": "fixture"}]
        return {"runs": [{"tool": {"driver": {"rules": rules}},
                          "invocations": [{"executionSuccessful": success}], "results": results}]}

    def test_missing_report_is_not_clean(self):
        with self.assertRaises(ValueError):
            codeql(self.root)
        with self.assertRaises(OSError):
            zap(self.root)

    def test_codeql_blocks_high_and_critical(self):
        for severity in ("7.0", "9.8"):
            self.write("go.sarif", self.sarif(severity))
            with self.assertRaises(ValueError):
                codeql(self.root)

    def test_codeql_preserves_lower_severity_without_blocking(self):
        self.write("go.sarif", self.sarif("6.5"))
        self.assertEqual(codeql(self.root)["findings"], 1)

    def test_codeql_failed_analysis_is_not_clean(self):
        self.write("go.sarif", self.sarif(success=False))
        with self.assertRaises(ValueError):
            codeql(self.root)

    def test_invalid_codeql_severity_is_not_clean(self):
        for severity in ("NaN", "inf", "-1", "11"):
            self.write("go.sarif", self.sarif(severity))
            with self.assertRaises(ValueError):
                codeql(self.root)

    def test_codeql_unknown_severity_is_not_clean(self):
        report = self.sarif("7.0")
        del report["runs"][0]["tool"]["driver"]["rules"][0]["properties"]["security-severity"]
        self.write("go.sarif", report)
        with self.assertRaises(ValueError):
            codeql(self.root)

    def zap_report(self, risk="1"):
        self.write("fixture.json", {"ready": True, "contents_unchanged": True, "clean_shutdown": True})
        self.write("coverage.json", {"passive_scan_complete": True,
                   "covered": ["GET /status", "GET /metrics", "POST /webhook", "GET /livez", "GET /readyz"]})
        self.write("report_json.json", {"site": [{"@name": "http://git-sync:8080", "alerts": [{"riskcode": risk}]}]})

    def test_zap_blocks_medium_and_high(self):
        for risk in ("2", "3"):
            self.zap_report(risk)
            with self.assertRaises(ValueError):
                zap(self.root)

    def test_zap_accepts_covered_low_risk_scan(self):
        self.zap_report()
        self.assertEqual(zap(self.root)["findings"], 1)

    def test_zap_missing_auth_coverage_is_not_clean(self):
        self.zap_report()
        self.write("coverage.json", {"passive_scan_complete": True, "covered": ["GET /livez"]})
        with self.assertRaises(ValueError):
            zap(self.root)

    def test_zap_incomplete_scan_is_not_clean(self):
        self.zap_report()
        self.write("coverage.json", {"passive_scan_complete": False})
        with self.assertRaises(ValueError):
            zap(self.root)

    def test_zap_outside_site_is_not_accepted(self):
        self.zap_report()
        self.write("report_json.json", {"site": [{"@name": "http://outside.invalid", "alerts": []}]})
        with self.assertRaises(ValueError):
            zap(self.root)

    def test_zap_failed_fixture_is_not_clean(self):
        self.zap_report()
        self.write("fixture.json", {"ready": True, "contents_unchanged": False, "clean_shutdown": True})
        with self.assertRaises(ValueError):
            zap(self.root)


if __name__ == "__main__":
    unittest.main()
