import json
import pathlib
import sys
import tempfile
import unittest

import compare
import load


class ComparisonTests(unittest.TestCase):
    def test_paired_commands_are_isolated_and_evaluated(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            source = root / "source"
            source.mkdir()
            (source / "task.txt").write_text("same task")
            agent = root / "agent.py"
            agent.write_text("import pathlib,sys,os\nassert sys.argv[1]=='local-test-model'\nassert pathlib.Path('task.txt').read_text()=='same task'\nassert not pathlib.Path('answer').exists()\npathlib.Path('answer').write_text(os.environ['WITHERDB_BENCH_ARM'])\n")
            evaluator = root / "evaluate.py"
            evaluator.write_text("import pathlib,json,os\nok=pathlib.Path('answer').read_text()==os.environ['WITHERDB_BENCH_ARM']\nprint(json.dumps(dict(success=ok,tests_passed=int(ok),tests_total=1)))\n")
            noop = [sys.executable, "-c", "pass"]
            config = {"model": "local-test-model", "tasks": [{"id": "fixture", "source": "source"}],
                      "agent": [sys.executable, str(agent), "{model}"],
                      "evaluator": [sys.executable, str(evaluator)],
                      "setup": dict(baseline=noop, witherdb=noop), "teardown": dict(baseline=noop, witherdb=noop),
                      "repetitions": 2, "timeout_seconds": 10}
            config_path = root / "config.json"
            config_path.write_text(json.dumps(config))
            report = compare.run(config_path, root / "results")
            self.assertEqual(len(report["pairs"]), 2)
            self.assertTrue(all(p["valid"] for p in report["pairs"]))
            self.assertEqual(list(report["pairs"][1]["arms"]), ["witherdb", "baseline"])
            self.assertFalse((source / "answer").exists())
            evaluator.write_text("print('invalid evaluator output')\n")
            failed = compare.run(config_path, root / "invalid-results")
            self.assertTrue(all(not p['valid'] for p in failed['pairs']))
            self.assertTrue(all(r['evaluator_protocol_error'] for p in failed['pairs'] for r in p['arms'].values()))

    def test_evaluator_rejects_invalid_counts(self):
        for value in ({"success": True, "tests_passed": 2, "tests_total": 1},
                      {"success": "yes", "tests_passed": 1, "tests_total": 1}):
            with self.assertRaises(ValueError):
                compare.evaluate(json.dumps(value))


class DiscoveryTests(unittest.TestCase):
    def test_private_record_and_reject_symlink_or_remote(self):
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            record = root / "instance.json"
            record.write_text(json.dumps(dict(address="127.0.0.1:1234", secret="a" * 64)))
            record.chmod(0o600)
            self.assertEqual(load.discovery(root), (1234, "a" * 64))
            record.chmod(0o644)
            with self.assertRaises(ValueError):
                load.discovery(root)
            record.chmod(0o600)
            record.write_text(json.dumps(dict(address="example.com:1234", secret="a" * 64)))
            with self.assertRaises(ValueError):
                load.discovery(root)
            record.unlink()
            record.symlink_to(root / "missing")
            with self.assertRaises(OSError):
                load.discovery(root)

    def test_percentiles_are_nearest_rank(self):
        self.assertEqual(load.percentiles(list(range(1, 101))), dict(p50_ms=50, p95_ms=95, p99_ms=99))


class LoadTests(unittest.TestCase):
    def test_saturated_teardown_drains_only_own_leases(self):
        import http.server
        import threading
        leases, ended, observed = {}, {}, [0]
        lock = threading.Lock()
        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = 'HTTP/1.1'
            def log_message(self, *args):
                pass
            def send(self, code, body=None):
                raw = json.dumps(body).encode() if body is not None else b''
                self.send_response(code)
                self.send_header('Content-Length', str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)
            def do_GET(self):
                with lock:
                    self.send(200, dict(live_leases=len(leases), observed=observed[0]))
            def do_POST(self):
                self.assert_auth()
                body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                key = body['session_id']
                with lock:
                    if self.path.endswith('/start'):
                        reused = key in leases
                        leases[key] = str(int(key[2:]) + 1).zfill(32)
                        self.send(200, dict(status='reused' if reused else 'started', lease_id=leases[key]))
                    elif self.path.endswith('/end'):
                        ended[key] = ended.get(key, 0) + 1
                        if ended[key] <= 3:
                            self.send(503, dict(status='overloaded'))
                        else:
                            self.assert_lease(key, body['lease_id'])
                            del leases[key]
                            self.send(204)
                    elif self.path.endswith('/pre-tool'):
                        self.send(200, dict(decision='allow', degraded=True))
                    else:
                        observed[0] += 1
                        self.send(202, dict(status='observed'))
            def assert_auth(self):
                if self.headers.get('Authorization') != 'Bearer ' + 'b' * 64:
                    raise AssertionError('missing authentication')
            def assert_lease(self, key, value):
                if leases[key] != value:
                    raise AssertionError('incorrect lease')
        server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            report = load.exercise(server.server_port, 'b' * 64, 10, 1, 2)
            self.assertEqual(report['correctness_failures'], {})
            self.assertEqual(report['registered'], 10)
            self.assertEqual(report['deferred_session_ends'], 10)
            self.assertEqual(report['accepted_posts'], 10)
            self.assertEqual(leases, {})
        finally:
            server.shutdown()
            thread.join()
            server.server_close()


if __name__ == "__main__":
    unittest.main()
