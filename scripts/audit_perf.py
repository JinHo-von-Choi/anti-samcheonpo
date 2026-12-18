"""Compare two samcheonpo builds on isolated, deterministic audit fixtures (Unix)."""
import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import sqlite3
import statistics
import subprocess
import sys
import tempfile
import time

SIZES = {"mixed": 3000, "read": 10000, "write": 2400}
ORDER = {"event": "session_id,seq", "event_observation": "session_id,seq",
         "verdict": "session_id,id", "session_seal": "session_id",
         "receipt_snapshot": "session_id", "schema_version": "version",
         "sqlite_master": "type,name"}


def fixture(root, mode, sessions, size):
    directory = root / "projects" / "example"
    directory.mkdir(parents=True, exist_ok=True)
    digest = hashlib.sha256()
    start = dt.datetime(2026, 11, 12)
    for index in range(sessions):
        name = mode if sessions == 1 else f"{mode}-{index:03}"
        with (directory / (name + ".jsonl")).open("wb") as stream:
            def emit(t, role, **msg):
                row = dict(timestamp=(start + dt.timedelta(seconds=t+index)).isoformat()+"Z",
                           type=role, uuid=str(t), sessionId=name, cwd="/w/proj",
                           message=dict(role=role, **msg))
                line = (json.dumps(row, ensure_ascii=False)+"\n").encode()
                digest.update(line)
                stream.write(line)

            emit(0, "user", content="패키지의 설정을 점검하고 정리해 줘")
            for i in range(size * index // sessions, size * (index + 1) // sessions):
                kind = ("read", "read", "write", "read", "check")[i % 5] if mode == "mixed" else mode
                number = i * 17 % 131 if mode == "mixed" else i
                args = dict(file_path=f"/w/proj/src/file{number:05d}.py")
                if kind == "check":
                    tool, args, result = "Bash", dict(command=f"pytest -q tests/test_case{i%31}.py"), "1 passed"
                elif kind == "write":
                    tool, result = "Write", "File created successfully."
                    args.update(content=f"number = {i}\n")
                else:
                    tool, result = "Read", f"def f_{i}():\n    return {i}\n"
                emit(i*6+1, "assistant", id=f"msg_{i}", model="claude-sonnet-5-5",
                     content=[dict(type="tool_use", id=f"t{i}", name=tool, input=args)],
                     usage=dict(input_tokens=75+i%130, output_tokens=50+i%15, cache_read_input_tokens=1000))
                emit(i*6+4, "user", content=[dict(type="tool_result", tool_use_id=f"t{i}", content=result)])
    return digest.hexdigest()


def fingerprints(path, sessions):
    db = sqlite3.connect(path.as_uri()+"?mode=ro", uri=True)
    try:
        if db.execute("PRAGMA integrity_check").fetchall() != [("ok",)] or db.execute("PRAGMA foreign_key_check").fetchone():
            raise ValueError("ledger integrity")
        if db.execute("SELECT count(*) FROM session").fetchone()[0] != sessions:
            raise ValueError("incomplete audit")
        out = {}
        for table, order in ORDER.items():
            h = hashlib.sha256()
            if table == "receipt_snapshot":
                # Stream the largest column to keep parent RSS out of child measurements.
                for rowid, session in db.execute("SELECT rowid,session_id FROM receipt_snapshot ORDER BY session_id"):
                    h.update(session.encode())
                    with db.blobopen(table, "payload", rowid, readonly=True) as blob:
                        h.update(len(blob).to_bytes(8, "big"))
                        while chunk := blob.read(65536):
                            h.update(chunk)
            else:
                for row in db.execute(f"SELECT * FROM {table} ORDER BY {order}"):
                    h.update(repr(row).encode())
            out[table] = h.hexdigest()
        seal = json.loads(db.execute("SELECT seal FROM session_seal LIMIT 1").fetchone()[0])
        out.update({k: seal[k] for k in ("config_hash", "price_version", "evaluator")})
        return out
    finally:
        db.close()


def file_digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def execute(exe, home, source, workers, refresh, profile=None):
    env = dict(HOME=str(home), SAMCHEONPO_HOME=str(home), CLAUDE_CONFIG_DIR=str(source),
               PATH=os.defpath, GOMAXPROCS="4", TZ="UTC", LANG="C")
    cmd = [exe, "audit", "--since", "all", "--agent", "claude", "--format", "json", "--workers", str(workers)]
    if refresh:
        cmd.append("--refresh")
    if profile:
        cmd.extend(["--profile-dir", str(profile)])
    with tempfile.TemporaryFile() as stdout, tempfile.TemporaryFile() as stderr:
        start = time.perf_counter()
        with subprocess.Popen(cmd, cwd=home, env=env, stdout=stdout, stderr=stderr) as p:
            _, status, usage = os.wait4(p.pid, 0)
            p.returncode = os.waitstatus_to_exitcode(status)
        elapsed = time.perf_counter() - start
        if p.returncode:
            stderr.seek(0)
            raise RuntimeError(stderr.read()[-600:].decode(errors="replace"))
        stdout.seek(0)
        payload = stdout.read()
        json.loads(payload)
        rss = usage.ru_maxrss / (1024 if sys.platform == "darwin" else 1)
        return dict(seconds=elapsed, rss_kib=rss, cpu_s=usage.ru_utime+usage.ru_stime,
                    receipt=hashlib.sha256(payload).hexdigest())


def group(exe, root, mode, sessions, workers, size, cache, profile=None):
    with tempfile.TemporaryDirectory(dir=root) as work:
        home = Path(work)
        source = Path(root) / f"{mode}-{sessions}"
        digest = fixture(source, mode, sessions, size)
        runs = []
        for phase in ["create", "update", "update"] + (["cached", "partial"] if cache else []):
            if phase == "partial":
                path = min(source.rglob("*.jsonl"))
                old, new = (b"number = 0", b"number = 100") if mode == "write" else (b"return 0", b"return 100")
                changed = path.read_bytes().replace(old, new, 1)
                if len(changed) == path.stat().st_size:
                    raise ValueError("fixture did not change")
                path.write_bytes(changed)
            dest = profile / str(len(runs)) if profile else None
            sample = execute(exe, home, source, workers, phase in ("create", "update"), dest)
            sample.update(phase=phase)
            runs.append(sample)
            if dest:
                sample["profile"] = json.loads((dest/"audit.json").read_text())
            sample["ledger"] = fingerprints(home/"ledger.db", sessions)
            if phase in ("cached", "update") and (runs[0]["receipt"], runs[0]["ledger"]) != (sample["receipt"], sample["ledger"]):
                raise ValueError(f"{phase} changed an unchanged input")
        return dict(input_sha256=digest, runs=runs)


def compare(a, b):
    if a["input_sha256"] != b["input_sha256"]:
        raise ValueError("input mismatch")
    for x, y in zip(a["runs"], b["runs"], strict=True):
        for k in ("receipt", "ledger", "phase"):
            if x.get(k) != y.get(k):
                diff = [t for t in ORDER if x[k][t] != y[k][t]] if k == "ledger" else []
                raise ValueError(f"{x['phase']} {k} mismatch {diff}")


def summary(pairs):
    result = {}
    for metric in ("seconds", "rss_kib"):
        values = [[statistics.median(x[metric] for x in pair[key]["runs"][:3])
                   for pair in pairs] for key in ("baseline", "candidate")]
        gain = [(1-y/x)*100 for x, y in zip(*values)]
        result[metric] = dict(baseline=statistics.median(values[0]), candidate=statistics.median(values[1]),
                              reduction_pct=statistics.median(gain), median_abs_pct=statistics.median(map(abs, gain)),
                              minimum_pct=min(gain), maximum_pct=max(gain), pairs_pct=gain)
    return result


def decision(report, control):
    if (len(report["pairs"]) < 5 or len(control["pairs"]) < 5 or
            control["builds"]["candidate"] != control["builds"]["baseline"] or
            control["builds"]["baseline"] != report["builds"]["baseline"] or
            any(report[k] != control[k] for k in ("mode", "sessions", "size", "workers")) or
            report["pairs"][0]["baseline"]["input_sha256"] != control["pairs"][0]["baseline"]["input_sha256"]):
        raise ValueError("need five pairs and matching controls")
    baseline = control["summary"]
    data = report["summary"]
    if any(v["median_abs_pct"] > 5 for v in baseline.values()):
        return "unstable"
    if any(v["reduction_pct"] < -5 for v in data.values()):
        return "regression"
    if data["seconds"]["reduction_pct"] <= baseline["seconds"]["median_abs_pct"]:
        return "no_clear_gain"
    if report["mode"] == "mixed" and data["seconds"]["reduction_pct"] < 20:
        return "below_mixed_target"
    return "improved"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    parser.add_argument("--pairs", type=int, default=5)
    parser.add_argument("--sessions", type=int, nargs="+", default=[1])
    parser.add_argument("--workers", type=int, nargs="+", default=[1])
    parser.add_argument("--modes", nargs="+", choices=SIZES, default=list(SIZES))
    parser.add_argument("--size", type=int, help="override event count for smoke tests")
    parser.add_argument("--cache", action="store_true", help="add unchanged and one-file refresh runs")
    parser.add_argument("--profile-dir", type=Path, help="collect separate candidate profiles after timing")
    parser.add_argument("--control", type=Path, help="JSONL from a baseline vs baseline run")
    args = parser.parse_args()
    controls = {}
    if args.control:
        for row in args.control.read_text().splitlines():
            c = json.loads(row)
            controls[c["mode"], c["sessions"], c["workers"]] = c
    if min(args.pairs, *args.sessions, *args.workers) < 1 or args.size is not None and args.size < max(args.sessions):
        parser.error("invalid sample size")
    builds = {k: getattr(args, k).resolve(strict=True) for k in ("baseline", "candidate")}
    hashes = {k: file_digest(path) for k, path in builds.items()}
    with tempfile.TemporaryDirectory() as root:
        for mode in args.modes:
            for sessions in args.sessions:
                for workers in args.workers:
                    options = (root, mode, sessions, workers, args.size or SIZES[mode], args.cache)
                    pairs = []
                    for i in range(args.pairs):
                        pair = {k: group(builds[k], *options) for k in (list(builds) if i % 2 == 0 else reversed(builds))}
                        compare(pair["baseline"], pair["candidate"])
                        pairs.append(pair)
                    report = dict(mode=mode, workers=workers, sessions=sessions, size=options[4],
                                  builds=hashes, pairs=pairs, summary=summary(pairs))
                    if args.control:
                        report["decision"] = decision(report, controls[mode, sessions, workers])
                    if args.profile_dir:
                        dest = args.profile_dir.resolve() / f"{mode}-{sessions}-{workers}"
                        dest.mkdir(parents=True)
                        profiled = group(builds["candidate"], *options, profile=dest)
                        compare(pairs[-1]["candidate"], profiled)
                        report["profiled"] = profiled
                    print(json.dumps(report), flush=True)


if __name__ == "__main__":
    main()
