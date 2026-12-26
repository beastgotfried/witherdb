"""Check only the saved baseline. Do not start a host, a model or a database."""

import csv
import hashlib
import json
import math
import statistics
from collections import Counter
from pathlib import Path


ROOT = Path(__file__).resolve().parent


def load(name):
    return json.loads((ROOT / name).read_text(encoding="utf-8"))


def rows(name):
    with (ROOT / name).open(encoding="utf-8", newline="") as source:
        return list(csv.DictReader(source))


def peak(intervals):
    # End points precede starts at the same millisecond.
    edges = [(t, delta) for a, b in intervals if b > a for t, delta in [(a, 1), (b, -1)]]
    live = maximum = 0
    for _, delta in sorted(edges):
        live += delta
        maximum = max(live, maximum)
    return maximum


def check_live():
    run = load("luna.json")
    calls = rows("attempts.csv")
    workers = {w["worker"]: w for w in run["by_worker"]}
    assert run["revision"] == "dcd57e046d16e9bb956de857c771548c5a3a9bc4"
    assert run["provider_model"] == "parsewave/gpt-6-luna"
    assert len(workers) == run["sessions_prompted"] == run["requested_workers"] == 20
    assert Counter(w["terminal"] for w in workers.values()) == {"stop": 16, "error": 4}
    assert len(calls) == run["native_calls"] == run["pytest_executions"] == 80
    assert run["unique_pytest_pids"] == run["daemon_counters"]["observed"] == 80
    assert run["receipts"] == {"total": 80, "hits": 48, "no_primary": 80}
    assert run["hard_blocks"] == run["degraded"] == run["overloaded"] == 0
    assert run["fingerprints"]["A"] != run["fingerprints"]["B"]
    assert set(workers) == set(run["prompt_intervals_ms"])
    for name, worker in workers.items():
        group = [r for r in calls if r["worker"] == name]
        assert len(group) == worker["calls"] == worker["pytest"] == worker["failed"]
        assert [r["gate"] for r in group] == worker["gate"]
        if worker["terminal"] == "error":
            assert not group and worker["errors"] == run["provider_errors"][name]
            continue
        assert not worker["errors"] and len(group) == 5
        assert "".join(r["command"] for r in group) == "AAAAB"
        assert worker["gate"] == ["allow"] + ["soft_warn"] * 3 + ["allow"]
        assert worker["notified"] == sum(int(r["ui_warnings"]) for r in group) == 3
        for i, row in enumerate(group, 1):
            assert int(row["step"]) == i
            assert row["prior_receipt"] == ("own" if 2 <= i <= 4 else "none")
            assert row["files_present"] == row["db_dependencies"] == "0"
            assert row["warning_in_result"] == "0"
            assert row["pi_exit"] == row["pytest_exit"] == row["db_exit"] == "1"
            assert row["assertion_matched"] == row["receipt_created"] == "1"
            times = [int(value) for key, value in row.items() if key.endswith("_ms")]
            assert times[:-1] == sorted(times[:-1]) and times[-2] <= times[-1] + 1
    assert Counter(r["gate"] for r in calls) == {"allow": 32, "soft_warn": 48}
    first = [r for r in calls if r["step"] == "1"]
    assert max(int(r["db_pre_ms"]) for r in first) < min(int(r["db_attempt_ms"]) for r in first)
    variants = [r for r in calls if r["command"] == "B"]
    leader = next(r for r in variants if r["worker"] == run["variant_leader"])
    assert sum(int(r["db_pre_ms"]) >= int(leader["db_attempt_ms"]) for r in variants) == 15
    intervals = list(run["prompt_intervals_ms"].values())
    assert peak(intervals) == 20
    assert min(b for a, b in intervals) - max(a for a, b in intervals) == 4305
    assert peak((int(r["pre_end_ms"]), int(r["post_start_ms"])) for r in calls) == 16
    assert peak((int(r["pytest_start_ms"]), int(r["pytest_end_ms"])) for r in calls) == 15
    for key, slot in [("pre_hook_ms", "pre"), ("result_hook_ms", "post")]:
        durations = sorted(int(r[slot + "_end_ms"]) - int(r[slot + "_start_ms"]) for r in calls)
        assert run["time"][key] == {
            "min": durations[0], "max": durations[-1], "median": statistics.median(durations),
            "p95_nearest_rank": durations[math.ceil(0.95 * len(durations)) - 1],
        }
    assert run["post_shutdown"]["live"] == run["shutdown_callbacks"] == 20
    last = run["lease_samples"][-1]
    assert last["ended_at_expiry"] == 20 and last["explicit_end_events"] == last["live"] == 0
    assert run["explicit_control"]["marker_totals"] == [1, 1, 2]
    method = (ROOT / "METHOD.md").read_text(encoding="utf-8")
    for name, digest in run["fixture_sha256"].items():
        body = "41\n" if name == "dependency.txt" else method.split(f"`{name}`:\n\n```python\n")[1].split("```")[0]
        assert hashlib.sha256(body.encode()).hexdigest() == digest


def check_controls():
    waves = rows("controls.csv")
    assert len(waves) == 54 and sum(int(r["executions"]) for r in waves) == 900
    for rep in "123":
        for mode in ["raw", "unbound", "bound"]:
            group = [r for r in waves if r["repetition"] == rep and r["mode"] == mode]
            assert [int(r["step"]) for r in group] == list(range(1, 7))
            for i, r in enumerate(group, 1):
                assert int(r["executions"]) + int(r["blocks"]) == int(r["workers"]) == 20
                assert int(r["blocks"]) == (20 if mode == "bound" and i in (2, 3, 4) else 0)
                assert int(r["warnings"]) == (20 if mode == "unbound" and i in (2, 3, 4, 6) else 0)
                assert r["degraded"] == r["record_errors"] == "0"
    hosts = load("hosts.json")
    for variant, notices in [("pi_interactive", 3), ("pi_headless", 0)]:
        checks = hosts[variant]["results"]
        assert [c["markers"] for c in checks] == [1, 2, 3, 4, 5, 5, 6]
        assert checks[5]["decision"] == "hard_block" and checks[6]["exit"] == 0
        assert checks[-1]["notifications"] == notices
    assert hosts["native"]["codex"]["results"] == ["unknown"] * 3
    assert hosts["native"]["claude"]["decisions"] == ["allow", "soft_warn", "soft_warn"]
    assert hosts["added_evidence"]["claude"]["marker_writes"] == 2
    for stripped in (False, True):
        cases = [r for r in hosts["paired_codex"] if r["strip_lease_on_denial_only"] == stripped]
        assert len(cases) == 3
        for r in cases:
            assert r["daemon_decisions"][1] == "hard_block"
            assert r["exit_markers"] == ([7, 0] if stripped else [7, 7, 0])
    system = load("system.json")
    assert sum(map(len, system["top_level_tests"].values())) == 149
    assert len(system["mcp"]["called"]) == len(system["fabricated_fields"]) == 9
    assert system["stall"]["clients"] == system["stall"]["degraded"] == 48
    assert system["postgres_outage"]["missing_attempts"] == 2
    assert system["lease"]["still_active_after_tokenless_end"]
    assert system["partial-scope"][0]["retry"] == "hard_block"
    assert all(x["independent_exit"] == 0 for x in system["partial-scope"])


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Run without -O to enable evidence checks.")
    check_live()
    check_controls()
    print("Evidence consistent: 16/20 workers completed; 48/48 identical retries executed.")
