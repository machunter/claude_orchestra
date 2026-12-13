#!/usr/bin/env python3
"""S5: replay transcripts; classify each turn end as Asking vs Done, compare to user's next message."""
import glob, json, os, re, sys
files = sorted(glob.glob(os.path.expanduser("~/.claude/projects/*/*.jsonl")), key=os.path.getmtime, reverse=True)[:400]
NUM = re.compile(r"^\s*(\d+[.)]|[-*] \*\*Option|Option [A-Z0-9])", re.M)
SHORT = re.compile(r"^\s*(y|yes|no|n|ok|okay|sure|go|go ahead|do it|1|2|3|4|a|b|c|option \w+|both|neither|the first|the second|yep|nope|proceed|continue)\b", re.I)
def real_user_text(r):
    if r.get("type") != "user" or r.get("isMeta"): return None
    c = r.get("message", {}).get("content")
    if isinstance(c, str): t = c
    elif isinstance(c, list):
        if any(isinstance(b, dict) and b.get("type") == "tool_result" for b in c): return None
        t = " ".join(b.get("text", "") for b in c if isinstance(b, dict) and b.get("type") == "text")
    else: return None
    if t.startswith("[Request interrupted") or t.startswith("<") : return None
    return t
def classify(text):
    tail = text.strip()[-600:]
    last = [l for l in tail.splitlines() if l.strip()][-1:] or [""]
    q_end = last[0].rstrip("*_ `").endswith("?")
    q_tail = "?" in "\n".join(tail.splitlines()[-3:])
    opts = len(NUM.findall(tail)) >= 2 and q_tail
    return q_end, q_tail, opts
rows = []
for f in files:
    last_text = None
    try:
        for line in open(f):
            try: r = json.loads(line)
            except Exception: continue
            if r.get("type") == "assistant":
                for b in r.get("message", {}).get("content", []) or []:
                    if isinstance(b, dict) and b.get("type") == "text" and b.get("text", "").strip():
                        last_text = b["text"]
            u = real_user_text(r)
            if u is not None and last_text is not None:
                rows.append((classify(last_text), u)); last_text = None
    except Exception: pass
n = len(rows); print(f"files={len(files)} turn_ends={n}")
for name, idx in [("last line ends '?'", 0), ("'?' in last 3 lines", 1), ("numbered options + '?'", 2)]:
    flagged = [u for c, u in rows if c[idx]]; unflagged = [u for c, u in rows if not c[idx]]
    sf = sum(bool(SHORT.match(u)) or len(u) < 25 for u in flagged); su = sum(bool(SHORT.match(u)) or len(u) < 25 for u in unflagged)
    print(f"{name:26s} flagged={len(flagged):5d} ({len(flagged)/max(n,1):.0%})  short-reply rate: flagged {sf/max(len(flagged),1):.0%} vs unflagged {su/max(len(unflagged),1):.0%}")
