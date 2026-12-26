"""Reconcile the published React trial, not the private artifacts or hidden tests."""

import hashlib
import json
from collections import Counter
from pathlib import Path


def check(run):
    rows = run["workers"]
    assert run["model"] == "parsewave/gpt-6.1-sol"
    assert run["pi"] == "1.10.0"
    assert run["cpuset"] == "0-7" and run["writer_cpus"] == [0.4] * 20
    assert [w["agent"] for w in rows] == [f"s{i:02}" for i in range(20)]
    assert all(w["model"] == run["model"] and w["level"] == "high" for w in rows)
    assert max(w["start_ms"] for w in rows) < min(w["first_reply_ms"] for w in rows)
    assert max(w["first_reply_ms"] for w in rows) < min(
        w["implement_end_ms"] for w in rows
    )
    assert run["start"]["live_leases"] == run["closed"] == 20
    assert not run["end"]["live_leases"] and all(w["shutdown"] for w in rows)
    assert run["merge"] == {"merged": True, "conflicts": []}
    assert all(sum(w["tokens"][k] for w in rows) == n for k, n in run["usage"].items())
    assert all(w["responses"] > 0 and w["tokens"]["output"] > 0 for w in rows)
    voters = {w["agent"]: w for w in rows if w["diff_sha256"]}
    votes = Counter()
    for w in rows:
        assert sum(w["tools"].values()) == w["calls"]
        assert sum(w["exit_counts"].values()) == w["shell_starts"]
        assert w["shell_starts"] + w["denied"] <= w["tools"].get("bash", 0)
        assert w["pre"] == sum(w["decisions"].values())
        assert w["denied"] == w["decisions"].get("hard_block", 0)
        assert (
            w["pre"] - w["denied"] - w["missing_post"] == w["post"] - w["missing_pre"]
        )
        assert w["paired"] <= w["strong_pre"] <= w["pre"]
        assert (
            sum(w["next_calls"].values())
            == w["feedback_delivered"] + w["denied_delivered"]
        )
        assert w["revisions"] >= 1
        if w["agent"] not in voters:
            assert not w["options"] and not w["vote"]
            continue
        i = list(voters).index(w["agent"])
        options = [
            list(voters)[(i + j) % len(voters)] for j in range(1, min(4, len(voters)))
        ]
        assert w["options"] == options and w["review_tools"] == 0
        if w["vote"] in options:
            votes[w["vote"]] += 1
    assert sum(votes.values()) == run["valid_votes"] == 20
    assert len(voters) == len({w["diff_sha256"] for w in rows}) == 20
    assert not any(w["errors"] or w["missing_pre"] or w["missing_post"] for w in rows)
    assert sum(w["calls"] for w in rows) == run["end"]["observed"] == 845
    assert sum(w["shell_starts"] for w in rows) == 322
    assert sum(w["successful_edits"] for w in rows) == 521
    assert sum(w["tool_errors"] for w in rows) == 70
    assert sum(w["timeouts"] for w in rows) == 3
    assert sum(w["confirmed"] for w in rows) == sum(w["paired"] for w in rows) == 1
    assert (
        sum(w["feedback_delivered"] for w in rows)
        == sum(w["receipts_shown"] for w in rows)
        == 52
    )
    assert sum(w["next_calls"].get("different call", 0) for w in rows) == 52
    repeats = [retry for w in rows for retry in w["retries_after_error"]]
    assert len(repeats) == 9 and sum(r["success"] for r in repeats) == 8
    assert all(r["prior_receipt"] and not r["prior_confirmed"] for r in repeats)
    assert sum(run["usage"].values()) == 25184435
    assert run["winner"] == "s18" and votes["s18"] == votes["s05"] == 3
    assert all(w["votes"] == votes[w["agent"]] for w in rows)
    assert (
        min(voters, key=lambda i: (-votes[i], voters[i]["diff_sha256"], i))
        == run["winner"]
    )
    for field, event in [
        ("pre", "pre_tool"),
        ("post", "tool_result"),
        ("lease_starts", "session_start"),
        ("explicit_end", "session_end"),
    ]:
        assert sum(w[field] for w in rows) == run["db_events"].get(event, 0)
    for decision, field in [
        ("hard_block", "hard_blocks"),
        ("soft_warn", "soft_warnings"),
    ]:
        assert sum(w["decisions"].get(decision, 0) for w in rows) == run["end"][field]
    control = run["control"]
    assert control["paired_exits"] == [2, 0]
    assert control["stats"]["hard_blocks"] == control["denied_without_dispatch"] == 2
    assert control["stats"]["soft_warnings"] == 1 and not control["stats"]["degraded"]
    assert (
        control["passed"] == run["control_statuses"].count("passed") == 83
        and control["reward"] == 0
    )
    assert run["checksums"]["submitted.json"] == run["checksums"]["received.json"]
    assert (
        run["input_unchanged"]
        and "src/data/lead_input.json" not in run["changed_files"]
    )
    official = run["official"]
    assert (
        official["task"]
        == "1127f3bf27b4b15441623eb07a28e4f4007f8115f8764e4289d10f1bcd894779"
    )
    assert official["verifier_exit"] == 0
    for statuses in [official["statuses"], run["control_statuses"]]:
        assert len(statuses) == 167 and set(statuses) <= {"passed", "failed"}
    assert official["failed"] == [
        i + 1 for i, v in enumerate(official["statuses"]) if v == "failed"
    ]
    assert official["passed"] == 167 - len(official["failed"])
    assert official["reward"] == int(not official["failed"]) == 0
    assert official["failed"] == [147] and official["passed"] == 166
    assert run["control_statuses"][146] == "passed"
    assert Counter(zip(run["control_statuses"], official["statuses"])) == {
        ("passed", "passed"): 82,
        ("failed", "passed"): 84,
        ("passed", "failed"): 1,
    }
    print(
        f"20 concurrent Sol sessions, {len(voters)} submissions, {sum(votes.values())} valid votes, selection {run['winner']}."
    )
    print(f"Verifier: {official['passed']}/167, reward {official['reward']}.")
    print(
        f"Live: {run['end']['hard_blocks']} hard blocks, {run['end']['soft_warnings']} soft warnings. Offline: two hard blocks without dispatch."
    )


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("Run without -O.")
    directory = Path(__file__).parent
    data = (directory / "run.json").read_bytes()
    if (
        hashlib.sha256(data).hexdigest()
        != (directory / "run.sha256").read_text().split()[0]
    ):
        raise SystemExit("Checksum mismatch")
    check(json.loads(data))
