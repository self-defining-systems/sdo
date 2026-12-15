#!/usr/bin/env python3
"""Tiny journey runner for manual validation: run_journeys.py BASE_URL SECONDS [RATE]"""
import re, sys, time, uuid, random, threading, urllib.request, collections, yaml, os
from concurrent.futures import ThreadPoolExecutor
base, secs = sys.argv[1], float(sys.argv[2])
spec = yaml.safe_load(open(os.path.join(os.path.dirname(__file__), "..", "journeys.yaml")))
rate = float(sys.argv[3]) if len(sys.argv) > 3 else spec["rate"]
def render(s, v):
    def f(m):
        t = m.group(1).split()
        if t[0] == "uuid": return str(uuid.uuid4())
        if t[0] == "rand_int": return str(random.randint(int(t[1]), int(t[2])))
        if t[0] == "rand_float": return "%.4f" % random.uniform(float(t[1]), float(t[2]))
        if t[0] == "pick": return random.choice(" ".join(t[1:]).split(","))
        if t[0] == "now_unix": return str(int(time.time()))
        return v[t[0]]
    return re.sub(r"\{\{(.*?)\}\}", f, s)
def call(req, v):
    url = base + render(req["path"], v)
    t = time.time()
    try:
        r = urllib.request.urlopen(urllib.request.Request(url, method=req["method"]), timeout=10)
        return r.status, r.read().decode(), time.time() - t
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode(), time.time() - t
    except Exception as e:
        return 0, str(e), time.time() - t
J = spec["journeys"]; W = [j["weight"] for j in J]
stats = collections.defaultdict(lambda: {"n": 0, "ok": 0, "lat": [], "rb": 0, "rbok": 0, "err": collections.Counter()})
lock = threading.Lock()
def run(j):
    v = {k: render(x, {}) for k, x in (j.get("vars") or {}).items()}
    st, body, lat = call(j["request"], v)
    ok = st == j["expect"]["status"] and j["expect"]["body_contains"] in body
    rbok = None
    if ok and j.get("readback"):
        rb = j["readback"]; st2, b2, _ = call(rb["request"], v)
        rbok = st2 == rb["expect"]["status"] and rb["expect"]["body_contains"] in b2
    with lock:
        s = stats[j["name"]]; s["n"] += 1; s["ok"] += ok; s["lat"].append(lat)
        if not ok: print(f"FAIL t={time.time()-T0:.0f}s {j['name']} {st} {body[:50]!r}", file=sys.stderr, flush=True)
        if not ok: s["err"][f"{st}:{body[:60]!r}"] += 1
        if rbok is not None: s["rb"] += 1; s["rbok"] += rbok
T0 = time.time(); end = T0 + secs
with ThreadPoolExecutor(64) as ex:
    nxt = time.time()
    while time.time() < end:
        ex.submit(run, random.choices(J, W)[0])
        nxt += 1 / rate; time.sleep(max(0, nxt - time.time()))
tot = 0
for name, s in sorted(stats.items()):
    l = sorted(s["lat"]); p = lambda q: l[min(len(l) - 1, int(q * len(l)))] * 1000
    tot += s["n"]
    print(f"{name:20s} n={s['n']:4d} ok={s['ok']/s['n']*100:6.1f}% p50={p(.5):6.0f}ms p95={p(.95):6.0f}ms p99={p(.99):6.0f}ms" +
          (f" readback={s['rbok']}/{s['rb']}" if s["rb"] else "") + (f" errs={dict(s['err'].most_common(2))}" if s["err"] else ""))
print("total", tot)
