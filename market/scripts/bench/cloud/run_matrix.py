#!/usr/bin/env python3
"""P6-Sm S3b/S3c matrix runner (cloud-side, private baseline tool).

Usage: run_matrix.py <out_root> <scenario> [tier ...]
S3b standalone scenarios: intake, settlement, human, ws, recovery, recovery-newid,
  e2e-ai, ai-synthetic, rate-ladder, tune-shards, tune-settler, soak
S3c mixed scenarios (fixed QuantSage background load on the same host):
  rate-r360, mixed-rate, mixed-human, mixed-settlement, mixed-ai, mixed-soak,
  background-only
"""
import datetime
import json
import os
import shutil
import signal
import subprocess
import sys
import threading
import time
import urllib.request
from pathlib import Path

BENCH_ROOT = os.environ.get("QS_BENCH_ROOT", "/opt/quantsage")
BIN_BENCH = os.environ.get("MARKET_BENCH_BIN", f"{BENCH_ROOT}/bin/market-bench")
BIN_CORE = os.environ.get("MARKET_BENCH_CORE", f"{BENCH_ROOT}/bin/market-core")
ADMIN_DSN = os.environ.get("MARKET_BENCH_ADMIN_DSN", "postgres://quantsage:local-dev-only@127.0.0.1:5543/quantsage_market?sslmode=disable")
JWT_SECRET = os.environ.get("MARKET_BENCH_JWT_SECRET", "bench-cloud-secret-0123456789abcdef")
PORT = int(os.environ.get("MARKET_BENCH_HTTP_PORT", "18090"))
BASE = f"http://127.0.0.1:{PORT}"
PG_CONTAINER = os.environ.get("MARKET_BENCH_PG_CONTAINER", "quantsage-market-bench-market-postgres-1")
SNAPSHOT_EVERY = os.environ.get("MARKET_BENCH_SNAPSHOT_EVERY", "5000")
GIT_COMMIT = os.environ.get("MARKET_BENCH_GIT_COMMIT", "1dc7bd1+s3c")
APP_PYTHON = os.environ.get("S3C_APP_PYTHON", f"{BENCH_ROOT}/app/backend/.venv/bin/python")
BACKGROUND_SCRIPT = os.environ.get("S3C_BACKGROUND_SCRIPT", f"{BENCH_ROOT}/scripts/background_load.py")
MIXED_MONITOR_SCRIPT = os.environ.get("S3C_MIXED_MONITOR", f"{BENCH_ROOT}/scripts/mixed_monitor.py")
APP_API_URL = os.environ.get("S3C_APP_API_URL", "http://127.0.0.1:8000")
APP_RAG_URL = os.environ.get("S3C_APP_RAG_URL", "http://127.0.0.1:8200")
APP_ENV = os.environ.get("S3C_APP_ENV", f"{BENCH_ROOT}/app/.env")
APP_EVENTS_DIR = os.environ.get("S3C_EVENTS_DIR", f"{BENCH_ROOT}/app/data/events")
MIXED_BG_WARMUP_S = float(os.environ.get("S3C_BG_WARMUP_S", "5"))
MIXED_BG_CAP_S = os.environ.get("S3C_BG_CAP_S", "7200")
BG_ONLY_DURATION = float(os.environ.get("S3C_BG_ONLY_DURATION", "300"))
MIXED_SCENARIOS = {"mixed-rate", "mixed-human", "mixed-settlement", "mixed-ai", "mixed-soak"}


def now_iso():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"


def write_json(path, obj):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(obj, ensure_ascii=False, indent=2) + "\n")


def psql(dbname, sql):
    out = subprocess.run(
        ["docker", "exec", PG_CONTAINER, "psql", "-U", "quantsage", "-d", dbname, "-Atc", sql],
        capture_output=True, text=True, timeout=60,
    )
    if out.returncode != 0:
        return {"error": out.stderr.strip()[:500]}
    return {"rows": [ln for ln in out.stdout.strip().splitlines() if ln != ""]}


def start_proc(name, argv, log_path, env_extra=None):
    log_path.parent.mkdir(parents=True, exist_ok=True)
    logf = open(log_path, "wb")
    env = os.environ.copy()
    env["MARKET_BENCH_GIT_COMMIT"] = GIT_COMMIT
    if env_extra:
        env.update({k: str(v) for k, v in env_extra.items()})
    p = subprocess.Popen(argv, stdout=logf, stderr=subprocess.STDOUT, env=env)
    return {"name": name, "proc": p, "log": log_path, "logf": logf, "argv": argv}


def stop_proc(r, grace=5.0):
    p = r["proc"]
    if p.poll() is None:
        p.terminate()
        try:
            p.wait(timeout=grace)
        except subprocess.TimeoutExpired:
            p.kill()
            p.wait(timeout=5)
    try:
        r["logf"].close()
    except Exception:
        pass
    return p.returncode


class DockerStatsSampler(threading.Thread):
    def __init__(self, out_path):
        super().__init__(daemon=True)
        self.out_path = Path(out_path)
        self.stop_evt = threading.Event()

    def run(self):
        self.out_path.parent.mkdir(parents=True, exist_ok=True)
        with open(self.out_path, "a") as f:
            while not self.stop_evt.is_set():
                ts = now_iso()
                try:
                    out = subprocess.run(
                        ["docker", "stats", "--no-stream", "--format",
                         "{{.Name}},{{.CPUPerc}},{{.MemUsage}},{{.MemPerc}}"],
                        capture_output=True, text=True, timeout=10,
                    )
                    for line in out.stdout.strip().splitlines():
                        f.write(f"{ts},{line}\n")
                    f.flush()
                except Exception as e:
                    f.write(f"{ts},ERROR,{str(e)[:120]}\n")
                    f.flush()
                self.stop_evt.wait(1.0)

    def stop(self):
        self.stop_evt.set()
        self.join(timeout=5)


def control_role_env(role, db_url, extra=None):
    env = {"MARKET_DATABASE_URL": db_url, "MARKET_LOG_SILENT": "0"}
    if role == "api":
        env.update({"JWT_SECRET": JWT_SECRET, "MARKET_HTTP_ADDR": f"127.0.0.1:{PORT}",
                    "MARKET_LOCAL_WORKER": "0", "MARKET_WS_POLL_INTERVAL_MS": "200",
                    "MARKET_DB_MAX_CONNS": "64", "MARKET_DB_MIN_CONNS": "8"})
    if extra:
        env.update({k: str(v) for k, v in extra.items()})
    return env


def wait_health(timeout=30.0):
    deadline = time.time() + timeout
    last = ""
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(BASE + "/healthz", timeout=2) as resp:
                if resp.status == 200:
                    return True
        except Exception as e:
            last = str(e)
        time.sleep(0.2)
    return False


def wait_log_contains(path, needle, timeout=60.0):
    deadline = time.time() + timeout
    while time.time() < deadline:
        try:
            if needle in Path(path).read_text(errors="ignore"):
                return True
        except Exception:
            pass
        time.sleep(0.5)
    return False


def wait_app_ready(timeout=60.0, require_models=True):
    """Wait for the existing QuantSage API + RAG service (mixed scenario precondition)."""
    deadline = time.time() + timeout
    api_ok = False
    rag_ok = False
    models = {}
    last = ""
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(APP_API_URL + "/health", timeout=2) as resp:
                api_ok = resp.status == 200
        except Exception as exc:
            api_ok = False
            last = str(exc)
        try:
            with urllib.request.urlopen(APP_RAG_URL + "/health", timeout=2) as resp:
                payload = json.loads(resp.read().decode("utf-8"))
                rag_ok = payload.get("status") == "ok"
                models = payload.get("models") or {}
        except Exception as exc:
            rag_ok = False
            last = str(exc)
        if not require_models:
            if api_ok and rag_ok:
                return True, {"api": api_ok, "rag": rag_ok, "models": models}
        elif api_ok and rag_ok and models.get("embedder") and models.get("reranker"):
            return True, {"api": api_ok, "rag": rag_ok, "models": models}
        time.sleep(0.5)
    return False, {"api": api_ok, "rag": rag_ok, "models": models, "last_error": last}


def start_mixed_background(out_root, tier_dir, meta, roles, background):
    auth_file = str(Path(out_root) / "background-auth.json")
    ready_file = tier_dir / "background-ready.json"
    bg_argv = [
        APP_PYTHON, BACKGROUND_SCRIPT,
        "--duration", MIXED_BG_CAP_S,
        "--out", str(tier_dir / "background.json"),
        "--auth-file", auth_file,
        "--ready-file", str(ready_file),
        "--api-url", APP_API_URL,
        "--rag-url", APP_RAG_URL,
        "--app-env", APP_ENV,
        "--events-dir", APP_EVENTS_DIR,
    ]
    roles["background"] = start_proc(
        "background", bg_argv, tier_dir / "logs" / "background.log"
    )
    mm_argv = [
        APP_PYTHON, MIXED_MONITOR_SCRIPT,
        "--out", str(tier_dir / "mixed-monitor.csv"),
        "--duration", MIXED_BG_CAP_S,
    ]
    roles["mixed-monitor"] = start_proc(
        "mixed-monitor", mm_argv, tier_dir / "logs" / "mixed-monitor.log"
    )
    ready_timeout = float(background.get("ready_timeout_s", 180.0))
    deadline = time.time() + ready_timeout
    while time.time() < deadline and not ready_file.exists():
        if roles["background"]["proc"].poll() is not None:
            break
        time.sleep(0.2)
    post_ready_s = float(background.get("warmup_s", MIXED_BG_WARMUP_S))
    if ready_file.exists():
        time.sleep(post_ready_s)
    meta["background"] = {
        "duration_cap_s": MIXED_BG_CAP_S,
        "ready_timeout_s": ready_timeout,
        "post_ready_s": post_ready_s,
        "ready": ready_file.exists(),
        "argv": bg_argv,
        "stopped_after_summarize": True,
    }


def stop_mixed_background(tier_dir, meta, roles):
    if "background" not in roles:
        return
    stop_rc = stop_proc(roles["background"], grace=45)
    meta["background_stop_rc"] = stop_rc
    meta["background_exists"] = (Path(tier_dir) / "background.json").exists()
    meta["background_stopped_at"] = now_iso()
    if "mixed-monitor" in roles:
        meta["mixed_monitor_stop_rc"] = stop_proc(roles["mixed-monitor"], grace=10)


def run_background_only(out_root, duration_s=300):
    tier_dir = Path(out_root) / "background-only" / f"bg{int(duration_s)}s"
    if tier_dir.exists():
        shutil.rmtree(tier_dir)
    (tier_dir / "logs").mkdir(parents=True)
    meta = {
        "scenario": "background-only", "tier": f"bg{int(duration_s)}s",
        "git_commit": GIT_COMMIT, "started_at": now_iso(), "duration_s": duration_s,
    }
    roles = {}
    t0 = time.time()
    try:
        auth_file = str(Path(out_root) / "background-auth.json")
        bg_argv = [
            APP_PYTHON, BACKGROUND_SCRIPT,
            "--duration", str(duration_s),
            "--out", str(tier_dir / "background.json"),
            "--auth-file", auth_file,
            "--api-url", APP_API_URL,
            "--rag-url", APP_RAG_URL,
            "--app-env", APP_ENV,
            "--events-dir", APP_EVENTS_DIR,
        ]
        mm_argv = [
            APP_PYTHON, MIXED_MONITOR_SCRIPT,
            "--out", str(tier_dir / "mixed-monitor.csv"),
            "--duration", str(duration_s + 5),
        ]
        roles["background"] = start_proc(
            "background", bg_argv, tier_dir / "logs" / "background.log"
        )
        roles["mixed-monitor"] = start_proc(
            "mixed-monitor", mm_argv, tier_dir / "logs" / "mixed-monitor.log"
        )
        p = roles["background"]["proc"]
        try:
            meta["background_rc"] = p.wait(timeout=int(duration_s + 120))
        except subprocess.TimeoutExpired:
            p.kill()
            meta["background_rc"] = -9
        meta["background_exists"] = (tier_dir / "background.json").exists()
        meta["mixed_monitor_stop_rc"] = stop_proc(roles["mixed-monitor"], grace=10)
    except Exception as exc:
        meta["error"] = f"{type(exc).__name__}: {exc}"
    finally:
        for name, r in list(roles.items()):
            try:
                stop_proc(r, grace=10)
            except Exception:
                pass
        meta["ended_at"] = now_iso()
        meta["duration_seconds"] = round(time.time() - t0, 2)
        write_json(tier_dir / "meta.json", meta)
    return meta


def run_tier(out_root, scenario, tier, tier_index, seed_args, loads_fn, engines=4, settlers=4,
             ai=None, warmup=1.0, kill_plan=None, note="", engine_grace=5.0, drain_timeout="240s",
             extra_sql=None, ai_wait_cycle=False, settler_shards=True, background=None):
    t0 = time.time()
    tier_dir = Path(out_root) / scenario / tier
    if tier_dir.exists():
        shutil.rmtree(tier_dir)
    (tier_dir / "runs").mkdir(parents=True)
    (tier_dir / "logs").mkdir(parents=True)
    meta = {
        "scenario": scenario, "tier": tier, "tier_index": tier_index,
        "git_commit": GIT_COMMIT, "started_at": now_iso(),
        "engine_processes": engines, "settler_processes": settlers,
        "snapshot_every": SNAPSHOT_EVERY, "ai": ai, "note": note,
        "seed_args": seed_args, "background_requested": bool(background),
    }
    roles = {}
    sampler = None
    db_name = None
    try:
        # seed
        seed_cmd = [BIN_BENCH, "seed", "--admin-dsn", ADMIN_DSN, "--out-dir", str(tier_dir),
                    "--jwt-secret", JWT_SECRET] + seed_args
        with open(tier_dir / "logs" / "seed.log", "wb") as lf:
            rc = subprocess.run(seed_cmd, stdout=lf, stderr=subprocess.STDOUT, timeout=180).returncode
        meta["seed_rc"] = rc
        if rc != 0:
            raise RuntimeError(f"seed failed rc={rc}")
        seed = json.loads((tier_dir / "seed.json").read_text())
        db_url = seed["database_url"]
        db_name = seed["database_name"]
        market_id = seed["market_id"]
        meta["database_name"] = db_name
        meta["market_id"] = market_id

        # roles
        roles["api"] = start_proc("api", [BIN_CORE, "api"], tier_dir / "logs" / "api.log",
                                  control_role_env("api", db_url))
        for s in range(engines):
            roles[f"engine-{s}"] = start_proc(
                f"engine-{s}", [BIN_CORE, "engine"], tier_dir / "logs" / f"engine-{s}.log",
                control_role_env("engine", db_url, {
                    "MARKET_ENGINE_ID": f"cloud-engine-{s}", "MARKET_ENGINE_SHARDS": str(s),
                    "MARKET_ENGINE_POLL_MS": "100", "MARKET_ENGINE_BATCH": "100",
                    "MARKET_SNAPSHOT_EVERY": SNAPSHOT_EVERY, "MARKET_DB_MAX_CONNS": "16",
                }))
        for s in range(settlers):
            roles[f"settler-{s}"] = start_proc(
                f"settler-{s}", [BIN_CORE, "settler"], tier_dir / "logs" / f"settler-{s}.log",
                control_role_env("settler", db_url, {
                    "MARKET_SETTLER_ID": f"cloud-settler-{s}",
                    **({"MARKET_SETTLER_SHARDS": str(s)} if settler_shards else {}),
                    "MARKET_SETTLER_POLL_MS": "100", "MARKET_DB_MAX_CONNS": "16",
                }))
        if ai:
            roles["ai"] = start_proc("ai", [BIN_CORE, "ai"], tier_dir / "logs" / "ai.log",
                                     control_role_env("ai", db_url, {
                                         "MARKET_AI_ID": "cloud-ai",
                                         "MARKET_AI_POLL_MS": str(ai["poll_ms"]),
                                         "MARKET_DB_MAX_CONNS": "16",
                                     }))
        roles["monitor"] = start_proc(
            "monitor", [BIN_BENCH, "monitor", "--out", str(tier_dir / "monitor.csv"),
                        "--interval", "1s", "--dsn", db_url, "--roles", "api,engine,settler,ai",
                        "--duration", "3600s"],
            tier_dir / "logs" / "monitor.log")
        sampler = DockerStatsSampler(tier_dir / "docker-stats.csv")
        sampler.start()

        if not wait_health(30):
            raise RuntimeError("api healthz not ready")
        if warmup > 0:
            time.sleep(warmup)
        if ai and ai_wait_cycle:
            ok = wait_log_contains(tier_dir / "logs" / "ai.log", "ai cycle", timeout=90)
            meta["ai_first_cycle_within_90s"] = ok
        if background:
            start_mixed_background(out_root, tier_dir, meta, roles, background)

        # loads
        load_specs = loads_fn(tier_dir)
        meta["loads"] = []
        for spec in load_specs:
            env_extra = {"MARKET_BENCH_GIT_COMMIT": GIT_COMMIT}
            r = start_proc(spec["name"], spec["argv"], tier_dir / "logs" / f"{spec['name']}.log", env_extra)
            roles[spec["name"]] = r
            meta["loads"].append({"name": spec["name"], "argv": spec["argv"]})

        if kill_plan:
            target = kill_plan["target"]
            time.sleep(kill_plan["at_seconds"])
            r = roles[target]
            meta["kill_at"] = now_iso()
            r["proc"].send_signal(signal.SIGKILL)
            r["proc"].wait(timeout=10)
            meta["killed_pid"] = r["proc"].pid
            time.sleep(kill_plan.get("restart_delay", 0.2))
            meta["restart_at"] = now_iso()
            restart_env = {k: (db_url if v == "__DB_URL__" else v) for k, v in kill_plan["restart_env"].items()}
            rr = start_proc(target + "-restart", kill_plan["restart_argv"], tier_dir / "logs" / f"{target}-restart.log", restart_env)
            roles["engine-restart"] = rr
            meta["restart_pid"] = rr["proc"].pid

        load_results = {}
        for name in [s["name"] for s in load_specs]:
            p = roles[name]["proc"]
            try:
                rc = p.wait(timeout=int(load_specs[0].get("wait_timeout", 3600)))
            except subprocess.TimeoutExpired:
                p.kill()
                rc = -9
            load_results[name] = rc
        meta["load_returncodes"] = load_results

        # stop AI load source
        if ai and "ai" in roles:
            stop_proc(roles["ai"], grace=5)
        if sampler:
            sampler.stop()
        # API metrics snapshot
        try:
            with urllib.request.urlopen(BASE + "/metrics", timeout=5) as resp:
                (tier_dir / "metrics-api.txt").write_bytes(resp.read())
        except Exception as e:
            meta["metrics_error"] = str(e)
        # stop monitor
        if "monitor" in roles:
            stop_proc(roles["monitor"], grace=3)
        if sampler:
            sampler.stop()

        # summarize (waits for quiescence, then DB-derived metrics + reconcile)
        sum_cmd = [BIN_BENCH, "summarize", "--results-dir", str(tier_dir),
                   "--seed-file", str(tier_dir / "seed.json"), "--base-url", BASE,
                   "--reconcile", "--out-dir", str(tier_dir), "--drain-timeout", drain_timeout]
        sum_path = tier_dir / "logs" / "summarize.log"
        with open(sum_path, "wb") as lf:
            try:
                proto = subprocess.run(sum_cmd, stdout=lf, stderr=subprocess.STDOUT, timeout=360)
                sum_rc = proto.returncode
            except subprocess.TimeoutExpired:
                sum_rc = -9
        meta["summarize_rc"] = sum_rc
        meta["summary_exists"] = (tier_dir / "summary.json").exists()
        if background:
            stop_mixed_background(tier_dir, meta, roles)

        # extra queries
        extra = {"queries": {}, "ai_cycles": None}
        price = {"market_id": market_id}
        extra["queries"]["orders_by_origin_status"] = psql(
            db_name,
            f"SELECT origin, status, COALESCE(reject_code,''), COUNT(*) FROM market.orders "
            f"WHERE market_id='{market_id}' GROUP BY 1,2,3 ORDER BY 1,2,3;")
        extra["queries"]["ai_orders"] = psql(
            db_name,
            f"SELECT origin, COUNT(*) FROM market.orders WHERE market_id='{market_id}' GROUP BY 1 ORDER BY 1;")
        extra["queries"]["trades"] = psql(
            db_name,
            f"SELECT COUNT(*), COUNT(*) FILTER (WHERE settled_at IS NULL), "
            f"COALESCE(EXTRACT(EPOCH FROM (MAX(settled_at)-MIN(created_at)))*1000,0) FROM market.trades "
            f"WHERE market_id='{market_id}';")
        if kill_plan:
            ka = meta.get("kill_at", "")
            ra = meta.get("restart_at", "")
            extra["queries"]["first_done_after_restart"] = psql(
                db_name,
                f"SELECT COALESCE(MIN(done_at)::text,'') FROM market.engine_commands "
                f"WHERE market_id='{market_id}' AND done_at IS NOT NULL AND done_at >= '{ra}'::timestamptz;")
            extra["queries"]["first_trade_after_restart"] = psql(
                db_name,
                f"SELECT COALESCE(MIN(created_at)::text,'') FROM market.trades "
                f"WHERE market_id='{market_id}' AND created_at >= '{ra}'::timestamptz;")
            extra["queries"]["pending_at_kill"] = psql(
                db_name,
                f"SELECT COUNT(*) FROM market.engine_commands WHERE market_id='{market_id}' "
                f"AND created_at <= '{ka}'::timestamptz;")
        if extra_sql:
            for k, sql in extra_sql.items():
                extra["queries"][k] = psql(db_name, sql.format(market_id=market_id))
        if ai:
            log_text = ""
            try:
                log_text = (tier_dir / "logs" / "ai.log").read_text(errors="ignore")
            except Exception:
                pass
            cycles = []
            for line in log_text.splitlines():
                if '"msg":"ai cycle"' in line:
                    try:
                        cycles.append(json.loads(line))
                    except Exception:
                        pass
            extra["ai_cycles"] = {
                "count": len(cycles),
                "first": cycles[0]["time"] if cycles else None,
                "last": cycles[-1]["time"] if cycles else None,
                "sum_placed": sum(c.get("placed", 0) for c in cycles),
                "sum_cancelled": sum(c.get("cancelled", 0) for c in cycles),
                "sum_rejected": sum(c.get("rejected", 0) for c in cycles),
                "sum_errors": sum(c.get("errors", 0) for c in cycles),
                "aicount": cycles[-1].get("ais") if cycles else None,
                "sample_last": cycles[-1] if cycles else None,
            }
        write_json(tier_dir / "extra.json", extra)
        meta["extra_file"] = "extra.json"
    except Exception as e:
        meta["error"] = f"{type(e).__name__}: {e}"
    finally:
        if sampler:
            try:
                sampler.stop()
            except Exception:
                pass
        # terminate all roles except already dead ones
        for name, r in list(roles.items()):
            try:
                stop_proc(r, grace=engine_grace)
            except Exception:
                pass
        # cleanup database
        if db_name and os.environ.get("KEEP_DB") != "1":
            try:
                subprocess.run([BIN_BENCH, "cleanup", "--seed-file", str(tier_dir / "seed.json")],
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=60)
            except Exception:
                pass
        meta["ended_at"] = now_iso()
        meta["duration_seconds"] = round(time.time() - t0, 2)
        write_json(tier_dir / "meta.json", meta)
    return meta


def scenario_tiers(scenario):
    """Return ordered list of tier definitions (dicts)."""
    tiers = []
    if scenario == "intake":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "256", "--ai-total", "0", "--seed-shares", "1000000"]
        specs = [(16, 1), (16, 256), (64, 1), (64, 256), (256, 1), (256, 256)]
        for idx, (conc, accts) in enumerate(specs, 1):
            label = f"c{conc}-{'same' if accts == 1 else 'disperse'}"
            def loads_fn(td, conc=conc, accts=accts, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "intake", "--tier", label, "--tier-index", str(idx),
                    "--concurrency", str(conc), "--duration", "10s", "--accounts", str(accts),
                    "--symbols", "8", "--qty", "100", "--buy-ratio", "0", "--cancel-ratio", "0.5",
                    "--market-ratio", "0", "--read-ratio", "0", "--price-mode", "passive",
                    "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn})
    elif scenario == "settlement":
        for idx, (label, accts, qty) in enumerate([
            ("hot-1lot", 2, 100), ("hot-sweep", 2, 5000),
            ("uniform-1lot", 64, 100), ("uniform-sweep", 64, 5000),
        ], 1):
            seed = ["--symbols", "8", "--shards", "4", "--humans", "64", "--ai-total", "0", "--seed-shares", "1000000"]
            def loads_fn(td, accts=accts, qty=qty, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "settlement", "--tier", label, "--tier-index", str(idx),
                    "--concurrency", "8", "--duration", "10s", "--accounts", str(accts),
                    "--symbols", "8", "--qty", str(qty), "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                    "--market-ratio", "0", "--read-ratio", "0", "--price-mode", "mixed",
                    "--price-offset-bps", "100", "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn})
    elif scenario == "human":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "64", "--ai-total", "0", "--seed-shares", "100000"]
        for idx, conc in enumerate([10, 25, 50], 1):
            label = f"c{conc}"
            def loads_fn(td, conc=conc, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "human", "--tier", label, "--tier-index", str(idx),
                    "--concurrency", str(conc), "--duration", "15s", "--accounts", "64",
                    "--symbols", "8", "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                    "--read-ratio", "0.2", "--price-mode", "mixed", "--price-offset-bps", "100",
                    "--think-ms", "500", "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn})
        # open-loop burst 10x for 2 seconds
        def burst_loads(td):
            return [{"name": "load-http", "argv": [
                BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                "--base-url", BASE, "--scenario", "human", "--tier", "burst-10x", "--tier-index", "4",
                "--rate", "20", "--burst-multiplier", "10", "--burst-seconds", "2",
                "--concurrency", "32", "--duration", "10s", "--accounts", "64",
                "--symbols", "8", "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                "--read-ratio", "0.2", "--price-mode", "mixed", "--price-offset-bps", "100",
                "--out", str(td / "runs" / "load-http.json")]}]
        tiers.append({"label": "burst-10x", "index": 4, "seed": seed, "loads": burst_loads})
    elif scenario == "ws":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "256", "--ai-total", "0", "--seed-shares", "1000"]
        combos = []
        for conns in (100, 500, 1000):
            for nch in (1, 5, 10):
                combos.append((conns, nch))
        chan_map = {1: "book.600001", 5: ",".join(f"book.60000{i}" for i in range(1, 6)),
                    10: ",".join([f"book.60000{i}" for i in range(1, 6)] + [f"trades.60000{i}" for i in range(1, 6)])}
        for idx, (conns, nch) in enumerate(combos, 1):
            label = f"c{conns}-ch{nch}"
            def loads_fn(td, conns=conns, nch=nch, idx=idx, label=label):
                channels = chan_map[nch]
                return [
                    {"name": "load-http", "argv": [
                        BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                        "--base-url", BASE, "--scenario", "ws", "--tier", label, "--tier-index", str(idx),
                        "--concurrency", "10", "--duration", "10s", "--accounts", "256",
                        "--symbols", "8", "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                        "--read-ratio", "0", "--price-mode", "mixed", "--price-offset-bps", "100",
                        "--think-ms", "100", "--out", str(td / "runs" / "load-http.json")]},
                    {"name": "load-ws", "argv": [
                        BIN_BENCH, "load", "ws", "--seed-file", str(td / "seed.json"),
                        "--base-url", BASE, "--scenario", "ws", "--tier", label, "--tier-index", str(idx),
                        "--conns", str(conns), "--channels", channels, "--duration", "10s",
                        "--out", str(td / "runs" / "load-ws.json")]},
                ]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn, "seed_shares_note": "1k"})
    elif scenario == "recovery":
        seed = ["--symbols", "4", "--shards", "1", "--humans", "64", "--ai-total", "0", "--seed-shares", "1000000"]
        label = "kill-leader-1shard"
        def loads_fn(td):
            return [{"name": "load-http", "argv": [
                BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                "--base-url", BASE, "--scenario", "recovery", "--tier", label, "--tier-index", "1",
                "--concurrency", "16", "--duration", "14s", "--accounts", "64",
                "--symbols", "4", "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                "--read-ratio", "0", "--price-mode", "mixed", "--price-offset-bps", "100",
                "--out", str(td / "runs" / "load-http.json")]}]
        kill_plan = {
            "target": "engine-0", "at_seconds": 4.0, "restart_delay": 0.2,
            "restart_argv": [BIN_CORE, "engine"],
            "restart_env": {
                "MARKET_DATABASE_URL": "__DB_URL__", "MARKET_ENGINE_ID": "cloud-engine-0",
                "MARKET_ENGINE_SHARDS": "0", "MARKET_ENGINE_POLL_MS": "100",
                "MARKET_ENGINE_BATCH": "100", "MARKET_SNAPSHOT_EVERY": SNAPSHOT_EVERY,
                "MARKET_DB_MAX_CONNS": "16",
            },
        }
        tiers.append({"label": label, "index": 1, "seed": seed, "loads": loads_fn,
                      "engines": 1, "settlers": 1, "kill_plan": kill_plan})
    elif scenario == "recovery-newid":
        seed = ["--symbols", "4", "--shards", "1", "--humans", "64", "--ai-total", "0", "--seed-shares", "1000000"]
        label = "kill-leader-newid-1shard"
        def loads_fn(td):
            return [{"name": "load-http", "argv": [
                BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                "--base-url", BASE, "--scenario", "recovery-newid", "--tier", label, "--tier-index", "1",
                "--concurrency", "8", "--duration", "17s", "--accounts", "64",
                "--symbols", "4", "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                "--read-ratio", "0", "--price-mode", "mixed", "--price-offset-bps", "100",
                "--think-ms", "50", "--out", str(td / "runs" / "load-http.json")]}]
        kill_plan = {
            "target": "engine-0", "at_seconds": 5.0, "restart_delay": 0.2,
            "restart_argv": [BIN_CORE, "engine"],
            "restart_env": {
                "MARKET_DATABASE_URL": "__DB_URL__", "MARKET_ENGINE_ID": "cloud-engine-rto",
                "MARKET_ENGINE_SHARDS": "0", "MARKET_ENGINE_POLL_MS": "100",
                "MARKET_ENGINE_BATCH": "100", "MARKET_SNAPSHOT_EVERY": SNAPSHOT_EVERY,
                "MARKET_DB_MAX_CONNS": "16",
            },
        }
        tiers.append({"label": label, "index": 1, "seed": seed, "loads": loads_fn,
                      "engines": 1, "settlers": 1, "kill_plan": kill_plan})
    elif scenario == "e2e-ai":
        # tier list: (label, ai_count, poll_ms, symbols, shards, humans)
        ai_tiers = [
            ("ai50-t1hz-s10", 50, 1000, 10, 4, 4),
            ("ai100-t1hz-s10", 100, 1000, 10, 4, 4),
            ("ai200-t1hz-s10", 200, 1000, 10, 4, 4),
            ("ai400-t1hz-s10", 400, 1000, 10, 4, 4),
            ("ai800-t1hz-s10", 800, 1000, 10, 4, 4),
            ("ai100-t0.5hz-s10", 100, 2000, 10, 4, 4),
            ("ai100-t2hz-s10", 100, 500, 10, 4, 4),
            ("ai100-t5hz-s10", 100, 200, 10, 4, 4),
            ("ai100-t1hz-s30", 100, 1000, 30, 4, 4),
            ("ai100-t1hz-s100", 100, 1000, 100, 4, 4),
        ]
        for idx, (label, n_ai, poll_ms, symbols, shards, humans) in enumerate(ai_tiers, 1):
            seed = ["--symbols", str(symbols), "--shards", str(shards), "--humans", str(humans),
                    "--ai-total", str(n_ai), "--seed-shares", "1000000"]
            def loads_fn(td, label=label, idx=idx, symbols=symbols):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "e2e-ai", "--tier", label, "--tier-index", str(idx),
                    "--concurrency", "4", "--duration", "20s", "--accounts", "4",
                    "--symbols", str(symbols), "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0",
                    "--market-ratio", "0", "--read-ratio", "0", "--price-mode", "aggressive",
                    "--price-offset-bps", "100", "--think-ms", "100",
                    "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn,
                          "ai": {"poll_ms": poll_ms}, "warmup": 1.0, "ai_wait_cycle": False,
                          "drain_timeout": "240s"})
    elif scenario == "ai-synthetic":
        seed = ["--symbols", "10", "--shards", "4", "--humans", "64", "--ai-total", "0", "--seed-shares", "1000000"]
        for idx, cr in enumerate([0.0, 0.3, 0.7], 1):
            label = f"cancel{int(cr*100)}"
            def loads_fn(td, cr=cr, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "ai-synthetic", "--tier", label, "--tier-index", str(idx),
                    "--concurrency", "8", "--duration", "10s", "--accounts", "64",
                    "--symbols", "10", "--qty", "100", "--buy-ratio", "0.5",
                    "--cancel-ratio", str(cr), "--market-ratio", "0", "--read-ratio", "0",
                    "--price-mode", "mixed", "--price-offset-bps", "100", "--think-ms", "10",
                    "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn})
    elif scenario == "rate-ladder":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "256", "--ai-total", "0", "--seed-shares", "1000000"]
        for idx, rate in enumerate([50, 100, 200, 400, 600, 800], 1):
            label = f"r{rate}"
            def loads_fn(td, rate=rate, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "rate-ladder", "--tier", label, "--tier-index", str(idx),
                    "--rate", str(rate), "--concurrency", "32", "--duration", "15s",
                    "--accounts", "256", "--symbols", "8", "--qty", "100", "--buy-ratio", "0",
                    "--cancel-ratio", "0.5", "--market-ratio", "0", "--read-ratio", "0",
                    "--price-mode", "passive", "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn})
    elif scenario == "tune-shards":
        seed = ["--symbols", "8", "--shards", "1", "--humans", "256", "--ai-total", "0", "--seed-shares", "1000000"]
        for idx, rate in enumerate([400, 600], 1):
            label = f"1shard-r{rate}"
            def loads_fn(td, rate=rate, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "tune-shards", "--tier", label, "--tier-index", str(idx),
                    "--rate", str(rate), "--concurrency", "32", "--duration", "15s",
                    "--accounts", "256", "--symbols", "8", "--qty", "100", "--buy-ratio", "0",
                    "--cancel-ratio", "0.5", "--market-ratio", "0", "--read-ratio", "0",
                    "--price-mode", "passive", "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn,
                          "engines": 1, "settlers": 1})
    elif scenario == "tune-settler":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "64", "--ai-total", "0", "--seed-shares", "1000000"]
        for idx, (label, accts, qty) in enumerate([("hot-1lot-1settler", 2, 100), ("uniform-1lot-1settler", 64, 100)], 1):
            def loads_fn(td, accts=accts, qty=qty, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "tune-settler", "--tier", label, "--tier-index", str(idx),
                    "--concurrency", "8", "--duration", "10s", "--accounts", str(accts),
                    "--symbols", "8", "--qty", str(qty), "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                    "--market-ratio", "0", "--read-ratio", "0", "--price-mode", "mixed",
                    "--price-offset-bps", "100", "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn,
                          "engines": 4, "settlers": 1, "settler_shards": False})
    elif scenario == "soak":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "64", "--ai-total", "0", "--seed-shares", "1000000"]
        label = "human25-ai0-30m"
        def loads_fn(td):
            return [{"name": "load-http", "argv": [
                BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                "--base-url", BASE, "--scenario", "soak", "--tier", label, "--tier-index", "1",
                "--concurrency", "25", "--duration", "1800s", "--accounts", "64",
                "--symbols", "8", "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                "--read-ratio", "0.2", "--price-mode", "mixed", "--price-offset-bps", "100",
                "--think-ms", "500", "--out", str(td / "runs" / "load-http.json")]}]
        tiers.append({"label": label, "index": 1, "seed": seed, "loads": loads_fn,
                      "warmup": 1.0, "drain_timeout": "300s",
                      "engine_grace": 10.0})
    elif scenario == "rate-r360":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "256", "--ai-total", "0", "--seed-shares", "1000000"]
        label = "r360"
        def loads_fn(td):
            return [{"name": "load-http", "argv": [
                BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                "--base-url", BASE, "--scenario", "rate-r360", "--tier", label, "--tier-index", "1",
                "--rate", "360", "--concurrency", "32", "--duration", "15s",
                "--accounts", "256", "--symbols", "8", "--qty", "100", "--buy-ratio", "0",
                "--cancel-ratio", "0.5", "--market-ratio", "0", "--read-ratio", "0",
                "--price-mode", "passive", "--out", str(td / "runs" / "load-http.json")]}]
        tiers.append({"label": label, "index": 1, "seed": seed, "loads": loads_fn,
                      "note": "S3c independent control for r360"})
    elif scenario == "mixed-rate":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "256", "--ai-total", "0", "--seed-shares", "1000000"]
        for idx, rate in [(1, 360), (5, 600), (6, 800)]:
            label = f"r{rate}"
            def loads_fn(td, rate=rate, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "mixed-rate", "--tier", label, "--tier-index", str(idx),
                    "--rate", str(rate), "--concurrency", "32", "--duration", "15s",
                    "--accounts", "256", "--symbols", "8", "--qty", "100", "--buy-ratio", "0",
                    "--cancel-ratio", "0.5", "--market-ratio", "0", "--read-ratio", "0",
                    "--price-mode", "passive", "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn,
                          "background": {"warmup_s": 5.0}})
    elif scenario == "mixed-human":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "64", "--ai-total", "0", "--seed-shares", "100000"]
        for idx, conc in [(1, 10), (2, 25), (3, 50)]:
            label = f"c{conc}"
            def loads_fn(td, conc=conc, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "mixed-human", "--tier", label, "--tier-index", str(idx),
                    "--concurrency", str(conc), "--duration", "15s", "--accounts", "64",
                    "--symbols", "8", "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                    "--read-ratio", "0.2", "--price-mode", "mixed", "--price-offset-bps", "100",
                    "--think-ms", "500", "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn,
                          "background": {"warmup_s": 5.0}})
    elif scenario == "mixed-settlement":
        seed = ["--symbols", "10", "--shards", "4", "--humans", "64", "--ai-total", "0", "--seed-shares", "1000000"]
        label = "cancel30"
        def loads_fn(td):
            return [{"name": "load-http", "argv": [
                BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                "--base-url", BASE, "--scenario", "mixed-settlement", "--tier", label, "--tier-index", "2",
                "--concurrency", "8", "--duration", "10s", "--accounts", "64",
                "--symbols", "10", "--qty", "100", "--buy-ratio", "0.5",
                "--cancel-ratio", "0.3", "--market-ratio", "0", "--read-ratio", "0",
                "--price-mode", "mixed", "--price-offset-bps", "100", "--think-ms", "10",
                "--out", str(td / "runs" / "load-http.json")]}]
        tiers.append({"label": label, "index": 2, "seed": seed, "loads": loads_fn,
                      "background": {"warmup_s": 5.0}})
    elif scenario == "mixed-ai":
        ai_tiers = [
            (2, "ai100-t1hz-s10", 100, 1000, 10),
            (3, "ai200-t1hz-s10", 200, 1000, 10),
            (4, "ai400-t1hz-s10", 400, 1000, 10),
            (5, "ai800-t1hz-s10", 800, 1000, 10),
            (9, "ai100-t1hz-s30", 100, 1000, 30),
        ]
        for idx, label, n_ai, poll_ms, symbols in ai_tiers:
            seed = ["--symbols", str(symbols), "--shards", "4", "--humans", "4",
                    "--ai-total", str(n_ai), "--seed-shares", "1000000"]
            def loads_fn(td, label=label, idx=idx, symbols=symbols):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "mixed-ai", "--tier", label, "--tier-index", str(idx),
                    "--concurrency", "4", "--duration", "20s", "--accounts", "4",
                    "--symbols", str(symbols), "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0",
                    "--market-ratio", "0", "--read-ratio", "0", "--price-mode", "aggressive",
                    "--price-offset-bps", "100", "--think-ms", "100",
                    "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn,
                          "ai": {"poll_ms": poll_ms}, "warmup": 1.0, "ai_wait_cycle": False,
                          "drain_timeout": "240s", "background": {"warmup_s": 5.0}})
    elif scenario == "mixed-soak":
        seed = ["--symbols", "8", "--shards", "4", "--humans", "64", "--ai-total", "0", "--seed-shares", "1000000"]
        label = "human25-ai0-30m"
        def loads_fn(td):
            return [{"name": "load-http", "argv": [
                BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                "--base-url", BASE, "--scenario", "mixed-soak", "--tier", label, "--tier-index", "1",
                "--concurrency", "25", "--duration", "1800s", "--accounts", "64",
                "--symbols", "8", "--qty", "100", "--buy-ratio", "0.5", "--cancel-ratio", "0.1",
                "--read-ratio", "0.2", "--price-mode", "mixed", "--price-offset-bps", "100",
                "--think-ms", "500", "--out", str(td / "runs" / "load-http.json")]}]
        tiers.append({"label": label, "index": 1, "seed": seed, "loads": loads_fn,
                      "warmup": 1.0, "drain_timeout": "300s",
                      "engine_grace": 10.0, "background": {"warmup_s": 5.0}})
    elif scenario == "mixed-rate-lower":
        # S3d supplementary diagnostics (below S3c r360): same load as mixed-rate.
        seed = ["--symbols", "8", "--shards", "4", "--humans", "256", "--ai-total", "0", "--seed-shares", "1000000"]
        for idx, rate in enumerate([100, 150, 200, 250, 300], 1):
            label = f"r{rate}"
            def loads_fn(td, rate=rate, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "mixed-rate-lower", "--tier", label, "--tier-index", str(idx),
                    "--rate", str(rate), "--concurrency", "32", "--duration", "15s",
                    "--accounts", "256", "--symbols", "8", "--qty", "100", "--buy-ratio", "0",
                    "--cancel-ratio", "0.5", "--market-ratio", "0", "--read-ratio", "0",
                    "--price-mode", "passive", "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn,
                          "background": {"warmup_s": 5.0}})
    elif scenario == "mixed-settlement-ladder":
        # S3d supplementary diagnostics: open-loop action rate ladder, same
        # settlement fixture as mixed-settlement/cancel30.
        seed = ["--symbols", "10", "--shards", "4", "--humans", "64", "--ai-total", "0", "--seed-shares", "1000000"]
        for idx, rate in enumerate([100, 150, 200, 250], 1):
            label = f"rate{rate}"
            def loads_fn(td, rate=rate, idx=idx, label=label):
                return [{"name": "load-http", "argv": [
                    BIN_BENCH, "load", "http", "--seed-file", str(td / "seed.json"),
                    "--base-url", BASE, "--scenario", "mixed-settlement-ladder", "--tier", label, "--tier-index", str(idx),
                    "--rate", str(rate), "--concurrency", "32", "--duration", "10s",
                    "--accounts", "64", "--symbols", "10", "--qty", "100", "--buy-ratio", "0.5",
                    "--cancel-ratio", "0.3", "--market-ratio", "0", "--read-ratio", "0",
                    "--price-mode", "mixed", "--price-offset-bps", "100",
                    "--out", str(td / "runs" / "load-http.json")]}]
            tiers.append({"label": label, "index": idx, "seed": seed, "loads": loads_fn,
                          "background": {"warmup_s": 5.0}})
    return tiers


def main():
    if len(sys.argv) < 3:
        print(__doc__)
        sys.exit(2)
    out_root = Path(sys.argv[1])
    scenario = sys.argv[2]
    wanted = set(sys.argv[3:])
    if scenario in MIXED_SCENARIOS or scenario == "background-only":
        ok, info = wait_app_ready(timeout=90)
        if not ok:
            print("APP_NOT_READY", json.dumps(info, ensure_ascii=False), flush=True)
            sys.exit(1)
        print(f"app_ready={json.dumps(info, ensure_ascii=False)}", flush=True)
    if scenario == "background-only":
        meta = run_background_only(out_root, duration_s=BG_ONLY_DURATION)
        print(json.dumps({k: meta.get(k) for k in (
            "scenario", "tier", "error", "background_rc", "background_exists",
            "duration_seconds")}, ensure_ascii=False), flush=True)
        if meta.get("error"):
            print("TIER_ERROR", meta.get("error"), flush=True)
        return
    tiers = scenario_tiers(scenario)
    if wanted:
        tiers = [t for t in tiers if t["label"] in wanted]
    print(f"scenario={scenario} tiers={[t['label'] for t in tiers]} out_root={out_root}", flush=True)
    for t in tiers:
        print(f"=== {scenario}/{t['label']} ===", flush=True)
        ai = t.get("ai")
        if ai:
            ai = dict(ai)
        loads_fn = t["loads"]
        meta = run_tier(
            out_root, scenario, t["label"], t["index"], t["seed"], loads_fn,
            engines=t.get("engines", 4), settlers=t.get("settlers", 4),
            ai=ai, warmup=t.get("warmup", 1.0), kill_plan=t.get("kill_plan"),
            note=t.get("note", ""), engine_grace=t.get("engine_grace", 5.0),
            drain_timeout=t.get("drain_timeout", "240s"),
            ai_wait_cycle=t.get("ai_wait_cycle", False),
            settler_shards=t.get("settler_shards", True),
            background=t.get("background"),
        )
        print(json.dumps({k: meta.get(k) for k in ("scenario", "tier", "error", "seed_rc", "summarize_rc", "summary_exists", "background_exists", "duration_seconds")}, ensure_ascii=False), flush=True)
        if meta.get("error"):
            print("TIER_ERROR", meta.get("error"), flush=True)


if __name__ == "__main__":
    main()
