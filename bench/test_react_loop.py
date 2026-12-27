import json
import sys
import subprocess
import pathlib
import tempfile
import unittest

import react_loop as loop


class ImprovementTests(unittest.TestCase):
    def test_select_one_change_at_a_time(self):
        self.assertEqual(loop.decide([]), "explore")
        low = dict(policy="explore", passed=166, exposure=3, distinct=False)
        self.assertEqual(loop.decide([low]), "early")
        high = dict(low, exposure=17)
        self.assertEqual(loop.decide([high]), "verify")
        self.assertEqual(loop.decide([low, dict(high, policy="early")]), "plateau")
        self.assertEqual(loop.decide([dict(high, passed=167)]), "verify")
        self.assertEqual(loop.decide([dict(high, distinct=True)]), "verify")
        self.assertEqual(loop.decide([dict(high, passed=167, distinct=True)]), "target")
        self.assertNotEqual(loop.decide([dict(low, passed=167, distinct=True, exposure=0)]), "target")
        self.assertEqual(loop.decide([dict(low, passed=165)]), "regression")
        self.assertEqual(
            loop.decide(
                [
                    low,
                    dict(low, policy="early", distinct=True),
                    dict(high, policy="verify", distinct=True),
                ]
            ),
            "exhausted",
        )

    def test_peer_choice_cannot_use_release_scores(self):
        rows = [
            dict(id=k, patchHash=f"{20 - i:064x}", vote=loop.LANES[(i + 1) % 20], reviewCalls=0, commit=k)
            for i, k in enumerate(loop.LANES)
        ]
        votes = [
            dict(id=row["id"], vote=row["vote"], options=[loop.LANES[(i + j) % 20] for j in (1, 2, 3)])
            for i, row in enumerate(rows)
        ]
        board = dict(winner="s19", votes=1, reviews=votes, commit="s19")
        loop.check_choice(board, rows, votes)
        with self.assertRaises(ValueError):
            loop.check_choice(dict(board, winner="s00"), rows, votes)
        votes[0]["vote"] = "s00"
        with self.assertRaises(ValueError):
            loop.check_choice(board, rows, votes)

    def test_control_cannot_authorize_another_policy(self):
        with tempfile.TemporaryDirectory() as d:
            root = pathlib.Path(d)
            p = root / "react-lead-form/environment/docker-compose.yaml"
            p.parent.mkdir(parents=True)
            services = {k: dict(environment={}) for k in loop.LANES}
            services["main"] = dict(
                environment=dict(WITHERDB_SWARM_DIR="/lanes", WITHERDB_SWARM_MODE="explore")
            )
            p.write_text(json.dumps(dict(services=services)))
            loop.check_policy(root, "explore")
            with self.assertRaises(ValueError):
                loop.check_policy(root, "verify")
            services["s00"] = services["main"]
            p.write_text(json.dumps(dict(services=services)))
            with self.assertRaises(ValueError):
                loop.check_policy(root, "explore")

    def test_strict_release_evidence(self):
        statuses = ["passed"] * 166 + ["failed"]
        tests = [dict(name=f"{n}: result", status=s) for n, s in enumerate(statuses, 1)]
        metrics = dict(
            reward=0,
            passed=166,
            failed=[167],
            statuses=statuses,
            task=loop.TASK,
            verifier=loop.VERIFIER,
            verifier_exit=0,
        )
        self.assertEqual(loop.grade(metrics, tests, "0"), 166)
        for override in (
            dict(reward=1),
            dict(passed=167),
            dict(task="drift"),
            dict(verifier_exit=1),
            dict(failed=[]),
            dict(reward=False),
        ):
            with self.assertRaises(ValueError):
                loop.grade(dict(metrics, **override), tests, "0")
        for invalid in (
            tests[:-1],
            list(reversed(tests)),
            [dict(tests[0], status="skipped"), *tests[1:]],
        ):
            with self.assertRaises(ValueError):
                loop.grade(metrics, invalid, "0")
        with self.assertRaises(ValueError):
            loop.grade(metrics, tests, "1")

    def test_review_binds_two_submissions_and_sources(self):
        files = {"s00": {"src/a.ts": b"const a=0;"}, "s01": {"src/b.ts": b"const b=1;"}}
        evidence = [
            dict(lane=k, path=next(iter(f)), line=1, strategy=s)
            for (k, f), s in zip(files.items(), ["in-memory rollback", "journal replay"])
        ]
        review = dict(axis="transaction", examples=evidence)
        self.assertTrue(loop.reviewed(review, files, {}))
        self.assertFalse(loop.reviewed(dict(axis="none", examples=[]), files, {}))
        for bad in (
            dict(lane="s00"),
            dict(line=0),
            dict(line=2),
            dict(path="app.ts"),
            dict(strategy="in-memory rollback"),
        ):
            with self.assertRaises(ValueError):
                loop.reviewed(dict(review, examples=[evidence[0], dict(evidence[1], **bad)]), files, {})
        with self.assertRaises(ValueError):
            loop.reviewed(review, files, files["s00"])

    def test_stop_interruption_and_replay(self):
        with tempfile.TemporaryDirectory() as d:
            root = pathlib.Path(d)
            self.assertEqual(loop.plan(root), ("explore", []))
            trial = root / "probe"
            trial.mkdir()
            self.assertRaises(FileNotFoundError, loop.plan, root)
            (trial / "live.lock").write_text("react-000000000000")
            self.assertRaises(FileNotFoundError, loop.plan, root)
            (root / "STOP").touch()
            self.assertEqual(loop.plan(root), ("stopped", []))
            self.assertRaises(FileExistsError, loop.reserve, root, "explore")
            self.assertFalse((root / "early").exists())
            (root / "STOP").unlink()
            (trial / "ready.json").write_text(json.dumps({"control": "../escape", "key": {}}))
            self.assertRaises(ValueError, loop.plan, root)
            self.assertRaises(FileExistsError, loop.reserve, root, "explore")

    def test_failed_control_cannot_start_paid_trial(self):
        with tempfile.TemporaryDirectory() as d:
            root = pathlib.Path(d)
            script = root / "adapters/witherdb_react/react_trial.py"
            script.parent.mkdir(parents=True)
            python = root / ".venv/bin/python"
            python.parent.mkdir(parents=True)
            python.symlink_to(sys.executable)
            script.write_text(
                "from pathlib import Path\nimport sys\n"
                "Path('paid' if '--live' in sys.argv else 'offline').touch()\n"
                "raise SystemExit(1)\n"
            )
            with self.assertRaises(subprocess.CalledProcessError):
                loop.advance(root, "explore", root)
            self.assertTrue((root / "offline").exists())
            self.assertFalse((root / "paid").exists())
            self.assertRaises(FileNotFoundError, loop.plan, root)
            self.assertRaises(FileExistsError, loop.advance, root, "explore", root)

    def test_emergency_stop_is_shared_with_each_guard(self):
        with tempfile.TemporaryDirectory() as d:
            root = pathlib.Path(d)
            p = loop.reserve(root, "explore")
            self.assertFalse((p / "STOP").exists())
            (p / "STOP").touch()
            self.assertTrue((root / "STOP").exists())
            self.assertRaises(FileExistsError, loop.reserve, root, "early")
