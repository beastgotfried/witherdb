"""Reconcile the published Pi observations without a database, provider or network."""

import csv
import hashlib
import json
import math
import statistics
from collections import Counter
from pathlib import Path


ROOT = Path(__file__).resolve().parent
BASE = ROOT.parent / "pi-luna-20-dcd57e0"
REVISION = "f7f6aded27dbfb11dc4b53a2d015f009c25fdf72"


def load(path):
    return json.loads(path.read_text(encoding="utf-8"))


def ledger(directory):
    with (directory / "attempts.csv").open(encoding="utf-8", newline="") as source:
        return list(csv.DictReader(source))


def duration(values):
    ordered = sorted(values)
    return statistics.median(ordered), ordered[math.ceil(0.95 * len(ordered)) - 1]


def peak(intervals):
    rows = list(intervals)
    return max(sum(start <= t < end for start, end in rows) for t, _ in rows)


def check_live():
    old, run = load(BASE / "luna.json"), load(ROOT / "luna.json")
    assert run["revision"] == REVISION and run["baseline"] == old["revision"]
    assert run["commands"] == old["commands"] and run["fixture_sha256"] == old["fixture_sha256"]
    assert run["provider_model"] == old["provider_model"] == "parsewave/gpt-6-luna"
    assert run["pi"] == old["pi"] == "1.10.0"
    method = (BASE / "METHOD.md").read_text(encoding="utf-8")
    prompt = method.split("### Worker prompt")[1].split("```text\n")[1].split("```")[0].rstrip()
    assert hashlib.sha256(prompt.encode()).hexdigest() == run["prompt_sha256"]
    before, calls = ledger(BASE), ledger(ROOT)
    assert len(before) == 80 and all(x["pytest_exit"] == "1" for x in before)
    assert Counter(x["gate"] for x in before if x["step"] in ("2", "3", "4")) == {"soft_warn": 48}
    assert sum(x["command"] == "B" and x["gate"] == "allow" for x in before) == 16
    assert old["post_shutdown"]["live"] == 20 and old["daemon_counters"]["cache_hits"] == 0
    assert run["no_extension_exits"] == [1] * 5
    workers = {w["worker"]: w for w in run["workers"]}
    assert set(workers) == {f"Luna-{n:02}" for n in range(1, 21)} == {c["worker"] for c in calls}
    assert len(workers) == len(run["workers"]) == run["workers_requested"] == 20
    assert len(calls) == run["calls"] == run["proposal_key_mismatches"] == 72
    assert len({c["attempt"] for c in calls}) == len(calls)
    assert len({c["canonical"] for c in calls}) == 1
    assert len({c["exact"] for c in calls}) == 2
    assert len({c["state"] for c in calls}) == 20
    assert all(c[k] for c in calls for k in ("attempt", "canonical", "exact", "state"))
    assert {int(c["marker_pid"]) for c in calls if c["marker_pid"]} == set(range(1, 21))
    assert run["planned"] - len(calls) == 28 and run["planned"] == 5 * len(workers)
    assert Counter(w["sequence"] for w in workers.values()) == {"A": 3, "AA": 5, "AAAA": 1, "AAAAB": 11}
    assert sum(w["tokens"] for w in workers.values()) == 119608
    for name, w in workers.items():
        rows = [c for c in calls if c["worker"] == name]
        assert w["model"] == run["provider_model"] and w["effort"] == "low"
        assert w["terminal"] == "stop" and not w["provider_errors"] and w["ui_confirmations"] == 1
        assert w["responses"] == len(rows) + 1 and w["sequence"] == "".join(c["command"] for c in rows)
        start, end = w["prompt_ms"]
        assert start < end <= w["dispose_ms"] <= w["db_end_ms"] <= w["shutdown_ms"] <= run["batch_ms"]
        last = start
        for i, c in enumerate(rows, 1):
            assert int(c["step"]) == i and c["input_keys"] == "command"
            assert c["state_match"] == c["receipt_match"] == "1"
            assert c["exact_match"] == ("1" if c["command"] == "A" else "0")
            assert (c["exact"] == rows[0]["exact"]) == (c["command"] == "A")
            assert c["state"] == rows[0]["state"] and c["context_receipt"] == rows[0]["attempt"]
            assert c["prior_receipt"] == ("" if i == 1 else rows[0]["attempt"])
            assert c["verified_post"] == str(int(i == 1)) and bool(c["marker_pid"]) == (i == 1)
            assert last <= int(c["pre_ms"]) <= int(c["db_pre_ms"]) <= int(c["context_ms"]) <= end
            last = int(c["context_ms"])
            assert c["markers_after"] == "1"
            if i == 1:
                assert c["gate"] == "allow" and c["prior"] == "none" and c["context"] == "confirmed"
                assert c["markers_before"] == "0" and not c["denied_ms"]
                assert c["pytest_exit"] == c["pi_exit"] == c["db_exit"] == c["receipt_created"] == "1"
                times = [int(c[key + "_ms"]) for key in ("db_pre", "passed", "pytest_start", "pytest_end",
                                                        "post", "db_attempt", "recorded", "context")]
                assert times == sorted(times)
            else:
                assert c["gate"] == "hard_block" and c["prior"] == "own" and c["context"] == "denial"
                assert c["markers_before"] == "1" and c["receipt_created"] == "0"
                assert int(c["db_pre_ms"]) <= int(c["denied_ms"]) <= last
                assert not any(c[k] for k in ("passed_ms", "pytest_start_ms", "pytest_end_ms", "post_ms",
                                               "db_attempt_ms", "recorded_ms", "pytest_exit", "pi_exit", "db_exit"))
    assert Counter(c["step"] for c in calls) == {"1": 20, "2": 17, "3": 12, "4": 12, "5": 11}
    first = [c for c in calls if c["step"] == "1"]
    denied = [c for c in calls if c["denied_ms"]]
    assert Counter(c["command"] for c in denied) == {"A": 41, "B": 11}
    assert len(first) == run["pytest_pids"] == 20
    db, daemon = run["database"], run["daemon"]
    assert db["actions"] == [{"exit_code": 1, "n": 20, "result": "failed"}]
    assert db["fp_counts"] == {"exact_fp": 2, "fp": 1, "state_fp": 20}
    assert db["receipts"]["hits"] == daemon["hard_blocks"] == len(denied)
    assert db["receipts"]["total"] == daemon["observed"] == db["verdicts"]["assertions"] == 20
    assert {e["decision"] or e["event_type"]: e["n"] for e in db["events"]} == {
        "session_start": 20, "session_end": 20, "tool_result": 20, "allow": 20, "hard_block": 52}
    state = db["state"]
    assert state["sessions"] == state["branches"] == state["ids"] == state["ended"] == state["explicit_end_events"] == 20
    assert state["expired"] == state["live"] == daemon["live_leases"] == daemon["pi_waits"] == 0
    sample = run["immediate_lease_sample"]
    assert sample["at"] - run["batch_ms"] == 178 and sample["at"] < sample["first_expiry"]
    assert sample["ended"] == sample["explicit_end_events"] == 20
    assert sample["ended_at_expiry"] == sample["live"] == sample["daemon_live"] == 0
    assert state["projects"] == state["worktrees"] == 1 and state["at"] - run["batch_ms"] == 334
    assert daemon["degraded"] == daemon["overloaded"] == daemon["soft_warnings"] == 0
    assert (daemon["cache_hits"], daemon["cache_misses"]) == (35, 37)
    assert run["batch_ms"] == 30828 and run["barriers"]["first"]["arrivals"] == 20
    assert run["barriers"]["first"]["ms"] - run["barriers"]["prompt"]["ms"] == 4266
    assert max(int(c["db_pre_ms"]) for c in first) < min(int(c["db_attempt_ms"]) for c in first)
    assert peak(w["prompt_ms"] for w in workers.values()) == 20
    assert peak((int(c["passed_ms"]), int(c["post_ms"])) for c in first) == 20
    assert peak((int(c["pytest_start_ms"]), int(c["pytest_end_ms"])) for c in first) == 15
    for stages, expected in [("1", (54, 59)), ("2345", (19, 36))]:
        assert duration(int(c["pre_end_ms"]) - int(c["pre_start_ms"]) for c in before
                        if c["step"] in stages) == expected
    assert duration(int(c["passed_ms"]) - int(c["pre_ms"]) for c in first) == (743.5, 762)
    assert duration(int(c["denied_ms"]) - int(c["pre_ms"]) for c in denied) == (156, 185)
    assert duration(int(c["recorded_ms"]) - int(c["post_ms"]) for c in first) == (492, 545)


def check_controls():
    data = load(ROOT / "controls.json")
    assert data["revision"] == REVISION and data["inference"] == "synthetic-local"
    assert set(data["modes"]) == {"interactive", "headless"}
    for mode, control in data["modes"].items():
        rows = control["calls"]
        assert not any(c["files"] for c in rows)
        assert [c["markers"] for c in rows] == [1, 1, 1, 2, 3, 4, 4, 5]
        assert [c["value"] for c in rows] == [41, 41, 41, 42, 42, 41, 41, 42]
        assert [c["exit"] for c in rows] == [1, None, None, 0, 0, 1, None, 0]
        assert [c["feedback"] for c in rows] == ["confirmed", "denial", "denial", "none", "none", "confirmed", "denial", "none"]
        assert rows[-1]["notifications"] == (0 if mode == "headless" else 2)
        assert not control["active_after_shutdown"] and control["network"] == control["extension_errors"] == 0
        assert control["db"][-3:] == ["succeeded"] * 3
    assert data["external"]["actual"] == [1, 0]
    assert data["external"]["results"][1]["decision"] == "soft_warn"
    down, up = data["outage"], data["recovery"]
    assert down["markers"] == [1, 1] and down["pending"] == up["replayedEvents"] == up["stats"]["pi_replayed"] == 2
    assert up["pending"] == 0 and up["markers"] == [1, 1, 1] and up["stats"]["hard_blocks"] == 1
    shared = data["same_state"]
    assert shared["sessions"] == shared["branches"] == 20 and shared["network"] == 0
    assert shared["markers"] == [1, 0, 0] and shared["merge"] and not shared["end"]["live_leases"]
    assert shared["distinct_receipts"] == shared["own_hits"] == 1 and shared["sibling_hits"] == 0
    assert [(w["confirmed"], w["denied"], w["markers"]) for w in shared["waves"]] == [(1, 19, [1]), (0, 20, [1])]


def check_dashboard():
    page = (ROOT / "dashboard.html").read_text(encoding="utf-8")
    tag = '<script id="trace-data" type="application/json">'
    assert page.count(tag) == 1, "Missing or duplicate dashboard data"
    data = json.loads(page.split(tag)[1].split("</script>")[0])
    run = load(ROOT / "luna.json")
    for key in ("commands", "batch_ms", "revision", "provider_model", "pi", "planned", "daemon"):
        assert data[key] == run[key], key
    assert data["workers"] == run["workers"]
    assert data["calls"] == ledger(ROOT), "Dashboard calls do not match attempts.csv"
    assert len({c["worker"] for c in data["calls"] if c["gate"] == "hard_block"}) == 17


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Run without -O to enable evidence checks.")
    check_live()
    check_controls()
    check_dashboard()
    print("20 live sessions: 20 executions, 41 exact and 11 reordered retries blocked. 28 unmade calls excluded.")
