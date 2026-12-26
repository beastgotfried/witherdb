"""Check the published M008 summaries. This does not re-execute hidden tests."""

import hashlib
import json
from collections import Counter
from pathlib import Path


def check(run):
    assert run["model"] == "parsewave/gpt-6.1-sol"
    assert run["reasoning"] == "high" and run["pi"] == "1.10.0"
    rows = run["workers"]
    names = [f"s{i:02}" for i in range(20)]
    assert [row["agent"] for row in rows] == names
    assert max(r["first_ms"] for r in rows) < min(r["first_reply_ms"] for r in rows)
    assert min(r["implement_end_ms"] for r in rows) > max(r["first_ms"] for r in rows)
    assert all(r["responses"] > 0 and r["tokens"]["output"] > 0 for r in rows)
    assert all(
        0
        < r["successful_edits"]
        <= r["tools"].get("write", 0) + r["tools"].get("edit", 0)
        for r in rows
    )
    assert len({r["candidate_sha256"] for r in rows}) == 20
    assert sum(r["responses"] for r in rows) == 357
    assert sum(sum(r["tokens"].values()) for r in rows) == 6478166
    assert sum(r["shell_starts"] for r in rows) == 232
    assert sum(r["shell_nonzero"] + r["shell_no_code"] for r in rows) == 36
    assert sum(r["bash_classifications"].get("shell action", 0) for r in rows) == 232
    assert sum(r["calls"] for r in rows) == 329
    assert sum(r["post_without_pre"] for r in rows) == run["end"]["degraded"] == 3
    assert not any(r["errors"] or r["paired"] or r["strong_state_checks"] for r in rows)
    assert run["start"]["live_leases"] == 20
    assert run["end"]["live_leases"] == 0
    assert run["closed"] == 20
    assert run["merge"] == {"merged": True, "conflicts": []}
    voters = {r["agent"]: r for r in rows if r["candidate_sha256"]}
    assert run["winner"] in voters
    votes = Counter()
    for r in rows:
        assert r["calls"] == sum(r["tools"].values())
        assert r["db_pre"] == sum(r["decisions"].values())
        assert (
            r["db_pre"] - r["pre_without_post"] - r["decisions"].get("hard_block", 0)
            == r["db_post"] - r["post_without_pre"]
        )
        assert r["shell_starts"] <= r["tools"].get("bash", 0)
        assert r["index_revisions"] >= 1
        if r["agent"] not in voters:
            assert not r["review_options"] and not r["vote"]
            continue
        i = list(voters).index(r["agent"])
        options = [
            list(voters)[(i + j) % len(voters)] for j in range(1, min(4, len(voters)))
        ]
        assert r["review_options"] == options and r["review_tools"] == 0
        if r["vote"] in options:
            votes[r["vote"]] += 1
    assert len(voters) == sum(votes.values()) == 20 and run["winner"] == "s04"
    assert all(votes[r["agent"]] == r["votes"] for r in rows)
    assert run["winner"] == min(
        voters, key=lambda a: (-votes[a], voters[a]["candidate_sha256"], a)
    )
    events = run["db_events"]
    assert sum(r["db_pre"] for r in rows) == events["pre_tool"]
    assert sum(r["db_post"] for r in rows) == events["tool_result"]
    assert events["session_start"] == sum(r["lease_starts"] for r in rows)
    assert all(r["lease_starts"] >= 1 for r in rows)
    assert run["cpu_limit"]["new"] == [400000000] * 20
    assert run["cpu_limit"]["old"] == [2000000000] * 20
    assert sum(r["explicit_end"] is True for r in rows) == events.get("session_end", 0)
    for field in ("hard_block", "soft_warn"):
        counter = {"hard_block": "hard_blocks", "soft_warn": "soft_warnings"}[field]
        assert sum(r["decisions"].get(field, 0) for r in rows) == run["end"][counter]
    ctrl = run["control"]["stats"]
    assert (ctrl["hard_blocks"], ctrl["soft_warnings"], ctrl["live_leases"]) == (
        2,
        1,
        0,
    )
    assert run["control"]["checks"] and ctrl["observed"] == 51
    assert not run["official"]["resolved"] and not run["official"]["partial"]
    assert run["shutdown_callbacks"] == 20 and not run["infrastructure_invalid"]
    assert (
        run["feature_failures"]
        == run["regression_failures"]
        == ["github.com/zeromicro/go-zero/core/collection/TestTimingWheel_SetTimer"]
    )
    assert len(set(run["missing_regressions"])) == 6
    assert all("/core/collection/Benchmark" in t for t in run["missing_regressions"])
    assert run["feature_passes_by_package"]["rest"] == 8
    assert run["feature_passes_by_package"]["rest/internal/fileserver"] == 31
    assert sum(run["feature_passes_by_package"].values()) == 49
    assert run["baseline_failures"] == 9 and run["other_failures"] == 2
    assert run["raw_timeouts"] == 1
    assert not run["fallback"] and not run["extra_products"] and not run["mismatches"]
    assert run["tests_matched"] == 359 and run["submitted"] == 347
    assert "rest/internal/fileserver/filehandler.go" in run["changed"]
    for summary, count in [
        (run["official"]["summary"], 1452),
        (run["raw_summary"], 1453),
    ]:
        assert (
            summary["none_to_pass_achieved"] == 49
            and summary["none_to_pass_required"] == 50
        )
        assert (
            summary["pass_to_pass_achieved"] == count - 7
            and summary["pass_to_pass_required"] == count
        )
        assert (
            summary["pass_to_pass_failed"] == 1 and summary["pass_to_pass_missing"] == 6
        )
        assert summary["error"] == 0
        assert summary["failed"] == run["baseline_failures"] + run["other_failures"]
    print(
        f"{len(rows)} Sol sessions; {len(voters)} tagged submissions; {sum(votes.values())} peer votes."
    )
    print(
        f"Winner {run['winner']}; {events['pre_tool']} pre-tool events; {events['tool_result']} results."
    )
    print(
        "M008 unresolved; 49/50 feature checks and 1,445/1,452 filtered regression checks."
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
