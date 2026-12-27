#!/usr/bin/env python3
"""Advance one supervised React experiment. Default: audit only, no inference."""

import argparse
from collections import Counter
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import tarfile

TASK = "1127f3bf27b4b15441623eb07a28e4f4007f8115f8764e4289d10f1bcd894779"
VERIFIER = "0.23.1.dev202609170426"
MODEL = "parsewave/gpt-6.1-sol"
LANES = [f"s{i:02}" for i in range(20)]
MODES = ("explore", "early", "verify")


def require(ok, message):
    if not ok:
        raise ValueError(message)


def read(path):
    return json.loads(path.read_bytes())


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def decide(history):
    best = (166, False)
    inconclusive = 0
    for row in history:
        score = (row["passed"], row["distinct"] and row["exposure"] > 0)
        if score == (167, True):
            return "target"
        if score[0] < best[0]:
            return "regression"
        inconclusive = 0 if score > best else inconclusive + 1
        if inconclusive >= 2:
            return "plateau"
        best = max(best, score)
    if not history:
        return "explore"
    used = {row["policy"] for row in history}
    if history[-1]["exposure"] < 10 and "early" not in used:
        return "early"
    return "verify" if "verify" not in used else "exhausted"


def grade(metrics, tests, reward):
    require(
        len(tests) == 167 and all(t["name"].startswith(f"{i}:") for i, t in enumerate(tests, 1)),
        "incomplete or reordered checks",
    )
    statuses = [t["status"] for t in tests]
    require(set(statuses) <= {"passed", "failed"}, "invalid assertion status")
    failed = [i for i, s in enumerate(statuses, 1) if s == "failed"]
    score = int(not failed)
    require(
        metrics["task"] == TASK
        and metrics["verifier"] == VERIFIER
        and metrics["verifier_exit"] == 0
        and metrics["statuses"] == statuses
        and metrics["failed"] == failed
        and metrics["passed"] == 167 - len(failed)
        and type(metrics["reward"]) is int
        and metrics["reward"] == score
        and reward.strip() == str(score),
        "release evidence mismatch",
    )
    return metrics["passed"]


def source_files(path):
    require(path.stat().st_size <= 16 << 20, "oversized archive")
    files = {}
    total = 0
    with tarfile.open(path, "r:") as archive:
        for entry in archive:
            if entry.isdir():
                continue
            total += entry.size
            require(
                entry.isfile()
                and entry.name not in files
                and 0 <= entry.size <= 4 << 20
                and total <= 16 << 20
                and not entry.name.startswith("/")
                and ".." not in entry.name.split("/"),
                "invalid archive",
            )
            files[entry.name] = archive.extractfile(entry).read()
    return files


def reviewed(review, files, starter):
    axis, examples = review["axis"], review["examples"]
    if axis == "none" and examples == []:
        return False
    require(
        axis in ("transport", "transaction", "recovery") and len(examples) == 2, "invalid review axis"
    )
    require(
        len({e["lane"] for e in examples})
        == len({e["strategy"].strip().casefold() for e in examples})
        == 2,
        "require two lanes and strategies",
    )
    matched = []
    for e in examples:
        name, line = e["path"], e["line"]
        require(
            e["lane"] in files and name.endswith((".ts", ".tsx")) and e["strategy"].strip(),
            "invalid example",
        )
        data = files[e["lane"]].get(name)
        require(
            data
            and data != starter.get(name)
            and type(line) is int
            and 1 <= line <= len(data.splitlines()),
            "invalid source position",
        )
        selected = data.splitlines()[line - 1].strip()
        require(
            selected and selected not in {s.strip() for s in starter.get(name, b"").splitlines()},
            "unchanged source line",
        )
        matched.append(data)
    require(matched[0] != matched[1], "identical implementation files")
    return True


def check_choice(board, rows, votes):
    require(votes == board["reviews"] and len(votes) == len(LANES), "missing votes")
    require([v["id"] for v in votes] == LANES, "invalid voters")
    counts = Counter()
    for i, (vote, row) in enumerate(zip(votes, rows)):
        options = [LANES[(i + j) % 20] for j in (1, 2, 3)]
        require(
            vote["options"] == options
            and vote["vote"] in options
            and row["vote"] == vote["vote"]
            and row["reviewCalls"] == 0,
            "invalid peer review",
        )
        counts[vote["vote"]] += 1
    chosen = min(rows, key=lambda row: (-counts[row["id"]], row["patchHash"], row["id"]))
    require(
        board["winner"] == chosen["id"]
        and board["votes"] == counts[chosen["id"]]
        and board["commit"] == chosen["commit"],
        "selection drift",
    )


def check_policy(root, mode):
    services = read(root / "react-lead-form/environment/docker-compose.yaml")["services"]
    controller = services["main"]["environment"]
    require(
        controller.get("WITHERDB_SWARM_MODE") == mode
        and controller.get("WITHERDB_SWARM_DIR") == "/lanes"
        and all("WITHERDB_SWARM_MODE" not in services[k]["environment"] for k in LANES),
        "unexpected trial policy",
    )


def trial(folder, name, live):
    require(re.fullmatch(r"react-[0-9a-f]{12}", name), "bad trial name")
    root = folder / name
    require(not root.is_symlink() and not (root / "stopped").exists(), "invalid trial")
    board = read(root / "swarm.json")
    stats = read(root / "end.json")
    limits = read(root / "limits.json")
    require(
        board["mode"] == ("live" if live else "control")
        and board["workers"] == board["closed"] == 20
        and stats["degraded"] == stats["overloaded"] == stats["live_leases"] == 0
        and read(root / "merge.json")["merged"] is True,
        "incomplete swarm or unhealthy gate",
    )
    require(
        sorted(x["lane"] for x in limits) == LANES
        and len({x["container"] for x in limits}) == 20
        and all(
            x["cpus"] == 400000000
            and x["cpuset"] == "0-7"
            and x["network"] == "none"
            and x["memory"] == 2**30
            for x in limits
        ),
        "unsafe writer limits",
    )
    ctrf = read(root / "verifier/ctrf.json")["results"]
    tests = ctrf["tests"]
    metrics = read(root / "metrics.json")
    passed = grade(metrics, tests, (root / "verifier/reward.txt").read_text())
    require(
        ctrf["summary"]["tests"] == 167
        and ctrf["summary"]["passed"] == passed
        and ctrf["summary"]["failed"] == 167 - passed,
        "invalid release summary",
    )
    result = read(root / "trials" / name / "result.json")
    status = read(root / "verifier-exit.json")["container"]
    require(
        status["ExitCode"] == 0
        and not status["OOMKilled"]
        and result["exception_info"] is None
        and result["reward_valid"]
        and result["verifier_result"]["rewards"] == {"reward": metrics["reward"]},
        "verifier did not complete",
    )
    require(board["winner"] in LANES, "invalid winner")
    require(result["trial_name"] == name, "wrong Harbor trial")
    winner = root / (board["winner"] + ".tar")
    require(digest(winner) == board["commit"], "winner changed")
    hashes = {k: hashlib.sha256(v).hexdigest() for k, v in source_files(winner).items()}
    require(hashes == read(root / "submitted.json") == read(root / "received.json"), "transfer mismatch")
    rows = [read(root / (lane + ".json")) for lane in LANES]
    require(
        all(
            x["id"] == lane
            and x["model"] == MODEL
            and x["level"] == "high"
            and not x["errors"]
            and x["retrieval"]
            and x["shutdown"]
            and x["closed"]
            for lane, x in zip(LANES, rows)
        )
        and all(len({x[k] for x in rows}) == 20 for k in ("branch", "session", "pid")),
        "invalid writer evidence",
    )
    calls = [c for x in rows for c in x["calls"]]
    require(
        all(c.get("end") and not c.get("degraded") for c in calls)
        and (not live or sum(bool(c.get("denied")) for c in calls) == stats["hard_blocks"])
        and all(not c.get("dispatched") and not c.get("bashStart") for c in calls if c.get("denied")),
        "incomplete, degraded or inconsistent tool record",
    )
    notices = [c for c in calls if c.get("approach")]
    require(
        len(notices) == stats.get("approach_notices", 0)
        and all(
            not c.get("approachDelivered")
            or (
                c.get("approach")
                and c.get("feedbackDelivered")
                and c.get("allowed")
                and c.get("delivered")
                and not c.get("denied")
            )
            for c in calls
        ),
        "notice mismatch",
    )
    if live:
        check_choice(board, rows, read(root / "votes.json"))
    else:
        owner = rows[0]["calls"]
        peer = read(root / "peer.json")["calls"]
        first, retry, repaired = owner[0], owner[1], owner[4]
        require(
            passed == 83
            and first["confirmed"]
            and first["bashExit"] == 2
            and first["receipt"]
            and repaired["bashExit"] == 0
            and repaired["digest"] == first["digest"]
            and len(peer) == 1
            and stats["hard_blocks"] == 2
            and stats["soft_warnings"] == 1
            and all(
                c["denied"]
                and c["delivered"]
                and c["receipt"] == first["receipt"]
                and c["digest"] == first["digest"]
                and not c.get("dispatched")
                and not c.get("bashStart")
                for c in (retry, peer[0])
            )
            and len(notices) == 1
            and notices[0].get("approachDelivered"),
            "native control failed",
        )
    return board, rows, passed


def audit(folder, mode):
    ready = read(folder / "ready.json")
    require(re.fullmatch(r"react-[0-9a-f]{12}", ready["control"]), "bad control")
    key = ready["key"]
    require(
        key.get("task") == TASK and key.get("model") == MODEL and key.get("approach") == mode,
        "control key mismatch",
    )
    control, _, _ = trial(folder, ready["control"], False)
    require(control["approach"] == mode, "control policy changed")
    name = (folder / "live.lock").read_text()
    board, rows, passed = trial(folder, name, True)
    root = folder / name
    check_policy(root, mode)
    check_policy(folder / ready["control"], mode)
    require(
        board["candidates"] == read(root / "candidates.json")
        and [c["id"] for c in board["candidates"]] == LANES
        and max(r["start"] for r in rows) < min(r["firstResponse"] for r in rows),
        "incomplete live trial",
    )
    for part in ("tests", "image"):
        require(
            read(root / "verifier-start.json")[part]
            == read(folder / ready["control"] / "verifier-start.json")[part],
            "release verifier changed",
        )
    prompt = "react-lead-form/instruction.md"
    require(digest(root / prompt) == digest(folder / ready["control"] / prompt), "prompt drift")
    starter = source_files(root / "starter.tar")
    require(starter == source_files(folder / ready["control"] / "starter.tar"), "starter drift")
    files = {}
    for c, r in zip(board["candidates"], rows):
        lane = c["id"]
        archive = root / (lane + ".tar")
        require(
            r["commit"] == c["commit"] == digest(archive)
            and r["patchHash"] == digest(root / (lane + ".diff")),
            "submission drift",
        )
        files[lane] = source_files(archive)
        require(
            files[lane]["src/data/lead_input.json"] == starter["src/data/lead_input.json"],
            "input changed",
        )
    exposure = sum(
        any(
            c.get("approachDelivered") and c["delivered"] <= r["stages"]["implement"]["end"]
            for c in r["calls"]
        )
        for r in rows
    )
    review = read(folder / "review.json")
    require(review["trial"] == name, "wrong review")
    return dict(
        trial=name,
        policy=mode,
        passed=passed,
        reward=int(passed == 167),
        exposure=exposure,
        distinct=reviewed(review, files, starter),
        winner=board["winner"],
        estimated_usd=round(sum(r["catalogCost"] for r in rows), 4),
    )


def location(root, mode):
    return root / ("probe" if mode == "explore" else mode)


def plan(root):
    history = []
    if (root / "STOP").exists():
        return "stopped", history
    while True:
        mode = decide(history)
        if mode not in MODES:
            return mode, history
        folder = location(root, mode)
        require(not folder.is_symlink(), "invalid experiment folder")
        if not folder.exists():
            require(
                not any(location(root, m).exists() for m in set(MODES) - {r["policy"] for r in history}),
                "unexpected experiment folder",
            )
            return mode, history
        row = audit(folder, mode)
        if history:
            require(build_key(folder) == build_key(location(root, "explore")), "adapter or CLI changed")
        history.append(row)


def build_key(folder):
    key = read(folder / "ready.json")["key"]
    return {k: key[k] for k in ("task", "model", "cli", "adapter")}


def reserve(root, mode):
    if (root / "STOP").exists():
        raise FileExistsError("campaign stopped")
    require(mode in MODES, "bad policy")
    folder = location(root, mode)
    folder.mkdir(mode=0o700)
    (folder / "STOP").symlink_to(root / "STOP")
    return folder


def advance(root, mode, harbor):
    require(mode in MODES, "no further experiment")
    script = harbor / "adapters/witherdb_react/react_trial.py"
    python = harbor / ".venv/bin/python"
    require(script.is_file() and python.is_file(), "missing Harbor adapter")
    env = dict(
        os.environ,
        REACT_APPROACH=mode,
        PYTHONPATH=os.pathsep.join(
            str(script.parent.parent / d) for d in ("witherdb_react", "witherdb_m008")
        ),
        HARBOR_TELEMETRY="0",
        PYTHONDONTWRITEBYTECODE="1",
    )
    env.pop("REACT_GUARDED", None)
    require(root.stat().st_mode & 0o077 == 0, "use a private campaign directory")
    folder = reserve(root, mode)
    for live in (False, True):
        require(not (root / "STOP").exists(), "campaign stopped")
        args = [python, "-Bu", script, "--output", folder]
        if live:
            ready = read(folder / "ready.json")
            require(
                ready["key"]["approach"] == mode
                and ready["key"]["cli"] == digest(Path(env["WITHER_LINUX"])),
                "wrong build",
            )
            if mode != "explore":
                require(
                    build_key(folder) == build_key(location(root, "explore")), "adapter or CLI changed"
                )
            board, _, _ = trial(folder, ready["control"], False)
            check_policy(folder / ready["control"], mode)
            require(
                board["approach"] == mode and not (root / "STOP").exists(), "control failed or stopped"
            )
            args.append("--live")
        with (folder / ("live.log" if live else "control.log")).open("xb") as log:
            subprocess.run(args, cwd=harbor, env=env, check=True, stdout=log, stderr=subprocess.STDOUT)
    print("Inspect all frozen candidates before adding review.json.", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("campaign", type=Path)
    parser.add_argument(
        "--launch-one", type=Path, metavar="HARBOR", help="start one control and one paid swarm"
    )
    args = parser.parse_args()
    root = args.campaign.resolve(strict=True)
    if args.launch_one:
        os.umask(0o077)
        with (root / "campaign.lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            mode, history = plan(root)
            print(json.dumps(dict(next=mode, history=history)), flush=True)
            advance(root, mode, args.launch_one.resolve(strict=True))
    else:
        mode, history = plan(root)
        print(json.dumps(dict(next=mode, history=history)))


if __name__ == "__main__":
    try:
        main()
    except (
        ValueError,
        KeyError,
        IndexError,
        TypeError,
        OSError,
        subprocess.SubprocessError,
        tarfile.TarError,
    ) as err:
        raise SystemExit(f"Paused: {err}") from None
