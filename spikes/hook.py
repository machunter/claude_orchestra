#!/usr/bin/env python3
"""Spike hook: logs every event; for PermissionRequest replies per the MODE file.
MODE file contents: allow | deny | none | sleep:<sec> | sleep:<sec>:allow | garbage | exit2
"""
import json, os, sys, time
OUT = os.environ.get("SPIKE_OUT", os.path.join(os.path.dirname(__file__), "out"))
os.makedirs(OUT, exist_ok=True)
ev = sys.argv[1]
raw = sys.stdin.read()
try:
    data = json.loads(raw)
except Exception:
    data = {"_raw": raw}
rec = {"t": time.time(), "event": ev, "env_session": os.environ.get("ORCHESTRA_SESSION"), "input": data}
with open(os.path.join(OUT, "events.jsonl"), "a") as f:
    f.write(json.dumps(rec) + "\n")
if ev != "PermissionRequest":
    sys.exit(0)
try:
    mode = open(os.path.join(OUT, "MODE")).read().strip()
except FileNotFoundError:
    mode = "none"
def log(msg):
    with open(os.path.join(OUT, "events.jsonl"), "a") as f:
        f.write(json.dumps({"t": time.time(), "event": "_hook_reply", "msg": msg}) + "\n")
parts = mode.split(":")
if parts[0] == "sleep":
    time.sleep(float(parts[1]))
    parts = parts[2:] or ["none"]
m = parts[0]
out = None
if m == "allow":
    out = {"hookSpecificOutput": {"hookEventName": "PermissionRequest", "decision": {"behavior": "allow"}}}
elif m == "deny":
    out = {"hookSpecificOutput": {"hookEventName": "PermissionRequest", "decision": {"behavior": "deny", "message": "Denied by orchestra spike: use a file name starting with ok_ instead."}}}
elif m == "garbage":
    print("{not json"); log("garbage"); sys.exit(0)
elif m == "exit2":
    print("spike error", file=sys.stderr); log("exit2"); sys.exit(2)
log(m)
if out:
    print(json.dumps(out))
sys.exit(0)
