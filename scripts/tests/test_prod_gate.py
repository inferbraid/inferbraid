import copy
import json
import pathlib
import subprocess
import tempfile
import unittest


ROOT = pathlib.Path(__file__).resolve().parents[2]
VERSION = "v0.0.1-test"
WORKLOAD = {
    "requestRateRps": 5,
    "concurrency": 2,
    "windowSeconds": 2,
    "inputTokenLengths": [16, 32],
    "outputTokenLengths": [8, 24],
    "longStreamShare": 0.3,
}


class ProductionGateTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        directory = pathlib.Path(temp.name)
        self.config_path = directory / "config.json"
        self.model_path = directory / "model.json"
        self.recovery_path = directory / "recovery.json"
        self.config = {
            "gateVersion": "production-gate-v1",
            "candidateVersion": VERSION,
            "workload": copy.deepcopy(WORKLOAD),
            "thresholds": {
                "firstTokenP99Ms": 50,
                "errorRateMax": 0,
                "unexpectedStreamCutRateMax": 0,
                "rtoSecondsMax": 1,
                "rpoSecondsMax": 0,
            },
        }
        self.model = {
            "evidence": "Real-model",
            "releaseVersion": VERSION,
            "workload": copy.deepcopy(WORKLOAD),
            "requests": 10,
            "streams": 3,
            "errors": 0,
            "streamCuts": 0,
            "firstTokenP99Ms": 12,
            "errorRate": 0,
            "streamCutRate": 0,
            "failoverOk": True,
            "revocationBlockedBeforeUpstream": True,
            "rollbackKeptRevocation": True,
        }
        self.recovery = {
            "evidence": "Real-deps",
            "scenario": "postgres-withdrawal-store-reopen",
            "releaseVersion": VERSION,
            "rtoSeconds": 0.1,
            "rpoSeconds": 0,
        }

    def run_script(self, script, *args):
        return subprocess.run(
            [str(ROOT / "scripts" / script), *map(str, args)],
            universal_newlines=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            cwd=ROOT,
        )

    def check_config(self):
        self.config_path.write_text(json.dumps(self.config), encoding="utf-8")
        return self.run_script("check-prod-gate-config.sh", self.config_path, VERSION)

    def check_reports(self):
        self.config_path.write_text(json.dumps(self.config), encoding="utf-8")
        self.model_path.write_text(json.dumps(self.model), encoding="utf-8")
        self.recovery_path.write_text(json.dumps(self.recovery), encoding="utf-8")
        return self.run_script(
            "check-prod-thresholds.sh", self.config_path, self.model_path, self.recovery_path
        )

    def assert_rejected(self, result, detail):
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn(detail, result.stdout)

    def test_valid_config_and_evidence_allow_zero_loss_budgets(self):
        for result in (self.check_config(), self.check_reports()):
            self.assertEqual(result.returncode, 0, result.stdout)

    def test_config_rejects_non_finite_numbers(self):
        for value in (float("nan"), float("inf"), float("-inf")):
            with self.subTest(value=value):
                self.config["thresholds"]["firstTokenP99Ms"] = value
                self.assert_rejected(self.check_config(), "not finite")

    def test_evidence_rejects_non_finite_metrics(self):
        for value in (float("nan"), float("inf"), float("-inf")):
            with self.subTest(value=value):
                self.model["firstTokenP99Ms"] = value
                self.assert_rejected(self.check_reports(), "not finite")

    def test_non_finite_overflow_is_also_rejected(self):
        raw = json.dumps(self.config).replace('"firstTokenP99Ms": 50', '"firstTokenP99Ms": 1e309')
        self.config_path.write_text(raw, encoding="utf-8")
        result = self.run_script("check-prod-gate-config.sh", self.config_path, VERSION)
        self.assert_rejected(result, "not finite")

    def test_rejects_workloads_the_runner_cannot_measure(self):
        for field, value, detail in (
            ("concurrency", 1.5, "concurrency"),
            ("windowSeconds", True, "windowSeconds"),
            ("longStreamShare", 1.2, "longStreamShare"),
            ("longStreamShare", 0.01, "at least one streaming"),
            ("inputTokenLengths", [64, 32], "inputTokenLengths"),
        ):
            with self.subTest(field=field, value=value):
                self.config["workload"] = {**WORKLOAD, field: value}
                self.assert_rejected(self.check_config(), detail)

    def test_recovery_requires_both_metrics_and_enforces_maxima(self):
        for field in ("rtoSeconds", "rpoSeconds"):
            with self.subTest(field=field):
                original = self.recovery.pop(field)
                self.assert_rejected(self.check_reports(), field)
                self.recovery[field] = 2
                self.assert_rejected(self.check_reports(), "exceeds")
                self.recovery[field] = original

    def test_missing_recovery_report_is_a_failure(self):
        self.assertEqual(self.check_reports().returncode, 0)
        self.recovery_path.unlink()
        result = self.run_script(
            "check-prod-thresholds.sh", self.config_path, self.model_path, self.recovery_path
        )
        self.assert_rejected(result, "missing")

    def test_rejects_stale_either_report(self):
        for report in (self.model, self.recovery):
            report["releaseVersion"] = "v0.0.0-test"
            self.assert_rejected(self.check_reports(), "releaseVersion")
            report["releaseVersion"] = VERSION

    def test_rejects_missing_or_different_workload(self):
        del self.model["workload"]
        self.assert_rejected(self.check_reports(), "workload")
        self.model["workload"] = {**WORKLOAD, "concurrency": 1}
        self.assert_rejected(self.check_reports(), "workload")

    def test_rejects_less_traffic_or_another_stream_mix(self):
        self.model["requests"] = 9
        self.assert_rejected(self.check_reports(), "requests")
        self.model["requests"] = 10
        self.model["streams"] = 2
        self.assert_rejected(self.check_reports(), "streams")

    def test_rejects_inconsistent_reported_error_rate(self):
        self.model["errors"] = 1
        self.assert_rejected(self.check_reports(), "errorRate")


if __name__ == "__main__":
    unittest.main()
