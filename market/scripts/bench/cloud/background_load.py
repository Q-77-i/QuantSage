#!/usr/bin/env python3
"""P6-Sm S3c fixed mixed-scenario background load (cloud-side benchmark tool).

Drives the existing QuantSage stack on the same 8C16G host:
  1. RAG interactive rerank c1 (50 real event summaries, closed loop)
  2. RAG interactive embed c1 (1 query per request, 10 queries rotating)
  3. Backtest task queue with at most 1 in-flight task (ma_cross/000001/2024)
  4. Python API read 20 VU (bars / events / health, think 100ms)

Run with the backend venv python (needs httpx + pyarrow). Reads RAG_SERVICE_TOKEN
from the app .env; credentials / session cookie live in a private auth file (0600)
and are never printed.
"""

from __future__ import annotations

import argparse
import asyncio
import json
import os
import secrets
import signal
import time
import uuid
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

import httpx
import pyarrow.parquet as pq

DEFAULT_APP_ENV = "/opt/quantsage/app/.env"
DEFAULT_EVENTS_DIR = "/opt/quantsage/app/data/events"
BENCH_EMAIL_PREFIX = "s3c-mixed"
QUERIES = [
    "业绩预告",
    "股份回购",
    "减持公告",
    "中标合同",
    "政策支持",
    "行业景气",
    "重大资产重组",
    "分红方案",
    "股东增持",
    "产能扩张",
]
BACKTEST_BODY = {
    "strategy": "ma_cross",
    "symbol": "000001",
    "start": "2024-01-01",
    "end": "2024-12-31",
    "pit_mode": "pit",
    "costs": {"fees": True, "slippage": True, "slippage_bps": 5.0},
    "params": {},
}
READ_PATHS = [
    "/api/v1/market/000001/bars?start=2024-01-01&end=2024-12-31",
    "/api/v1/events?symbol=000001",
    "/health",
]


def env_value(path: str, key: str) -> str:
    try:
        lines = Path(path).read_text(encoding="utf-8").splitlines()
    except OSError:
        return ""
    for line in lines:
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        if k.strip() == key:
            return v.strip().strip('"').strip("'")
    return ""


def now_iso() -> str:
    return datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"


def parse_ts(value: Any) -> datetime | None:
    if not value:
        return None
    try:
        text = str(value)
        if text.endswith("Z"):
            text = text[:-1] + "+00:00"
        parsed = datetime.fromisoformat(text)
        return parsed if parsed.tzinfo else parsed.replace(tzinfo=UTC)
    except ValueError:
        return None


def pct(values: list[float], p: float) -> float | None:
    if not values:
        return None
    ordered = sorted(values)
    idx = min(len(ordered) - 1, max(0, int(round((len(ordered) - 1) * p))))
    return round(ordered[idx], 1)


def summarize(values: list[float]) -> dict[str, Any]:
    if not values:
        return {"count": 0, "p50": None, "p95": None, "p99": None, "max": None}
    return {
        "count": len(values),
        "p50": pct(values, 0.50),
        "p95": pct(values, 0.95),
        "p99": pct(values, 0.99),
        "max": round(max(values), 1),
    }


def load_documents(events_dir: str, count: int = 50) -> tuple[list[str], dict[str, Any]]:
    files = sorted(Path(events_dir).glob("cn-events_*.parquet"))
    if not files:
        raise RuntimeError(f"no events parquet under {events_dir}")
    day_file = files[-1]
    table = pq.read_table(day_file, columns=["event_id", "title", "summary"])
    rows = sorted(table.to_pylist(), key=lambda r: str(r.get("event_id") or ""))
    docs: list[str] = []
    for row in rows:
        title = (row.get("title") or "").strip()
        summary = (row.get("summary") or "").strip()
        text = f"{title}\n{summary}".strip() if title else summary
        if len(text) >= 20:
            docs.append(text[:1200])
        if len(docs) >= count:
            break
    if len(docs) < count:
        raise RuntimeError(f"not enough usable docs in {day_file.name}: {len(docs)}")
    lengths = sorted(len(d) for d in docs)
    meta = {
        "event_file": day_file.name,
        "event_date": day_file.stem.removeprefix("cn-events_"),
        "doc_count": len(docs),
        "doc_chars_min": lengths[0],
        "doc_chars_median": lengths[len(lengths) // 2],
        "doc_chars_max": lengths[-1],
        "doc_truncate_chars": 1200,
        "queries": QUERIES,
    }
    return docs, meta


def write_private_json(path: Path, obj: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(str(path), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as fh:
        json.dump(obj, fh, ensure_ascii=False, indent=2)
        fh.write("\n")


def load_auth_file(path: Path) -> dict[str, Any]:
    if not path.exists():
        return {}
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}


async def ensure_auth(api: httpx.AsyncClient, auth_file: Path) -> dict[str, Any]:
    state = load_auth_file(auth_file)
    email = state.get("email") or f"{BENCH_EMAIL_PREFIX}-{int(time.time())}@bench.local"
    password = state.get("password") or secrets.token_hex(16)
    cookie_name = state.get("cookie_name") or "qs_session"
    cookie_value = state.get("cookie_value") or ""

    if cookie_value:
        api.cookies.set(cookie_name, cookie_value)
        me = await api.get("/api/v1/auth/me", timeout=10.0)
        if me.status_code == 200:
            return state

    api.cookies.clear()
    login = await api.post(
        "/api/v1/auth/login",
        json={"email": email, "password": password, "remember": True},
        timeout=10.0,
    )
    if login.status_code == 401:
        reg = await api.post(
            "/api/v1/auth/register",
            json={"email": email, "password": password},
            timeout=20.0,
        )
        if reg.status_code == 409:
            email = f"{BENCH_EMAIL_PREFIX}-{int(time.time())}-{secrets.token_hex(4)}@bench.local"
            reg = await api.post(
                "/api/v1/auth/register",
                json={"email": email, "password": password},
                timeout=20.0,
            )
        reg.raise_for_status()
        response = reg
    else:
        login.raise_for_status()
        response = login

    cookies = response.cookies
    if not cookies:
        cookies = api.cookies
    if not cookies:
        raise RuntimeError("auth response did not set a session cookie")
    cookie_name, cookie_value = next(iter(cookies.items()))
    state = {
        "email": email,
        "password": password,
        "cookie_name": cookie_name,
        "cookie_value": cookie_value,
        "updated_at": now_iso(),
    }
    write_private_json(auth_file, state)
    api.cookies.set(cookie_name, cookie_value)
    return state


async def rerank_loop(
    client: httpx.AsyncClient, docs: list[str], stop: asyncio.Event, out: dict[str, Any]
) -> None:
    lat: list[float] = []
    errors = 0
    i = 0
    while not stop.is_set():
        started = time.perf_counter()
        try:
            resp = await client.post(
                "/v1/rerank",
                json={
                    "query": QUERIES[i % len(QUERIES)],
                    "documents": docs,
                    "request_class": "interactive",
                },
                timeout=180.0,
            )
            if resp.status_code != 200:
                errors += 1
            lat.append((time.perf_counter() - started) * 1000)
        except Exception:
            errors += 1
        i += 1
    out.update(summarize(lat), errors=errors, requests=len(lat), concurrency=1)


async def embed_loop(
    client: httpx.AsyncClient, stop: asyncio.Event, out: dict[str, Any]
) -> None:
    lat: list[float] = []
    errors = 0
    i = 0
    while not stop.is_set():
        started = time.perf_counter()
        try:
            resp = await client.post(
                "/v1/embed",
                json={
                    "texts": [QUERIES[i % len(QUERIES)]],
                    "request_class": "interactive",
                },
                timeout=180.0,
            )
            if resp.status_code != 200:
                errors += 1
            lat.append((time.perf_counter() - started) * 1000)
        except Exception:
            errors += 1
        i += 1
    out.update(summarize(lat), errors=errors, requests=len(lat), concurrency=1)


async def backtest_loop(
    client: httpx.AsyncClient, stop: asyncio.Event, out: dict[str, Any]
) -> None:
    submit_lat: list[float] = []
    queue_lat: list[float] = []
    run_lat: list[float] = []
    total_lat: list[float] = []
    statuses: dict[str, int] = {}
    errors = 0
    rate_limited = 0
    busy_retries = 0
    while not stop.is_set():
        key = f"s3c-mixed-{uuid.uuid4()}"
        created_at = time.perf_counter()
        try:
            resp = await client.post(
                "/api/v1/backtest",
                json=BACKTEST_BODY,
                headers={"Idempotency-Key": key},
                timeout=60.0,
            )
            if resp.status_code == 429:
                rate_limited += 1
                try:
                    delay = float(resp.headers.get("Retry-After") or "1")
                except ValueError:
                    delay = 1.0
                try:
                    await asyncio.wait_for(stop.wait(), timeout=min(max(delay, 0.5), 5.0))
                except TimeoutError:
                    pass
                continue
            if resp.status_code == 503:
                busy_retries += 1
                try:
                    await asyncio.wait_for(stop.wait(), timeout=0.5)
                except TimeoutError:
                    pass
                continue
            submit_lat.append((time.perf_counter() - created_at) * 1000)
            if resp.status_code != 202:
                errors += 1
                label = f"http_{resp.status_code}"
                statuses[label] = statuses.get(label, 0) + 1
                await asyncio.sleep(0.2)
                continue
            task_id = resp.json()["task_id"]
            deadline = time.monotonic() + 180
            row: dict[str, Any] = {}
            while time.monotonic() < deadline:
                if stop.is_set():
                    break
                tr = await client.get(f"/api/v1/tasks/{task_id}", timeout=30.0)
                if tr.status_code == 200:
                    row = tr.json()
                    if row.get("status") in ("done", "failed", "cancelled"):
                        break
                await asyncio.sleep(0.1)
            status = str(row.get("status") or ("stopped" if stop.is_set() else "timeout"))
            statuses[status] = statuses.get(status, 0) + 1
            if status not in ("done", "stopped"):
                errors += 1
            created = parse_ts(row.get("created_at"))
            started = parse_ts(row.get("started_at"))
            finished = parse_ts(row.get("finished_at"))
            if created and started:
                queue_lat.append((started - created).total_seconds() * 1000)
            if started and finished:
                run_lat.append((finished - started).total_seconds() * 1000)
            if created and finished:
                total_lat.append((finished - created).total_seconds() * 1000)
        except Exception:
            errors += 1
    out.update(
        max_inflight=1,
        submit=summarize(submit_lat),
        queue=summarize(queue_lat),
        run=summarize(run_lat),
        total=summarize(total_lat),
        statuses=statuses,
        errors=errors,
        rate_limited=rate_limited,
        busy_retries=busy_retries,
        tasks=sum(statuses.values()),
        request=BACKTEST_BODY,
    )


async def api_read_loop(
    client: httpx.AsyncClient,
    vus: int,
    think_ms: int,
    stop: asyncio.Event,
    out: dict[str, Any],
) -> None:
    lat_by_path: dict[str, list[float]] = {p: [] for p in READ_PATHS}
    err_by_path: dict[str, int] = {p: 0 for p in READ_PATHS}

    async def vu(idx: int) -> None:
        i = idx
        while not stop.is_set():
            path = READ_PATHS[i % len(READ_PATHS)]
            i += 1
            started = time.perf_counter()
            try:
                resp = await client.get(path, timeout=30.0)
                if resp.status_code != 200:
                    err_by_path[path] += 1
                lat_by_path[path].append((time.perf_counter() - started) * 1000)
            except Exception:
                err_by_path[path] += 1
            if not stop.is_set():
                try:
                    await asyncio.wait_for(stop.wait(), timeout=think_ms / 1000.0)
                except TimeoutError:
                    pass

    await asyncio.gather(*[vu(i) for i in range(vus)])
    per_path = {}
    all_lat: list[float] = []
    for path in READ_PATHS:
        per_path[path] = {**summarize(lat_by_path[path]), "errors": err_by_path[path]}
        all_lat.extend(lat_by_path[path])
    out.update(
        vus=vus,
        think_ms=think_ms,
        paths=READ_PATHS,
        per_path=per_path,
        all=summarize(all_lat),
        total_requests=len(all_lat),
        total_errors=sum(err_by_path.values()),
    )


async def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--duration", type=float, required=True)
    parser.add_argument("--out", required=True)
    parser.add_argument("--api-url", default="http://127.0.0.1:8000")
    parser.add_argument("--rag-url", default="http://127.0.0.1:8200")
    parser.add_argument("--app-env", default=DEFAULT_APP_ENV)
    parser.add_argument("--events-dir", default=DEFAULT_EVENTS_DIR)
    parser.add_argument("--auth-file", required=True)
    parser.add_argument("--ready-file", default="")
    parser.add_argument("--api-vus", type=int, default=20)
    parser.add_argument("--think-ms", type=int, default=100)
    parser.add_argument("--rerank-docs", type=int, default=50)
    parser.add_argument("--skip-rerank", action="store_true")
    parser.add_argument("--skip-embed", action="store_true")
    parser.add_argument("--skip-backtest", action="store_true")
    parser.add_argument("--skip-read", action="store_true")
    args = parser.parse_args()

    docs, docs_meta = load_documents(args.events_dir, args.rerank_docs)
    rag_token = env_value(args.app_env, "RAG_SERVICE_TOKEN")
    if not rag_token:
        raise RuntimeError(f"RAG_SERVICE_TOKEN missing in {args.app_env}")

    api_limits = httpx.Limits(max_connections=max(100, args.api_vus * 3), max_keepalive_connections=50)
    rag_limits = httpx.Limits(max_connections=10, max_keepalive_connections=4)
    out: dict[str, Any] = {
        "schema_version": 1,
        "tool": "background_load",
        "scenario": "s3c-mixed",
        "process_started_at": now_iso(),
        "duration_s": args.duration,
        "docs": docs_meta,
        "warmup": {},
        "rerank": {},
        "embed": {},
        "backtest": {},
        "api_read": {},
    }
    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGTERM, signal.SIGINT):
        try:
            loop.add_signal_handler(sig, stop.set)
        except (NotImplementedError, RuntimeError):
            pass
    async with (
        httpx.AsyncClient(base_url=args.api_url, timeout=30.0, limits=api_limits) as api,
        httpx.AsyncClient(
            base_url=args.rag_url,
            timeout=180.0,
            limits=rag_limits,
            headers={"Authorization": f"Bearer {rag_token}"},
        ) as rag,
    ):
        auth_started = time.perf_counter()
        await ensure_auth(api, Path(args.auth_file))
        warmup = out["warmup"]
        warmup["auth_ms"] = round((time.perf_counter() - auth_started) * 1000, 1)
        warmup_started = time.perf_counter()
        if not args.skip_embed:
            t0 = time.perf_counter()
            r = await rag.post(
                "/v1/embed",
                json={"texts": [QUERIES[0]], "request_class": "interactive"},
                timeout=180.0,
            )
            warmup["embed"] = {
                "status": r.status_code,
                "ms": round((time.perf_counter() - t0) * 1000, 1),
            }
        if not args.skip_rerank:
            t0 = time.perf_counter()
            r = await rag.post(
                "/v1/rerank",
                json={"query": QUERIES[0], "documents": docs, "request_class": "interactive"},
                timeout=300.0,
            )
            warmup["rerank"] = {
                "status": r.status_code,
                "ms": round((time.perf_counter() - t0) * 1000, 1),
            }
        if not args.skip_read:
            warmup["api_read"] = {}
            for path in READ_PATHS:
                t0 = time.perf_counter()
                r = await api.get(path, timeout=60.0)
                warmup["api_read"][path] = {
                    "status": r.status_code,
                    "ms": round((time.perf_counter() - t0) * 1000, 1),
                }
        warmup["total_ms"] = round((time.perf_counter() - warmup_started) * 1000, 1)
        out["started_at"] = now_iso()
        if args.ready_file:
            write_private_json(
                Path(args.ready_file),
                {"ready_at": out["started_at"], "warmup": warmup},
            )
        tasks: list[asyncio.Task[Any]] = []
        if not args.skip_rerank:
            tasks.append(asyncio.create_task(rerank_loop(rag, docs, stop, out["rerank"])))
        if not args.skip_embed:
            tasks.append(asyncio.create_task(embed_loop(rag, stop, out["embed"])))
        if not args.skip_backtest:
            tasks.append(asyncio.create_task(backtest_loop(api, stop, out["backtest"])))
        if not args.skip_read:
            tasks.append(
                asyncio.create_task(
                    api_read_loop(api, args.api_vus, args.think_ms, stop, out["api_read"])
                )
            )
        try:
            try:
                await asyncio.wait_for(stop.wait(), timeout=args.duration)
            except TimeoutError:
                pass
        finally:
            stop.set()
            await asyncio.gather(*tasks, return_exceptions=True)
    out["ended_at"] = now_iso()
    write_private_json(Path(args.out), out)
    print(
        json.dumps(
            {
                "out": args.out,
                "duration_s": args.duration,
                "rerank_requests": out["rerank"].get("requests"),
                "rerank_p95": out["rerank"].get("p95"),
                "embed_requests": out["embed"].get("requests"),
                "embed_p95": out["embed"].get("p95"),
                "backtest_tasks": out["backtest"].get("tasks"),
                "backtest_statuses": out["backtest"].get("statuses"),
                "backtest_rate_limited": out["backtest"].get("rate_limited"),
                "backtest_busy_retries": out["backtest"].get("busy_retries"),
                "api_read_requests": out["api_read"].get("total_requests"),
                "api_read_errors": out["api_read"].get("total_errors"),
            },
            ensure_ascii=False,
        )
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(asyncio.run(main()))
