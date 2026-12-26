#!/usr/bin/env python3
"""P6-Sm S4c dual-node smoke test (runs on Node A, stdlib only).

Checks the deployed two-node stack through the LB (and directly against each
node's private API): health, API reads, HTTP + WS load, per-node request
counters, role leases / engine shard leaders, close / settle idempotency,
summarize --reconcile (0 breaks hard gate) and backup dump verification.
Writes results under /opt/quantsage/s4/results/s4c-smoke-<UTC>/ and never
prints tokens or secrets.
"""
import argparse
import datetime
import json
import os
import re
import shutil
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

S4_HOME = Path(os.environ.get("S4_HOME", "/opt/quantsage/s4"))
ENV_FILE = Path(os.environ.get("S4_ENV_FILE", str(S4_HOME / "config" / "s4.env")))
MARKET_BENCH = S4_HOME / "bin" / "market-bench"
BACKUP_SH = S4_HOME / "scripts" / "backup.sh"

SINGLETON_ROLES = [
    ("controller", "controller"),
    ("ai", "ai"),
    ("surveillance", "surveillance"),
    ("strategy", "strategy"),
    ("reconciler", "reconciler"),
    ("ws_relay", "relay"),
]


class SmokeFail(Exception):
    pass


def utc_now():
    return datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_env(path):
    out = {}
    for line in Path(path).read_text().splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        out[k.strip()] = v.strip()
    return out


def parse_ts(s):
    try:
        return datetime.datetime.fromisoformat(s.replace("Z", "+00:00"))
    except Exception:
        return None


def http_text(method, url, token=None, body=None, timeout=30):
    data = None
    headers = {"Accept": "application/json, text/plain, */*"}
    if token:
        headers["Authorization"] = "Bearer " + token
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


def http_json(method, url, token=None, body=None, timeout=30):
    st, text = http_text(method, url, token=token, body=body, timeout=timeout)
    try:
        parsed = json.loads(text) if text else None
    except Exception:
        parsed = None
    return st, parsed, text


def save_json(path, obj, mode=None):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(obj, indent=2, sort_keys=True) + "\n")
    if mode is not None:
        os.chmod(path, mode)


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


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--lb-url", required=True)
    ap.add_argument("--results-dir", default="")
    ap.add_argument("--http-duration", default="10s")
    ap.add_argument("--ws-duration", default="8s")
    ap.add_argument("--skip-backup", action="store_true")
    args = ap.parse_args()

    lb = args.lb_url.strip().rstrip("/")
    if not (lb.startswith("http://") or lb.startswith("https://")):
        print("--lb-url must start with http:// or https://", file=sys.stderr)
        return 2
    stamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    results = Path(args.results_dir) if args.results_dir else S4_HOME / "results" / ("s4c-smoke-" + stamp)
    runs_dir = results / "runs"
    evidence_dir = results / "evidence"
    logs_dir = results / "logs"
    for d in (results, runs_dir, evidence_dir, logs_dir):
        d.mkdir(parents=True, exist_ok=True)
    os.chmod(results, 0o700)

    summary = {
        "schema_version": 1,
        "started_at": utc_now(),
        "lb_url": lb,
        "checks": {},
        "status": "running",
    }

    def check(name, cond, detail):
        ok = bool(cond)
        summary["checks"][name] = {"passed": ok, "detail": detail}
        print("[%s] %s: %s" % ("PASS" if ok else "FAIL", name, detail), flush=True)
        if not ok:
            raise SmokeFail("%s: %s" % (name, detail))

    try:
        env = parse_env(ENV_FILE)
        node_a_ip = env.get("S4_NODE_A_IP", "")
        node_b_ip = env.get("S4_NODE_B_IP", "")
        seed_path = Path(env.get("S4_SEED_FILE", ""))
        if not node_a_ip or not node_b_ip:
            raise SmokeFail("S4_NODE_A_IP / S4_NODE_B_IP missing in %s" % ENV_FILE)
        if not seed_path.is_file():
            raise SmokeFail("seed file missing: %s" % seed_path)
        seed = json.loads(seed_path.read_text())
        market_id = seed["market_id"]
        admin_token = seed["admin_token"]
        user_token = seed["humans"][0]["token"]
        symbols = seed.get("symbols", [])
        humans = seed.get("humans", [])
        expected_shards = sorted({int(s["shard_id"]) for s in symbols})
        summary["market_id"] = market_id
        summary["database_name"] = seed.get("database_name", "")
        summary["expected_shards"] = expected_shards
        shutil.copyfile(seed_path, results / "seed.json")
        os.chmod(results / "seed.json", 0o600)

        base_a = "http://%s:8090" % node_a_ip
        base_b = "http://%s:8090" % node_b_ip

        def save_evidence(name, obj):
            save_json(evidence_dir / name, obj)

        # 1. Health: direct node APIs + LB (wait for LB health check to mark both healthy).
        deadline = time.time() + 60
        last = {}
        while time.time() < deadline:
            st_ra, txt_ra = http_text("GET", base_a + "/readyz")
            st_rb, txt_rb = http_text("GET", base_b + "/readyz")
            st_lb, txt_lb = http_text("GET", lb + "/readyz")
            last = {
                "node_a_readyz": [st_ra, txt_ra.strip()],
                "node_b_readyz": [st_rb, txt_rb.strip()],
                "lb_readyz": [st_lb, txt_lb.strip()],
            }
            if st_ra == 200 and st_rb == 200 and st_lb == 200:
                break
            time.sleep(1)
        save_evidence("health.json", last)
        check("node_a_readyz", last["node_a_readyz"][0] == 200, "status=%s" % last["node_a_readyz"][0])
        check("node_b_readyz", last["node_b_readyz"][0] == 200, "status=%s" % last["node_b_readyz"][0])
        check("lb_readyz", last["lb_readyz"][0] == 200, "status=%s" % last["lb_readyz"][0])
        st_a, _ = http_text("GET", base_a + "/healthz")
        st_b, _ = http_text("GET", base_b + "/healthz")
        check("node_healthz", st_a == 200 and st_b == 200, "node_a=%s node_b=%s" % (st_a, st_b))

        # 2. API market read direct on A / B and through LB.
        api_checks = {}
        for label, base in (("node_a", base_a), ("node_b", base_b), ("lb", lb)):
            st, parsed, text = http_json("GET", base + "/api/v1/market/markets", token=user_token)
            contains = market_id in text
            api_checks[label] = {"status": st, "contains_market_id": contains}
            check("api_markets_" + label, st == 200 and contains, "status=%s contains=%s" % (st, contains))
        save_evidence("api-markets.json", api_checks)

        # 3. Metrics before LB load (to prove both nodes served LB traffic).
        metrics_before = {}
        for label, base in (("node_a", base_a), ("node_b", base_b)):
            st, text = http_text("GET", base + "/metrics")
            if st != 200:
                raise SmokeFail("metrics %s status=%s" % (label, st))
            (evidence_dir / ("metrics-before-%s.txt" % label.replace("_", "-"))).write_text(text)
            metrics_before[label] = non_health_requests(text)
        summary["metrics_before"] = metrics_before

        # 4. HTTP + WS load through LB, overlapping.
        max_http_syms = min(8, len(symbols))
        max_ws_syms = min(4, len(symbols))
        http_out = runs_dir / "load-http.json"
        ws_out = runs_dir / "load-ws.json"
        http_cmd = [
            str(MARKET_BENCH), "load", "http",
            "--seed-file", str(seed_path), "--base-url", lb,
            "--scenario", "s4c-smoke", "--tier", "smoke", "--tier-index", "0",
            "--duration", args.http_duration, "--concurrency", "4",
            "--accounts", str(min(4, len(humans))), "--symbols", str(max_http_syms),
            "--cancel-ratio", "0.2", "--read-ratio", "0.2", "--buy-ratio", "0.6",
            "--price-mode", "mixed", "--out", str(http_out),
        ]
        ws_cmd = [
            str(MARKET_BENCH), "load", "ws",
            "--seed-file", str(seed_path), "--base-url", lb,
            "--scenario", "s4c-smoke", "--tier", "smoke", "--tier-index", "0",
            "--conns", "4", "--symbols", str(max_ws_syms),
            "--duration", args.ws_duration, "--out", str(ws_out),
        ]
        http_log = open(logs_dir / "load-http.log", "wb")
        ws_log = open(logs_dir / "load-ws.log", "wb")
        p_http = subprocess.Popen(http_cmd, stdout=http_log, stderr=subprocess.STDOUT)
        time.sleep(1.0)
        p_ws = subprocess.Popen(ws_cmd, stdout=ws_log, stderr=subprocess.STDOUT)
        time.sleep(2.0)
        st_rl, rl_during, _ = http_json("GET", lb + "/api/v1/admin/market/role-leases", token=admin_token)
        st_es, es_during, _ = http_json("GET", lb + "/api/v1/admin/market/markets/%s/engine-status" % market_id, token=admin_token)
        save_evidence("role-leases-during.json", {"status": st_rl, "body": rl_during})
        save_evidence("engine-status-during.json", {"status": st_es, "body": es_during})
        rc_http = p_http.wait(timeout=90)
        rc_ws = p_ws.wait(timeout=90)
        http_log.close()
        ws_log.close()
        base_detail = "http_rc=%s ws_rc=%s" % (rc_http, rc_ws)
        if rc_http != 0 or rc_ws != 0:
            for f in ("load-http.log", "load-ws.log"):
                p = logs_dir / f
                if p.exists():
                    base_detail += " | %s=%s" % (f, p.read_text(errors="replace")[-300:])
        check("load_commands_exit_zero", rc_http == 0 and rc_ws == 0, base_detail)
        if not http_out.is_file() or not ws_out.is_file():
            raise SmokeFail("load result JSON missing")
        http_res = json.loads(http_out.read_text())
        ws_res = json.loads(ws_out.read_text())
        hr = http_res.get("requests", {})
        wc = ws_res.get("conns", {})
        wm = ws_res.get("messages", {})
        summary["http_load"] = {
            "total": hr.get("total"), "errors": hr.get("errors"),
            "error_rate": hr.get("error_rate"), "submit": hr.get("submit"),
            "cancel": hr.get("cancel"), "read": hr.get("read"),
            "business_rejects": hr.get("business_rejects"),
        }
        summary["ws_load"] = {
            "conns": wc, "messages": wm,
            "fanout_ms": ws_res.get("fanout_ms"),
        }
        check("http_load_no_errors",
              (hr.get("total") or 0) > 0 and (hr.get("errors") or 0) == 0,
              "total=%s errors=%s submit=%s cancel=%s read=%s" % (
                  hr.get("total"), hr.get("errors"), hr.get("submit"), hr.get("cancel"), hr.get("read")))
        check("ws_load_ok",
              wc.get("requested") == 4 and wc.get("connected") == 4 and (wc.get("failed") or 0) == 0
              and (wm.get("errors") or 0) == 0 and (wm.get("snapshot") or 0) > 0
              and (wm.get("delta") or 0) > 0 and (wm.get("resync_required") or 0) == 0,
              "connected=%s failed=%s snapshot=%s delta=%s resync=%s errors=%s" % (
                  wc.get("connected"), wc.get("failed"), wm.get("snapshot"), wm.get("delta"),
                  wm.get("resync_required"), wm.get("errors")))

        # 5. Metrics immediately after LB load: both nodes handled LB traffic.
        # (Captured before the direct-to-node checks below.)
        metrics_after = {}
        for label, base in (("node_a", base_a), ("node_b", base_b)):
            st, text = http_text("GET", base + "/metrics")
            if st != 200:
                raise SmokeFail("metrics %s status=%s" % (label, st))
            (evidence_dir / ("metrics-after-%s.txt" % label.replace("_", "-"))).write_text(text)
            metrics_after[label] = non_health_requests(text)
        summary["metrics_after"] = metrics_after
        delta_a = metrics_after["node_a"] - metrics_before["node_a"]
        delta_b = metrics_after["node_b"] - metrics_before["node_b"]
        summary["metrics_delta"] = {"node_a": delta_a, "node_b": delta_b}
        check("lb_traffic_reached_both_nodes", delta_a > 0 and delta_b > 0,
              "node_a_delta=%s node_b_delta=%s" % (delta_a, delta_b))

        # Direct WS checks on each node (snapshot works on both node APIs).
        direct_ws = {}
        for label, base in (("node_a", base_a), ("node_b", base_b)):
            out = evidence_dir / ("ws-direct-%s.json" % label.replace("_", "-"))
            cmd = [
                str(MARKET_BENCH), "load", "ws",
                "--seed-file", str(seed_path), "--base-url", base,
                "--scenario", "s4c-direct", "--tier", label, "--tier-index", "0",
                "--conns", "1", "--symbols", "1", "--duration", "3s", "--out", str(out),
            ]
            cp = subprocess.run(cmd, capture_output=True, text=True, timeout=60)
            (logs_dir / ("ws-direct-%s.log" % label.replace("_", "-"))).write_text(cp.stdout + cp.stderr)
            if cp.returncode != 0 or not out.is_file():
                direct_ws[label] = {"rc": cp.returncode, "error": "failed"}
                check("direct_ws_" + label, False, "rc=%s" % cp.returncode)
                continue
            res = json.loads(out.read_text())
            conns = res.get("conns", {})
            msgs = res.get("messages", {})
            ok = conns.get("connected") == 1 and (conns.get("failed") or 0) == 0 \
                and (msgs.get("errors") or 0) == 0 and (msgs.get("snapshot") or 0) > 0
            direct_ws[label] = {"rc": cp.returncode, "conns": conns, "messages": msgs}
            check("direct_ws_" + label, ok,
                  "connected=%s failed=%s snapshot=%s errors=%s" % (
                      conns.get("connected"), conns.get("failed"), msgs.get("snapshot"), msgs.get("errors")))
        summary["direct_ws"] = direct_ws

        # 6. Leader / lease verification.
        st, lease_body, lease_text = http_json("GET", lb + "/api/v1/admin/market/role-leases", token=admin_token)
        check("role_leases_http", st == 200 and isinstance(lease_body, dict), "status=%s" % st)
        items = lease_body.get("items", [])
        now = datetime.datetime.now(datetime.timezone.utc)

        def active_rows(role_name):
            rows = []
            for row in items:
                if row.get("role") != role_name:
                    continue
                exp = parse_ts(row.get("expires_at") or "")
                if exp is not None and exp > now - datetime.timedelta(seconds=1):
                    rows.append(row)
            return rows

        leader_map = {}
        for role_name, id_prefix in SINGLETON_ROLES:
            rows = active_rows(role_name)
            if len(rows) != 1:
                check("role_lease_" + role_name, False, "active_rows=%d (want 1)" % len(rows))
            row = rows[0]
            leader_id = row.get("leader_id", "")
            pat = re.compile(r"^%s-(node-a|node-b)$" % re.escape(id_prefix))
            ok = bool(pat.match(leader_id))
            leader_map[role_name] = {"leader_id": leader_id, "epoch": row.get("epoch"), "expires_at": row.get("expires_at")}
            check("role_lease_" + role_name, ok, "leader_id=%s epoch=%s" % (leader_id, row.get("epoch")))

        settler_rows = []
        for row in items:
            if row.get("role") != "settler":
                continue
            exp = parse_ts(row.get("expires_at") or "")
            if exp is not None and exp > now - datetime.timedelta(seconds=1):
                if not re.match(r"^settler-(node-a|node-b)$", row.get("leader_id", "")):
                    check("settler_leader_id", False, "unexpected leader_id=%s" % row.get("leader_id"))
                settler_rows.append({
                    "market_id": row.get("market_id"), "shard_id": row.get("shard_id"),
                    "leader_id": row.get("leader_id"), "epoch": row.get("epoch"),
                })
        # The dynamic settler releases leases when no tasks are pending; this is
        # expected and recorded for evidence rather than required to be non-empty.
        summary["settler_active_rows"] = settler_rows
        summary["leader_map"] = leader_map
        save_evidence("role-leases.json", {"items": items})

        es_body = None
        es_deadline = time.time() + 30
        while time.time() < es_deadline:
            st, es_body, _ = http_json("GET", lb + "/api/v1/admin/market/markets/%s/engine-status" % market_id, token=admin_token)
            if st == 200 and isinstance(es_body, dict):
                shard_pending = sum(int(s.get("pending_commands") or 0) for s in (es_body.get("shards") or []))
                if (shard_pending == 0 and es_body.get("pending_settlement_tasks") == 0
                        and es_body.get("failed_settlement_tasks") == 0):
                    break
            time.sleep(0.5)
        check("engine_status_http", st == 200 and isinstance(es_body, dict), "status=%s" % st)
        save_evidence("engine-status.json", es_body)
        shards = es_body.get("shards") or []
        by_shard = {int(s.get("shard_id")): s for s in shards}
        check("engine_status_shards_present",
              sorted(by_shard.keys()) == expected_shards,
              "shards=%s expected=%s" % (sorted(by_shard.keys()), expected_shards))
        engine_map = {}
        for sid in expected_shards:
            sh = by_shard[sid]
            leader_id = sh.get("leader_id", "")
            suffix = "01" if sid in (0, 1) else ("23" if sid in (2, 3) else "")
            pat = re.compile(r"^engine-(node-a|node-b)-%s$" % re.escape(suffix)) if suffix else re.compile(r"^engine-(node-a|node-b)-")
            ok = bool(pat.match(leader_id)) and int(sh.get("epoch") or 0) >= 1
            engine_map[str(sid)] = {
                "leader_id": leader_id, "epoch": sh.get("epoch"),
                "last_seq": sh.get("last_seq"), "pending_commands": sh.get("pending_commands"),
            }
            check("engine_shard_%d_leader" % sid, ok, "leader_id=%s epoch=%s" % (leader_id, sh.get("epoch")))
        check("engine_status_no_pending",
              (es_body.get("pending_settlement_tasks") or 0) == 0
              and (es_body.get("failed_settlement_tasks") or 0) == 0
              and all((s.get("pending_commands") or 0) == 0 for s in shards),
              "pending_settlement=%s failed_settlement=%s" % (
                  es_body.get("pending_settlement_tasks"), es_body.get("failed_settlement_tasks")))
        summary["engine_shards"] = engine_map

        # 7. Close day twice (idempotent).
        close_url = lb + "/api/v1/admin/market/markets/%s/close" % market_id
        st1, close1, _ = http_json("POST", close_url, token=admin_token, timeout=45)
        save_evidence("close-1.json", {"status": st1, "body": close1})
        rec1 = (close1 or {}).get("reconciliation") or {}
        check("close_first",
              st1 == 200 and (close1 or {}).get("phase") == "closed"
              and (close1 or {}).get("status") == "closed"
              and (close1 or {}).get("is_last_day") is True
              and (close1 or {}).get("replayed") is not True
              and rec1.get("passed") is True and len(rec1.get("breaks") or []) == 0,
              "status=%s phase=%s is_last_day=%s replayed=%s rec=%s breaks=%s" % (
                  st1, (close1 or {}).get("phase"), (close1 or {}).get("is_last_day"),
                  (close1 or {}).get("replayed"), rec1.get("passed"), len(rec1.get("breaks") or [])))
        st2, close2, _ = http_json("POST", close_url, token=admin_token, timeout=45)
        save_evidence("close-2.json", {"status": st2, "body": close2})
        check("close_replay",
              st2 == 200 and (close2 or {}).get("replayed") is True
              and (close2 or {}).get("trade_date") == (close1 or {}).get("trade_date"),
              "status=%s replayed=%s trade_date=%s" % (
                  st2, (close2 or {}).get("replayed"), (close2 or {}).get("trade_date")))
        summary["close"] = {"trade_date": (close1 or {}).get("trade_date"),
                            "reconciliation_run_id": rec1.get("run_id"),
                            "equity_rows": (close1 or {}).get("equity_rows")}

        # 8. Settle season twice (idempotent) + settlement report.
        settle_url = lb + "/api/v1/admin/market/markets/%s/settle" % market_id
        st1, settle1, _ = http_json("POST", settle_url, token=admin_token, timeout=60)
        save_evidence("settle-1.json", {"status": st1, "body": settle1})
        s1 = settle1 or {}
        check("settle_first",
              st1 == 200 and s1.get("status") == "settled"
              and bool(s1.get("settlement_id")) and bool(s1.get("report_hash"))
              and bool(s1.get("leaderboard_snapshot_id")) and s1.get("replayed") is not True,
              "status=%s settlement_id=%s replayed=%s" % (
                  st1, bool(s1.get("settlement_id")), s1.get("replayed")))
        st2, settle2, _ = http_json("POST", settle_url, token=admin_token, timeout=60)
        save_evidence("settle-2.json", {"status": st2, "body": settle2})
        s2 = settle2 or {}
        check("settle_replay",
              st2 == 200 and s2.get("replayed") is True
              and s2.get("settlement_id") == s1.get("settlement_id")
              and s2.get("report_hash") == s1.get("report_hash"),
              "status=%s replayed=%s same_hash=%s" % (
                  st2, s2.get("replayed"), s2.get("report_hash") == s1.get("report_hash")))
        st_rep, rep, _ = http_json("GET", lb + "/api/v1/market/%s/settlement-report" % market_id, token=user_token)
        save_evidence("settlement-report-summary.json", {
            "status": st_rep,
            "settlement_id": (rep or {}).get("settlement_id"),
            "report_hash": (rep or {}).get("report_hash"),
        })
        check("settlement_report",
              st_rep == 200 and (rep or {}).get("settlement_id") == s1.get("settlement_id")
              and (rep or {}).get("report_hash") == s1.get("report_hash"),
              "status=%s matches=%s" % (st_rep, (rep or {}).get("report_hash") == s1.get("report_hash")))
        summary["settlement"] = {
            "settlement_id": s1.get("settlement_id"),
            "report_hash": s1.get("report_hash"),
            "leaderboard_snapshot_id": s1.get("leaderboard_snapshot_id"),
            "reconciliation_run_id": s1.get("reconciliation_run_id"),
        }

        # 9. summarize --reconcile (hard gate: passed=true, breaks=0).
        sum_log = logs_dir / "summarize.log"
        with open(sum_log, "wb") as fh:
            cp = subprocess.run([
                str(MARKET_BENCH), "summarize",
                "--seed-file", str(seed_path), "--results-dir", str(results),
                "--base-url", lb, "--reconcile", "--out-dir", str(results),
                "--drain-timeout", "90s",
            ], stdout=fh, stderr=subprocess.STDOUT, timeout=180)
        check("summarize_exit_zero", cp.returncode == 0,
              "rc=%s log=%s" % (cp.returncode, sum_log.read_text(errors="replace")[-300:]))
        summary_path = results / "summary.json"
        if not summary_path.is_file():
            raise SmokeFail("summary.json missing after summarize")
        sum_doc = json.loads(summary_path.read_text())
        rec = sum_doc.get("reconciliation") or {}
        check("reconcile_zero_breaks",
              rec.get("passed") is True and rec.get("breaks") == 0 and bool(rec.get("run_id")),
              "run_id=%s status=%s passed=%s breaks=%s" % (
                  rec.get("run_id"), rec.get("status"), rec.get("passed"), rec.get("breaks")))
        summary["reconciliation"] = {
            "run_id": rec.get("run_id"), "status": rec.get("status"),
            "passed": rec.get("passed"), "breaks": rec.get("breaks"),
        }

        # 10. Backup dump + sha256 + pg_restore --list verification.
        if args.skip_backup:
            summary["backup"] = {"skipped": True}
        else:
            backup_log = logs_dir / "backup.log"
            cp = subprocess.run(["bash", str(BACKUP_SH)], capture_output=True, text=True, timeout=120)
            backup_log.write_text(cp.stdout + cp.stderr)
            check("backup_exit_zero", cp.returncode == 0,
                  "rc=%s out_tail=%s" % (cp.returncode, (cp.stdout + cp.stderr)[-300:]))
            kv = {}
            for line in cp.stdout.splitlines():
                if "=" in line:
                    k, v = line.split("=", 1)
                    kv[k.strip()] = v.strip()
            check("backup_verified",
                  kv.get("pg_restore_list") == "ok" and bool(kv.get("backup_dir"))
                  and bool(kv.get("sha256")) and kv.get("size_bytes") not in (None, "", "0"),
                  "backup_dir=%s size_bytes=%s sha256=%s" % (
                      kv.get("backup_dir"), kv.get("size_bytes"), kv.get("sha256")))
            bdir = Path(kv.get("backup_dir", ""))
            if (bdir / "manifest.txt").is_file():
                shutil.copyfile(bdir / "manifest.txt", evidence_dir / "backup-manifest.txt")
            summary["backup"] = {
                "backup_dir": kv.get("backup_dir"), "size_bytes": kv.get("size_bytes"),
                "sha256": kv.get("sha256"), "schema_version": kv.get("schema_version"),
                "pg_restore_list": kv.get("pg_restore_list"),
            }

        summary["status"] = "passed"
        print("SMOKE_STATUS=passed", flush=True)
        rc = 0
    except SmokeFail as e:
        summary["status"] = "failed"
        summary["error"] = str(e)
        print("SMOKE_FAILED: %s" % e, file=sys.stderr, flush=True)
        print("SMOKE_STATUS=failed", flush=True)
        rc = 1
    except Exception as e:
        summary["status"] = "failed"
        summary["error"] = "%s: %s" % (type(e).__name__, e)
        print("SMOKE_FAILED: %s" % summary["error"], file=sys.stderr, flush=True)
        print("SMOKE_STATUS=failed", flush=True)
        rc = 1
    finally:
        summary["ended_at"] = utc_now()
        save_json(results / "smoke-summary.json", summary)
        print("results_dir=%s" % results, flush=True)
    return rc


if __name__ == "__main__":
    sys.exit(main())
