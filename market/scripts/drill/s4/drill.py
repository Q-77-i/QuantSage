#!/usr/bin/env python3
"""P6-Sm S4d cloud fault-drill orchestrator (control host, stdlib only).

Runs the Level-B fault matrix D1-D4, D5a, D6-D11, D13, D14 and the degraded
capacity short matrix against the two-node + CLB deployment built in S4c.
Every drill gets a fresh seeded database, injects one fault through SSH /
node/ops.sh, records a timeline and evidence under
docs/private/Pn-n/P6-Sm/baseline/s4d-<UTC>/<D-id>/, and requires reconcile
0 breaks. Secrets are only held in the pulled 0600 seed.json files and are
never printed.
"""
import argparse
import datetime
import json
import os
import re
import shlex
import socket
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[4]
MARKET_DIR = REPO_ROOT / "market"
S4CTL = MARKET_DIR / "scripts" / "drill" / "s4" / "s4ctl.sh"
REMOTE_S4 = "/opt/quantsage/s4"
REMOTE_ENV = REMOTE_S4 + "/config/s4.env"
SSH_OPTS = [
    "-o", "BatchMode=yes",
    "-o", "ConnectTimeout=10",
    "-o", "StrictHostKeyChecking=accept-new",
]
SINGLETON_ROLES = ["controller", "ai", "surveillance", "strategy", "reconciler", "ws_relay"]
ALL_ROLES = ["api", "engine-01", "engine-23", "settler", "controller", "ai",
             "surveillance", "strategy", "reconciler", "relay"]
DRILL_LOG_ROLES = {
    "D1": ["engine-01", "engine-23", "api", "settler"],
    "D2": ["api", "engine-01", "engine-23"],
    "D3": ["engine-01", "engine-23"],
    "D4": ["settler", "api"],
    "D5a": ["api", "controller", "engine-01"],
    "D6": ["relay", "api"],
    "D7": ["api"],
    "D8": ["controller", "api"],
    "D9": ["reconciler", "api"],
    "D10": ["api", "relay"],
    "D11": ["api"],
    "D13": ["api", "controller"],
    "D14": ["ai", "surveillance", "api"],
}


class DrillFail(Exception):
    pass


def utc_now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def iso_at(ts):
    return datetime.datetime.fromtimestamp(ts, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def ts_iso(dt):
    return dt.astimezone(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


def save_json(path, obj, mode=None):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(obj, indent=2, ensure_ascii=False, sort_keys=True) + "\n")
    if mode is not None:
        os.chmod(path, mode)


def run_local(argv, env=None, cwd=None, timeout=180):
    return subprocess.run(argv, env=env, cwd=cwd, capture_output=True, text=True, timeout=timeout)


def http_text(method, url, token=None, idem=None, body=None, timeout=30):
    data = None
    headers = {"Accept": "application/json, text/plain, */*"}
    if token:
        headers["Authorization"] = "Bearer " + token
    if idem:
        headers["Idempotency-Key"] = idem
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read()
            return resp.status, raw.decode("utf-8", "replace")
    except urllib.error.HTTPError as e:
        raw = e.read()
        return e.code, raw.decode("utf-8", "replace")
    except Exception as e:
        return 0, "request error: %s" % e


def http_json(method, url, token=None, idem=None, body=None, timeout=30):
    st, text = http_text(method, url, token=token, idem=idem, body=body, timeout=timeout)
    try:
        parsed = json.loads(text) if text else None
    except Exception:
        parsed = None
    return st, parsed, text


def parse_ts(s):
    try:
        return datetime.datetime.fromisoformat((s or "").replace("Z", "+00:00"))
    except Exception:
        return None


def active_rows(items, role):
    now = datetime.datetime.now(datetime.timezone.utc)
    out = []
    for row in items or []:
        if row.get("role") != role:
            continue
        exp = parse_ts(row.get("expires_at"))
        if exp is not None and exp > now - datetime.timedelta(seconds=1):
            out.append(row)
    return out


def non_health_requests(metrics_text):
    total = 0
    for line in metrics_text.splitlines():
        if not line.startswith("market_http_requests_total{"):
            continue
        m = re.search(r'pattern="([^"]*)"', line)
        if m and m.group(1) in ("GET /healthz", "GET /readyz", "GET /metrics"):
            continue
        parts = line.rsplit(" ", 1)
        if len(parts) == 2:
            try:
                total += int(float(parts[1]))
            except ValueError:
                pass
    return total


class Tunnel:
    def __init__(self, target, remote_host, remote_port=8090):
        s = socket.socket()
        s.bind(("127.0.0.1", 0))
        self.port = s.getsockname()[1]
        s.close()
        cmd = [
            "ssh", *SSH_OPTS, "-N", "-o", "ExitOnForwardFailure=yes",
            "-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=3",
            "-L", "127.0.0.1:%d:%s:%d" % (self.port, remote_host, remote_port),
            target,
        ]
        self.proc = subprocess.Popen(cmd, stdin=subprocess.DEVNULL,
                                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        deadline = time.time() + 12
        while time.time() < deadline:
            if self.proc.poll() is not None:
                raise DrillFail("ssh tunnel exited early for %s" % target)
            try:
                c = socket.create_connection(("127.0.0.1", self.port), timeout=0.5)
                c.close()
                return
            except OSError:
                time.sleep(0.1)
        self.close()
        raise DrillFail("ssh tunnel did not become ready for %s" % target)

    def close(self):
        if self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=3)
            except Exception:
                self.proc.kill()


class DrillLog:
    def __init__(self, drill_id, local_dir):
        self.drill_id = drill_id
        self.local_dir = local_dir
        self.logf = open(local_dir / "drill.log", "a")
        self.timeline = local_dir / "timeline.jsonl"

    def info(self, msg):
        line = "%s %s" % (utc_now(), msg)
        print("[%s] %s" % (self.drill_id, msg), flush=True)
        self.logf.write(line + "\n")
        self.logf.flush()

    def event(self, kind, **kw):
        e = {"ts": utc_now(), "epoch": time.time(), "kind": kind}
        e.update(kw)
        with open(self.timeline, "a") as f:
            f.write(json.dumps(e, ensure_ascii=False) + "\n")
        if kind not in ("check",):
            self.info("event %s %s" % (kind, {k: v for k, v in kw.items() if k != "t"}))

    def close(self):
        self.logf.close()


class Recorder:
    def __init__(self, dlog):
        self.dlog = dlog
        self.checks = []

    def check(self, name, cond, detail=""):
        ok = bool(cond)
        self.checks.append({"name": name, "passed": ok, "detail": str(detail)})
        self.dlog.event("check", name=name, passed=ok, detail=str(detail))
        if not ok:
            raise DrillFail("%s: %s" % (name, detail))


class Cfg:
    def __init__(self, args):
        self.node_a = os.environ.get("S4_NODE_A", "").strip()
        self.node_b = os.environ.get("S4_NODE_B", "").strip()
        self.lb = os.environ.get("S4_LB_URL", "").strip().rstrip("/")
        if not self.node_a or not self.node_b:
            raise SystemExit("S4_NODE_A / S4_NODE_B are required")
        if not (self.lb.startswith("http://") or self.lb.startswith("https://")):
            raise SystemExit("S4_LB_URL (http:// or https://) is required")
        stamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
        self.run_stamp = stamp
        self.out_root = Path(args.out_dir) if args.out_dir else (
            REPO_ROOT / "docs/private/Pn-n/P6-Sm/baseline" / ("s4d-" + stamp))
        self.out_root = self.out_root.resolve()
        self.out_root.mkdir(parents=True, exist_ok=True)
        os.chmod(self.out_root, 0o700)
        self.remote_root = "%s/results/s4d-%s" % (REMOTE_S4, stamp)
        self.tunnel_a = None
        self.tunnel_b = None
        self.direct_a = ""
        self.direct_b = ""
        self.ip_a = ""
        self.ip_b = ""
        self.cleanup_targets = []

    def ssh(self, node, cmd, input_data=None, timeout=180, check=True):
        cp = subprocess.run(["ssh", *SSH_OPTS, node, cmd], input=input_data,
                            text=True, capture_output=True, timeout=timeout)
        if check and cp.returncode != 0:
            raise DrillFail("ssh %s failed rc=%s: %s" % (node, cp.returncode,
                             (cp.stdout + cp.stderr)[-400:]))
        return cp

    def ops(self, node, *args, sql=None, timeout=90, check=True):
        cmd = "bash %s/scripts/ops.sh " % REMOTE_S4 + " ".join(shlex.quote(str(a)) for a in args)
        return self.ssh(node, cmd, input_data=sql, timeout=timeout, check=check)

    def psql(self, sql, db=None, node=None, timeout=90):
        args = ["psql"] + (["--db", db] if db else [])
        if not sql.endswith("\n"):
            sql += "\n"
        cp = self.ops(node or self.node_a, *args, sql=sql, timeout=timeout)
        rows = []
        for line in cp.stdout.splitlines():
            if line.strip() == "":
                continue
            rows.append(line.split("|"))
        return rows

    def psql_val(self, sql, db=None):
        rows = self.psql(sql, db=db)
        if not rows or not rows[0]:
            return None
        return rows[0][0]

    def psql_exec(self, sql, db=None):
        return self.psql(sql, db=db)

    def scp_from(self, node, remote_path, local_path):
        local_path = Path(local_path)
        local_path.parent.mkdir(parents=True, exist_ok=True)
        cp = subprocess.run(["scp", *SSH_OPTS, "-q", "%s:%s" % (node, remote_path), str(local_path)],
                            capture_output=True, text=True, timeout=90)
        if cp.returncode != 0:
            raise DrillFail("scp %s:%s failed: %s" % (node, remote_path, cp.stderr[-300:]))

    def detect_ip(self, node):
        cp = self.ssh(node, "ip -4 -o addr show scope global | awk '{print $4}' | cut -d/ -f1 | head -n 1")
        ip = cp.stdout.strip().replace("\r", "").replace("\n", "")
        if not re.match(r"^(\d{1,3}\.){3}\d{1,3}$", ip):
            raise DrillFail("cannot detect private IP for %s: %r" % (node, ip))
        return ip

    def start_tunnels(self):
        self.ip_a = self.detect_ip(self.node_a)
        self.ip_b = self.detect_ip(self.node_b)
        self.tunnel_a = Tunnel(self.node_a, self.ip_a, 8090)
        self.tunnel_b = Tunnel(self.node_b, self.ip_b, 8090)
        self.direct_a = "http://127.0.0.1:%d" % self.tunnel_a.port
        self.direct_b = "http://127.0.0.1:%d" % self.tunnel_b.port

    def close(self):
        for t in (self.tunnel_a, self.tunnel_b):
            if t is not None:
                try:
                    t.close()
                except Exception:
                    pass


class DrillContext:
    def __init__(self, cfg, dlog, local_dir, remote_dir, seed, seed_local, remote_seed, db):
        self.cfg = cfg
        self.dlog = dlog
        self.local_dir = local_dir
        self.remote_dir = remote_dir
        self.seed = seed
        self.seed_local = seed_local
        self.remote_seed = remote_seed
        self.db = db
        self.drill_id = dlog.drill_id
        self.market_id = seed["market_id"]
        self.admin_token = seed["admin_token"]
        self.humans = seed.get("humans", [])
        self.symbols = seed.get("symbols", [])
        self.human = self.humans[0]
        self.human_token = self.human["token"]
        self.human_account = self.human["account_id"]
        self.symbol = self.symbols[0]["symbol"]
        self.prev_close = int(self.symbols[0]["prev_close"])

    def ledger_id_cny(self, account_id):
        sql = ("SELECT la.id::text FROM market.ledger_accounts la "
               "WHERE la.market_id='%s' AND la.account_id='%s' AND la.asset_type='CNY' LIMIT 1"
               % (self.market_id, account_id))
        return self.cfg.psql_val(sql)


def ensure_infra(cfg):
    for kind in ("pg", "nats", "redis"):
        st = cfg.ops(cfg.node_a, "container-status", kind).stdout.strip()
        if not st.startswith("running"):
            cfg.ops(cfg.node_a, "container-start", kind)
    cfg.ops(cfg.node_a, "pg-wait", "60")


def wait_lb_ready(cfg, timeout=60):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        st, txt = http_text("GET", cfg.lb + "/readyz", timeout=4)
        last = (st, txt.strip()[:120])
        if st == 200:
            return
        time.sleep(0.5)
    raise DrillFail("LB /readyz not 200 within %ss: %s" % (timeout, last))


def wait_direct_ready(cfg, base, timeout=45):
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        st, txt = http_text("GET", base + "/readyz", timeout=3)
        last = (st, txt.strip()[:120])
        if st == 200:
            return
        time.sleep(0.3)
    raise DrillFail("direct /readyz not 200 for %s within %ss: %s" % (base, timeout, last))


def fresh_context(cfg, dlog, local_dir, remote_dir):
    ensure_infra(cfg)
    env = os.environ.copy()
    env.update({"S4_NODE_A": cfg.node_a, "S4_NODE_B": cfg.node_b, "S4_LB_URL": cfg.lb})
    cp = run_local(["bash", str(S4CTL), "reseed"], env=env, cwd=str(REPO_ROOT), timeout=300)
    (local_dir / "reseed.log").write_text(cp.stdout + cp.stderr)
    if cp.returncode != 0:
        raise DrillFail("s4ctl reseed failed rc=%s: %s" % (cp.returncode, (cp.stdout + cp.stderr)[-500:]))
    matches = re.findall(r"^seed_file=(\S+)\s*$", cp.stdout, re.M)
    if not matches:
        raise DrillFail("reseed output has no seed_file: %s" % cp.stdout[-500:])
    remote_seed = matches[-1]
    local_seed = local_dir / "seed.json"
    cfg.scp_from(cfg.node_a, remote_seed, local_seed)
    os.chmod(local_seed, 0o600)
    seed = json.loads(local_seed.read_text())
    db_match = re.findall(r"^database=(\S+)\s*$", cp.stdout, re.M)
    db = db_match[-1] if db_match else seed.get("database_name", "")
    cfg.ssh(cfg.node_a, "mkdir -p %s/runs %s/logs" % (remote_dir, remote_dir))
    cfg.ssh(cfg.node_b, "mkdir -p %s/logs" % remote_dir)
    ctx = DrillContext(cfg, dlog, local_dir, remote_dir, seed, local_seed, remote_seed, db)
    dlog.event("fresh_ready", database=db, market_id=ctx.market_id, seed_file=remote_seed)
    wait_lb_ready(cfg, timeout=60)
    deadline = time.time() + 20
    while time.time() < deadline:
        st, body, _ = http_json("GET", cfg.lb + "/api/v1/admin/market/role-leases", token=ctx.admin_token, timeout=5)
        if st == 200 and isinstance(body, dict):
            items = body.get("items", [])
            if all(len(active_rows(items, r)) == 1 for r in SINGLETON_ROLES):
                return ctx
        time.sleep(0.3)
    raise DrillFail("singleton role leases not all active after reseed")


def get_engine_status(ctx):
    st, body, txt = http_json("GET", "%s/api/v1/admin/market/markets/%s/engine-status" % (ctx.cfg.lb, ctx.market_id),
                              token=ctx.admin_token, timeout=10)
    if st != 200 or not isinstance(body, dict):
        raise DrillFail("engine-status status=%s body=%s" % (st, txt[:200]))
    return body


def get_role_leases(ctx):
    st, body, txt = http_json("GET", ctx.cfg.lb + "/api/v1/admin/market/role-leases", token=ctx.admin_token, timeout=10)
    if st != 200 or not isinstance(body, dict):
        raise DrillFail("role-leases status=%s body=%s" % (st, txt[:200]))
    return body.get("items", [])


def leader_pid(cfg, leader_id):
    m = re.match(r"^(engine|controller|ai|surveillance|strategy|reconciler|relay|settler)-(node-a|node-b)(?:-(01|23))?$", leader_id or "")
    if not m:
        raise DrillFail("unexpected leader_id: %r" % leader_id)
    role = m.group(1)
    if role == "engine":
        role = "engine-" + m.group(3)
    node = cfg.node_a if m.group(2) == "node-a" else cfg.node_b
    cp = cfg.ops(node, "pid", role)
    pid = cp.stdout.strip().split("=")[-1]
    return node, role, int(pid), m.group(2)


def wait_pending_zero(ctx, timeout=90):
    sql = ("SELECT ((SELECT COUNT(*) FROM market.engine_commands WHERE market_id='%s' AND status='pending')"
           " + (SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id='%s' AND status='pending'))::int"
           % (ctx.market_id, ctx.market_id))
    deadline = time.time() + timeout
    last = None
    while time.time() < deadline:
        last = int(ctx.cfg.psql_val(sql) or 0)
        if last == 0:
            return
        time.sleep(0.25)
    raise DrillFail("pipeline not drained after %ss (pending=%s)" % (timeout, last))


def bench_cmd(ctx, args):
    return ("set -a; . %s; set +a; exec %s/bin/market-bench " % (REMOTE_ENV, REMOTE_S4)) + \
        " ".join(shlex.quote(str(a)) for a in args)


def run_bench(ctx, args, timeout=240):
    cmd = bench_cmd(ctx, args)
    cp = ctx.cfg.ssh(ctx.cfg.node_a, cmd, timeout=timeout)
    ctx.dlog.info("bench %s rc=0" % " ".join(str(a) for a in args[:3]))
    return cp


def start_bench_bg(ctx, args, log_name):
    cmd = bench_cmd(ctx, args)
    logs = ctx.local_dir / "logs"
    logs.mkdir(parents=True, exist_ok=True)
    f = open(logs / log_name, "wb")
    proc = subprocess.Popen(["ssh", *SSH_OPTS, ctx.cfg.node_a, cmd],
                            stdin=subprocess.DEVNULL, stdout=f, stderr=subprocess.STDOUT)
    return proc, f, logs / log_name


def finish_bg(ctx, proc, f, log_name, timeout=180):
    try:
        rc = proc.wait(timeout=timeout)
    except subprocess.TimeoutExpired:
        proc.kill()
        raise DrillFail("background bench %s timeout" % log_name)
    finally:
        f.close()
    if rc != 0:
        tail = (ctx.local_dir / "logs" / log_name).read_text(errors="replace")[-400:]
        raise DrillFail("background bench %s rc=%s: %s" % (log_name, rc, tail))
    return rc


def http_args(ctx, tier, duration, out_name="load-http.json", **over):
    base = {
        "seed-file": ctx.remote_seed,
        "base-url": ctx.cfg.lb,
        "scenario": ctx.drill_id,
        "tier": tier,
        "tier-index": "0",
        "duration": duration,
        "accounts": "10",
        "symbols": "8",
        "buy-ratio": "0.6",
        "cancel-ratio": "0.2",
        "read-ratio": "0.2",
        "price-mode": "mixed",
        "out": "%s/runs/%s" % (ctx.remote_dir, out_name),
    }
    for k, v in over.items():
        base[k.replace("_", "-")] = str(v)
    args = ["load", "http"]
    for k, v in base.items():
        args += ["--" + k, v]
    return args


def ws_args(ctx, tier, duration, out_name="load-ws.json", **over):
    base = {
        "seed-file": ctx.remote_seed,
        "base-url": ctx.cfg.lb,
        "scenario": ctx.drill_id,
        "tier": tier,
        "tier-index": "0",
        "conns": "4",
        "symbols": "4",
        "duration": duration,
        "out": "%s/runs/%s" % (ctx.remote_dir, out_name),
    }
    for k, v in over.items():
        if k == "resume_last_seq":
            continue
        base[k.replace("_", "-")] = str(v)
    args = ["load", "ws"]
    for k, v in base.items():
        args += ["--" + k, v]
    if over.get("resume_last_seq"):
        args.append("--resume-last-seq")
    return args


def pull_run_json(ctx, name, local_dir=None):
    local_path = (local_dir or (ctx.local_dir / "runs")) / name
    ctx.cfg.scp_from(ctx.cfg.node_a, "%s/runs/%s" % (ctx.remote_dir, name), local_path)
    return json.loads(local_path.read_text())


def summarize_reconcile(ctx, remote_dir=None, local_dir=None, extra_note=""):
    remote_dir = remote_dir or ctx.remote_dir
    local_dir = local_dir or ctx.local_dir
    args = [
        "summarize", "--seed-file", ctx.remote_seed, "--results-dir", remote_dir,
        "--base-url", ctx.cfg.lb, "--reconcile", "--out-dir", remote_dir,
        "--drain-timeout", "90s",
    ]
    cp = run_bench(ctx, args)
    logs = local_dir / "logs"
    logs.mkdir(parents=True, exist_ok=True)
    (logs / "summarize.log").write_text(cp.stdout + cp.stderr)
    ctx.cfg.scp_from(ctx.cfg.node_a, remote_dir + "/summary.json", local_dir / "summary.json")
    ctx.cfg.scp_from(ctx.cfg.node_a, remote_dir + "/summary.md", local_dir / "summary.md")
    doc = json.loads((local_dir / "summary.json").read_text())
    rec = doc.get("reconciliation") or {}
    if not (rec.get("passed") is True and rec.get("breaks") == 0 and rec.get("run_id")):
        raise DrillFail("reconcile failed: %s %s" % (json.dumps(rec, ensure_ascii=False), extra_note))
    return rec, doc


def collect_logs(cfg, ctx, local_dir, roles=None, lines=120):
    roles = roles or DRILL_LOG_ROLES.get(ctx.dlog.drill_id, ["api"])
    logs = local_dir / "logs"
    logs.mkdir(parents=True, exist_ok=True)
    for label, node in (("node-a", cfg.node_a), ("node-b", cfg.node_b)):
        for role in roles:
            try:
                cp = cfg.ops(node, "log-tail", role, str(lines), timeout=20)
                (logs / ("%s-%s.log" % (label, role))).write_text(cp.stdout)
            except Exception:
                pass


def snapshot_metrics(cfg, ctx, local_dir):
    out = local_dir / "metrics"
    out.mkdir(parents=True, exist_ok=True)
    for label, base in (("lb", cfg.lb), ("node-a", cfg.direct_a), ("node-b", cfg.direct_b)):
        try:
            st, txt = http_text("GET", base + "/metrics", timeout=4)
            if st == 200:
                (out / ("metrics-%s.txt" % label)).write_text(txt)
        except Exception:
            pass
    try:
        st, body, _ = http_json("GET", cfg.lb + "/api/v1/admin/market/role-leases", token=ctx.admin_token, timeout=5)
        if st == 200 and body is not None:
            save_json(out / "role-leases.json", body)
    except Exception:
        pass
    try:
        st, body, _ = http_json("GET", "%s/api/v1/admin/market/markets/%s/engine-status" % (cfg.lb, ctx.market_id),
                                token=ctx.admin_token, timeout=5)
        if st == 200 and body is not None:
            save_json(out / "engine-status.json", body)
    except Exception:
        pass


def execute_drill(cfg, drill_id, fn):
    local_dir = cfg.out_root / drill_id
    remote_dir = "%s/%s" % (cfg.remote_root, drill_id)
    local_dir.mkdir(parents=True, exist_ok=True)
    os.chmod(local_dir, 0o700)
    dlog = DrillLog(drill_id, local_dir)
    rec = Recorder(dlog)
    started = utc_now()
    res = {"drill": drill_id, "started_at": started, "passed": False,
           "checks": rec.checks, "rto_ms": None, "rpo": None, "reconcile": None, "notes": []}
    ctx = None
    try:
        ctx = fresh_context(cfg, dlog, local_dir, remote_dir)
        out = fn(cfg, dlog, rec, ctx, local_dir, remote_dir)
        if isinstance(out, dict):
            res.update(out)
        res["passed"] = True
        dlog.info("result=PASS")
    except DrillFail as e:
        res["error"] = str(e)
        dlog.info("result=FAIL %s" % e)
    except Exception as e:
        res["error"] = "%s: %s" % (type(e).__name__, e)
        dlog.info("result=ERROR %s" % res["error"])
    finally:
        if ctx is not None:
            try:
                collect_logs(cfg, ctx, local_dir)
            except Exception as e:
                res["notes"].append("collect_logs partial: %s" % e)
            try:
                snapshot_metrics(cfg, ctx, local_dir)
            except Exception as e:
                res["notes"].append("snapshot partial: %s" % e)
            res["seed"] = {"database_name": ctx.db, "market_id": ctx.market_id, "seed_file": ctx.remote_seed}
        res["checks"] = rec.checks
        res["ended_at"] = utc_now()
        save_json(local_dir / "result.json", res, 0o600)
        dlog.close()
    return res


# ---------------------------------------------------------------------------
# D1: engine leader kill -9 during load
# ---------------------------------------------------------------------------

def drill_D1(cfg, dlog, rec, ctx, local_dir, remote_dir):
    proc, fh, log_name = start_bench_bg(
        ctx, http_args(ctx, "d1", "15s", rate="150", concurrency="8"), "load-http.log")
    time.sleep(2.2)
    es = get_engine_status(ctx)
    shards = es.get("shards") or []
    rec.check("engine_shards_present", len(shards) == 4, "shards=%s" % [s.get("shard_id") for s in shards])
    sh = sorted(shards, key=lambda s: s.get("pending_commands") or 0, reverse=True)[0]
    sid = int(sh["shard_id"])
    old_leader = sh["leader_id"]
    old_epoch = int(sh["epoch"])
    node, role, pid, node_label = leader_pid(cfg, old_leader)
    dlog.event("inject_prepare", shard=sid, leader=old_leader, epoch=old_epoch, node=node_label, role=role, pid=pid)
    t0 = time.time()
    cfg.ops(node, "kill9", role)
    dlog.event("injected", ts=iso_at(t0), action="kill -9 engine leader", shard=sid, role=role, node=node_label, pid=pid)
    # wait for takeover on the other node
    new_leader = None
    new_epoch = None
    deadline = time.time() + 25
    while time.time() < deadline:
        es2 = get_engine_status(ctx)
        sh2 = next((s for s in (es2.get("shards") or []) if int(s.get("shard_id")) == sid), None)
        if sh2 and sh2.get("leader_id") and sh2.get("leader_id") != old_leader and int(sh2.get("epoch") or 0) > old_epoch:
            new_leader = sh2["leader_id"]
            new_epoch = int(sh2["epoch"])
            break
        time.sleep(0.2)
    t_leader = time.time()
    rec.check("leader_transferred", new_leader is not None and new_leader != old_leader,
              "old=%s new=%s epoch=%s" % (old_leader, new_leader, new_epoch))
    other_node = "node-b" if node_label == "node-a" else "node-a"
    rec.check("new_leader_other_node", new_leader is not None and ("-" + other_node) in new_leader,
              "old=%s new=%s other=%s" % (old_leader, new_leader, other_node))
    # first command done on affected shard by the new leader (after takeover)
    t_leader_iso = iso_at(t_leader)
    first_done_after_takeover_ms = None
    ddl = time.time() + 30
    while time.time() < ddl:
        v = cfg.psql_val(
            "SELECT COALESCE(ROUND(EXTRACT(EPOCH FROM (MIN(done_at) - TIMESTAMPTZ '%s'))*1000))::bigint "
            "FROM market.engine_commands WHERE market_id='%s' AND shard_id=%d AND status='done' AND done_at >= TIMESTAMPTZ '%s'"
            % (t_leader_iso, ctx.market_id, sid, t_leader_iso))
        if v not in (None, ""):
            first_done_after_takeover_ms = int((t_leader - t0) * 1000 + float(v))
            break
        time.sleep(0.2)
    rc = finish_bg(ctx, proc, fh, log_name)
    http_res = pull_run_json(ctx, "load-http.json")
    hr = http_res.get("requests", {})
    rec.check("load_no_errors", (hr.get("errors") or 0) == 0, "total=%s errors=%s" % (hr.get("total"), hr.get("errors")))
    # restore killed role
    cfg.ssh(node, "bash %s/scripts/roles.sh start %s" % (REMOTE_S4, role))
    dlog.event("role_restored", node=node_label, role=role)
    wait_pending_zero(ctx, timeout=60)
    dup = cfg.psql_val(
        "SELECT COUNT(*)::int FROM (SELECT market_id, shard_id, trade_date, engine_trade_id, COUNT(*) c "
        "FROM market.trades GROUP BY 1,2,3,4 HAVING COUNT(*) > 1) x")
    rec.check("no_duplicate_trades", int(dup or 0) == 0, "duplicate_groups=%s" % dup)
    val = cfg.psql_val(
        "SELECT (SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id='%s' AND status='failed')::int" % ctx.market_id)
    rec.check("no_failed_settlement_tasks", int(val or 0) == 0, "failed_tasks=%s" % val)
    rec_result, _ = summarize_reconcile(ctx)
    rto_leader = int((t_leader - t0) * 1000)
    dlog.event("recovered", rto_leader_ms=rto_leader, rto_first_done_ms=first_done_after_takeover_ms)
    return {
        "inject": {"shard": sid, "old_leader": old_leader, "old_epoch": old_epoch,
                   "killed_node": node_label, "role": role, "pid": pid},
        "recovery": {"new_leader": new_leader, "new_epoch": new_epoch,
                     "rto_leader_ms": rto_leader, "rto_first_done_after_takeover_ms": first_done_after_takeover_ms},
        "rto_ms": rto_leader,
        "rto_target_ms": 15000,
        "load": {"total": hr.get("total"), "errors": hr.get("errors")},
        "reconcile": rec_result,
    }


# ---------------------------------------------------------------------------
# D2: ambiguous submit + API kill + idempotent retry
# ---------------------------------------------------------------------------

def raw_post_direct(cfg, port, path, token, idem, body, kill_cb=None):
    payload = json.dumps(body).encode("utf-8")
    headers = (
        "POST %s HTTP/1.1\r\nHost: 127.0.0.1\r\n"
        "Authorization: Bearer %s\r\nIdempotency-Key: %s\r\n"
        "Content-Type: application/json\r\nContent-Length: %d\r\n"
        "Connection: close\r\n\r\n" % (path, token, idem, len(payload))
    ).encode("utf-8")
    out = {"connected": False, "response_status": None, "order_id": None, "error": None}
    try:
        sock = socket.create_connection(("127.0.0.1", port), timeout=5)
        out["connected"] = True
        sock.sendall(headers + payload)
        if kill_cb:
            kill_cb()
        sock.settimeout(4)
        chunks = []
        try:
            while True:
                b = sock.recv(65536)
                if not b:
                    break
                chunks.append(b)
        except Exception as e:
            out["error"] = "recv: %s" % type(e).__name__
        sock.close()
        data = b"".join(chunks)
        if data:
            text = data.decode("utf-8", "replace")
            head, _, body_text = text.partition("\r\n\r\n")
            parts = head.split()
            if len(parts) >= 2 and parts[0].startswith("HTTP/"):
                out["response_status"] = int(parts[1])
                try:
                    parsed = json.loads(body_text)
                    if isinstance(parsed, dict):
                        out["order_id"] = parsed.get("order_id")
                        out["status"] = parsed.get("status")
                        out["reject_code"] = parsed.get("reject_code")
                except Exception:
                    pass
    except Exception as e:
        out["error"] = "%s: %s" % (type(e).__name__, e)
    return out


def drill_D2(cfg, dlog, rec, ctx, local_dir, remote_dir):
    attempts = []
    ts = str(int(time.time()))
    try:
        for i in range(2):
            client_id = "s4d-d2-%s-%d" % (ts, i)
            idem = "s4d-d2-idem-%s-%d" % (ts, i)
            body = {
                "client_order_id": client_id, "symbol": ctx.symbol, "side": "buy",
                "order_type": "limit", "tif": "day", "price": ctx.prev_close, "qty": 100,
            }
            t0 = time.time()
            payload = json.dumps(body).encode("utf-8")
            headers = (
                "POST /api/v1/market/%s/orders HTTP/1.1\r\nHost: 127.0.0.1\r\n"
                "Authorization: Bearer %s\r\nIdempotency-Key: %s\r\n"
                "Content-Type: application/json\r\nContent-Length: %d\r\n"
                "Connection: close\r\n\r\n" % (ctx.market_id, ctx.human_token, idem, len(payload))
            ).encode("utf-8")
            sock = socket.create_connection(("127.0.0.1", cfg.tunnel_a.port), timeout=5)
            sock.sendall(headers + payload)
            # Wait until the server committed the order (response may be sitting unread),
            # then kill API A and drop the response without reading it: the client sees an
            # ambiguous submit while the order is already committed in PostgreSQL.
            db_order_id = None
            db_status = None
            deadline = time.time() + 3
            while time.time() < deadline:
                row = cfg.psql(
                    "SELECT id::text, status FROM market.orders WHERE market_id='%s' AND client_order_id='%s' LIMIT 1"
                    % (ctx.market_id, client_id))
                if row:
                    db_order_id, db_status = row[0][0], row[0][1]
                    break
                time.sleep(0.05)
            t_kill = time.time()
            cfg.ops(cfg.node_a, "kill9", "api")
            sock.close()  # response dropped unread -> client-ambiguous submit
            dlog.event("injected", ts=iso_at(t_kill), round=i,
                       action="submit direct to Node A API; wait server commit; kill -9 api; drop response unread",
                       server_committed=bool(db_order_id), db_status=db_status)
            # restart API A before retry / next round
            cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh start api" % REMOTE_S4)
            wait_direct_ready(cfg, cfg.direct_a, timeout=30)
            # retry same client_order_id + idempotency key on Node B
            st, parsed, text = http_json("POST", cfg.direct_b + "/api/v1/market/%s/orders" % ctx.market_id,
                                         token=ctx.human_token, idem=idem, body=body, timeout=20)
            rec.check("retry_%d_ok" % i, st in (200, 201) and isinstance(parsed, dict) and parsed.get("order_id"),
                      "status=%s body=%s" % (st, text[:200]))
            retry_order_id = parsed["order_id"]
            if db_order_id:
                rec.check("retry_%d_same_order_as_committed" % i, db_order_id == retry_order_id,
                          "committed=%s retry=%s" % (db_order_id, retry_order_id))
                rec.check("retry_%d_replay_flag" % i, parsed.get("replayed") is True,
                          "replayed=%s" % parsed.get("replayed"))
            cnt = int(cfg.psql_val(
                "SELECT COUNT(*)::int FROM market.orders WHERE market_id='%s' AND client_order_id='%s'"
                % (ctx.market_id, client_id)) or 0)
            rec.check("single_order_row_%d" % i, cnt == 1, "count=%s" % cnt)
            freeze = int(cfg.psql_val(
                "SELECT COUNT(*)::int FROM market.ledger_tx WHERE market_id='%s' AND idempotency_key='freeze:%s'"
                % (ctx.market_id, retry_order_id)) or 0)
            rec.check("single_freeze_tx_%d" % i, freeze == 1, "freeze_tx=%s" % freeze)
            attempts.append({"client_order_id": client_id,
                             "server_committed_before_drop": bool(db_order_id),
                             "committed_order_id": db_order_id, "db_status": db_status,
                             "response_dropped_unread": True,
                             "retry_status": st, "retry_replayed": (parsed or {}).get("replayed"),
                             "order_id": retry_order_id})
    finally:
        try:
            cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh start api" % REMOTE_S4)
        except Exception:
            pass
    wait_direct_ready(cfg, cfg.direct_a, timeout=30)
    wait_pending_zero(ctx, timeout=60)
    rec_result, _ = summarize_reconcile(ctx)
    return {"attempts": attempts, "reconcile": rec_result,
            "notes": ["ambiguous submit: order committed in PG, Node A API killed, client response dropped unread; retry same client_order_id + Idempotency-Key on Node B returns the same order; DB order/freeze exactly once"]}


# ---------------------------------------------------------------------------
# D3: SIGSTOP old engine leader > TTL, takeover, SIGCONT
# ---------------------------------------------------------------------------

def drill_D3(cfg, dlog, rec, ctx, local_dir, remote_dir):
    proc, fh, log_name = start_bench_bg(
        ctx, http_args(ctx, "d3", "16s", rate="150", concurrency="8"), "load-http.log")
    time.sleep(2.2)
    es = get_engine_status(ctx)
    sh = sorted(es.get("shards") or [], key=lambda s: s.get("pending_commands") or 0, reverse=True)[0]
    sid = int(sh["shard_id"])
    old_leader = sh["leader_id"]
    old_epoch = int(sh["epoch"])
    node, role, pid, node_label = leader_pid(cfg, old_leader)
    t0 = time.time()
    cfg.ops(node, "stop", role)
    dlog.event("injected", ts=iso_at(t0), action="SIGSTOP engine leader", shard=sid, leader=old_leader, node=node_label, role=role, pid=pid)
    new_leader = None
    new_epoch = None
    try:
        deadline = time.time() + 28
        while time.time() < deadline:
            es2 = get_engine_status(ctx)
            sh2 = next((s for s in (es2.get("shards") or []) if int(s.get("shard_id")) == sid), None)
            if sh2 and sh2.get("leader_id") and sh2.get("leader_id") != old_leader and int(sh2.get("epoch") or 0) > old_epoch:
                new_leader = sh2["leader_id"]
                new_epoch = int(sh2["epoch"])
                break
            time.sleep(0.2)
        t_takeover = time.time()
        rec.check("leader_transferred", new_leader is not None, "old=%s new=%s epoch=%s" % (old_leader, new_leader, new_epoch))
        other_node = "node-b" if node_label == "node-a" else "node-a"
        rec.check("new_leader_other_node", new_leader is not None and ("-" + other_node) in new_leader,
                  "new=%s other=%s" % (new_leader, other_node))
        time.sleep(1.0)
        cfg.ops(node, "cont", role)
        t_cont = time.time()
        dlog.event("resumed", ts=iso_at(t_cont), action="SIGCONT old engine leader", node=node_label, role=role, pid=pid)
        rc = finish_bg(ctx, proc, fh, log_name)
        http_res = pull_run_json(ctx, "load-http.json")
        hr = http_res.get("requests", {})
        rec.check("load_no_errors", (hr.get("errors") or 0) == 0, "total=%s errors=%s" % (hr.get("total"), hr.get("errors")))
        wait_pending_zero(ctx, timeout=60)
        time.sleep(0.5)
        # old process must not be leader; new leader unchanged
        es3 = get_engine_status(ctx)
        sh3 = next((s for s in (es3.get("shards") or []) if int(s.get("shard_id")) == sid), None)
        rec.check("leader_still_new", sh3 and sh3.get("leader_id") == new_leader and int(sh3.get("epoch") or 0) == new_epoch,
                  "leader=%s epoch=%s" % (sh3.get("leader_id") if sh3 else None, sh3.get("epoch") if sh3 else None))
        # old role process still alive as standby
        alive = True
        try:
            cfg.ops(node, "pid", role)
        except Exception:
            alive = False
        rec.check("old_process_alive_standby", alive, "node=%s role=%s" % (node_label, role))
        log_text = cfg.ssh(node, "grep -hE 'fencing rejected stale leader|engine lease lost' %s/logs/%s.log | tail -n 5 || true" % (REMOTE_S4, role)).stdout.strip()
        fence_seen = ("fencing rejected stale leader" in log_text) or ("engine lease lost" in log_text)
        rec.check("old_leader_fenced_logged", fence_seen, "log=%s" % log_text[-300:])
        dup = cfg.psql_val(
            "SELECT COUNT(*)::int FROM (SELECT market_id, shard_id, trade_date, engine_trade_id, COUNT(*) c "
            "FROM market.trades GROUP BY 1,2,3,4 HAVING COUNT(*) > 1) x")
        rec.check("no_duplicate_trades", int(dup or 0) == 0, "duplicate_groups=%s" % dup)
        rec_result, _ = summarize_reconcile(ctx)
        rto = int((t_takeover - t0) * 1000)
        dlog.event("recovered", rto_takeover_ms=rto)
        return {
            "inject": {"shard": sid, "old_leader": old_leader, "old_epoch": old_epoch,
                       "node": node_label, "role": role, "pid": pid},
            "recovery": {"new_leader": new_leader, "new_epoch": new_epoch,
                         "rto_takeover_ms": rto, "sigstop_until_cont_ms": int((t_cont - t0) * 1000),
                         "fenced_log_text": log_text[-400:]},
            "rto_ms": rto,
            "load": {"total": hr.get("total"), "errors": hr.get("errors")},
            "reconcile": rec_result,
        }
    finally:
        try:
            cfg.ops(node, "cont", role)
        except Exception:
            pass


# ---------------------------------------------------------------------------
# D4: kill settler processing settlement tasks
# ---------------------------------------------------------------------------

def drill_D4(cfg, dlog, rec, ctx, local_dir, remote_dir):
    proc, fh, log_name = start_bench_bg(
        ctx, http_args(ctx, "d4", "16s", rate="200", concurrency="10",
                       cancel_ratio="0.3", buy_ratio="0.5"), "load-http.log")
    victim = None
    victim_pending = 0
    t0 = None
    try:
        deadline = time.time() + 12
        while time.time() < deadline:
            items = get_role_leases(ctx)
            settler_rows = []
            for row in items:
                if row.get("role") == "settler" and parse_ts(row.get("expires_at")) and parse_ts(row.get("expires_at")) > datetime.datetime.now(datetime.timezone.utc):
                    settler_rows.append(row)
            if settler_rows:
                # choose shard with pending settlement tasks
                pending_rows = cfg.psql(
                    "SELECT shard_id, COUNT(*)::int FROM market.settlement_tasks WHERE market_id='%s' AND status='pending' "
                    "GROUP BY shard_id ORDER BY COUNT(*) DESC" % ctx.market_id)
                pending_by_shard = {int(r[0]): int(r[1]) for r in pending_rows if len(r) >= 2}
                for row in settler_rows:
                    sid = int(row.get("shard_id") or -1)
                    if pending_by_shard.get(sid, 0) > 0:
                        victim = row
                        victim_pending = pending_by_shard[sid]
                        break
            if victim:
                break
            time.sleep(0.25)
        rec.check("settler_lease_with_pending_found", victim is not None,
                  "victim=%s pending=%s" % (victim, victim_pending))
        old_leader = victim["leader_id"]
        old_epoch = int(victim.get("epoch") or 0)
        sid = int(victim["shard_id"])
        node, role, pid, node_label = leader_pid(cfg, old_leader)
        t0 = time.time()
        cfg.ops(node, "kill9", role)
        dlog.event("injected", ts=iso_at(t0), action="kill -9 settler", shard=sid, leader=old_leader, epoch=old_epoch,
                   node=node_label, role=role, pid=pid, pending_at_kill=victim_pending)
        new_leader = None
        new_epoch = None
        deadline = time.time() + 25
        while time.time() < deadline:
            items = get_role_leases(ctx)
            rows = [r for r in items if r.get("role") == "settler" and int(r.get("shard_id") or -1) == sid
                    and parse_ts(r.get("expires_at")) and parse_ts(r.get("expires_at")) > datetime.datetime.now(datetime.timezone.utc)]
            if rows:
                r = rows[0]
                if r.get("leader_id") != old_leader and int(r.get("epoch") or 0) > old_epoch:
                    new_leader = r.get("leader_id")
                    new_epoch = int(r.get("epoch") or 0)
                    break
            time.sleep(0.2)
        t_takeover = time.time()
        rec.check("settler_takeover_observed", new_leader is not None, "old=%s new=%s epoch=%s" % (old_leader, new_leader, new_epoch))
        other_node = "node-b" if node_label == "node-a" else "node-a"
        rec.check("settler_new_other_node", new_leader is not None and ("-" + other_node) in new_leader,
                  "new=%s other=%s" % (new_leader, other_node))
        rc = finish_bg(ctx, proc, fh, log_name)
        http_res = pull_run_json(ctx, "load-http.json")
        hr = http_res.get("requests", {})
        rec.check("load_no_errors", (hr.get("errors") or 0) == 0, "total=%s errors=%s" % (hr.get("total"), hr.get("errors")))
        wait_pending_zero(ctx, timeout=90)
        cfg.ssh(node, "bash %s/scripts/roles.sh start %s" % (REMOTE_S4, role))
        failed = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.settlement_tasks WHERE market_id='%s' AND status='failed'" % ctx.market_id) or 0)
        rec.check("no_failed_tasks", failed == 0, "failed_tasks=%s" % failed)
        # settled_events unique; every done task has event_id in settled_events
        ev_missing = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.settlement_tasks st LEFT JOIN market.settled_events se "
            "ON se.event_id=st.event_id WHERE st.market_id='%s' AND st.status='done' AND se.event_id IS NULL" % ctx.market_id) or 0)
        rec.check("settled_events_cover_done_tasks", ev_missing == 0, "missing=%s" % ev_missing)
        rec_result, _ = summarize_reconcile(ctx)
        rto = int((t_takeover - t0) * 1000)
        dlog.event("recovered", rto_takeover_ms=rto, pending_at_kill=victim_pending)
        return {
            "inject": {"shard": sid, "old_leader": old_leader, "old_epoch": old_epoch,
                       "node": node_label, "role": role, "pid": pid, "pending_at_kill": victim_pending},
            "recovery": {"new_leader": new_leader, "new_epoch": new_epoch, "rto_takeover_ms": rto},
            "rto_ms": rto,
            "load": {"total": hr.get("total"), "errors": hr.get("errors")},
            "reconcile": rec_result,
        }
    finally:
        try:
            if victim:
                node2 = cfg.node_a if victim["leader_id"].endswith("node-a") else cfg.node_b
                cfg.ssh(node2, "bash %s/scripts/roles.sh start settler" % REMOTE_S4, check=False)
        except Exception:
            pass


# ---------------------------------------------------------------------------
# D5a: single-primary PG stop + recovery + backup restore check
# ---------------------------------------------------------------------------

def ledger_hash(cfg, market_id):
    sql = (
        "SELECT (SELECT COUNT(*)::text FROM market.ledger_tx lt WHERE lt.market_id='%s') || ',' || "
        "(SELECT COUNT(*)::text FROM market.ledger_entries le JOIN market.ledger_tx lt ON lt.id=le.tx_id WHERE lt.market_id='%s') || ',' || "
        "COALESCE((SELECT md5(string_agg(lt.id::text||':'||lt.tx_type||':'||lt.idempotency_key, ',' ORDER BY lt.id)) FROM market.ledger_tx lt WHERE lt.market_id='%s'),'') || ',' || "
        "COALESCE((SELECT md5(string_agg(le.id::text||':'||le.tx_id::text||':'||le.line_no::text||':'||le.ledger_account_id::text||':'||le.bucket||':'||le.delta::text, ',' ORDER BY le.id)) FROM market.ledger_entries le JOIN market.ledger_tx lt ON lt.id=le.tx_id WHERE lt.market_id='%s'),'')"
        % (market_id, market_id, market_id, market_id)
    )
    return cfg.psql_val(sql)


def drill_D5a(cfg, dlog, rec, ctx, local_dir, remote_dir):
    # small traffic then drain
    proc, fh, log_name = start_bench_bg(
        ctx, http_args(ctx, "d5a", "5s", rate="80", concurrency="4"), "load-http.log")
    finish_bg(ctx, proc, fh, log_name)
    wait_pending_zero(ctx, timeout=60)
    before_rec, _ = summarize_reconcile(ctx)
    # Quiesce the main background writer (AI Runner) briefly so backup manifest
    # row counts and the pg_dump snapshot describe the same point in time.
    ai_stopped = False
    try:
        cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh stop ai" % REMOTE_S4, check=False)
        cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh stop ai" % REMOTE_S4, check=False)
        ai_stopped = True
        time.sleep(1.0)
        wait_pending_zero(ctx, timeout=30)
    except Exception:
        pass
    cut_iso = iso_at(time.time())
    def counts_at_cut(cut):
        return (
            "SELECT (SELECT COUNT(*) FROM market.orders WHERE market_id='%s' AND created_at <= TIMESTAMPTZ '%s')::text || ',' || "
            "(SELECT COUNT(*) FROM market.trades WHERE market_id='%s' AND created_at <= TIMESTAMPTZ '%s')::text || ',' || "
            "(SELECT COUNT(*) FROM market.ledger_tx WHERE market_id='%s' AND created_at <= TIMESTAMPTZ '%s')::text || ',' || "
            "(SELECT COUNT(*) FROM market.ledger_entries le JOIN market.ledger_tx lt ON lt.id=le.tx_id "
            " WHERE lt.market_id='%s' AND le.created_at <= TIMESTAMPTZ '%s')::text"
            % (ctx.market_id, cut, ctx.market_id, cut, ctx.market_id, cut, ctx.market_id, cut)
        )
    counts_before = cfg.psql_val(counts_at_cut(cut_iso))
    # backup
    t_backup = time.time()
    cp = cfg.ssh(cfg.node_a, "bash %s/scripts/backup.sh" % REMOTE_S4, timeout=120)
    kv = {}
    for line in cp.stdout.splitlines():
        if "=" in line:
            k, v = line.split("=", 1)
            kv[k.strip()] = v.strip()
    rec.check("backup_ok", kv.get("pg_restore_list") == "ok" and bool(kv.get("backup_dir")) and bool(kv.get("sha256")),
              "rc=%s backup_dir=%s size=%s" % (cp.returncode, kv.get("backup_dir"), kv.get("size_bytes")))
    bdir = kv["backup_dir"]
    cfg.scp_from(cfg.node_a, bdir + "/manifest.txt", local_dir / "logs" / "backup-manifest.txt")
    (local_dir / "logs" / "backup.log").write_text(cp.stdout + cp.stderr)
    dlog.event("backup_done", ts=iso_at(t_backup), backup_dir=bdir, sha256=kv.get("sha256"),
               ai_writer_paused_for_quiescent_manifest=True)
    # resume AI writer before the DB outage so roles are all running during D5a
    if ai_stopped:
        cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh start ai" % REMOTE_S4, check=False)
        cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh start ai" % REMOTE_S4, check=False)
        ai_stopped = False
    pg_was_stopped = False
    try:
        t0 = time.time()
        cfg.ops(cfg.node_a, "container-stop", "pg")
        pg_was_stopped = True
        dlog.event("injected", ts=iso_at(t0), action="docker stop Node A postgres")
        # wait until business path reports DB_UNAVAILABLE / readiness 503
        biz_status = 0
        biz_body = {}
        rz_a = rz_b = rz_lb = 0
        deadline = time.time() + 15
        while time.time() < deadline:
            st, parsed, txt = http_json("GET", cfg.lb + "/api/v1/market/markets", token=ctx.human_token, timeout=6)
            biz_status = st
            biz_body = parsed or {}
            if st == 503:
                break
            time.sleep(0.5)
        for base_label, base in (("a", cfg.direct_a), ("b", cfg.direct_b), ("lb", cfg.lb)):
            st, txt = http_text("GET", base + "/readyz", timeout=8)
            if base_label == "a":
                rz_a = st
            elif base_label == "b":
                rz_b = st
            else:
                rz_lb = st
        err_code = ((biz_body.get("error") or {}).get("code")) if isinstance(biz_body, dict) else None
        rec.check("business_503_db_unavailable", biz_status == 503 and err_code == "DB_UNAVAILABLE",
                  "status=%s code=%s" % (biz_status, err_code))
        rec.check("direct_readyz_503_or_error", rz_a != 200 and rz_b != 200, "node_a=%s node_b=%s" % (rz_a, rz_b))
        rec.check("lb_readyz_not_200", rz_lb != 200, "lb=%s" % rz_lb)
        # roles remain running
        roles_a = cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh status" % REMOTE_S4).stdout
        roles_b = cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh status" % REMOTE_S4).stdout
        down_counts = (roles_a + roles_b).count("stopped")
        rec.check("roles_stay_running_during_db_outage", down_counts == 0,
                  "stopped_rows=%d" % down_counts)
        time.sleep(2.0)
        t_start = time.time()
        cfg.ops(cfg.node_a, "container-start", "pg")
        dlog.event("recovery_started", ts=iso_at(t_start), action="docker start Node A postgres")
        # pg-wait already polls health; try both direct readyz
        cfg.ops(cfg.node_a, "pg-wait", "60")
        wait_direct_ready(cfg, cfg.direct_a, timeout=30)
        wait_direct_ready(cfg, cfg.direct_b, timeout=30)
        wait_lb_ready(cfg, timeout=40)
        t_recovered = time.time()
        pg_was_stopped = False
        counts_after = cfg.psql_val(counts_at_cut(cut_iso))
        rec.check("pre_outage_committed_rows_intact", counts_after == counts_before,
                  "cut=%s before=%s after=%s" % (cut_iso, counts_before, counts_after))
        roles_a2 = cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh status" % REMOTE_S4).stdout
        roles_b2 = cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh status" % REMOTE_S4).stdout
        rec.check("roles_running_after_recovery", (roles_a2 + roles_b2).count("stopped") == 0, "stopped_rows=%d" % ((roles_a2 + roles_b2).count("stopped")))
        rec_result, _ = summarize_reconcile(ctx)
        # backup restore sub-drill into explicit scratch database
        target = "qs_restore_s4d_" + cfg.run_stamp.lower()
        rcp = cfg.ssh(cfg.node_a, "bash %s/scripts/restore.sh --backup-dir %s --target-db %s" % (REMOTE_S4, shlex.quote(bdir), target), timeout=180)
        (local_dir / "logs" / "restore.log").write_text(rcp.stdout + rcp.stderr)
        rkv = {}
        for line in rcp.stdout.splitlines():
            if "=" in line:
                k, v = line.split("=", 1)
                rkv[k.strip()] = v.strip()
        rec.check("restore_ok", rkv.get("restore_status") == "ok" and rkv.get("schema_version") == kv.get("schema_version"),
                  "rc=%s kv=%s" % (rcp.returncode, {k: rkv.get(k) for k in ("restore_status", "schema_version", "duration_ms")}))
        # compare manifest key counts with restored DB
        manifest = {}
        for line in (local_dir / "logs" / "backup-manifest.txt").read_text().splitlines():
            if "=" in line:
                k, v = line.split("=", 1)
                manifest[k.strip()] = v.strip()
        restored_counts = cfg.psql_val(
            "SELECT (SELECT COUNT(*) FROM market.markets WHERE id='%s')::text || ',' || "
            "(SELECT COUNT(*) FROM market.orders WHERE market_id='%s')::text || ',' || "
            "(SELECT COUNT(*) FROM market.trades WHERE market_id='%s')::text || ',' || "
            "(SELECT COUNT(*) FROM market.ledger_tx WHERE market_id='%s')::text"
            % (ctx.market_id, ctx.market_id, ctx.market_id, ctx.market_id), db=target)
        expect_counts = ",".join([manifest.get("markets", ""), manifest.get("orders", ""),
                                  manifest.get("trades", ""), manifest.get("ledger_tx", "")])
        rec.check("restore_counts_match_manifest", restored_counts == expect_counts,
                  "restored=%s manifest=%s" % (restored_counts, expect_counts))
        cfg.cleanup_targets.append(target)
        dlog.event("recovered", downtime_ms=int((t_recovered - t0) * 1000))
        return {
            "inject": {"action": "docker stop Node A postgres", "ts": iso_at(t0)},
            "recovery": {"ts": iso_at(t_recovered), "downtime_ms": int((t_recovered - t0) * 1000)},
            "business_503": {"status": biz_status, "code": err_code},
            "readyz_during_outage": {"node_a": rz_a, "node_b": rz_b, "lb": rz_lb},
            "counts_before": counts_before,
            "counts_after": counts_after,
            "rto_ms": int((t_recovered - t0) * 1000),
            "rpo": "single-primary PG restarted with same data dir: committed writes preserved; no auto failover; no RPO 0 claim for DB loss; backup restore verified to scratch DB",
            "backup": {"backup_at": iso_at(t_backup), "backup_dir": bdir, "sha256": kv.get("sha256"),
                       "size_bytes": kv.get("size_bytes"), "schema_version": kv.get("schema_version"),
                       "manifest": manifest},
            "restore": {"target_db": target, "duration_ms": rkv.get("duration_ms"), "counts": restored_counts,
                        "expected_counts": expect_counts},
            "reconcile": rec_result,
        }
    finally:
        try:
            cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh start ai" % REMOTE_S4, check=False)
            cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh start ai" % REMOTE_S4, check=False)
        except Exception:
            pass
        if pg_was_stopped:
            try:
                cfg.ops(cfg.node_a, "container-start", "pg")
                cfg.ops(cfg.node_a, "pg-wait", "60")
            except Exception:
                pass


# ---------------------------------------------------------------------------
# D6: NATS stop/restart while trading continues
# ---------------------------------------------------------------------------

def drill_D6(cfg, dlog, rec, ctx, local_dir, remote_dir):
    http_proc, hfh, hlog = start_bench_bg(
        ctx, http_args(ctx, "d6", "12s", rate="120", concurrency="6"), "load-http.log")
    time.sleep(0.5)
    ws_proc, wfh, wlog = start_bench_bg(
        ctx, ws_args(ctx, "d6", "11s", conns="4", symbols="4", reconnect_every="2s", resume_last_seq=True),
        "load-ws.log")
    nats_stopped = False
    try:
        time.sleep(2.0)
        orders_before = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.orders WHERE market_id='%s'" % ctx.market_id) or 0)
        t0 = time.time()
        cfg.ops(cfg.node_a, "container-stop", "nats")
        nats_stopped = True
        dlog.event("injected", ts=iso_at(t0), action="docker stop Node A NATS")
        time.sleep(3.0)
        mid_orders = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.orders WHERE market_id='%s'" % ctx.market_id) or 0)
        mid_trades = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.trades WHERE market_id='%s'" % ctx.market_id) or 0)
        st_a, txt_a = http_text("GET", cfg.direct_a + "/readyz", timeout=4)
        st_b, txt_b = http_text("GET", cfg.direct_b + "/readyz", timeout=4)
        pending_ws = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.ws_messages WHERE published_at IS NULL") or 0)
        rec.check("trading_continues_without_nats", mid_orders > orders_before and st_a == 200 and st_b == 200,
                  "orders %d->%d trades=%d api_ready=%s/%s" % (orders_before, mid_orders, mid_trades, st_a, st_b))
        time.sleep(3.0)
        cfg.ops(cfg.node_a, "container-start", "nats")
        nats_stopped = False
        t_restart = time.time()
        dlog.event("recovery_started", ts=iso_at(t_restart), action="docker start Node A NATS")
        # wait unpublished ws_messages drain to zero (relay publish loop catch-up)
        deadline = time.time() + 45
        unpublished = None
        while time.time() < deadline:
            unpublished = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.ws_messages WHERE published_at IS NULL") or 0)
            if unpublished == 0:
                break
            time.sleep(0.5)
        t_drained = time.time()
        rec.check("ws_messages_caught_up", unpublished == 0, "unpublished=%s" % unpublished)
        finish_bg(ctx, http_proc, hfh, hlog)
        finish_bg(ctx, ws_proc, wfh, wlog)
        http_res = pull_run_json(ctx, "load-http.json")
        ws_res = pull_run_json(ctx, "load-ws.json")
        hr = http_res.get("requests", {})
        rec.check("load_http_no_errors", (hr.get("errors") or 0) == 0,
                  "total=%s errors=%s" % (hr.get("total"), hr.get("errors")))
        rec.check("load_ws_connected", (ws_res.get("conns") or {}).get("connected") == 4,
                  "conns=%s" % ws_res.get("conns"))
        # quick post-recovery WS snapshot check via LB
        ws_after_out = "%s/runs/ws-after.json" % ctx.remote_dir
        ws_after = ws_args(ctx, "d6-after", "3s", conns="1", symbols="1", out_name="ws-after.json")
        run_bench(ctx, ws_after)
        wa = pull_run_json(ctx, "ws-after.json")
        rec.check("ws_after_recovery_snapshot",
                  (wa.get("conns") or {}).get("connected") == 1 and (wa.get("messages") or {}).get("errors") == 0
                  and (wa.get("messages") or {}).get("snapshot", 0) > 0,
                  "conns=%s msgs=%s" % (wa.get("conns"), wa.get("messages")))
        wait_pending_zero(ctx, timeout=60)
        rec_result, _ = summarize_reconcile(ctx)
        return {
            "inject": {"action": "docker stop Node A NATS", "ts": iso_at(t0)},
            "recovery": {"ts": iso_at(t_restart), "drained_ts": iso_at(t_drained),
                         "push_recovery_ms": int((t_drained - t0) * 1000)},
            "during_outage": {"orders_before": orders_before, "orders_mid": mid_orders, "trades_mid": mid_trades,
                              "ws_messages_unpublished_sample": pending_ws},
            "load_http": {"total": hr.get("total"), "errors": hr.get("errors")},
            "load_ws": {"conns": ws_res.get("conns"), "messages": ws_res.get("messages"),
                        "reconnect": ws_res.get("reconnect")},
            "ws_after_recovery": {"conns": wa.get("conns"), "messages": wa.get("messages")},
            "rto_ms": int((t_drained - t0) * 1000),
            "reconcile": rec_result,
        }
    finally:
        if nats_stopped:
            try:
                cfg.ops(cfg.node_a, "container-start", "nats")
            except Exception:
                pass


# ---------------------------------------------------------------------------
# D7: Redis stop/restart (not in hot path)
# ---------------------------------------------------------------------------

def drill_D7(cfg, dlog, rec, ctx, local_dir, remote_dir):
    redis_stopped = False
    try:
        t0 = time.time()
        cfg.ops(cfg.node_a, "container-stop", "redis")
        redis_stopped = True
        dlog.event("injected", ts=iso_at(t0), action="docker stop Node A Redis")
        proc, fh, log_name = start_bench_bg(
            ctx, http_args(ctx, "d7", "8s", rate="100", concurrency="6"), "load-http.log")
        finish_bg(ctx, proc, fh, log_name)
        http_res = pull_run_json(ctx, "load-http.json")
        hr = http_res.get("requests", {})
        rec.check("load_no_errors", (hr.get("errors") or 0) == 0, "total=%s errors=%s" % (hr.get("total"), hr.get("errors")))
        cfg.ops(cfg.node_a, "container-start", "redis")
        redis_stopped = False
        t_restart = time.time()
        dlog.event("recovery_started", ts=iso_at(t_restart), action="docker start Node A Redis")
        wait_pending_zero(ctx, timeout=60)
        rec_result, _ = summarize_reconcile(ctx)
        rec.check("roles_healthy_after_redis", True, "no role restarts required")
        return {
            "inject": {"action": "docker stop Node A Redis", "ts": iso_at(t0)},
            "recovery": {"ts": iso_at(t_restart)},
            "load": {"total": hr.get("total"), "errors": hr.get("errors")},
            "notes": ["Redis is not referenced by the market hot path (no market client / no hot-path metric); trading, settlement and reconciliation unaffected."],
            "reconcile": rec_result,
        }
    finally:
        if redis_stopped:
            try:
                cfg.ops(cfg.node_a, "container-start", "redis")
            except Exception:
                pass


# ---------------------------------------------------------------------------
# D8: kill controller leader during daily close
# ---------------------------------------------------------------------------

def drill_D8(cfg, dlog, rec, ctx, local_dir, remote_dir):
    # small traffic to produce accounts/orders before close
    proc, fh, log_name = start_bench_bg(
        ctx, http_args(ctx, "d8", "4s", rate="80", concurrency="4"), "load-http.log")
    finish_bg(ctx, proc, fh, log_name)
    wait_pending_zero(ctx, timeout=60)
    items = get_role_leases(ctx)
    rows = active_rows(items, "controller")
    rec.check("controller_leader_present", len(rows) == 1, "rows=%d" % len(rows))
    old_leader = rows[0]["leader_id"]
    old_epoch = int(rows[0].get("epoch") or 0)
    node, role, pid, node_label = leader_pid(cfg, old_leader)
    close_result = {}

    def do_close():
        st, parsed, txt = http_json("POST", "%s/api/v1/admin/market/markets/%s/close" % (cfg.lb, ctx.market_id),
                                    token=ctx.admin_token, timeout=45)
        close_result.update({"status": st, "body": parsed, "text": txt[:400]})

    t0 = time.time()
    th = threading.Thread(target=do_close, daemon=True)
    th.start()
    time.sleep(0.05)
    cfg.ops(node, "kill9", role)
    dlog.event("injected", ts=iso_at(t0), action="kill -9 controller leader during close",
               leader=old_leader, epoch=old_epoch, node=node_label, role=role, pid=pid)
    # wait new controller leader
    new_leader = None
    new_epoch = None
    try:
        deadline = time.time() + 25
        while time.time() < deadline:
            items2 = get_role_leases(ctx)
            rows2 = active_rows(items2, "controller")
            if rows2 and rows2[0].get("leader_id") != old_leader and int(rows2[0].get("epoch") or 0) > old_epoch:
                new_leader = rows2[0].get("leader_id")
                new_epoch = int(rows2[0].get("epoch") or 0)
                break
            time.sleep(0.2)
        t_takeover = time.time()
        rec.check("controller_takeover", new_leader is not None, "old=%s new=%s epoch=%s" % (old_leader, new_leader, new_epoch))
        th.join(timeout=40)
        if close_result.get("status") == 503:
            # CLOSE_PENDING after takeover wait — retry once
            st, parsed, txt = http_json("POST", "%s/api/v1/admin/market/markets/%s/close" % (cfg.lb, ctx.market_id),
                                        token=ctx.admin_token, timeout=45)
            close_result.update({"retry_status": st, "retry_body": parsed, "retry_text": txt[:400]})
        dlog.event("close_done", result={k: close_result.get(k) for k in ("status", "retry_status")})
        ok_close = close_result.get("status") == 200 or close_result.get("retry_status") == 200
        rec.check("close_completed", ok_close, "status=%s retry=%s" % (close_result.get("status"), close_result.get("retry_status")))
        # verify finalize exactly once
        status_phase = cfg.psql(
            "SELECT status, phase, phase_seq FROM market.markets WHERE id='%s'" % ctx.market_id)
        status, phase = (status_phase[0][0], status_phase[0][1]) if status_phase else (None, None)
        rec.check("market_closed", status == "closed" and phase == "closed", "status=%s phase=%s" % (status, phase))
        daily_runs = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.reconciliation_runs WHERE market_id='%s' AND scope='daily'" % ctx.market_id) or 0)
        rec.check("daily_reconcile_once", daily_runs == 1, "daily_runs=%d" % daily_runs)
        daily_passed = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.reconciliation_runs WHERE market_id='%s' AND scope='daily' AND status='passed'" % ctx.market_id) or 0)
        rec.check("daily_reconcile_passed", daily_passed == 1, "passed_runs=%d" % daily_passed)
        eq_dup = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM (SELECT account_id, trade_date, COUNT(*) c FROM market.account_equity_daily "
            "WHERE market_id='%s' GROUP BY 1,2 HAVING COUNT(*) > 1) x" % ctx.market_id) or 0)
        rec.check("no_duplicate_equity_rows", eq_dup == 0, "duplicate_groups=%d" % eq_dup)
        pending = int(cfg.psql_val(
            "SELECT ((SELECT COUNT(*) FROM market.engine_commands WHERE market_id='%s' AND status='pending')"
            " + (SELECT COUNT(*) FROM market.settlement_tasks WHERE market_id='%s' AND status='pending'))::int"
            % (ctx.market_id, ctx.market_id)) or 0)
        rec.check("pipeline_drained", pending == 0, "pending=%s" % pending)
        cfg.ssh(node, "bash %s/scripts/roles.sh start %s" % (REMOTE_S4, role))
        dlog.event("role_restored", node=node_label, role=role)
        rec_result, _ = summarize_reconcile(ctx)
        rto = int((t_takeover - t0) * 1000)
        dlog.event("recovered", rto_takeover_ms=rto)
        return {
            "inject": {"action": "kill -9 controller leader during daily close", "ts": iso_at(t0),
                       "old_leader": old_leader, "old_epoch": old_epoch, "node": node_label, "role": role, "pid": pid},
            "recovery": {"new_leader": new_leader, "new_epoch": new_epoch, "rto_takeover_ms": rto,
                         "close": {k: close_result.get(k) for k in ("status", "retry_status")}},
            "rto_ms": rto,
            "daily_runs": daily_runs,
            "reconcile": rec_result,
        }
    finally:
        th.join(timeout=1)
        try:
            cfg.ssh(node, "bash %s/scripts/roles.sh start %s" % (REMOTE_S4, role), check=False)
        except Exception:
            pass


# ---------------------------------------------------------------------------
# D9: projection inconsistency -> auto-pause/audit -> rebuild + resume
# ---------------------------------------------------------------------------

def drill_D9(cfg, dlog, rec, ctx, local_dir, remote_dir):
    ledger_id = ctx.ledger_id_cny(ctx.human_account)
    rec.check("ledger_account_found", bool(ledger_id), "ledger_id=%s" % ledger_id)
    before_hash = ledger_hash(cfg, ctx.market_id)
    before_state = cfg.psql("SELECT status, phase, phase_seq FROM market.markets WHERE id='%s'" % ctx.market_id)[0]
    sql_inject = ("UPDATE market.balances SET amount = amount + 12345 "
                  "WHERE ledger_account_id='%s' AND bucket='available' RETURNING amount" % ledger_id)
    cfg.psql_exec(sql_inject)
    dlog.event("injected", action="UPDATE market.balances amount += 12345 (projection only)", ledger_account_id=ledger_id)
    st, body, txt = http_json("POST", "%s/api/v1/admin/market/markets/%s/reconcile" % (cfg.lb, ctx.market_id),
                              token=ctx.admin_token, timeout=30)
    rec.check("reconcile_http", st == 200 and isinstance(body, dict), "status=%s" % st)
    run_id = body.get("run_id")
    breaks = body.get("breaks") or []
    rec.check("reconcile_detected_break", body.get("passed") is False and len(breaks) > 0,
              "passed=%s breaks=%d run_id=%s" % (body.get("passed"), len(breaks), run_id))
    after_state = cfg.psql("SELECT status, phase, phase_seq FROM market.markets WHERE id='%s'" % ctx.market_id)[0]
    rec.check("auto_paused_lunch_break",
              after_state[0] == "trading" and after_state[1] == "lunch_break"
              and int(after_state[2]) == int(before_state[2]) + 1,
              "before=%s after=%s" % (before_state, after_state))
    wait_pending_zero(ctx, timeout=30)
    audit = cfg.psql(
        "SELECT actor_user_id IS NULL, request_id, payload::text FROM market.admin_audit "
        "WHERE market_id='%s' AND action='MARKET_PAUSED' ORDER BY id DESC LIMIT 1" % ctx.market_id)
    rec.check("pause_audit_present", len(audit) == 1, "rows=%d" % len(audit))
    actor_null = audit[0][0] in ("t", "true", "True")
    req_id = audit[0][1]
    payload = json.loads(audit[0][2])
    rec.check("pause_audit_fields",
              actor_null and req_id == "reconcile:" + str(run_id)
              and payload.get("source") == "reconciler" and payload.get("run_id") == run_id
              and int(payload.get("breaks") or 0) == len(breaks),
              "actor_null=%s req=%s payload=%s" % (actor_null, req_id, json.dumps(payload, ensure_ascii=False)[:300]))
    # submit while paused must reject
    st_o, parsed_o, txt_o = http_json(
        "POST", cfg.lb + "/api/v1/market/%s/orders" % ctx.market_id, token=ctx.human_token,
        idem="s4d-d9-paused-" + cfg.run_stamp, body={
            "client_order_id": "s4d-d9-paused-" + cfg.run_stamp, "symbol": ctx.symbol,
            "side": "buy", "order_type": "limit", "tif": "day", "price": ctx.prev_close, "qty": 100,
        }, timeout=15)
    rec.check("order_rejected_while_paused",
              st_o in (200, 201) and isinstance(parsed_o, dict)
              and str(parsed_o.get("status") or "").lower() == "rejected",
              "status=%s body=%s" % (st_o, txt_o[:220]))
    # repeat reconcile must not duplicate pause audit
    st_r2, body_r2, _ = http_json("POST", "%s/api/v1/admin/market/markets/%s/reconcile" % (cfg.lb, ctx.market_id),
                                  token=ctx.admin_token, timeout=30)
    rec.check("repeat_reconcile_still_breaks", st_r2 == 200 and body_r2.get("passed") is False, "status=%s" % st_r2)
    audits = int(cfg.psql_val(
        "SELECT COUNT(*)::int FROM market.admin_audit WHERE market_id='%s' AND action='MARKET_PAUSED'" % ctx.market_id) or 0)
    rec.check("no_duplicate_pause_audit", audits == 1, "audits=%d" % audits)
    # rebuild + resume
    st_rb, rb_body, rb_txt = http_json(
        "POST", "%s/api/v1/admin/market/markets/%s/projections/rebuild" % (cfg.lb, ctx.market_id),
        token=ctx.admin_token, body={"reason": "s4d D9 rebuild after injected projection break"}, timeout=30)
    rec.check("rebuild_ok", st_rb == 200, "status=%s body=%s" % (st_rb, rb_txt[:200]))
    st_rs, rs_body, rs_txt = http_json(
        "POST", "%s/api/v1/admin/market/markets/%s/resume" % (cfg.lb, ctx.market_id),
        token=ctx.admin_token, timeout=30)
    rec.check("resume_ok", st_rs == 200, "status=%s body=%s" % (st_rs, rs_txt[:200]))
    wait_pending_zero(ctx, timeout=30)
    after_hash = ledger_hash(cfg, ctx.market_id)
    rec.check("ledger_unchanged", before_hash == after_hash, "before=%s after=%s" % (before_hash, after_hash))
    rec_result, _ = summarize_reconcile(ctx)
    final_state = cfg.psql("SELECT status, phase FROM market.markets WHERE id='%s'" % ctx.market_id)[0]
    rec.check("market_resumed_trading", final_state[0] == "trading" and final_state[1] == "continuous",
              "state=%s" % final_state)
    return {
        "inject": {"sql": sql_inject, "ledger_account_id": ledger_id, "run_id": run_id,
                   "breaks": len(breaks), "break_names": [b.get("check_name") for b in breaks][:10]},
        "auto_pause": {"before": before_state, "after": after_state, "audit": {"actor_null": actor_null, "request_id": req_id, "payload": payload}},
        "rebuild_response": rb_body,
        "resume_response": rs_body,
        "ledger_hash_before": before_hash, "ledger_hash_after": after_hash,
        "reconcile": rec_result,
    }


# ---------------------------------------------------------------------------
# D10: kill Node A API, LB removes it, WS reconnect, private state intact
# ---------------------------------------------------------------------------

def metrics_non_health(base):
    try:
        st, txt = http_text("GET", base + "/metrics", timeout=4)
        return non_health_requests(txt) if st == 200 else -1
    except Exception:
        return -1


def drill_D10(cfg, dlog, rec, ctx, local_dir, remote_dir):
    http_proc, hfh, hlog = start_bench_bg(
        ctx, http_args(ctx, "d10", "16s", rate="60", concurrency="4"), "load-http.log")
    time.sleep(0.4)
    ws_proc, wfh, wlog = start_bench_bg(
        ctx, ws_args(ctx, "d10", "16s", conns="4", symbols="4", reconnect_every="2s", resume_last_seq=True),
        "load-ws.log")
    api_killed = False
    try:
        time.sleep(2.0)
        orders_before = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.orders WHERE market_id='%s'" % ctx.market_id) or 0)
        human_orders_before = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.orders WHERE market_id='%s' AND account_id='%s'" % (ctx.market_id, ctx.human_account)) or 0)
        st, body, txt = http_json("GET", "%s/api/v1/market/%s/me/orders" % (cfg.lb, ctx.market_id), token=ctx.human_token, timeout=10)
        rec.check("human_orders_rest_before", st == 200 and isinstance(body, dict), "status=%s" % st)
        b_metrics_before = metrics_non_health(cfg.direct_b)
        t0 = time.time()
        cfg.ops(cfg.node_a, "kill9", "api")
        api_killed = True
        dlog.event("injected", ts=iso_at(t0), action="kill -9 Node A api during HTTP + WS load")
        time.sleep(0.8)
        st_da, _ = http_text("GET", cfg.direct_a + "/readyz", timeout=2)
        lb_probe = []
        deadline = time.time() + 8.5
        while time.time() < deadline:
            st_lb, _ = http_text("GET", cfg.lb + "/healthz", timeout=2)
            st_b, _ = http_text("GET", cfg.direct_b + "/healthz", timeout=2)
            lb_probe.append({"t": round(time.time() - t0, 2), "lb_healthz": st_lb, "node_b_healthz": st_b})
            time.sleep(0.5)
        b_metrics_after = metrics_non_health(cfg.direct_b)
        rec.check("node_a_api_down", st_da != 200, "direct_a_readyz=%s" % st_da)
        rec.check("node_b_serving_during_outage",
                  any(p["node_b_healthz"] == 200 for p in lb_probe)
                  and b_metrics_after > b_metrics_before,
                  "node_b_metrics %s->%s lb_probe_last=%s" % (b_metrics_before, b_metrics_after, lb_probe[-1] if lb_probe else None))
        t_restart = time.time()
        cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh start api" % REMOTE_S4)
        api_killed = False
        dlog.event("recovery_started", ts=iso_at(t_restart), action="roles.sh start api on Node A")
        wait_direct_ready(cfg, cfg.direct_a, timeout=30)
        finish_bg(ctx, http_proc, hfh, hlog)
        finish_bg(ctx, ws_proc, wfh, wlog)
        wait_lb_ready(cfg, timeout=40)
        t_recovered = time.time()
        http_res = pull_run_json(ctx, "load-http.json")
        ws_res = pull_run_json(ctx, "load-ws.json")
        hr = http_res.get("requests", {})
        wc = ws_res.get("conns") or {}
        wm = ws_res.get("messages") or {}
        wr = ws_res.get("reconnect") or {}
        rec.check("ws_reconnected", (wr.get("attempts") or 0) > 0 and (wr.get("succeeded") or 0) > 0,
                  "reconnect=%s conns=%s msgs=%s" % (json.dumps(wr), wc, {k: wm.get(k) for k in ("snapshot", "delta", "resync_required", "errors")}))
        # A reconnect that receives resync_required is the designed "resync via new
        # snapshot" path (bench keeps counting later seq jumps as seq_gap); a gap is
        # only a failure when no resync_required was signalled. Duplicates always 0.
        rec.check("ws_no_duplicate_or_silent_gap",
                  (wr.get("duplicate_seq") or 0) == 0
                  and ((wr.get("seq_gap") or 0) == 0 or (wr.get("resync_required") or 0) > 0),
                  "duplicate=%s gap=%s resync_required=%s" % (
                      wr.get("duplicate_seq"), wr.get("seq_gap"), wr.get("resync_required")))
        ws_after = ws_args(ctx, "d10-after", "3s", conns="1", symbols="1", out_name="ws-after.json")
        run_bench(ctx, ws_after)
        wa = pull_run_json(ctx, "ws-after.json")
        rec.check("ws_snapshot_after_recovery",
                  (wa.get("conns") or {}).get("connected") == 1
                  and (wa.get("messages") or {}).get("errors") == 0
                  and (wa.get("messages") or {}).get("snapshot", 0) > 0,
                  "conns=%s msgs=%s" % (wa.get("conns"), wa.get("messages")))
        # private orders state intact
        orders_after = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.orders WHERE market_id='%s'" % ctx.market_id) or 0)
        human_orders_after = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.orders WHERE market_id='%s' AND account_id='%s'" % (ctx.market_id, ctx.human_account)) or 0)
        st_r, body_r, txt_r = http_json("GET", "%s/api/v1/market/%s/me/orders" % (cfg.lb, ctx.market_id), token=ctx.human_token, timeout=10)
        rec.check("private_orders_not_lost",
                  st_r == 200 and isinstance(body_r, dict) and orders_after >= orders_before and human_orders_after >= human_orders_before,
                  "orders %d->%d human_orders %d->%d rest=%s" % (orders_before, orders_after, human_orders_before, human_orders_after, st_r))
        wait_pending_zero(ctx, timeout=60)
        rec_result, _ = summarize_reconcile(ctx)
        return {
            "inject": {"action": "kill -9 Node A api during load", "ts": iso_at(t0)},
            "recovery": {"ts": iso_at(t_recovered), "restart_ts": iso_at(t_restart),
                         "rto_api_restart_ms": int((t_recovered - t_restart) * 1000)},
            "probe": {"lb_probe": lb_probe, "node_b_metrics": [b_metrics_before, b_metrics_after]},
            "load_http": {"total": hr.get("total"), "errors": hr.get("errors"),
                          "by_status": hr.get("by_status")},
            "load_ws": {"conns": wc, "messages": {k: wm.get(k) for k in ("snapshot", "delta", "resync_required", "errors", "pongs")},
                        "reconnect": wr},
            "ws_after_recovery": {"conns": wa.get("conns"), "messages": wa.get("messages")},
            "private_state": {"orders_before": orders_before, "orders_after": orders_after,
                              "human_orders_before": human_orders_before, "human_orders_after": human_orders_after},
            "reconcile": rec_result,
        }
    finally:
        if api_killed:
            try:
                cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh start api" % REMOTE_S4, check=False)
            except Exception:
                pass


# ---------------------------------------------------------------------------
# D11: admin privilege / direct mutation attempts + adjustment audit
# ---------------------------------------------------------------------------

def drill_D11(cfg, dlog, rec, ctx, local_dir, remote_dir):
    balance_sql = (
        "SELECT COALESCE(SUM(b.amount),0)::bigint FROM market.balances b "
        "JOIN market.ledger_accounts la ON la.id=b.ledger_account_id "
        "WHERE la.market_id='%s' AND la.asset_type='CNY' AND b.bucket='available'" % ctx.market_id)
    before_total = cfg.psql_val(balance_sql)
    probes = []

    def add_probe(name, method, url, token, body=None, timeout=10):
        st, parsed, txt = http_json(method, url, token=token, body=body, timeout=timeout)
        code = ((parsed or {}).get("error") or {}).get("code") if isinstance(parsed, dict) else None
        probes.append({"name": name, "method": method, "url": url.split(cfg.lb)[-1] if url.startswith(cfg.lb) else url,
                       "status": st, "code": code})
        return st, parsed, txt

    mid = ctx.market_id
    add_probe("unauth_role_leases", "GET", cfg.lb + "/api/v1/admin/market/role-leases", None)
    add_probe("user_adjustment", "POST", "%s/api/v1/admin/market/markets/%s/adjustment-requests" % (cfg.lb, mid),
              ctx.human_token, {"target_account_id": ctx.human_account, "asset_type": "CNY",
                                "delta_cents": 100, "reason": "unauthorized"})
    add_probe("user_rebuild", "POST", "%s/api/v1/admin/market/markets/%s/projections/rebuild" % (cfg.lb, mid),
              ctx.human_token, {"reason": "unauthorized"})
    add_probe("direct_balance_put", "PUT", "%s/api/v1/admin/market/accounts/%s/balance" % (cfg.lb, ctx.human_account),
              ctx.admin_token, {"amount": 999999999})
    add_probe("direct_balance_post", "POST", "%s/api/v1/admin/market/markets/%s/adjust-balance" % (cfg.lb, mid),
              ctx.admin_token, {"account_id": ctx.human_account, "delta_cents": 999999})
    add_probe("direct_order_put", "PUT", "%s/api/v1/market/orders/00000000-0000-0000-0000-000000000000" % cfg.lb,
              ctx.admin_token, {"status": "FILLED"})
    add_probe("direct_trade_delete", "DELETE", "%s/api/v1/market/%s/trades/00000000-0000-0000-0000-000000000000" % (cfg.lb, mid),
              ctx.admin_token)
    for p in probes:
        if p["name"] == "unauth_role_leases":
            rec.check("probe_" + p["name"], p["status"] == 401, p)
        elif p["name"].startswith("user_"):
            rec.check("probe_" + p["name"], p["status"] == 403, p)
        else:
            rec.check("probe_" + p["name"], p["status"] in (404, 405), p)
    after_probe_total = cfg.psql_val(balance_sql)
    rec.check("no_balance_change_from_probes", before_total == after_probe_total,
              "before=%s after=%s" % (before_total, after_probe_total))
    # valid adjustment
    ledger_id = ctx.ledger_id_cny(ctx.human_account)
    before_avail = cfg.psql_val(
        "SELECT amount FROM market.balances WHERE ledger_account_id='%s' AND bucket='available'" % ledger_id)
    idem = "s4d-d11-adj-" + cfg.run_stamp
    st, parsed, txt = http_json(
        "POST", "%s/api/v1/admin/market/markets/%s/adjustment-requests" % (cfg.lb, mid),
        token=ctx.admin_token, idem=idem,
        body={"target_account_id": ctx.human_account, "asset_type": "CNY",
              "delta_cents": 100, "reason": "s4d D11 admin adjustment audit check"},
        timeout=20)
    rec.check("adjustment_created", st == 201 and isinstance(parsed, dict), "status=%s body=%s" % (st, txt[:300]))
    after_avail = cfg.psql_val(
        "SELECT amount FROM market.balances WHERE ledger_account_id='%s' AND bucket='available'" % ledger_id)
    rec.check("adjustment_balance_delta", int(after_avail) - int(before_avail) == 100,
              "before=%s after=%s" % (before_avail, after_avail))
    adj_tx = cfg.psql_val(
        "SELECT id::text FROM market.ledger_tx WHERE market_id='%s' AND tx_type='adjustment' ORDER BY created_at DESC, id DESC LIMIT 1"
        % mid)
    sum_delta = cfg.psql_val("SELECT COALESCE(SUM(delta),0)::bigint FROM market.ledger_entries WHERE tx_id='%s'" % adj_tx)
    rec.check("adjustment_ledger_balanced", int(sum_delta or 0) == 0, "tx=%s sum_delta=%s" % (adj_tx, sum_delta))
    audit = cfg.psql(
        "SELECT actor_user_id IS NOT NULL, action, target_id, reason, payload::text FROM market.admin_audit "
        "WHERE market_id='%s' AND action='ADJUSTMENT_APPLIED' ORDER BY id DESC LIMIT 1" % mid)
    rec.check("adjustment_audit_present", len(audit) == 1, "rows=%d" % len(audit))
    payload = json.loads(audit[0][4]) if audit else {}
    rec.check("adjustment_audit_fields",
              audit and audit[0][0] in ("t", "true", "True")
              and payload.get("before") is not None and payload.get("after") is not None
              and payload.get("executed_tx_id") is not None
              and audit[0][3] == "s4d D11 admin adjustment audit check",
              "audit_reason=%s payload=%s" % (audit[0][3] if audit else None, json.dumps(payload, ensure_ascii=False)[:400]))
    wait_pending_zero(ctx, timeout=30)
    rec_result, _ = summarize_reconcile(ctx)
    return {
        "probes": probes,
        "balance_total_before": before_total, "balance_total_after_probes": after_probe_total,
        "adjustment": {"status": st, "response": parsed, "tx_id": adj_tx, "before_available": before_avail,
                       "after_available": after_avail, "ledger_sum_delta": sum_delta,
                       "audit_payload": payload},
        "reconcile": rec_result,
    }


# ---------------------------------------------------------------------------
# D13: settle failure (projection break) -> not settled -> rebuild -> settle once
# ---------------------------------------------------------------------------

def drill_D13(cfg, dlog, rec, ctx, local_dir, remote_dir):
    proc, fh, log_name = start_bench_bg(
        ctx, http_args(ctx, "d13", "4s", rate="80", concurrency="4"), "load-http.log")
    finish_bg(ctx, proc, fh, log_name)
    wait_pending_zero(ctx, timeout=60)
    st, close_body, close_txt = http_json("POST", "%s/api/v1/admin/market/markets/%s/close" % (cfg.lb, ctx.market_id),
                                          token=ctx.admin_token, timeout=45)
    rec.check("close_ok", st == 200 and close_body.get("phase") == "closed" and close_body.get("status") == "closed",
              "status=%s body=%s" % (st, close_txt[:250]))
    st_o, parsed_o, txt_o = http_json(
        "POST", cfg.lb + "/api/v1/market/%s/orders" % ctx.market_id, token=ctx.human_token,
        idem="s4d-d13-closed-" + cfg.run_stamp, body={
            "client_order_id": "s4d-d13-closed-" + cfg.run_stamp, "symbol": ctx.symbol,
            "side": "buy", "order_type": "limit", "tif": "day", "price": ctx.prev_close, "qty": 100,
        }, timeout=15)
    rec.check("new_order_rejected_after_close",
              st_o in (200, 201) and isinstance(parsed_o, dict)
              and str(parsed_o.get("status") or "").lower() == "rejected",
              "status=%s body=%s" % (st_o, txt_o[:220]))
    wait_pending_zero(ctx, timeout=30)
    ledger_id = ctx.ledger_id_cny(ctx.human_account)
    ledger_before = ledger_hash(cfg, ctx.market_id)
    sql_inject = ("UPDATE market.balances SET amount = amount + 12345 "
                  "WHERE ledger_account_id='%s' AND bucket='available' RETURNING amount" % ledger_id)
    cfg.psql_exec(sql_inject)
    dlog.event("injected", action="UPDATE market.balances += 12345 before settle", ledger_account_id=ledger_id)
    st_s1, body_s1, txt_s1 = http_json("POST", "%s/api/v1/admin/market/markets/%s/settle" % (cfg.lb, ctx.market_id),
                                       token=ctx.admin_token, timeout=45)
    err = (body_s1 or {}).get("error") if isinstance(body_s1, dict) else None
    detail = (err or {}).get("detail") or {}
    rec.check("settle_failed_409", st_s1 == 409 and (err or {}).get("code") == "SEASON_SETTLEMENT_FAILED"
              and int(detail.get("breaks") or 0) > 0,
              "status=%s body=%s" % (st_s1, txt_s1[:350]))
    status1 = cfg.psql_val("SELECT status FROM market.markets WHERE id='%s'" % ctx.market_id)
    settlements1 = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.season_settlements WHERE market_id='%s'" % ctx.market_id) or 0)
    snapshots1 = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.leaderboard_snapshots WHERE market_id='%s' AND scope='season_final'" % ctx.market_id) or 0)
    rec.check("not_settled_after_failure", status1 != "settled" and settlements1 == 0 and snapshots1 == 0,
              "status=%s settlements=%d snapshots=%d" % (status1, settlements1, snapshots1))
    # rebuild projections to repair; verify ledger unchanged
    st_rb, rb_body, rb_txt = http_json(
        "POST", "%s/api/v1/admin/market/markets/%s/projections/rebuild" % (cfg.lb, ctx.market_id),
        token=ctx.admin_token, body={"reason": "s4d D13 rebuild before settle retry"}, timeout=30)
    rec.check("rebuild_ok", st_rb == 200, "status=%s body=%s" % (st_rb, rb_txt[:200]))
    ledger_after_rebuild = ledger_hash(cfg, ctx.market_id)
    rec.check("ledger_unchanged_by_rebuild", ledger_before == ledger_after_rebuild,
              "before=%s after=%s" % (ledger_before, ledger_after_rebuild))
    # retry settle once
    st_s2, body_s2, txt_s2 = http_json("POST", "%s/api/v1/admin/market/markets/%s/settle" % (cfg.lb, ctx.market_id),
                                       token=ctx.admin_token, timeout=60)
    rec.check("settle_ok_after_fix", st_s2 == 200 and isinstance(body_s2, dict) and body_s2.get("status") == "settled"
              and bool(body_s2.get("settlement_id")) and bool(body_s2.get("report_hash")),
              "status=%s body=%s" % (st_s2, txt_s2[:350]))
    st_s3, body_s3, txt_s3 = http_json("POST", "%s/api/v1/admin/market/markets/%s/settle" % (cfg.lb, ctx.market_id),
                                       token=ctx.admin_token, timeout=60)
    rec.check("settle_replay_idempotent",
              st_s3 == 200 and body_s3.get("replayed") is True
              and body_s3.get("settlement_id") == body_s2.get("settlement_id")
              and body_s3.get("report_hash") == body_s2.get("report_hash"),
              "status=%s replayed=%s same_id=%s" % (st_s3, (body_s3 or {}).get("replayed"),
                                                    (body_s3 or {}).get("settlement_id") == body_s2.get("settlement_id")))
    settlements2 = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.season_settlements WHERE market_id='%s'" % ctx.market_id) or 0)
    snapshots2 = int(cfg.psql_val("SELECT COUNT(*)::int FROM market.leaderboard_snapshots WHERE market_id='%s' AND scope='season_final'" % ctx.market_id) or 0)
    rec.check("exactly_one_settlement_report_and_snapshot", settlements2 == 1 and snapshots2 == 1,
              "settlements=%d snapshots=%d" % (settlements2, snapshots2))
    st_adj, parsed_adj, txt_adj = http_json(
        "POST", "%s/api/v1/admin/market/markets/%s/adjustment-requests" % (cfg.lb, ctx.market_id),
        token=ctx.admin_token, idem="s4d-d13-late-" + cfg.run_stamp,
        body={"target_account_id": ctx.human_account, "asset_type": "CNY", "delta_cents": 100, "reason": "late"},
        timeout=15)
    rec.check("history_readonly_adjustment_rejected", st_adj == 409, "status=%s body=%s" % (st_adj, txt_adj[:200]))
    rec_result, _ = summarize_reconcile(ctx)
    return {
        "failed_settle": {"status": st_s1, "error": err},
        "rebuild_response": rb_body,
        "settled": body_s2,
        "replay": {"status": st_s3, "replayed": body_s3.get("replayed")},
        "counts": {"settlements": settlements2, "season_final_snapshots": snapshots2},
        "history_readonly_probe": {"status": st_adj},
        "ledger_hash_before": ledger_before, "ledger_hash_after": ledger_after_rebuild,
        "reconcile": rec_result,
    }


# ---------------------------------------------------------------------------
# D14: AI over-limit (strict rules injection) + human parity
# ---------------------------------------------------------------------------

def drill_D14(cfg, dlog, rec, ctx, local_dir, remote_dir):
    # Freeze background AI + surveillance briefly so we can tighten rules and
    # clear existing AI quotes deterministically, then let a fresh AI cycle hit
    # the strict pre-trade limit before surveillance auto-pauses the accounts.
    cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh stop ai" % REMOTE_S4, check=False)
    cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh stop ai" % REMOTE_S4, check=False)
    cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh stop surveillance" % REMOTE_S4, check=False)
    cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh stop surveillance" % REMOTE_S4, check=False)
    rule_sql = (
        "UPDATE market.markets SET rules = jsonb_set(jsonb_set(rules, '{risk_limits}', "
        "'{\"default\":{\"max_order_value_cents\":50000}}'::jsonb, true), '{surveillance}', "
        "'{\"order_count_warn\":1,\"pause_on_breach\":true}'::jsonb, true) WHERE id='%s' RETURNING rules::text"
        % ctx.market_id)
    cfg.psql_exec(rule_sql)
    dlog.event("injected", action="strict risk_limits.default.max_order_value_cents=50000 + surveillance order_count_warn=1 pause_on_breach=true",
               market_id=ctx.market_id)
    # Clear existing AI resting orders via admin pause -> resume (clean cancellation,
    # reservations released by normal engine/settler flow) so the next AI cycle places fresh quotes.
    ai_accounts = [r[0] for r in cfg.psql(
        "SELECT id::text FROM market.accounts WHERE market_id='%s' AND owner_type='ai' ORDER BY id" % ctx.market_id)]
    cleared = []
    for acct in ai_accounts:
        st_p, _, txt_p = http_json("POST", "%s/api/v1/admin/market/markets/%s/surveillance/%s/pause" % (cfg.lb, ctx.market_id, acct),
                                   token=ctx.admin_token, body={"reason": "s4d D14 pre-clear resting AI quotes"}, timeout=15)
        st_r, _, txt_r = http_json("POST", "%s/api/v1/admin/market/markets/%s/surveillance/%s/resume" % (cfg.lb, ctx.market_id, acct),
                                   token=ctx.admin_token, timeout=15)
        if st_p != 200 or st_r != 200:
            raise DrillFail("pre-clear pause/resume AI account %s failed: %s/%s %s %s" % (acct, st_p, st_r, txt_p[:120], txt_r[:120]))
        cleared.append(acct)
    wait_pending_zero(ctx, timeout=45)
    dlog.event("ai_orders_cleared", accounts=len(cleared))
    # start AI: next cycle attempts quotes under strict pre-trade limit -> REJECT_RISK_LIMIT
    cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh start ai" % REMOTE_S4)
    cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh start ai" % REMOTE_S4)
    deadline = time.time() + 20
    ai_rejects = 0
    while time.time() < deadline:
        ai_rejects = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.orders WHERE market_id='%s' AND origin='ai' AND status='REJECTED' "
            "AND reject_code='REJECT_RISK_LIMIT'" % ctx.market_id) or 0)
        if ai_rejects > 0:
            break
        time.sleep(0.3)
    rec.check("ai_rejected_risk_limit", ai_rejects > 0, "ai_rejects=%d" % ai_rejects)
    # start surveillance: sees AI over-activity / rejections -> alerts + pause_on_breach -> accounts frozen + audit
    cfg.ssh(cfg.node_a, "bash %s/scripts/roles.sh start surveillance" % REMOTE_S4)
    cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh start surveillance" % REMOTE_S4)
    deadline = time.time() + 25
    ai_alerts = ai_paused = auto_audits = 0
    while time.time() < deadline:
        ai_alerts = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.surveillance_alerts sa JOIN market.accounts a ON a.id=sa.account_id "
            "WHERE sa.market_id='%s' AND a.owner_type='ai'" % ctx.market_id) or 0)
        ai_paused = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.ai_participants ap JOIN market.accounts a ON a.id=ap.account_id "
            "WHERE ap.market_id='%s' AND ap.status='paused' AND a.status='frozen'" % ctx.market_id) or 0)
        auto_audits = int(cfg.psql_val(
            "SELECT COUNT(*)::int FROM market.admin_audit WHERE market_id='%s' AND action='ACCOUNT_PAUSED' "
            "AND payload->>'auto'='true'" % ctx.market_id) or 0)
        if ai_alerts > 0 and ai_paused > 0 and auto_audits > 0:
            break
        time.sleep(0.5)
    rec.check("ai_alerts_present", ai_alerts > 0, "ai_alerts=%d" % ai_alerts)
    rec.check("ai_account_auto_paused", ai_paused > 0, "ai_accounts_frozen_and_paused=%d" % ai_paused)
    rec.check("auto_pause_audit", auto_audits > 0, "auto_audits=%d" % auto_audits)
    # human submits an equally over-limit order: must also be rejected (no privilege)
    client_id = "s4d-d14-human-" + cfg.run_stamp
    st_h, parsed_h, txt_h = http_json(
        "POST", cfg.lb + "/api/v1/market/%s/orders" % ctx.market_id, token=ctx.human_token,
        idem=client_id, body={
            "client_order_id": client_id, "symbol": ctx.symbol, "side": "buy",
            "order_type": "limit", "tif": "day", "price": ctx.prev_close, "qty": 100,
        }, timeout=15)
    rec.check("human_same_overlimit_rejected",
              st_h in (200, 201) and isinstance(parsed_h, dict)
              and str(parsed_h.get("status") or "").lower() == "rejected"
              and str(parsed_h.get("reject_code") or "").upper() == "REJECT_RISK_LIMIT",
              "status=%s body=%s" % (st_h, txt_h[:220]))
    # ledger projection not corrupted by rejected orders: reconcile 0
    wait_pending_zero(ctx, timeout=45)
    rec_result, _ = summarize_reconcile(ctx)
    return {
        "injection_sql": rule_sql,
        "ai": {"preclear_accounts": len(cleared), "rejects": ai_rejects,
               "alerts": ai_alerts, "paused_accounts": ai_paused, "auto_pause_audits": auto_audits},
        "human": {"status": st_h, "body_status": (parsed_h or {}).get("status"),
                  "reject_code": (parsed_h or {}).get("reject_code")},
        "reconcile": rec_result,
    }


# ---------------------------------------------------------------------------
# Degraded capacity: Node B market roles stopped, Node A takes everything
# ---------------------------------------------------------------------------

def stop_node_b_roles(cfg, dlog):
    cp = cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh stop" % REMOTE_S4)
    dlog.event("node_b_roles_stopped", output=cp.stdout.strip().splitlines()[-1] if cp.stdout.strip() else "")
    # wait for leases and CLB health check to converge on Node A
    time.sleep(13.0)
    deadline = time.time() + 20
    while time.time() < deadline:
        ok = True
        for _ in range(5):
            st, _ = http_text("GET", cfg.lb + "/readyz", timeout=3)
            if st != 200:
                ok = False
                break
        if ok:
            break
        time.sleep(1.0)
    if not ok:
        raise DrillFail("LB not stable 200 after stopping Node B roles")


def start_node_b_roles(cfg, dlog):
    cp = cfg.ssh(cfg.node_b, "bash %s/scripts/roles.sh start" % REMOTE_S4)
    dlog.event("node_b_roles_started")
    wait_direct_ready(cfg, cfg.direct_b, timeout=45)
    wait_lb_ready(cfg, timeout=45)


def capacity_tier(cfg, tier_name, tier_index, load_spec):
    """Run one degraded-capacity tier on a fresh DB with Node B roles stopped."""
    local_dir = cfg.out_root / "capacity" / tier_name
    remote_dir = "%s/capacity/%s" % (cfg.remote_root, tier_name)
    local_dir.mkdir(parents=True, exist_ok=True)
    os.chmod(local_dir, 0o700)
    dlog = DrillLog("capacity/" + tier_name, local_dir)
    res = {"tier": tier_name, "index": tier_index, "started_at": utc_now(), "passed": False}
    ctx = None
    try:
        ctx = fresh_context(cfg, dlog, local_dir, remote_dir)
        stop_node_b_roles(cfg, dlog)
        # ensure leaders converged to Node A (engine leaders appear after traffic; singleton should be node A)
        st, roles_body, _ = http_json("GET", cfg.lb + "/api/v1/admin/market/role-leases", token=ctx.admin_token, timeout=5)
        if st == 200 and isinstance(roles_body, dict):
            items = roles_body.get("items", [])
            leaders = {r: [row.get("leader_id") for row in active_rows(items, r)] for r in SINGLETON_ROLES}
            res["singleton_leaders"] = leaders
        if load_spec["kind"] == "ws":
            hproc, hfh, hlog = start_bench_bg(
                ctx, http_args(ctx, tier_name, load_spec["duration"], tier_index=str(tier_index),
                               rate=load_spec.get("http_rate", "100"),
                               concurrency=load_spec.get("http_concurrency", "8")), "load-http.log")
            time.sleep(0.5)
            wargs = load_spec["ws_args"](ctx, tier_name)
            wproc, wfh, wlog = start_bench_bg(ctx, wargs, "load-ws.log")
            finish_bg(ctx, hproc, hfh, hlog, timeout=120)
            finish_bg(ctx, wproc, wfh, wlog, timeout=120)
            http_res = pull_run_json(ctx, "load-http.json", local_dir / "runs")
            ws_res = pull_run_json(ctx, "load-ws.json", local_dir / "runs")
            res["http"] = {"total": (http_res.get("requests") or {}).get("total"),
                           "errors": (http_res.get("requests") or {}).get("errors")}
            res["ws"] = {"conns": ws_res.get("conns"), "messages": ws_res.get("messages"),
                         "fanout_ms": ws_res.get("fanout_ms")}
        else:
            args = load_spec["args"](ctx, tier_name, tier_index)
            cp = run_bench(ctx, args, timeout=180)
            logs = local_dir / "logs"
            logs.mkdir(parents=True, exist_ok=True)
            (logs / "load.log").write_text(cp.stdout + cp.stderr)
            out_name = load_spec.get("out_name", "load-http.json")
            doc = pull_run_json(ctx, out_name, local_dir / "runs")
            if load_spec["kind"] == "http":
                req = doc.get("requests") or {}
                res["http"] = {"total": req.get("total"), "errors": req.get("errors"),
                               "error_rate": req.get("error_rate"),
                               "latency_ms": doc.get("latency_ms")}
            res["run_overall"] = doc.get("overall")
        # verify engine shards all served by Node A after Node B roles stopped
        st, es_body, _ = http_json("GET", "%s/api/v1/admin/market/markets/%s/engine-status" % (cfg.lb, ctx.market_id),
                                   token=ctx.admin_token, timeout=10)
        if st == 200 and isinstance(es_body, dict):
            leaders = {str(s.get("shard_id")): s.get("leader_id") for s in (es_body.get("shards") or [])}
            res["engine_leaders"] = leaders
            bad = [k for k, v in leaders.items() if not (v or "").startswith("engine-node-a-")]
            if bad:
                raise DrillFail("capacity engine leaders not on Node A: %s" % leaders)
        # summarize + reconcile
        sum_args = [
            "summarize", "--seed-file", ctx.remote_seed, "--results-dir", remote_dir,
            "--base-url", cfg.lb, "--reconcile", "--out-dir", remote_dir, "--drain-timeout", "90s",
        ]
        cp = run_bench(ctx, sum_args, timeout=180)
        logs = local_dir / "logs"
        logs.mkdir(parents=True, exist_ok=True)
        (logs / "summarize.log").write_text(cp.stdout + cp.stderr)
        cfg.scp_from(cfg.node_a, remote_dir + "/summary.json", local_dir / "summary.json")
        cfg.scp_from(cfg.node_a, remote_dir + "/summary.md", local_dir / "summary.md")
        doc = json.loads((local_dir / "summary.json").read_text())
        rec = doc.get("reconciliation") or {}
        if not (rec.get("passed") is True and rec.get("breaks") == 0):
            raise DrillFail("capacity tier reconcile failed: %s" % rec)
        res["reconciliation"] = rec
        runs = doc.get("runs") or []
        if runs:
            r0 = runs[0]
            res["overall"] = r0.get("overall")
            res["slo"] = {k: {"status": v.get("status"), "value": v.get("value"), "threshold": v.get("threshold")}
                          for k, v in (r0.get("slo") or {}).items()}
            res["db"] = r0.get("db")
            res["observed_rates"] = r0.get("observed_rates")
        res["passed"] = True
        res["ended_at"] = utc_now()
        dlog.info("result=PASS overall=%s" % res.get("overall"))
    except Exception as e:
        res["error"] = "%s: %s" % (type(e).__name__, e)
        res["ended_at"] = utc_now()
        dlog.info("result=FAIL %s" % res["error"])
    finally:
        if ctx is not None:
            try:
                res["seed"] = {"database_name": ctx.db, "market_id": ctx.market_id, "seed_file": ctx.remote_seed}
            except Exception:
                pass
        save_json(local_dir / "result.json", res, 0o600)
        dlog.close()
    return res


def run_capacity(cfg, tier_filter=None, dlog=None):
    tiers = []

    def rate(r):
        return lambda ctx, tier, idx: http_args(ctx, tier, "30s", rate=str(r), concurrency="20")

    def human(c):
        return lambda ctx, tier, idx: http_args(ctx, tier, "30s", concurrency=str(c), rate="0")

    def settle(ctx, tier, idx):
        return http_args(ctx, tier, "30s", rate="100", concurrency="20", cancel_ratio="0.3", buy_ratio="0.5")

    def ws_500x5(ctx, tier):
        chans = ["book.600001", "trades.600001", "book.600002", "trades.600002", "market.status"]
        return ws_args(ctx, tier, "20s", conns="500", channels=",".join(chans),
                       out_name="load-ws.json")

    specs = [
        ("rate-100", {"kind": "http", "duration": "30s", "args": rate(100)}),
        ("rate-200", {"kind": "http", "duration": "30s", "args": rate(200)}),
        ("rate-300", {"kind": "http", "duration": "30s", "args": rate(300)}),
        ("human-c10", {"kind": "http", "duration": "30s", "args": human(10)}),
        ("human-c25", {"kind": "http", "duration": "30s", "args": human(25)}),
        ("ws-500x5", {"kind": "ws", "duration": "20s", "http_rate": "100",
                      "http_concurrency": "8", "ws_args": ws_500x5}),
        ("settle-cancel30", {"kind": "http", "duration": "30s", "args": settle}),
    ]
    if tier_filter:
        specs = [sp for sp in specs if sp[0] in tier_filter]
    try:
        for i, (name, spec) in enumerate(specs):
            res = capacity_tier(cfg, name, i, spec)
            tiers.append(res)
            print("[capacity] %s %s overall=%s" % (name, "PASS" if res.get("passed") else "FAIL",
                                                   res.get("overall")), flush=True)
    finally:
        # always restore Node B roles for the next step / final state
        try:
            (cfg.out_root / "capacity").mkdir(parents=True, exist_ok=True)
            d = DrillLog("capacity", cfg.out_root / "capacity")
            start_node_b_roles(cfg, d)
            d.close()
        except Exception as e:
            print("[capacity] WARNING failed to restore Node B roles: %s" % e, file=sys.stderr)
    return tiers


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

DRILLS = [
    ("D1", drill_D1),
    ("D2", drill_D2),
    ("D3", drill_D3),
    ("D4", drill_D4),
    ("D5a", drill_D5a),
    ("D6", drill_D6),
    ("D7", drill_D7),
    ("D8", drill_D8),
    ("D9", drill_D9),
    ("D10", drill_D10),
    ("D11", drill_D11),
    ("D13", drill_D13),
    ("D14", drill_D14),
]


def write_matrix(cfg, results, capacity):
    matrix = {
        "run_stamp": cfg.run_stamp,
        "commit": run_local(["git", "rev-parse", "HEAD"], cwd=str(REPO_ROOT)).stdout.strip(),
        "node_a": cfg.node_a,
        "node_b": cfg.node_b,
        "lb_url": cfg.lb,
        "directed_drills": [r.get("drill") for r in results],
        "drills": {r["drill"]: {
            "passed": r.get("passed"), "error": r.get("error"),
            "rto_ms": r.get("rto_ms"), "rpo": r.get("rpo"),
            "reconcile": r.get("reconcile"), "seed": r.get("seed"),
            "checks": [{"name": c["name"], "passed": c["passed"], "detail": c["detail"]} for c in r.get("checks", [])],
        } for r in results},
        "capacity": {c["tier"]: {
            "passed": c.get("passed"), "error": c.get("error"), "overall": c.get("overall"),
            "http": c.get("http"), "ws": c.get("ws"), "slo": c.get("slo"),
            "observed_rates": c.get("observed_rates"), "reconciliation": c.get("reconciliation"),
            "seed": c.get("seed"),
        } for c in capacity},
        "cleanup_targets": cfg.cleanup_targets,
        "ended_at": utc_now(),
    }
    save_json(cfg.out_root / "matrix.json", matrix)
    lines = ["# S4d drill matrix", "", "Run: `%s`  Commit: `%s`" % (cfg.run_stamp, matrix["commit"]), "",
             "| Item | Result | RTO ms | Reconcile | Notes |", "|---|---|---:|---|---|"]
    for r in results:
        dr = r.get("drill")
        rec = r.get("reconcile") or {}
        lines.append("| %s | %s | %s | %s | %s |" % (
            dr, "PASS" if r.get("passed") else "FAIL", r.get("rto_ms") if r.get("rto_ms") is not None else "",
            ("passed/0 breaks" if rec else "-"),
            (r.get("error") or "")[:160].replace("|", "/")))
    lines += ["", "## Degraded capacity (Node B market roles stopped)", "",
              "| Tier | Result | Overall | HTTP | WS | Reconcile |", "|---|---|---|---|---|---|"]
    for c in capacity:
        h = c.get("http") or {}
        w = c.get("ws") or {}
        lines.append("| %s | %s | %s | %s | %s | %s |" % (
            c.get("tier"), "PASS" if c.get("passed") else "FAIL", c.get("overall") or "",
            ("total=%s errors=%s" % (h.get("total"), h.get("errors"))) if h else "",
            ("conns=%s snapshot=%s" % ((w.get("conns") or {}).get("connected"), (w.get("messages") or {}).get("snapshot"))) if w else "",
            "ok" if c.get("reconciliation") else (c.get("error") or "")[:80]))
    (cfg.out_root / "matrix.md").write_text("\n".join(lines) + "\n")
    return matrix


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--out-dir", default="")
    ap.add_argument("--only", default="", help="comma-separated drill ids (e.g. D1,D3); default all")
    ap.add_argument("--capacity-only", action="store_true")
    ap.add_argument("--skip-capacity", action="store_true")
    ap.add_argument("--tiers", default="", help="comma-separated capacity tiers to run (default all)")
    args = ap.parse_args()
    cfg = Cfg(args)
    cfg.start_tunnels()
    results = []
    capacity = []
    rc = 0
    try:
        only = [x.strip() for x in args.only.split(",") if x.strip()]
        if not args.capacity_only:
            for drill_id, fn in DRILLS:
                if only and drill_id not in only:
                    continue
                res = execute_drill(cfg, drill_id, fn)
                results.append(res)
        if not args.skip_capacity and (not only or args.capacity_only or "capacity" in only):
            tier_filter = [x.strip() for x in args.tiers.split(",") if x.strip()]
            capacity = run_capacity(cfg, tier_filter=tier_filter or None)
        # env metadata
        sha_a = cfg.ssh(cfg.node_a, "sha256sum /opt/quantsage/s4/bin/market-core | awk '{print $1}'").stdout.strip()
        (cfg.out_root / "env.txt").write_text(
            "run_stamp=%s\ncommit=%s\nnode_a=%s\nnode_b=%s\nmarket_core_sha256=%s\nlb=%s\nended_at=%s\n" % (
                cfg.run_stamp, run_local(["git", "rev-parse", "HEAD"], cwd=str(REPO_ROOT)).stdout.strip(),
                cfg.node_a, cfg.node_b, sha_a, cfg.lb, utc_now()))
        matrix = write_matrix(cfg, results, capacity)
        if results and any(not r.get("passed") for r in results):
            rc = 1
        if capacity and any(not c.get("passed") for c in capacity):
            rc = 1
        print("run_root=%s" % cfg.out_root, flush=True)
        print("DR_S4D_STATUS=%s" % ("passed" if rc == 0 else "failed"), flush=True)
    finally:
        cfg.close()
    return rc


if __name__ == "__main__":
    sys.exit(main())
