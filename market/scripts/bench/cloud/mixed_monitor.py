#!/usr/bin/env python3
"""P6-Sm S3c 1s host + QuantSage API/RAG resource sampler (cloud-side benchmark tool).

Reads /proc directly; no third-party deps. PG / Qdrant / market roles are sampled by
`market-bench monitor` and `docker stats` in the same tier directory.
"""

from __future__ import annotations

import argparse
import csv
import os
import time
from datetime import UTC, datetime
from pathlib import Path

CLK_TCK = os.sysconf(os.sysconf_names["SC_CLK_TCK"])
PAGE_SIZE = os.sysconf("SC_PAGE_SIZE")


def now_iso() -> str:
    return datetime.now(UTC).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"


def host_cpu_times() -> tuple[int, int]:
    fields = Path("/proc/stat").read_text(encoding="utf-8").splitlines()[0].split()[1:]
    values = [int(v) for v in fields]
    idle = values[3] + (values[4] if len(values) > 4 else 0)
    total = sum(values)
    return idle, total


def mem_available_mb() -> float:
    for line in Path("/proc/meminfo").read_text(encoding="utf-8").splitlines():
        if line.startswith("MemAvailable:"):
            return round(int(line.split()[1]) / 1024.0, 1)
    return 0.0


def load1() -> float:
    return float(Path("/proc/loadavg").read_text(encoding="utf-8").split()[0])


def matching_pids(needle: str) -> list[int]:
    pids: list[int] = []
    for entry in Path("/proc").iterdir():
        if not entry.name.isdigit():
            continue
        try:
            cmdline = (entry / "cmdline").read_bytes().replace(b"\x00", b" ").decode(
                "utf-8", errors="ignore"
            )
        except OSError:
            continue
        if needle in cmdline and "mixed_monitor.py" not in cmdline:
            try:
                comm = (entry / "comm").read_text(encoding="utf-8").strip()
            except OSError:
                continue
            if comm.startswith("python"):
                pids.append(int(entry.name))
    return sorted(pids)


def proc_stats(pid: int) -> tuple[int, int] | None:
    """Return (rss_bytes, cpu_ticks) for pid."""
    try:
        stat = Path(f"/proc/{pid}/stat").read_text(encoding="utf-8")
        # comm may contain spaces/parens; parse after the last ')'
        rest = stat.rsplit(")", 1)[1].split()
        utime = int(rest[11])
        stime = int(rest[12])
        rss_pages = int(rest[21])
        return rss_pages * PAGE_SIZE, utime + stime
    except (OSError, ValueError, IndexError):
        return None


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--out", required=True)
    parser.add_argument("--interval", type=float, default=1.0)
    parser.add_argument("--duration", type=float, required=True)
    parser.add_argument("--api-pattern", default="app.main:app")
    parser.add_argument("--rag-pattern", default="app.rag.service")
    args = parser.parse_args()

    out_path = Path(args.out)
    out_path.parent.mkdir(parents=True, exist_ok=True)
    prev_idle, prev_total = host_cpu_times()
    prev_proc: dict[int, int] = {}
    prev_ts = time.monotonic()
    deadline = prev_ts + args.duration

    with open(out_path, "w", newline="", encoding="utf-8") as fh:
        writer = csv.writer(fh)
        writer.writerow(
            [
                "ts",
                "host_cpu_pct",
                "mem_available_mb",
                "load1",
                "api_pids",
                "api_rss_mb",
                "api_cpu_pct",
                "rag_pids",
                "rag_rss_mb",
                "rag_cpu_pct",
            ]
        )
        fh.flush()
        while time.monotonic() < deadline:
            time.sleep(max(0.05, args.interval - (time.monotonic() - prev_ts)))
            ts = time.monotonic()
            elapsed = max(ts - prev_ts, 1e-6)
            idle, total = host_cpu_times()
            dt = max(total - prev_total, 1)
            host_cpu = round(100.0 * (1.0 - (idle - prev_idle) / dt), 1)
            prev_idle, prev_total = idle, total
            prev_ts = ts

            row: dict[str, object] = {
                "ts": now_iso(),
                "host_cpu_pct": host_cpu,
                "mem_available_mb": mem_available_mb(),
                "load1": load1(),
            }
            cur_proc: dict[int, int] = {}
            for prefix, pattern in (("api", args.api_pattern), ("rag", args.rag_pattern)):
                pids = matching_pids(pattern)
                rss_mb = 0.0
                cpu_pct = 0.0
                for pid in pids:
                    stats = proc_stats(pid)
                    if stats is None:
                        continue
                    rss, ticks = stats
                    rss_mb += rss / (1024.0 * 1024.0)
                    cur_proc[pid] = ticks
                    if pid in prev_proc:
                        cpu_pct += 100.0 * (ticks - prev_proc[pid]) / CLK_TCK / elapsed
                row[f"{prefix}_pids"] = len(pids)
                row[f"{prefix}_rss_mb"] = round(rss_mb, 1)
                row[f"{prefix}_cpu_pct"] = round(cpu_pct, 1)
            prev_proc = cur_proc
            writer.writerow(
                [
                    row["ts"],
                    row["host_cpu_pct"],
                    row["mem_available_mb"],
                    row["load1"],
                    row["api_pids"],
                    row["api_rss_mb"],
                    row["api_cpu_pct"],
                    row["rag_pids"],
                    row["rag_rss_mb"],
                    row["rag_cpu_pct"],
                ]
            )
            fh.flush()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
