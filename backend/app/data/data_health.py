"""数据质量体检（M2c）——`scripts/run_health_check.py` 的引擎，规格见 SPEC §3 M2c。

**三条硬规则（改动前先读）**

1. **每个检查自带 try/except**：异常折成 `level="error"` 的 `Check`。一条 SQL 炸掉不该
   吞掉整份报告——「哪一项没跑成」本身就是要看得见的信息。
2. **全部检查共用一条连接**：`run_all()` 建一次 `duckdb_client.connect(data_dir)` 传给每个
   检查；`DataNotReady` 时直接生成一条 error Check 并短路（不打 traceback）。
3. **集合式 SQL、一条连接**：禁止 `bars()` / `latest_closes()` 这类逐标的 API（5,798 只
   × 每次 connect 起步 11ms），禁止对全量结果 `to_pylist()`；读 TIMESTAMPTZ 必须走
   arrow——缺 pytz 时裸 `fetchall()` 直接抛 `Invalid Input Error`。

**分级口径**：`error` = 不变量被破坏（重复行、倒挂、分片缺失或 sha 不符、日历不一致、
分片截断、台账损坏、交易日上的事件缺口）；`warn` = 需要人看一眼；`info` = 记录与基线。

`BASELINE` 里的数字是 2026-10-07 的实测值，**只用于报告里做对照，不是硬阈值**——数据每天
在长，把基线写成断言等于给自己埋雷。判级只由不变量决定。
"""

from __future__ import annotations

import hashlib
import json
import re
from collections.abc import Callable
from dataclasses import dataclass, field
from datetime import UTC, date, datetime
from pathlib import Path
from typing import Literal

import duckdb

from app.backtest.types import CN_TZ  # 最底层、不 import 包内任何模块（见其 docstring）
from app.core.config import REPO_ROOT
from app.data import bars
from app.data import calendar as cal
from app.data import duckdb_client as dc
from app.etl import runner as etl_runner
from app.etl import store as etl_store

Level = Literal["error", "warn", "info"]

#: 冻结日历余量低于此天数即告警——到期 `CalendarOutOfRange` 会硬停 ETL 与回测。
#: **单一来源**在 `app/data/calendar.py`（M2d 起 ETL 台账的 note 也用同一个阈值，
#: 两处各写一份会漂移）
CALENDAR_RUNWAY_WARN_DAYS = cal.RUNWAY_WARN_DAYS
#: X5 行情落后折算成「交易日」的上限。行情是年度整片的**重下载**（日常约 99MB 下载 +
#: 全量分片校验约 190s ⇒ 一个交易日 6–7 分钟，见 SPEC §3 M2d），不是日更，所以阈值按交易日给
#: （自然日的周末与长假不该把它顶红）。超了才说，别天天喊。
BARS_STALE_TRADING_DAYS = 5
#: X6 归档上界停滞的自然日上限。源侧滚动窗口会停更（实测停过 9 天），停多久算异常由人定，
#: 这里只负责让它**看得见**——与 E7 的「源侧有、本地无」互补
ARCHIVE_STALL_DAYS = 3
#: X7 源侧**行情通道**停滞的交易日上限（E3a）。**刻意不复用 `BARS_STALE_TRADING_DAYS`**——
#: 两个量看着同值，但一个量「本地 vs 日历」、一个量「源侧 vs 日历」，将来要分开调时不该互相牵动。
#: 按交易日而非自然日：行情的源侧维度是 `{year, adjust}`，周末与长假不该顶红。
SOURCE_STALL_TRADING_DAYS = 5
#: B5 自洽性容差（百分点）：close 环比与 `change_pct` 的允许偏差。**必须写死**——
#: 容差取 0 时实测命中 762 万条，判据就不可复现了。
STEP_TOLERANCE_PP = 0.011
#: B7 相邻交易日标的数跌幅：超 10% 告警
ENVELOPE_DROP = 0.10
#: 涨跌幅理论上限：北交所 30%。超它的必须是复牌首日/重新上市这类参考价重置
MAX_DAILY_MOVE_PCT = 31.0
#: 允许的 `trading_status`。`unknown` 实测存在（仅 qfq、5,099 行、价格齐全、无消费方）
#: 但**故意不在白名单里**——它需要一次归类决策，报告要把它顶出来
TRADING_STATUS_OK = ("traded", "no_turnover_observed", "suspended")
#: `direction_norm` 只可能由 `etl.store.DIRECTION_MAP` 产生；NULL 是「类别不可映射」的正常结果
DIRECTION_NORM_OK = ("bullish", "bearish", "neutral")

#: 2026-10-07 实测基线。只作对照，不作阈值。
BASELINE: dict[str, object] = {
    "bars_rows": 23_972_942,
    "bars_symbols": 5_798,
    "bars_window": ("2020-01-02", "2026-09-30"),
    "events_rows": 289_519,
    "events_days": 84,
    "no_price_rows": 271,  # 每个复权口径
    "no_price_symbols": 49,
    "step_self_consistency": {"hfq": 40, "qfq": 448, "raw": 28_686},
    "step_over_limit": 106,
    "env_min": 3_761,
    "env_max": 5_572,
    "event_id_reuse": 18,
    "empty_symbols": 102_080,
    "legacy_files": 3,
    "calendar_runway_days": 85,
}
#: B5 自洽性命中超过基线的这个倍数才告警——单日新增不可能把它推高，只有口径变化会
STEP_ALERT_FACTOR = 10


@dataclass(frozen=True, slots=True)
class Check:
    """一项检查的结论。`data` 放机读明细——清单只进这里，不撑爆人读报告。"""

    id: str
    level: Level
    title: str
    detail: str = ""
    data: dict = field(default_factory=dict)


# ── 取数小工具 ──────────────────────────────────────────────


def _rows(con: duckdb.DuckDBPyConnection, sql: str, params: list | None = None) -> list[dict]:
    # arrow 而非 fetchall：TIMESTAMPTZ 的 Python 转换依赖已废弃的 pytz（同 duckdb_client）
    return con.execute(sql, params or []).to_arrow_table().to_pylist()


def _one(con: duckdb.DuckDBPyConnection, sql: str, params: list | None = None) -> dict:
    rows = _rows(con, sql, params)
    return rows[0] if rows else {}


def _sql_str(value: str) -> str:
    return "'" + value.replace("'", "''") + "'"


def _pct(part: int, total: int) -> str:
    return f"{part:,}（{100 * part / total:.4f}%）" if total else f"{part:,}"


def _read_json(path: Path) -> dict:
    if not path.exists():
        raise FileNotFoundError(f"缺少清单 {path}——先跑 scripts/download_bars.py / download_events.py")
    return json.loads(path.read_text(encoding="utf-8"))


def _sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _data_dir(data_dir: Path | None) -> Path:
    return Path(data_dir) if data_dir is not None else REPO_ROOT / "data"


def _brief(items: list[str], limit: int = 3) -> str:
    if not items:
        return "无"
    head = "、".join(items[:limit])
    return f"{head} 等 {len(items)} 项" if len(items) > limit else head


# ── 行情（bars）────────────────────────────────────────────


def check_b1_shards(con, data_dir) -> Check:
    """分片对账：`_meta/bars.json` 声明 vs 磁盘实际。sha 逐片重算——清单是记录不是测量。"""
    base = _data_dir(data_dir)
    manifest = _read_json(base / "_meta" / "bars.json")
    declared = {Path(item["path"]).name: item for item in manifest.get("outputs", [])}
    actual = {path.name: path for path in sorted((base / "bars").glob("*.parquet"))}

    missing = sorted(set(declared) - set(actual))
    extra = sorted(set(actual) - set(declared))
    bad: list[str] = []
    for name in sorted(set(declared) & set(actual)):
        item, path = declared[name], actual[name]
        count = _one(con, f"SELECT count(*) AS n FROM read_parquet({_sql_str(str(path))})")["n"]
        if count != item["rows"] or _sha256(path) != item["sha256"]:
            bad.append(name)

    problems = len(missing) + len(extra) + len(bad)
    detail = (
        f"清单声明 {len(declared)} 片、磁盘 {len(actual)} 片；"
        f"缺片 {len(missing)}、多片 {len(extra)}、行数或 sha 不符 {len(bad)}"
    )
    if problems:
        detail += f"；{'；'.join(filter(None, [
            f'缺 {_brief(missing)}' if missing else '',
            f'多 {_brief(extra)}' if extra else '',
            f'不符 {_brief(bad)}' if bad else '',
        ]))}"
    return Check(
        id="B1",
        level="error" if problems else "info",
        title="分片与清单一致" if not problems else f"分片与清单不一致（{problems} 处）",
        detail=detail,
        data={"missing": missing, "extra": extra, "mismatched": bad},
    )


def check_b2_duplicates(con, data_dir) -> Check:
    """`(symbol, trade_date, adjustment)` 唯一——重复即同一根 bar 被算两遍。"""
    dupes = _rows(
        con,
        "SELECT symbol, trade_date, adjustment, count(*) AS n FROM bars"
        " GROUP BY 1, 2, 3 HAVING count(*) > 1 ORDER BY n DESC",
    )
    labels = [f"{r['symbol']}@{r['trade_date']}×{r['n']}" for r in dupes]
    return Check(
        id="B2",
        level="error" if dupes else "info",
        title="无重复 bar" if not dupes else f"重复 bar（{len(dupes)} 组）",
        detail=f"重复键 {len(dupes)} 组" + (f"：{_brief(labels)}" if dupes else "（基线 0）"),
        data={"duplicates": labels[:50]},
    )


def check_b3_nulls(con, data_dir) -> Check:
    """缺失值比例。逐列只报数（多处属实设计）；**只对「有成交却无价」设不变量**。"""
    columns = [
        "open", "high", "low", "close", "volume", "amount",
        "change_pct", "turnover_pct", "adj_factor", "available_at",
        "is_suspended", "trading_status",
    ]
    picked = ", ".join(f"count(*) FILTER (WHERE {c} IS NULL) AS \"{c}\"" for c in columns)
    row = _one(con, f"SELECT count(*) AS total, {picked} FROM bars")
    total = row["total"]
    # 无价即无价、不是零价：只有「没成交」允许整行价为空，别处出现空价就是数据坏了
    stray = _one(
        con,
        "SELECT count(*) AS n FROM bars WHERE close IS NULL"
        " AND trading_status <> 'no_turnover_observed'",
    )["n"]
    ratios = "、".join(
        f"{c} {_pct(int(row[c]), total)}" for c in columns if row[c]
    ) or "各列均无空值"
    return Check(
        id="B3",
        level="error" if stray else "info",
        title="缺失值比例正常" if not stray else f"有 {stray} 行无价却非「未观察到成交」",
        detail=(
            f"共 {total:,} 行；非空列略，有空值的列：{ratios}。"
            f"「有成交却无价」例外 {stray} 行（基线 0）"
        ),
        data={f"null_{c}": int(row[c]) for c in columns} | {"total": total, "stray": stray},
    )


def check_b4_no_price(con, data_dir) -> Check:
    """无价 bar 计数——与 `duckdb_client.bars()` 的剔除口径显式对齐。"""
    buckets = _rows(
        con,
        "SELECT adjustment, count(*) AS n, count(DISTINCT symbol) AS symbols,"
        " min(trade_date) AS first_day, max(trade_date) AS last_day"
        " FROM bars WHERE close IS NULL GROUP BY 1 ORDER BY 1",
    )
    if not buckets:
        return Check(id="B4", level="info", title="无无价 bar", detail="基线 271 行/复权")
    per_adjust = {b["adjustment"]: b["n"] for b in buckets}
    first = min(b["first_day"] for b in buckets)
    last = max(b["last_day"] for b in buckets)
    symbols = max(b["symbols"] for b in buckets)  # 各复权口径的只数未必相同，取并集上界
    return Check(
        id="B4",
        level="info",
        title=f"无价 bar {buckets[0]['n']} 行/复权",
        detail=(
            f"按复权 {per_adjust}；{symbols} 只，{first} → {last}。"
            f"`bars()` 与 `latest_closes()` 已按同口径剔除（基线 {BASELINE['no_price_rows']} 行/复权）"
        ),
        data={"by_adjust": per_adjust, "first_day": str(first), "last_day": str(last)},
    )


def check_b5_steps(con, data_dir) -> Check:
    """异常步长，两条分开报：涨跌幅越界（粗）与 close 环比对不上 `change_pct`（细）。"""
    over = _rows(
        con,
        f"""
        WITH ranked AS (
            SELECT symbol, trade_date, change_pct, trading_status,
                   row_number() OVER (PARTITION BY symbol ORDER BY trade_date) AS rn
            FROM bars WHERE adjustment = 'qfq' AND change_pct IS NOT NULL
        )
        SELECT symbol, trade_date, change_pct FROM ranked
        WHERE rn > 5 AND abs(change_pct) > {MAX_DAILY_MOVE_PCT}
        ORDER BY abs(change_pct) DESC
        """,
    )
    # 前 5 个交易日不参与：新股上市初期无涨跌幅限制，那是规则不是异常
    labels = [f"{r['symbol']}@{r['trade_date']} {r['change_pct']:.1f}%" for r in over]

    inconsistent: dict[str, int] = {}
    beyond_1pp: dict[str, int] = {}
    adjusts = [r["adjustment"] for r in _rows(con, "SELECT DISTINCT adjustment FROM bars ORDER BY 1")]
    for adjust in adjusts:
        row = _one(
            con,
            """
            WITH step AS (
                SELECT close, change_pct,
                       lag(close) OVER (PARTITION BY symbol ORDER BY trade_date) AS prev_close
                FROM bars WHERE adjustment = ? AND close IS NOT NULL
            )
            SELECT count(*) FILTER (WHERE abs((close / prev_close - 1) * 100 - change_pct) > ?) AS n,
                   count(*) FILTER (WHERE abs((close / prev_close - 1) * 100 - change_pct) > 1) AS n_1pp
            FROM step WHERE prev_close IS NOT NULL AND change_pct IS NOT NULL
            """,
            [adjust, STEP_TOLERANCE_PP],
        )
        inconsistent[adjust] = int(row["n"])
        beyond_1pp[adjust] = int(row["n_1pp"])

    # raw 复权本就与 change_pct 不同源（M2a 实测不一致率是 qfq 的 60 倍），只报不判
    # 没见过的复权口径按基线 0 处理——任何命中都值得看一眼，而 raw 已知不干净，只报不判
    known = BASELINE["step_self_consistency"]
    alerts = [
        adjust
        for adjust, n in inconsistent.items()
        if adjust != "raw" and n > STEP_ALERT_FACTOR * int(known.get(adjust, 0))
    ]
    level: Level = "warn" if over or alerts else "info"
    pieces = []
    if over:
        pieces.append(f"单日涨跌超 {MAX_DAILY_MOVE_PCT:.0f}% 且非上市初期：{len(over)} 条（{_brief(labels)}）")
    else:
        pieces.append(f"无单日涨跌超 {MAX_DAILY_MOVE_PCT:.0f}% 的行")
    pieces.append(
        f"自洽性（容差 {STEP_TOLERANCE_PP}pp，>1pp 另计）：{inconsistent}／{beyond_1pp}"
    )
    pieces.append(f"对照基线 {BASELINE['step_self_consistency']}")
    return Check(
        id="B5",
        level=level,
        title="步长正常" if not over and not alerts else f"步长需复核（越界 {len(over)} 条）",
        detail="。".join(pieces),
        data={
            "over_limit": labels[:50],
            "inconsistent": inconsistent,
            "beyond_1pp": beyond_1pp,
            "tolerance_pp": STEP_TOLERANCE_PP,
        },
    )


def check_b6_status(con, data_dir) -> Check:
    """`trading_status` 取值白名单——出现新取值意味着下游的过滤口径要重看一眼。"""
    buckets = _rows(
        con,
        "SELECT trading_status, adjustment, count(*) AS n FROM bars GROUP BY 1, 2 ORDER BY 3 DESC",
    )
    unknown = [b for b in buckets if b["trading_status"] not in TRADING_STATUS_OK]
    summary = "、".join(f"{b['trading_status']}({b['adjustment']}) {b['n']:,}" for b in unknown)
    known = "、".join(
        f"{b['trading_status']}({b['adjustment']}) {b['n']:,}"
        for b in buckets
        if b["trading_status"] in TRADING_STATUS_OK
    )
    return Check(
        id="B6",
        level="warn" if unknown else "info",
        title="trading_status 取值在册" if not unknown else f"出现白名单外取值 {summary}",
        detail=(
            f"取值分布：{known}。"
            + (f"白名单外：{summary}——需一次归类决策，本轮只报不改" if unknown else "白名单外：无")
        ),
        data={"unknown": [dict(b) for b in unknown]},
    )


def check_b7_envelope(con, data_dir) -> Check:
    """每日标的数包络——抓的是**分片截断**（某天只落了一半标的）。

    不查「某标的是否少几天」：那是停牌，数据层本来就不记录停牌日（`is_suspended` 只有
    21 行），写成判据会命中 500 只长期停牌股。
    """
    row = _one(
        con,
        f"""
        WITH daily AS (
            SELECT trade_date, count(DISTINCT symbol) AS n FROM bars GROUP BY 1
        ), steps AS (
            SELECT trade_date, n, lag(n) OVER (ORDER BY trade_date) AS prev FROM daily
        )
        SELECT count(*) AS days, min(n) AS lo, max(n) AS hi,
               count(*) FILTER (WHERE prev IS NOT NULL AND n < prev * {1 - ENVELOPE_DROP}) AS drops,
               arg_min(trade_date, n) AS lo_day
        FROM steps
        """,
    )
    drops = int(row["drops"] or 0)
    return Check(
        id="B7",
        level="error" if drops else "info",
        title="每日标的数连续" if not drops else f"有 {drops} 天标的数骤降（疑似分片截断）",
        detail=(
            f"{row['days']} 个交易日，标的数 {row['lo']:,} → {row['hi']:,}"
            f"（最低 {row['lo_day']}）；相邻日跌幅超 {ENVELOPE_DROP:.0%} 的 {drops} 天"
            f"（基线 {BASELINE['env_min']:,} → {BASELINE['env_max']:,}、0 天）"
        ),
        data={"days": int(row["days"]), "min": int(row["lo"]), "max": int(row["hi"]), "drops": drops},
    )


def check_b8_calendar(con, data_dir) -> Check:
    """交易日历 × 行情 `trade_date` 双向对账（复用 `calendar.audit`，不另写一份）。"""
    days = [r["trade_date"] for r in _rows(con, "SELECT DISTINCT trade_date FROM bars")]
    result = cal.audit(days)
    first, last = result.window
    detail = (
        f"窗口 {first} → {last}；行情 {result.data_days} 个交易日、日历同期 {result.calendar_days} 个"
    )
    if not result.ok:
        detail += (
            f"；仅日历有 {len(result.only_in_calendar)} 天、仅数据有 {len(result.only_in_data)} 天："
            f"{_brief([str(d) for d in (*result.only_in_calendar, *result.only_in_data)])}"
        )
    return Check(
        id="B8",
        level="error" if not result.ok else "info",
        title="日历与行情双向一致" if result.ok else "日历与行情不一致",
        detail=detail,
        data={
            "only_in_calendar": [str(d) for d in result.only_in_calendar],
            "only_in_data": [str(d) for d in result.only_in_data],
        },
    )


# ── 事件（events）───────────────────────────────────────────


def check_e1_partitions(con, data_dir) -> Check:
    """日分区完整性：清单 vs 磁盘 vs 字节。旁注里的 sha 是记录，须重算才算数。"""
    base = _data_dir(data_dir)
    events_dir, raw_dir = base / "events", base / "raw" / "events"
    entries = etl_store.read_day_entries(events_dir, raw_dir)
    on_disk = {e.file for e in entries}
    manifest = _read_json(base / "_meta" / "events.json")
    declared = {d["file"]: d for d in manifest.get("days", [])}

    missing_sidecar = [e.file for e in entries if e.rows < 0]
    only_in_manifest = sorted(set(declared) - on_disk)
    only_on_disk = sorted(on_disk - set(declared))
    corrupt = [
        e.file
        for e in entries
        if e.rows >= 0 and _sha256(events_dir / e.file) != e.sha256
    ]
    rows_off = [
        e.file
        for e in entries
        if e.file in declared and e.rows >= 0 and e.rows != declared[e.file]["rows"]
    ]

    problems = missing_sidecar + only_in_manifest + only_on_disk + corrupt + rows_off
    detail = (
        f"磁盘 {len(entries)} 个日分区、清单 {len(declared)} 个；"
        f"缺旁注 {len(missing_sidecar)}、清单独有 {len(only_in_manifest)}、磁盘独有 {len(only_on_disk)}、"
        f"字节与旁注不符 {len(corrupt)}、行数不符 {len(rows_off)}"
    )
    if problems:
        detail += f"；{_brief(problems)}"
    return Check(
        id="E1",
        level="error" if problems else "info",
        title="日分区完整" if not problems else f"日分区有问题（{len(problems)} 处）",
        detail=detail,
        data={
            "missing_sidecar": missing_sidecar,
            "only_in_manifest": only_in_manifest,
            "only_on_disk": only_on_disk,
            "corrupt": corrupt,
            "rows_off": rows_off,
        },
    )


def check_e2_duplicates(con, data_dir) -> Check:
    """重复行：平台 `dedup_key` 为准（日内），`(event_id, content_hash)` 兜底（全局）。"""
    by_key = _one(
        con,
        "SELECT count(*) AS n FROM (SELECT event_time::DATE AS day, dedup_key FROM events"
        " WHERE dedup_key IS NOT NULL GROUP BY 1, 2 HAVING count(*) > 1)",
    )["n"]
    by_pair = _one(
        con,
        "SELECT count(*) AS n FROM (SELECT event_id, content_hash FROM events"
        " GROUP BY 1, 2 HAVING count(*) > 1)",
    )["n"]
    total = int(by_key) + int(by_pair)
    return Check(
        id="E2",
        level="error" if total else "info",
        title="无重复事件" if not total else f"重复事件（dedup_key {by_key} 组、锚点对 {by_pair} 组）",
        detail=f"日内 dedup_key 重复 {by_key} 组、全局 (event_id, content_hash) 重复 {by_pair} 组（基线 0）",
        data={"dedup_key_groups": int(by_key), "pair_groups": int(by_pair)},
    )


def check_e3_available_at(con, data_dir) -> Check:
    """`available_at` 空值 / 倒挂——倒挂即 PIT 语义被破坏，是不变量。"""
    row = _one(
        con,
        "SELECT count(*) AS total, count(*) FILTER (WHERE available_at IS NULL) AS nulls,"
        " count(*) FILTER (WHERE available_at IS NOT NULL AND event_time IS NOT NULL"
        "   AND available_at < event_time) AS inverted,"
        " count(*) FILTER (WHERE reported_available_at IS NULL) AS reported_nulls"
        " FROM events",
    )
    problems = int(row["nulls"]) + int(row["inverted"])
    return Check(
        id="E3",
        level="error" if problems else "info",
        title="available_at 语义完好" if not problems else "available_at 有空值或倒挂",
        detail=(
            f"共 {row['total']:,} 行；空值 {row['nulls']}、倒挂（< event_time）{row['inverted']}、"
            f"reported_available_at 空 {row['reported_nulls']}（基线 0 / 0 / 0）"
        ),
        data={k: int(row[k]) for k in ("total", "nulls", "inverted", "reported_nulls")},
    )


def check_e4_direction(con, data_dir) -> Check:
    """方向映射：`direction_norm` 是自产列的取值不变量；`direction` 只挑长串脏值。"""
    bad_norm = _rows(
        con,
        "SELECT direction_norm, count(*) AS n FROM events"
        f" WHERE direction_norm IS NOT NULL AND direction_norm NOT IN {DIRECTION_NORM_OK}"
        " GROUP BY 1 ORDER BY 2 DESC",
    )
    dirty = _rows(
        con,
        "SELECT event_id, direction FROM events WHERE length(direction) > 12 ORDER BY event_id",
    )
    labels = [f"{r['event_id']}={r['direction']!r}" for r in dirty]
    level: Level = "error" if bad_norm else ("warn" if dirty else "info")
    detail = (
        f"direction_norm 白名单外 {len(bad_norm)} 种（基线 0；NULL 是「类别不可映射」的正常结果）；"
        f"长串 direction（>12 字符）{len(dirty)} 条（基线 1，源数据损坏）"
        + (f"：{_brief(labels)}" if dirty else "")
    )
    return Check(
        id="E4",
        level=level,
        title="方向映射合法" if not bad_norm and not dirty else f"方向取值待复核（脏值 {len(dirty)} 条）",
        detail=detail,
        data={"bad_norm": [dict(r) for r in bad_norm], "dirty": labels[:50]},
    )


def check_e5_symbols(con, data_dir) -> Check:
    """`symbols` 数组形态。空数组占三分之一是**设计要求**（宏观/政策类事件不挂标的）。"""
    row = _one(
        con,
        "SELECT count(*) AS total, count(*) FILTER (WHERE len(symbols) = 0) AS empty FROM events",
    )
    # UNNEST 不能直接跟在 WHERE 后面用，必须先摊平成子查询
    malformed = _rows(
        con,
        "SELECT s FROM (SELECT DISTINCT unnest(symbols) AS s FROM events)"
        " WHERE NOT regexp_matches(s, '^[0-9]{6}$')",
    )
    uniq = _one(
        con,
        "SELECT count(*) AS n FROM (SELECT DISTINCT unnest(symbols) AS s FROM events)",
    )["n"]
    return Check(
        id="E5",
        level="warn" if malformed else "info",
        title="symbols 形态正常" if not malformed else f"有 {len(malformed)} 个非六位码",
        detail=(
            f"{row['total']:,} 行中空数组 {_pct(int(row['empty']), int(row['total']))}"
            f"（基线 35.3%，设计要求）；展开后 {uniq:,} 只标的；非六位码 {len(malformed)} 个"
        ),
        data={"empty": int(row["empty"]), "unique_symbols": int(uniq),
              "malformed": [r["s"] for r in malformed][:50]},
    )


def check_e6_event_id_reuse(con, data_dir) -> Check:
    """`event_id` 跨日复用——平台行为（按月复发的同题事件复用 id），**永不判 error**。"""
    rows = _rows(
        con,
        "SELECT event_id, count(DISTINCT event_time::DATE) AS days FROM events"
        " GROUP BY 1 HAVING count(DISTINCT event_time::DATE) > 1 ORDER BY days DESC",
    )
    return Check(
        id="E6",
        level="info",
        title=f"event_id 跨日复用 {len(rows)} 例（平台行为）",
        detail=(
            f"{len(rows)} 例、最多跨 {rows[0]['days'] if rows else 0} 天（基线 {BASELINE['event_id_reuse']}）。"
            "查询层不得拿它当主键去重，前端列表 key 必须带时间"
        ),
        data={"reused": [r["event_id"] for r in rows][:50]},
    )


def check_e7_gap(con, data_dir) -> Check:
    """覆盖缺口——**本地算**。

    不复用 `etl.runner.status()`：它调 `archive.coverage()`（子进程调 xiaoshi CLI，需网络与
    密钥、超时 300s），不可达时 `archive_last=None` 使缺口列表静默为空——那会把「查不到
    归档」打印成「缺口 0」。这里只比「本地语料窗口内、磁盘上却没有的日分区」，落在交易日
    上的缺口比自然日缺口严重。
    """
    base = _data_dir(data_dir)
    entries = etl_store.read_day_entries(base / "events", base / "raw" / "events")
    if not entries:
        return Check(id="E7", level="warn", title="本地无事件语料", detail="缺口无从判定")

    present = {e.date for e in entries}
    start = date.fromisoformat(min(present))
    end = date.fromisoformat(max(present))
    # 台账里记为 `empty` 的日子不算缺口——那是归档当天真的没有可收内容（与 status() 同一份语义）
    empty_days = etl_runner.empty_day_set(etl_runner.paths(base))

    missing: list[tuple[str, bool]] = []
    day = start
    while day <= end:
        stamp = day.isoformat()
        if stamp not in present and stamp not in empty_days:
            try:
                on_trading_day = cal.is_session(day)
            except cal.CalendarOutOfRange:
                on_trading_day = False
            missing.append((stamp, on_trading_day))
        day = date.fromordinal(day.toordinal() + 1)

    trading = [stamp for stamp, is_trading in missing if is_trading]
    natural = [stamp for stamp, is_trading in missing if not is_trading]
    level: Level = "error" if trading else ("warn" if natural else "info")
    return Check(
        id="E7",
        level=level,
        title="语料窗口内无缺口" if not missing else f"语料缺口 {len(missing)} 天",
        detail=(
            f"窗口 {start} → {end}（{len(present)} 天有分区）；"
            f"交易日缺口 {len(trading)} 天、自然日缺口 {len(natural)} 天；"
            f"台账记 empty 的 {len(empty_days)} 天不计入"
            + (f"；{_brief([*trading, *natural])}" if missing else "")
        ),
        data={"trading_day_gaps": trading, "natural_day_gaps": natural, "empty_days": sorted(empty_days)},
    )


# ── 日历、遗留物与挂账 ──────────────────────────────────────


def check_x1_calendar_runway(con, data_dir) -> Check:
    """冻结日历余量。到期 `CalendarOutOfRange` 会硬停 ETL 与回测——不是「再等等」能解决的。"""
    first, last = cal.coverage()
    runway = cal.runway()
    return Check(
        id="X1",
        level="warn" if runway < CALENDAR_RUNWAY_WARN_DAYS else "info",
        title=f"日历余量 {runway} 天",
        detail=(
            f"冻结日历 {first} → {last}，余量 {runway} 天（阈值 {CALENDAR_RUNWAY_WARN_DAYS} 天，"
            f"基线 {BASELINE['calendar_runway_days']} 天）。余量耗尽的出路是**按交易所"
            "当年休市通知补录后重跑 scripts/generate_calendar.py**——上界受官方已公布"
            "休市安排限制"
        ),
        data={"first": str(first), "last": str(last), "runway_days": runway},
    )


def check_x2_legacy_files(con, data_dir) -> Check:
    """P1 遗留物。parquet 侧已清干净，`raw/` 无人管——留着会被日后误读成语料。"""
    base = _data_dir(data_dir)
    legacy = sorted(
        path.name for path in (base / "raw" / "events").glob("*.jsonl")
    )
    lock = base / "raw" / ".xiaoshi-execution.lock"
    lock_note = ""
    if lock.exists():
        age_days = (date.today() - datetime.fromtimestamp(lock.stat().st_mtime).date()).days
        lock_note = f"；锁文件存在（{age_days} 天前，非阻塞信息）"
    return Check(
        id="X2",
        level="warn" if legacy else "info",
        title=f"raw/events 有 {len(legacy)} 个 P1 遗留文件" if legacy else "无遗留文件",
        detail=(
            f"`raw/events/` 下 P1 形状的 `{{symbol}}.jsonl` {len(legacy)} 个"
            f"（基线 {BASELINE['legacy_files']}）：{_brief(legacy)}{lock_note}"
        ),
        data={"legacy": legacy, "lock_exists": lock.exists()},
    )


def check_x3_ledger(con, data_dir) -> Check:
    """`etl_runs.jsonl` 逐行可解析。**宽松解析、缺键容忍**——schema 已演进过。"""
    path = _data_dir(data_dir) / "_meta" / "etl_runs.jsonl"
    if not path.exists():
        return Check(id="X3", level="warn", title="无 ETL 台账", detail=f"{path} 不存在")
    bad: list[str] = []
    scopes: list[str] = []
    for number, line in enumerate(path.read_text(encoding="utf-8").splitlines(), start=1):
        if not line.strip():
            continue
        try:
            scopes.append(json.loads(line).get("scope", "?"))
        except json.JSONDecodeError as exc:
            bad.append(f"第 {number} 行：{exc.msg}")
    return Check(
        id="X3",
        level="error" if bad else "info",
        title="ETL 台账可解析" if not bad else f"台账有 {len(bad)} 行无法解析",
        detail=f"{len(scopes)} 次运行（{_brief(scopes, 5)}）；解析失败 {len(bad)} 行"
        + (f"：{_brief(bad)}" if bad else ""),
        data={"runs": len(scopes), "scopes": scopes, "bad_lines": bad},
    )


def check_x4_index_lag(con, data_dir) -> Check:
    """向量索引落后：本地事件日分区 ↔ Qdrant 的 `day` 分区（M2c 补口）。

    **Qdrant 不可达降级为 info，不是 error**——索引是语料的派生物，它没跟上不该把整份体检
    判失败（同 B3 对 `adj_factor` 的口径）；但也不能静默：2026-10-09 收口当天索引落后了
    8 天，没有任何地方看得见，是手工对账才撞出来的。
    """
    base = _data_dir(data_dir)
    local = {
        path.name[len("cn-events_") : -len(".parquet")]
        for path in (base / "events").glob("cn-events_*.parquet")
    }
    if not local:
        return Check(id="X4", level="info", title="向量索引：无本地语料可对账", detail="events/ 下没有日分区")

    try:
        from app.rag import collection as rag_collection

        by_day = rag_collection.count_by_day(rag_collection.get_client())
    except Exception as exc:  # noqa: BLE001 - 见 docstring：依赖不可达不该判失败
        return Check(
            id="X4",
            level="info",
            title="向量索引：查不到（Qdrant 不可达）",
            detail=(
                f"本地 {len(local)} 天；{type(exc).__name__}: {exc}"[:200]
                + "——索引是派生物，本项不参与成败；但**别把「查不到」读成「没落后」**"
            ),
            data={"local_days": len(local), "error": f"{type(exc).__name__}"},
        )

    missing = sorted(local - set(by_day))
    empty = sorted(day for day in local & set(by_day) if not by_day[day])
    behind = [day for day in missing if day <= max(local)]
    return Check(
        id="X4",
        level="warn" if behind or empty else "info",
        title=(
            f"向量索引落后 {len(behind)} 天" if behind else "向量索引与语料一致"
        ),
        detail=(
            f"本地 {len(local)} 天 ↔ 索引 {len(by_day)} 天；未嵌 {len(behind)} 天"
            + (f"（{_brief(behind)}）" if behind else "")
            + (f"；嵌了但为 0 点 {len(empty)} 天（{_brief(empty)}）" if empty else "")
            + "。补嵌：`python scripts/embed_events.py`（ETL 之后自动跑，见 etl_embed_after_run）"
        ),
        data={"local_days": len(local), "index_days": len(by_day), "missing": behind, "empty": empty},
    )


def check_x5_bars_staleness(con, data_dir) -> Check:
    """行情停更：本地行情末端 vs 日历上「今天及以前最后一个交易日」（M2c 补口 + M2d 加源侧边界）。

    阈值按**交易日**给——行情不是日更（年度整片重下载），按自然日算会让每个周末都报一次。
    detail 里明写「不是日更」，否则读者会以为坏了。

    **M2d 起多报两件**：① 源侧止于哪天（读 `_meta/bars_sync.json`，**本地读、不联网**
    ——E7 的教训）；② 上一轮刷新是什么结果。有了这两件，「落后」才分得清是我们没拉还是
    源侧没发——这正是 M2d 立这条可见性的原因（2026-10-12：本地止于 09-30，体检只报 info，
    而源侧其实已经到 10-09）。
    """
    latest = _one(con, "SELECT max(trade_date) AS day FROM bars").get("day")
    state = bars.read_sync_state(_data_dir(data_dir) / "_meta")
    source = f"；源侧止于 {state.source_last}" if state.source_last else "；尚未探过源侧"
    probe = f"（{state.last_probe_at[:16]} 探测，上一轮 {state.status}）" if state.last_probe_at else ""
    if latest is None:
        return Check(id="X5", level="info", title="行情停更：无行情数据", detail=f"bars/ 下没有可读的分片{source}")
    expected = cal.last_session_on_or_before(date.today())
    behind = len(cal.sessions(latest, expected)) - 1 if expected > latest else 0
    return Check(
        id="X5",
        level="warn" if behind > BARS_STALE_TRADING_DAYS else "info",
        title=f"行情落后 {behind} 个交易日" if behind else "行情与日历一致",
        detail=(
            f"本地行情止于 {latest}，日历上最近一个交易日是 {expected}（落后 {behind} 个交易日，"
            f"阈值 {BARS_STALE_TRADING_DAYS}）{source}{probe}。**行情是年度整片的重下载、不是日更**"
            "（日常约 99MB 下载 + 全量分片校验约 190s，一个交易日 6–7 分钟，见 SPEC §3 M2d）；"
            "**源侧的滞后是观测值不是契约**——canonical 轨道实测连停过两个交易日（平台另有更快的 "
            "available 轨道，但有缺口、我们不用），所以落后几天要结合上面那个「源侧止于」看"
        ),
        data={
            "latest_bar": str(latest),
            "expected": str(expected),
            "behind_trading_days": behind,
            "source_last": state.source_last or None,
            "last_probe_at": state.last_probe_at or None,
            "last_status": state.status or None,
        },
    )


def check_x6_archive_stall(con, data_dir) -> Check:
    """归档自己停更：从 **ETL 台账**读最近一次的 `archive_last`（M2c 补口）。

    **本地读，不联网**——E7 那条教训就是别去调 xiaoshi CLI 的 `coverage()`（需网络与密钥、
    300s 超时，失败时静默把「查不到」显示成「缺口 0」）。台账每次运行都记了当时读到的
    `archive_last`，够用。抓的是「源侧不发了」，与 E7 的「源侧有、本地无」互补。
    """
    path = _data_dir(data_dir) / "_meta" / "etl_runs.jsonl"
    if not path.exists():
        return Check(id="X6", level="info", title="归档停更：无台账可判", detail=f"{path} 不存在")
    latest_run, latest_archive = None, None
    for line in reversed(path.read_text(encoding="utf-8").splitlines()):
        if not line.strip():
            continue
        try:
            entry = json.loads(line)
        except json.JSONDecodeError:
            continue  # 坏行交给 X3 报，这里只找能读的
        if entry.get("archive_last"):
            latest_archive, latest_run = entry["archive_last"], entry.get("started_at")
            break
    if not latest_archive:
        return Check(
            id="X6",
            level="info",
            title="归档停更：台账里没有 archive_last",
            detail="老格式的台账行没有这个键（schema 演进过）——**无从判断**，不当成停更",
        )
    stalled = (date.today() - date.fromisoformat(latest_archive)).days
    return Check(
        id="X6",
        level="warn" if stalled > ARCHIVE_STALL_DAYS else "info",
        title=f"归档上界停在 {latest_archive}（{stalled} 天前）" if stalled > ARCHIVE_STALL_DAYS else "归档在正常推进",
        detail=(
            f"最近一次运行的 `archive_last` = {latest_archive}（{stalled} 天前，阈值 {ARCHIVE_STALL_DAYS} 天，"
            f"读自 {latest_run}）。**源侧滚动窗口会停更**（实测停过 9 天，恢复后积压撞上 7 天回落窗口，"
            "漏掉中间的交易日）——停更期间 `--status` 的 gap 会一直是 0，**不能据此以为一切正常**；"
            "恢复发布那天先看 gap，>0 就跑 `--backfill`"
        ),
        data={"archive_last": latest_archive, "stalled_days": stalled, "last_run": latest_run},
    )


def _release_time(manifest_version: str) -> datetime | None:
    """从发布标识里抠出发布时刻（`history-public-v1-YYYYMMDDTHHMMSSZ`）。

    **解析不出返回 None，不猜**——这个值只做副作用（detail 旁证），判级不靠它。
    """
    match = re.search(r"(\d{8})T(\d{6})Z", manifest_version or "")
    if not match:
        return None
    try:
        return datetime.strptime(match.group(1) + match.group(2), "%Y%m%d%H%M%S").replace(tzinfo=UTC)
    except ValueError:
        return None


def check_x7_source_stall(con, data_dir) -> Check:
    """**源侧行情通道自己**停更：`bars_sync.json` 的 `source_last` 落后日历多少个交易日（E3a）。

    与 X5 的分工：X5 量「本地 vs 日历」——源侧冻结时它只会说「落后 N 个交易日」，
    **看不出是谁的锅**（我们没拉？还是源侧没发？）。本项量的是**源侧自己的数据边界**，
    标题直接给出归因。事件侧的同类问题由 X6 承担（那条量的就是源侧事件通道），不重复判。

    **判据锚在 `source_last`，不是发布标识的时间戳**——账本 26 轮刷新的实证里有
    「**发布会动、数据不动**」的形态：2026-10-13 那轮发布标识从 `…20261012T130505Z`
    前进到 `…20261012T200508Z`，而 `source_last` 一动不动仍是 10-09（走了完整 21 片下载
    会话，二级门禁判分片 sha 全同、未换入）。只盯发布标识，那天会判「源侧刚发过、正常」。
    **判据要锚在用户看得见的那一行**（页头「行情截至 X」显示的就是数据边界）。

    本地读、**不联网**——读的是 M2d 每次探测写下的门禁记忆，同 X5/X6 的既有口径。
    """
    state = bars.read_sync_state(_data_dir(data_dir) / "_meta")
    release = _release_time(state.manifest_version)
    share = {
        "manifest_version": state.manifest_version or None,
        "release_at": release.astimezone(CN_TZ).isoformat() if release else None,
        "last_probe_at": state.last_probe_at or None,
    }
    if not state.source_last:
        return Check(
            id="X7",
            level="info",
            title="源侧停滞：无从判断（没有 source_last）",
            detail=(
                "`_meta/bars_sync.json` 里没有 `source_last`（还没探过源侧，或字段缺）——"
                "**不当成停滞**。跑一次 `scripts/download_bars.py` 或等下一轮刷新即可拿到读数"
            ),
            data={"source_last": None, "stalled_trading_days": None, **share},
        )
    try:
        boundary = date.fromisoformat(state.source_last)
    except ValueError:
        return Check(
            id="X7",
            level="info",
            title="源侧停滞：无从判断（source_last 不是日期）",
            detail=f"`source_last` = {state.source_last!r} 不是日期——**无从判断**（不是停滞，也不是正常）",
            data={"source_last": state.source_last, "stalled_trading_days": None, **share},
        )

    expected = cal.last_session_on_or_before(date.today())
    stalled = len(cal.sessions(boundary, expected)) - 1 if expected > boundary else 0
    stalled_detail = (
        f"源侧最后一次发布 {release.astimezone(CN_TZ):%Y-%m-%d %H:%M}（北京，取自发布标识 "
        f"`{state.manifest_version}`）"
        if release
        else f"发布标识 `{state.manifest_version or '（空）'}` 读不出发布时间"
    )
    return Check(
        id="X7",
        level="warn" if stalled > SOURCE_STALL_TRADING_DAYS else "info",
        title=(
            f"源侧行情止于 {boundary}（{stalled} 个交易日未推进）"
            if stalled
            else "源侧行情与日历一致"
        ),
        detail=(
            f"源侧（canonical 轨道）的数据边界止于 {boundary}，日历上最近一个交易日是 {expected}"
            f"（落后 {stalled} 个交易日，阈值 {SOURCE_STALL_TRADING_DAYS}）；{stalled_detail}"
            f"（{state.last_probe_at[:16]} 探测，上一轮 {state.status}）。**这一项量的是源侧自己，"
            "不是我们**——本地是否已追平源侧看 X5，两者在追平时同值。⚠ **发布标识前进不等于数据前进**"
            "（实测 2026-10-13 标识换了一版而边界不动）⇒ 判据只认 `source_last`"
        ),
        data={
            "source_last": str(boundary),
            "expected": str(expected),
            "stalled_trading_days": stalled,
            **share,
        },
    )


def check_g1_datanotready(con, data_dir) -> Check:
    """挂账（只报不修）：`DataNotReady` 判据仍是「目录里有没有 parquet」。"""
    return Check(
        id="G1",
        level="info",
        title="挂账：DataNotReady 判据仍是「目录里有没有 parquet」",
        detail=(
            "`duckdb_client.connect()` 只看 bars/ 与 events/ 有没有文件。物化的原子换入已把"
            "「静默残缺」堵在写入侧，判据本身改成「清单声明的分片全在」留 M5——本模块的 B1/E1 "
            "已经具备该对账能力"
        ),
        data={"owner": "M5"},
    )


def check_g2_fingerprint(con, data_dir) -> Check:
    """**已销账**（原 M2a 遗留①「回测落库不含数据版本指纹」）——E7d 已交付，SPEC §7.7。

    保留该检查位而不是删掉：`CHECKS` 的标识（B1…G2）是报告与看板上的稳定锚，删一条会让
    G 组断档，下一个人看到 G1 后面没有 G2 时会去翻历史找原因——那正是这一条要省下的时间。
    """
    return Check(
        id="G2",
        level="info",
        title="已销账：backtest_runs 含数据版本指纹（E7d）",
        detail=(
            "原挂账**已交付**：`backtest_runs.data_digest` 列 + 报告 `meta.data_digest` + 列表/详情"
            "响应 + 前端「数据指纹」四处同值；口径是**窗口内分片**（`window_digest()`，只覆盖这次真会"
            "读到的数据，比全量更贴题）。旧记录缺失显示「—」且**不回填**——回填是拿今天的数据重算，"
            "属于伪造。见 SPEC §7.7"
        ),
        data={"status": "closed", "delivered_by": "E7d"},
    )


CHECKS: tuple[Callable[..., Check], ...] = (
    check_b1_shards,
    check_b2_duplicates,
    check_b3_nulls,
    check_b4_no_price,
    check_b5_steps,
    check_b6_status,
    check_b7_envelope,
    check_b8_calendar,
    check_e1_partitions,
    check_e2_duplicates,
    check_e3_available_at,
    check_e4_direction,
    check_e5_symbols,
    check_e6_event_id_reuse,
    check_e7_gap,
    check_x1_calendar_runway,
    check_x2_legacy_files,
    check_x3_ledger,
    check_x4_index_lag,
    check_x5_bars_staleness,
    check_x6_archive_stall,
    check_x7_source_stall,
    check_g1_datanotready,
    check_g2_fingerprint,
)


def run_all(*, data_dir: Path | None = None, only: set[str] | None = None) -> list[Check]:
    """跑完全部检查。数据没落盘时短路成一条 error——不打 traceback。"""
    base = _data_dir(data_dir)
    selected = [fn for fn in CHECKS if not only or fn.__name__.split("_")[1].upper() in only]
    try:
        con = dc.connect(base)
    except dc.DataNotReady as exc:
        return [Check(id="DATA", level="error", title="数据未就绪", detail=str(exc))]

    try:
        results: list[Check] = []
        for fn in selected:
            try:
                results.append(fn(con, base))
            except Exception as exc:  # 一条 SQL 炸掉不该吞掉整份报告
                results.append(
                    Check(
                        id=fn.__name__.split("_")[1].upper(),
                        level="error",
                        title="检查执行失败",
                        detail=f"{type(exc).__name__}: {exc}",
                    )
                )
        return results
    finally:
        con.close()


def exit_code(checks: list[Check], *, strict: bool = False) -> int:
    """有 error 退 1；`--strict` 时 warn 也退 1。"""
    levels = {check.level for check in checks}
    if "error" in levels or (strict and "warn" in levels):
        return 1
    return 0


def status_from_counts(*, error: int, warn: int) -> str:
    """**红灯口径**（E3a）：有 error 红、否则有 warn 黄、否则绿。

    两个入口共用这一条规则：手里是 `Check` 走 `overall_status`，手里是落档里的计数
    （看板读台账）走这里。**看板与 API 都从服务端拿结论**——前端不重算，重算就会有两套口径。
    与 `exit_code` 的分工：那个是给 CI/脚本的退出码（`--strict` 时 warn 也算失败），
    这个是给人看的颜色（warn 只标黄，永远不等于失败）。
    """
    if error:
        return "red"
    if warn:
        return "yellow"
    return "green"


def overall_status(checks: list[Check]) -> str:
    """`status_from_counts` 的 in-memory 形态——直接吃一轮 `run_all()` 的结果。"""
    return status_from_counts(
        error=sum(1 for check in checks if check.level == "error"),
        warn=sum(1 for check in checks if check.level == "warn"),
    )


def summarize(checks: list[Check]) -> str:
    """一行总账，给脚本收尾用。"""
    counts = {level: sum(1 for c in checks if c.level == level) for level in ("error", "warn", "info")}
    return (
        f"共 {len(checks)} 项：error {counts['error']}、warn {counts['warn']}、info {counts['info']}"
    )
