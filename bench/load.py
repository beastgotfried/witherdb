#!/usr/bin/env python3
"""Finite authenticated session/hook load against an already-started local daemon."""
import argparse
import concurrent.futures
import collections
import http.client
import json
import math
import os
import pathlib
import re
import stat
import threading
import time
import uuid


def discovery(directory):
    root = pathlib.Path(directory)
    if not root.is_absolute():
        raise ValueError("runtime directory must be absolute")
    info = root.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
        raise ValueError("runtime directory must be private and owned by this user")
    fd = os.open(root / "instance.json", os.O_RDONLY | os.O_NOFOLLOW)
    with os.fdopen(fd, "rb") as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
            raise ValueError("discovery file must be private and owned by this user")
        data = stream.read(4097)
    if len(data) > 4096:
        raise ValueError("discovery file too large")
    record = json.loads(data)
    match = re.fullmatch(r"127\.0\.0\.1:([0-9]{1,5})", record.get("address", ""))
    secret = record.get("secret", "")
    if not match or not 1 <= int(match[1]) <= 65535 or not re.fullmatch(r"[0-9a-f]{64}", secret):
        raise ValueError("invalid discovery record")
    return int(match[1]), secret


class Client:
    def __init__(self, port, secret, timeout):
        self.connection = http.client.HTTPConnection("127.0.0.1", port, timeout=timeout)
        self.secret = secret
        self.samples = []

    def request(self, route, payload=None):
        start = time.perf_counter()
        status, body = 0, {}
        try:
            self.connection.request("GET" if payload is None else "POST", route,
                                    None if payload is None else json.dumps(payload),
                                    {"Authorization": "Bearer " + self.secret, "Content-Type": "application/json"})
            response = self.connection.getresponse()
            status = response.status
            raw = response.read(65537)
            if len(raw) > 65536:
                raise ValueError("response too large")
            body = json.loads(raw) if raw else {}
            if not isinstance(body, dict):
                raise ValueError("response must be an object")
        except (OSError, ValueError, http.client.HTTPException):
            status, body = 0, {}
            self.connection.close()
        self.samples.append((route, status, (time.perf_counter() - start) * 1000))
        return status, body

    def close(self):
        self.connection.close()


def percentiles(values):
    values = sorted(values)
    return {f"p{p}_ms": round(values[max(0, math.ceil(len(values) * p / 100) - 1)], 3)
            for p in (50, 95, 99)} if values else {}


def exercise(port, secret, agents, iterations, timeout):
    marker = uuid.uuid4().hex
    barrier = threading.Barrier(agents)
    ready = threading.Barrier(agents)
    def worker(number):
        client = Client(port, secret, timeout)
        identity = {"host": "bench", "project_id": "bench-" + marker,
                    "worktree_id": "w-" + str(number), "session_id": "s-" + str(number), "run_id": marker}
        failures, degraded, accepted, registered = [], 0, 0, False
        pending_end = None
        barrier.wait(timeout=30)
        for attempt in range(10):
            status, body = client.request("/v1/sessions/start", identity)
            if status != 503:
                break
            time.sleep(0.002 * (attempt + 1) + 0.001 * (number % 7))
        lease = body.get("lease_id")
        ready.wait(timeout=30)
        try:
            if status == 503:
                return client.samples, failures, degraded, accepted, registered, pending_end
            if status != 200 or not isinstance(lease, str) or not re.fullmatch(r"[0-9a-f]{32}", lease):
                failures.append("session_start")
                return client.samples, failures, degraded, accepted, registered, pending_end
            registered = True
            status, body = client.request("/v1/sessions/start", identity)
            if status != 503 and (status != 200 or body.get("lease_id") != lease or body.get("status") != "reused"):
                failures.append("lease_reuse")
            for index in range(iterations):
                if time.perf_counter() - workload_start >= 240:
                    failures.append("four_minute_budget_exhausted")
                    break
                payload = {"session_id": identity["session_id"], "tool_name": "read_file",
                           "tool_input": {"path": "src/main.go", "iteration": index}}
                status, body = client.request("/v1/hooks/pre-tool", payload)
                if status != 200 or body.get("decision") not in ("allow", "soft_warn", "hard_block"):
                    failures.append("pre_tool_protocol")
                degraded += int(body.get("degraded") is True)
                status, body = client.request("/v1/hooks/post-tool", payload)
                if status == 202 and body.get("status") == "observed":
                    accepted += 1
                elif status != 503:
                    failures.append("post_tool_protocol")
        finally:
            if registered:
                for attempt in range(3):
                    status, _ = client.request("/v1/sessions/end", dict(identity, lease_id=lease))
                    if status != 503:
                        break
                    time.sleep(0.01 * (attempt + 1))
                if status != 204:
                    pending_end = dict(identity, lease_id=lease)
            client.close()
        return client.samples, failures, degraded, accepted, registered, pending_end

    control = Client(port, secret, timeout)
    status, before = control.request("/_witherd/stats")
    if status != 200:
        raise ValueError("authenticated stats unavailable")
    start = workload_start = time.perf_counter()
    with concurrent.futures.ThreadPoolExecutor(max_workers=agents) as pool:
        results = list(pool.map(worker, range(agents)))
    # Drain only our leases after the synchronized request burst has finished.
    pending = [result[5] for result in results if result[5] is not None]
    drain = Client(port, secret, timeout)
    drain_failures = 0
    for identity in pending:
        for attempt in range(3):
            status, _ = drain.request("/v1/sessions/end", identity)
            if status != 503:
                break
            time.sleep(0.01 * (attempt + 1))
        drain_failures += int(status != 204)
    drain.close()
    elapsed = time.perf_counter() - start
    status, after = control.request("/_witherd/stats")
    control.close()
    samples = [sample for result in results for sample in result[0]] + drain.samples
    failures = collections.Counter(reason for result in results for reason in result[1])
    if drain_failures:
        failures["session_end"] += drain_failures
    accepted = sum(result[3] for result in results)
    if status != 200 or after.get("observed", -1) - before.get("observed", 0) != accepted:
        failures["observed_counter_mismatch_or_other_traffic"] += 1
    if status != 200 or after.get("live_leases") != before.get("live_leases"):
        failures["lease_count_mismatch_or_other_traffic"] += 1
    routes = {}
    for route in sorted({s[0] for s in samples}):
        subset = [s for s in samples if s[0] == route]
        routes[route] = dict(percentiles([s[2] for s in subset]),
                             statuses=dict(collections.Counter(str(s[1]) for s in subset)))
    return {"agents": agents, "iterations": iterations, "elapsed_seconds": round(elapsed, 3),
            "requests": len(samples), "requests_per_second": round(len(samples) / elapsed, 2),
            "registered": sum(result[4] for result in results), "accepted_posts": accepted,
            "deferred_session_ends": len(pending),
            "degraded_pre_checks": sum(result[2] for result in results),
            "overloaded_requests": sum(s[1] == 503 for s in samples),
            "correctness_failures": dict(failures), "routes": routes}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--runtime-dir", default=os.environ.get("WITHERDB_RUNTIME_DIR"))
    parser.add_argument("--agents", type=int, nargs="+", default=[10], choices=[10, 100, 500])
    parser.add_argument("--iterations", type=int, default=20)
    parser.add_argument("--timeout", type=float, default=2)
    args = parser.parse_args()
    if not args.runtime_dir or not 1 <= args.iterations <= 100 or not 0 < args.timeout <= 5:
        parser.error("private runtime directory, iterations 1..100 and timeout (0,5] required")
    try:
        port, secret = discovery(args.runtime_dir)
        reports = [exercise(port, secret, n, args.iterations, args.timeout) for n in args.agents]
    except Exception:
        parser.exit(2, "load exercise failed; check the private runtime and daemon (details suppressed)\n")
    print(json.dumps({"schema_version": 1, "runs": reports}, indent=2))
    return int(any(r["correctness_failures"] for r in reports))


if __name__ == "__main__":
    raise SystemExit(main())
