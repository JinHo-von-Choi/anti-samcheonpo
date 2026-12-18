import copy
from pathlib import Path
import sqlite3
import tempfile
import unittest

import audit_perf as perf


class AuditComparisonTest(unittest.TestCase):
    def test_fixture_regeneration(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root)
            first = perf.fixture(path, "mixed", 10, 131)
            self.assertEqual(first, perf.fixture(path, "mixed", 10, 131))
            files = list(path.rglob("*.jsonl"))
            self.assertEqual(len(files), 10)
            self.assertEqual(sum(len(p.read_text().splitlines()) for p in files), 10+2*131)

    def test_modified_verdict_fails_even_with_same_receipt(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "test.db"
            db = sqlite3.connect(path)
            try:
                db.executescript("""
                  CREATE TABLE session(id);
                  INSERT INTO session VALUES('a');
                  CREATE TABLE event(session_id,seq);
                  CREATE TABLE event_observation(session_id,seq);
                  CREATE TABLE verdict(session_id,id,rule);
                  INSERT INTO verdict VALUES('a',1,'first');
                  CREATE TABLE receipt_snapshot(session_id,payload);
                  INSERT INTO receipt_snapshot VALUES('a','{}');
                  CREATE TABLE schema_version(version);
                  CREATE TABLE session_seal(session_id,seal);
                  INSERT INTO session_seal VALUES('a','{"evaluator":"v","price_version":"p","config_hash":"h"}');
                """)
                before = perf.fingerprints(path, 1)
                db.execute("UPDATE verdict SET rule='different'")
                db.commit()
                after = perf.fingerprints(path, 1)
            finally:
                db.close()
            def sample(ledger):
                return dict(input_sha256="fixture", runs=[dict(phase="create", receipt="same", ledger=ledger)])
            with self.assertRaisesRegex(ValueError, "verdict"):
                perf.compare(sample(before), sample(after))

    def test_control_noise_and_memory_gate(self):
        def group(sec, mem):
            return dict(input_sha256="fixture",
                        runs=[dict(seconds=t, rss_kib=mem) for t in (sec, sec*10, sec)])
        pairs = [dict(baseline=group(10, 100), candidate=group(10, 100)) for _ in range(5)]
        control = dict(mode="mixed", sessions=1, size=3000, workers=1,
                       builds=dict(baseline="a", candidate="a"), pairs=pairs, summary=perf.summary(pairs))
        report = copy.deepcopy(control)
        for pair in report["pairs"]:
            pair["candidate"] = group(7, 100)
        report["summary"] = perf.summary(report["pairs"])
        self.assertEqual(perf.decision(report, control), "improved")
        report["summary"]["rss_kib"]["reduction_pct"] = -6
        self.assertEqual(perf.decision(report, control), "regression")
        control["summary"]["seconds"]["median_abs_pct"] = 6
        self.assertEqual(perf.decision(report, control), "unstable")


if __name__ == "__main__":
    unittest.main()
