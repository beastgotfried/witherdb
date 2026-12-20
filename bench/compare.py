#!/usr/bin/env python3
"""Run paired local agent harnesses and a common evaluator without downloading data."""
import argparse
import hashlib
import json
import os
import pathlib
import shutil
import subprocess
import time


def command(argv, values):
    if not isinstance(argv, list) or not argv or not all(isinstance(s, str) for s in argv):
        raise ValueError("commands must be nonempty argv arrays")
    return [s.format_map(values) for s in argv]


def digest_tree(root):
    digest = hashlib.sha256()
    for path in sorted(root.rglob("*")):
        if path.is_symlink():
            raise ValueError("task source must not contain symlinks")
        if path.is_file():
            name = path.relative_to(root).as_posix().encode()
            digest.update(len(name).to_bytes(8, "big") + name)
            with path.open("rb") as stream:
                for block in iter(lambda: stream.read(1024 * 1024), b""):
                    digest.update(block)
            digest.update(b"\0")
        elif not path.is_dir():
            raise ValueError("task source must contain only regular files and directories")
    if (root / ".git").is_file():
        raise ValueError("task source must not contain a linked worktree .git file")
    return digest.hexdigest()


def invoke(argv, cwd, env, timeout, capture=False):
    start = time.monotonic()
    # Each invocation gets its own process group so a timeout also stops children.
    try:
        process = subprocess.Popen(argv, cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                                   stdout=subprocess.PIPE if capture else subprocess.DEVNULL,
                                   stderr=subprocess.DEVNULL, start_new_session=True)
    except OSError:
        return {"exit_code": None, "timed_out": False, "launch_failed": True,
                "seconds": round(time.monotonic() - start, 3)}, None
    try:
        data, _ = process.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        try:
            os.killpg(process.pid, 9)
        except ProcessLookupError:
            pass
        process.communicate()
        return {"exit_code": None, "timed_out": True, "seconds": round(time.monotonic() - start, 3)}, None
    if capture and len(data) > 65536:
        return {"exit_code": process.returncode, "timed_out": False, "output_too_large": True,
                "seconds": round(time.monotonic() - start, 3)}, None
    return {"exit_code": process.returncode, "timed_out": False,
            "seconds": round(time.monotonic() - start, 3)}, data


def evaluate(raw):
    value = json.loads(raw)
    if not isinstance(value, dict) or type(value.get("success")) is not bool:
        raise ValueError("evaluator must return a success boolean")
    for key in ("tests_passed", "tests_total"):
        if type(value.get(key)) is not int or value[key] < 0:
            raise ValueError("evaluator must return nonnegative integer test counts")
    if value["tests_passed"] > value["tests_total"]:
        raise ValueError("invalid evaluator test counts")
    return {k: value[k] for k in ("success", "tests_passed", "tests_total")}


def run(config_path, output, pass_env=()):
    config_path = pathlib.Path(config_path).resolve()
    raw = config_path.read_bytes()
    config = json.loads(raw)
    model = config["model"]
    if not isinstance(model, str) or not model.strip() or not config["tasks"]:
        raise ValueError("model and local tasks are required")
    if not any("{model}" in s for s in config["agent"]):
        raise ValueError("agent command must explicitly use the common {model}")
    repetitions = config.get("repetitions", 1)
    timeout = config.get("timeout_seconds", 900)
    if type(repetitions) is not int or not 1 <= repetitions <= 20 or not 0 < timeout <= 7200:
        raise ValueError("invalid repetition count or command timeout")
    output = pathlib.Path(output).absolute()
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    report = {"schema_version": 1, "model": model, "configuration_sha256": hashlib.sha256(raw).hexdigest(), "pairs": []}
    base_env = {key: os.environ[key] for key in ("PATH", "LANG", "LC_ALL", "SYSTEMROOT") if key in os.environ}
    for key in pass_env:
        if key not in os.environ:
            raise ValueError("explicitly passed environment variable is missing")
        base_env[key] = os.environ[key]
    for task_index, task in enumerate(config["tasks"]):
        source = (config_path.parent / task["source"]).resolve(strict=True)
        if not source.is_dir() or output == source or source in output.parents:
            raise ValueError("output must be outside task sources")
        source_digest = digest_tree(source)
        for repetition in range(repetitions):
            pair = {"task_id": task["id"], "source_sha256": source_digest, "repetition": repetition, "arms": {}}
            # Alternate order to expose rather than hide warm-cache/order effects.
            arms = ("baseline", "witherdb") if repetition % 2 == 0 else ("witherdb", "baseline")
            for arm in arms:
                arm_root = output / f"task-{task_index}-repeat-{repetition}-{arm}"
                arm_root.mkdir(mode=0o700)
                workspace = arm_root / "workspace"
                shutil.copytree(source, workspace)
                if digest_tree(workspace) != source_digest:
                    raise ValueError("task source changed while preparing paired workspaces")
                home = arm_root / "home"
                home.mkdir(mode=0o700)
                runtime = arm_root / "runtime"
                runtime.mkdir(mode=0o700)
                temporary = arm_root / "tmp"
                temporary.mkdir(mode=0o700)
                task_file = arm_root / "task.json"
                task_file.write_text(json.dumps(task), encoding="utf-8")
                env = dict(base_env, HOME=str(home), USERPROFILE=str(home),
                           XDG_CONFIG_HOME=str(home / ".config"), XDG_CACHE_HOME=str(home / ".cache"),
                           TMPDIR=str(temporary), TMP=str(temporary), TEMP=str(temporary),
                           WITHERDB_RUNTIME_DIR=str(runtime), WITHERDB_BENCH_ARM=arm,
                           WITHERDB_BENCH_TASK=str(task_file), WITHERDB_BENCH_MODEL=model)
                values = {"workspace": str(workspace), "arm_root": str(arm_root), "task": str(task_file),
                          "model": model, "arm": arm, "runtime": str(runtime)}
                record = {}
                try:
                    record["setup"], _ = invoke(command(config["setup"][arm], values), workspace, env, timeout)
                    if record["setup"]["exit_code"] == 0:
                        record["agent"], _ = invoke(command(config["agent"], values), workspace, env, timeout)
                        record["evaluator"], data = invoke(command(config["evaluator"], values), workspace, env, timeout, True)
                        if record["evaluator"]["exit_code"] == 0:
                            try:
                                record["evaluation"] = evaluate(data)
                            except (ValueError, TypeError):
                                record["evaluator_protocol_error"] = True
                finally:
                    record["teardown"], _ = invoke(command(config["teardown"][arm], values), workspace, env, timeout)
                pair["arms"][arm] = record
            pair["valid"] = all(r.get("setup", {}).get("exit_code") == 0 and
                                r.get("agent", {}).get("exit_code") == 0 and
                                r.get("evaluator", {}).get("exit_code") == 0 and
                                r.get("teardown", {}).get("exit_code") == 0 and "evaluation" in r
                                for r in pair["arms"].values())
            report["pairs"].append(pair)
            # Atomic publication leaves completed pairs reviewable on interruption.
            target = output / "results.json"
            staging = output / "results.pending"
            staging.write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
            staging.replace(target)
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("config")
    parser.add_argument("--output", required=True, help="new private directory outside the source tree")
    parser.add_argument("--pass-env", action="append", default=[], help="explicit credential/config variable to inherit")
    args = parser.parse_args()
    try:
        report = run(args.config, args.output, args.pass_env)
    except Exception:
        parser.exit(2, "comparison failed; inspect local commands/configuration (details suppressed)\n")
    print(json.dumps({"completed_pairs": len(report["pairs"]), "valid_pairs": sum(p["valid"] for p in report["pairs"])}))
    return int(any(not p["valid"] for p in report["pairs"]))


if __name__ == "__main__":
    raise SystemExit(main())
