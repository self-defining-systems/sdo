#!/usr/bin/env python3
"""Hand load generator: per-journey success/latency and write->readback lag.
usage: load.py BASE_URL [rate=15] [seconds=60]"""
import sys, time, uuid, random, threading, urllib.request, urllib.parse, collections, statistics
from concurrent.futures import ThreadPoolExecutor
base = sys.argv[1]; rate = float(sys.argv[2]) if len(sys.argv) > 2 else 15; dur = float(sys.argv[3]) if len(sys.argv) > 3 else 60
N = 60
stats = collections.defaultdict(lambda: {"n": 0, "ok": 0, "lat": [], "err": collections.Counter()})
lags, lag_fail, lock = [], [], threading.Lock()
fails = collections.Counter(); T0 = time.time()

def call(method, path, form=None):
    data = urllib.parse.urlencode(form).encode() if form else None
    req = urllib.request.Request(base + path, data=data, method=method)
    t = time.time()
    try:
        with urllib.request.urlopen(req, timeout=3) as r:
            return r.status, r.read().decode(), time.time() - t
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()[:80], time.time() - t
    except Exception as e:
        return 0, type(e).__name__, time.time() - t

def rec(name, ok, lat, why):
    with lock:
        s = stats[name]; s["n"] += 1; s["ok"] += ok; s["lat"].append(lat)
        if not ok: s["err"][why] += 1; fails[(name, int(time.time() - T0))] += 1

def journey():
    r = random.random(); u = random.randint(1, N)
    if r < .42:
        st, b, l = call("GET", f"/wrk2-api/home-timeline/read?user_id={u}&start=0&stop=10"); rec("home", st == 200, l, st)
    elif r < .76:
        st, b, l = call("GET", f"/wrk2-api/user-timeline/read?user_id={u}&start=0&stop=10"); rec("user", st == 200, l, st)
    elif r < .84:
        v = random.randint(1, N)
        st, b, l = call("POST", "/wrk2-api/user/follow", {"user_name": f"username_{u}", "followee_name": f"username_{v}"}); rec("follow", st == 200, l, (st, b[:40]))
    else:
        m = "fz-" + uuid.uuid4().hex
        st, b, l = call("POST", "/wrk2-api/post/compose", {"username": f"username_{u}", "user_id": u, "post_type": 0, "text": "hello " + m})
        rec("compose", st == 200, l, (st, b[:40]))
        if st == 200:
            t0 = time.time()
            for i in range(40):
                s2, b2, _ = call("GET", f"/wrk2-api/user-timeline/read?user_id={u}&start=0&stop=30")
                if s2 == 200 and m in b2:
                    with lock: lags.append(time.time() - t0)
                    return
                time.sleep(0.25)
            with lock: lag_fail.append(m)

end = time.time() + dur
with ThreadPoolExecutor(64) as ex:
    nxt = time.time()
    while time.time() < end:
        ex.submit(journey); nxt += 1 / rate
        time.sleep(max(0, nxt - time.time()))
for k, s in sorted(stats.items()):
    l = sorted(s["lat"]); p = lambda q: l[int(q * (len(l) - 1))] * 1000
    print(f"{k:8s} n={s['n']:4d} ok={s['ok']/s['n']*100:5.1f}% p50={p(.5):6.0f}ms p95={p(.95):6.0f}ms p99={p(.99):6.0f}ms errs={dict(s['err'])}")
if lags:
    l = sorted(lags); print(f"readback: {len(l)} ok, p50={l[len(l)//2]*1000:.0f}ms max={l[-1]*1000:.0f}ms, never-visible-in-10s={len(lag_fail)}")
if fails:
    byname = collections.defaultdict(list)
    for (n, sec), c in sorted(fails.items(), key=lambda x: x[0][1]): byname[n].append(sec)
    for n, secs in byname.items(): print(f"failure seconds (t+s) {n}: {secs[0]}..{secs[-1]} ({len(secs)} distinct)")
