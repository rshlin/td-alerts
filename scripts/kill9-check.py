#!/usr/bin/env python3
"""kill -9 check: td-alerts under scripts/run.sh loses and repeats no alert.

Usage: scripts/kill9-check.py [--seed N] [--batches N] [--kills N]

Runs the same random EVAL tick stream twice through POST /eval/ticks, each time
under scripts/run.sh --stub with a fresh database in a temporary directory:
once with `kill -9` of the server (the PID in var/td-alerts.pid) after random
acknowledged batches, run.sh restarting it, and once without. The alerts of the
two runs, keyed by rule name, symbol, triggered_at and values (without the
wall-clock received_at), must be equal.
Exit status 0 on PASS, 1 on FAIL. Needs python3 only; builds through run.sh.
"""

import argparse
import json
import os
import random
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from datetime import datetime, timedelta, timezone

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
PID_FILE = os.path.join(ROOT, "var", "td-alerts.pid")
USER = "k9"

RULES = [
    ("price-up", ["EVAL:A"], {"left": {"price": {}}, "op": "crosses_above", "right": {"value": 100}}),
    ("price-down", ["EVAL:A", "EVAL:B"], {"left": {"price": {}}, "op": "crosses_below", "right": {"value": 100}}),
    ("sma-cross", ["EVAL:A", "EVAL:B"], {"left": {"price": {}}, "op": "crosses_above",
                                         "right": {"indicator": {"name": "sma", "interval": "1min", "time_period": 3}}}),
    ("rsi-low", ["EVAL:B"], {"left": {"indicator": {"name": "rsi", "interval": "1min", "time_period": 4}},
                             "op": "lt", "right": {"value": 40}}),
    ("ema-over", ["EVAL:A"], {"all": [
        {"left": {"price": {}}, "op": "gt", "right": {"indicator": {"name": "ema", "interval": "5min", "time_period": 3}}},
        {"left": {"price": {}}, "op": "gt", "right": {"value": 99}}]}),
]


def stream(seed, batches):
    rnd = random.Random(seed)
    ts = datetime(2026, 12, 12, 15, 0, tzinfo=timezone.utc)
    px = 100.0
    out = []
    for _ in range(batches):
        batch = []
        for _ in range(rnd.randint(1, 4)):
            ts += timedelta(milliseconds=rnd.randint(0, 40_000))
            px = round(px + rnd.gauss(0, 0.3), 2)
            batch.append({"symbol": rnd.choice(["EVAL:A", "EVAL:B"]), "price": px,
                          "timestamp": ts.strftime("%Y-%m-%dT%H:%M:%S.") + f"{ts.microsecond // 1000:03d}Z"})
        out.append(batch)
    return out


def call(base, method, path, body=None, timeout=10):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + path, data=data, method=method, headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        raw = resp.read()
        return resp.status, (json.loads(raw) if raw else None)


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def server_pid():
    try:
        with open(PID_FILE) as f:
            return int(f.read().strip())
    except (OSError, ValueError):
        return None


def wait_ready(base, not_pid=None, timeout=120):
    """Waits for /readyz from a server whose PID is not not_pid; returns the PID."""
    deadline = time.time() + timeout
    while time.time() < deadline:
        pid = server_pid()
        if pid and pid != not_pid:
            try:
                status, _ = call(base, "GET", "/readyz", timeout=2)
                if status == 200:
                    return pid
            except (urllib.error.URLError, OSError):
                pass
        time.sleep(0.1)
    raise SystemExit("kill9-check: server not ready in time")


def run(label, db, batches, kills, rnd):
    port = free_port()
    base = f"http://127.0.0.1:{port}"
    env = dict(os.environ, DB_PATH=db, HTTP_ADDR=f"127.0.0.1:{port}", LOG_LEVEL="warn")
    runner = subprocess.Popen([os.path.join(ROOT, "scripts", "run.sh"), "--stub"], cwd=ROOT, env=env,
                              stderr=subprocess.DEVNULL)
    try:
        pid = wait_ready(base)
        names = {}
        for name, symbols, cond in RULES:
            status, body = call(base, "POST", f"/users/{USER}/rules", {"name": name, "symbols": symbols, "condition": cond})
            if status != 201:
                raise SystemExit(f"kill9-check: create rule {name}: {status} {body}")
            names[body["rule_id"]] = name
        kill_at = set(rnd.sample(range(1, len(batches) - 1), kills)) if kills else set()
        for i, batch in enumerate(batches):
            status, body = call(base, "POST", "/eval/ticks", {"ticks": batch})
            if status != 200 or body.get("accepted") != len(batch):
                raise SystemExit(f"kill9-check: batch {i}: {status} {body}")
            if i in kill_at:
                os.kill(pid, signal.SIGKILL)
                pid = wait_ready(base, not_pid=pid)
        status, body = call(base, "GET", f"/users/{USER}/alerts")
        # received_at is the wall-clock arrival time of the firing tick: it differs between runs.
        alerts = sorted((names[a["rule_id"]], a["symbol"], a["triggered_at"],
                         json.dumps({k: v for k, v in a["values"].items() if k != "received_at"}, sort_keys=True))
                        for a in body["alerts"])
        print(f"kill9-check: {label}: {len(batches)} batches, {kills} kills, {len(alerts)} alerts", file=sys.stderr)
        return alerts
    finally:
        runner.send_signal(signal.SIGTERM)
        runner.wait(timeout=30)


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--seed", type=int, default=1)
    p.add_argument("--batches", type=int, default=400)
    p.add_argument("--kills", type=int, default=3)
    args = p.parse_args()
    batches = stream(args.seed, args.batches)
    with tempfile.TemporaryDirectory(prefix="kill9-check-") as tmp:
        killed = run("with kill -9", os.path.join(tmp, "killed.db"), batches, args.kills, random.Random(args.seed))
        whole = run("without", os.path.join(tmp, "whole.db"), batches, 0, None)
    if not whole:
        print("kill9-check: FAIL: the stream raised no alert, nothing was checked")
        return 1
    if killed != whole:
        lost = [a for a in whole if a not in killed]
        extra = [a for a in killed if a not in whole]
        print(f"kill9-check: FAIL: lost {len(lost)} {lost[:3]}, extra or repeated {len(extra)} {extra[:3]}")
        return 1
    print(f"kill9-check: PASS: {len(whole)} alerts equal after {args.kills} kill -9")
    return 0


if __name__ == "__main__":
    sys.exit(main())
