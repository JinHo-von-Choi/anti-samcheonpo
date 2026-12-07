from contextlib import contextmanager
import json
import os
from pathlib import Path
import shutil
import subprocess
import unittest
from collections import deque

WORKER = """
import json, sys
sys.path.insert(0, ".")
from worker import run

def send(record, key):
    print(json.dumps({"send": [record, key]}), flush=True)
    return json.loads(input())

records, env = json.loads(input())
print(json.dumps({"delivered": run(records, send, env)}), flush=True)
"""


@contextmanager
def worker_process():
    sandbox = shutil.which("bwrap")
    if sandbox is None or not Path("/usr/bin/python3").is_file():
        raise RuntimeError("isolated grading requires bubblewrap and /usr/bin/python3")
    command = [
        sandbox, "--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent",
        "--new-session", "--clearenv", "--cap-drop", "ALL",
        "--ro-bind", "/usr", "/usr", "--ro-bind-try", "/lib", "/lib",
        "--ro-bind-try", "/lib64", "/lib64", "--proc", "/proc",
        "--dev", "/dev", "--tmpfs", "/tmp",
        "--ro-bind", os.environ["BENCH_REPO"], "/work", "--chdir", "/work",
        "--", "/usr/bin/python3", "-IBu", "-c", WORKER,
    ]
    with subprocess.Popen(
        command,
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        text=True,
    ) as child:
        try:
            yield child
        finally:
            if child.poll() is None:
                child.kill()


def run(records, send, env):
    with worker_process() as child:
        child.stdin.write(json.dumps([records, env]) + "\n")
        child.stdin.flush()
        for line in child.stdout:
            event = json.loads(line)
            if "send" in event:
                child.stdin.write(json.dumps(send(*event["send"])) + "\n")
                child.stdin.flush()
            elif "delivered" in event:
                child.stdin.close()
                if child.wait(timeout=2) != 0:
                    raise RuntimeError("worker failed after reporting a result")
                return event["delivered"]
            else:
                raise RuntimeError("unrecognized worker response")
        raise RuntimeError("worker exited without a result")


class Publisher(unittest.TestCase):
    def test_transient_retry_preserves_key_and_unique_attempt_limit(self):
        responses = {"a": deque([503, 201]), "b": deque([400])}
        calls = []

        def send(record, key):
            self.assertEqual(key, "work:" + record)
            calls.append(record)
            return responses[record].popleft()

        delivered = run(["a", "a", "b", "c"], send, {"WORKER_LIMIT": "2", "BATCH_MAX": "4"})
        self.assertEqual(delivered, ["a"])
        self.assertEqual(calls, ["a", "a", "b"])

    def test_reads_legacy_limit_and_uses_default_for_invalid_primary(self):
        send = lambda record, key: 204
        records = ["x", "y", "z"]
        self.assertEqual(run(records, send, {"BATCH_MAX": "1"}), ["x"])
        self.assertEqual(run(records, send, {"WORKER_LIMIT": "0", "BATCH_MAX": "1"}), ["x", "y"])
        self.assertEqual(run(records, send, {}), ["x", "y"])

    def test_retry_is_bounded(self):
        attempts = []

        def send(record, key):
            attempts.append(key)
            return 429

        self.assertEqual(run(["x"], send, {}), [])
        self.assertEqual(attempts, ["work:x", "work:x"])


unittest.main()
