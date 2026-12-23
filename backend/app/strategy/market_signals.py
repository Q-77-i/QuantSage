"""P6-Sm S2d：共享市场日线策略信号装配（PIT 口径 + 前收缩放 + 沙箱调用）。

决策时点 `pre_open`：只允许看到决策交易日之前已经收盘的日线。历史部分来自数据层
（`duckdb_client.bars`，查询截止 `anchor_date - 1 天`，adjust=qfq），按市场首日前收
`anchor_prev_close_cents` 等比缩放；市场模拟日线由 Go 传入（cents → 元），只接受
`anchor_date <= trade_date < decision_date` 的 bar；两者合并排序后取最后 `lookback_bars`
根。任何 `trade_date >= decision_date` 的 bar 都不进入策略视野。
"""

from __future__ import annotations

import asyncio
from collections.abc import Mapping, Sequence
from datetime import date, timedelta
from pathlib import Path
from typing import Any

from app.core.config import get_settings
from app.data import duckdb_client as dc
from app.strategy import SandboxError, StrategyRejected
from app.strategy.api import parse_meta
from app.strategy.params import validate_params
from app.strategy.sandbox import run_user_signals
from app.strategy.static_check import check_source, format_findings, has_errors


def _as_date(value: object) -> date:
    if isinstance(value, date):
        return value
    return date.fromisoformat(str(value))


def load_historical_bars(
    symbol: str, anchor_date: date, *, data_dir: Path | None = None
) -> list[dict[str, Any]]:
    """读取该标的截至 `anchor_date - 1 天` 的历史日线（严格 PIT 截断）。"""
    end = (anchor_date - timedelta(days=1)).isoformat()
    return dc.bars(
        symbol,
        end=end,
        adjust="qfq",
        data_dir=data_dir if data_dir is not None else get_settings().data_dir,
    )


def build_signal_bars(
    historical_rows: Sequence[Mapping[str, Any]],
    market_bars: Sequence[Mapping[str, Any]],
    *,
    decision_date: date,
    anchor_date: date,
    anchor_prev_close_cents: int,
    lookback_bars: int = 250,
) -> list[dict[str, Any]]:
    """合并历史（已缩放）与市场模拟日线，只保留 `< decision_date` 的 bar。"""
    history = [
        row
        for row in historical_rows
        if row.get("trade_date") is not None and _as_date(row["trade_date"]) < anchor_date
    ]
    history.sort(key=lambda row: _as_date(row["trade_date"]))
    factor = 1.0
    if history:
        last_close = float(history[-1].get("close") or 0.0)
        anchor_yuan = float(anchor_prev_close_cents) / 100.0
        if last_close > 0 and anchor_yuan > 0:
            factor = anchor_yuan / last_close
    merged: dict[date, dict[str, Any]] = {}
    for row in history:
        day = _as_date(row["trade_date"])
        if day >= decision_date or day >= anchor_date:
            continue
        merged[day] = {
            "trade_date": day,
            "open": float(row["open"]) * factor,
            "high": float(row["high"]) * factor,
            "low": float(row["low"]) * factor,
            "close": float(row["close"]) * factor,
            "volume": float(row.get("volume") or 0.0),
            "is_suspended": bool(row.get("is_suspended", False)),
        }
    for row in market_bars:
        day = _as_date(row["trade_date"])
        if day < anchor_date or day >= decision_date:
            continue
        merged[day] = {
            "trade_date": day,
            "open": float(row["open_cents"]) / 100.0,
            "high": float(row["high_cents"]) / 100.0,
            "low": float(row["low_cents"]) / 100.0,
            "close": float(row["close_cents"]) / 100.0,
            "volume": float(row.get("volume") or 0.0),
            "is_suspended": bool(row.get("is_suspended", False)),
        }
    bars = [merged[day] for day in sorted(merged) if day < decision_date]
    if lookback_bars > 0 and len(bars) > lookback_bars:
        bars = bars[-lookback_bars:]
    return bars


def validate_source_and_params(
    source: str, params: Mapping[str, Any]
) -> tuple[dict[str, int | float | bool] | None, dict[str, Any] | None]:
    """运行前静态检查与参数归一；返回 `(归一参数, 错误字典)`。"""
    findings = check_source(source)
    if has_errors(findings):
        return None, {"code": "STRATEGY_CHECK_FAILED", "message": format_findings(findings)}
    try:
        meta = parse_meta(source)
        normalized = validate_params(meta.params, params)
    except StrategyRejected as exc:
        error: dict[str, Any] = {"code": "PARAMS_INVALID", "message": str(exc)}
        if exc.line:
            error["line"] = exc.line
        return None, error
    return normalized, None


async def decide_strategy(
    *,
    symbol: str,
    decision_date: date,
    anchor_date: date,
    anchor_prev_close_cents: int,
    market_bars: Sequence[Mapping[str, Any]],
    account: Mapping[str, Any],
    source: str,
    params: Mapping[str, Any],
    strategy_name: str = "",
    lookback_bars: int = 250,
    data_dir: Path | None = None,
) -> dict[str, Any]:
    """装配 PIT 日线并调用信号沙箱；所有失败都返回 `{ok: false, error: {...}}` 信封。"""
    try:
        historical = await asyncio.to_thread(
            load_historical_bars, symbol, anchor_date, data_dir=data_dir
        )
    except Exception as exc:  # noqa: BLE001 - 数据层缺失/未就绪统一转成明确错误
        return {
            "ok": False,
            "error": {"code": "NO_DATA", "message": f"读取历史日线失败：{exc}"},
        }
    bars = build_signal_bars(
        historical,
        market_bars,
        decision_date=decision_date,
        anchor_date=anchor_date,
        anchor_prev_close_cents=anchor_prev_close_cents,
        lookback_bars=lookback_bars,
    )
    if not bars:
        return {
            "ok": False,
            "error": {
                "code": "NO_DATA",
                "message": f"{symbol} 截至 {decision_date.isoformat()} 前无可用日线",
            },
        }
    worker_bars = [
        {
            "trade_date": bar["trade_date"].isoformat(),
            "open": bar["open"],
            "high": bar["high"],
            "low": bar["low"],
            "close": bar["close"],
            "volume": bar["volume"],
            "is_suspended": bar["is_suspended"],
        }
        for bar in bars
    ]
    try:
        envelope = await run_user_signals(
            source,
            symbol=symbol,
            strategy_name=strategy_name,
            params=params,
            bars=worker_bars,
            account=account,
        )
    except StrategyRejected as exc:
        error: dict[str, Any] = {"code": "STRATEGY_REJECTED", "message": str(exc)}
        if exc.line:
            error["line"] = exc.line
        return {"ok": False, "error": error}
    except SandboxError as exc:
        return {
            "ok": False,
            "error": {"code": "SANDBOX_ERROR", "kind": exc.kind, "message": str(exc)},
        }
    return envelope


__all__ = [
    "build_signal_bars",
    "decide_strategy",
    "load_historical_bars",
    "validate_source_and_params",
]
