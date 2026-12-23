"""P6-Sm S2d：内部策略信号端点（PIT 截断 / 前收缩放 / 沙箱 / 鉴权）。"""

from __future__ import annotations

import asyncio
from datetime import date
from pathlib import Path

import pytest
from fastapi.testclient import TestClient

from app.core.config import get_settings
from app.main import app
from app.strategy import SandboxError, SandboxLimits, market_signals
from app.strategy.market_signals import build_signal_bars, decide_strategy
from app.strategy.sandbox import run_user_signals
from tests.conftest import make_backtest_dir, trading_days

SYMBOL = "600519"
STRATEGY_ID = "11111111-1111-1111-1111-111111111111"
BACKTEST_ID = "22222222-2222-2222-2222-222222222222"

THRESHOLD_SOURCE = '''
PARAMS = {"threshold": {"type": "float", "default": 11.0, "min": 0, "max": 100}}
USES_EVENTS = False

def on_bar(ctx, p):
    if ctx.position.is_flat and ctx.bar.close > p["threshold"]:
        return [Signal(Side.BUY, reason="above threshold")]
    if not ctx.position.is_flat and ctx.bar.close < p["threshold"]:
        return [Signal(Side.SELL, reason="below threshold")]
    return []
'''

STATEFUL_SOURCE = '''
USES_EVENTS = False
_CALLS = [0]

def on_bar(ctx):
    _CALLS[0] += 1
    return [Signal(Side.BUY, reason=f"call={_CALLS[0]} idx={ctx.index} len={len(ctx.history)}")]
'''


def _history_rows(start: date, count: int, close: float = 10.0) -> list[dict[str, object]]:
    rows = []
    for day in trading_days(start, count):
        c = close
        rows.append({"trade_date": day, "open": c, "high": c, "low": c, "close": c, "volume": 1e5})
    return rows


@pytest.fixture
def data_dir(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    rows = _history_rows(date(2026, 12, 1), 23, 10.0)
    # A bar on/after anchor_date must be ignored by the historical loader cutoff.
    rows.append(
        {"trade_date": date(2026, 12, 24), "open": 99.0, "high": 99.0, "low": 99.0, "close": 99.0, "volume": 1e5}
    )
    root = make_backtest_dir(tmp_path, rows, events=[])
    monkeypatch.setattr(get_settings(), "data_dir", root)
    return root


def _decision_body(**overrides: object) -> dict[str, object]:
    body: dict[str, object] = {
        "strategy_id": STRATEGY_ID,
        "strategy_version": 1,
        "backtest_run_id": BACKTEST_ID,
        "strategy_name": "阈值策略",
        "source": THRESHOLD_SOURCE,
        "symbol": SYMBOL,
        "decision_date": "2026-12-25",
        "anchor_date": "2026-12-24",
        "anchor_prev_close_cents": 1000,
        "params": {"threshold": 11.0},
        "market_bars": [
            {
                "trade_date": "2026-12-24",
                "open_cents": 1100,
                "high_cents": 1210,
                "low_cents": 1090,
                "close_cents": 1200,
                "volume": 50000,
            }
        ],
        "account": {
            "cash_available_cents": 100_000_000,
            "equity_cents": 100_000_000,
            "position_shares": 0,
            "avg_cost_cents": 0,
        },
        "lookback_bars": 250,
    }
    body.update(overrides)
    return body


def test_build_signal_bars_pit_scale_merge_and_lookback() -> None:
    historical = [
        {"trade_date": day, "open": 5.0, "high": 5.0, "low": 5.0, "close": 5.0, "volume": 100}
        for day in trading_days(date(2026, 12, 1), 5)
    ]
    # 历史最后收盘 5.0 元，市场首日前收 10.0 元 → 历史整体放大 2 倍。
    market_bars = [
        {
            "trade_date": "2026-12-24",
            "open_cents": 1100,
            "high_cents": 1200,
            "low_cents": 1050,
            "close_cents": 1150,
            "volume": 200,
        },
        # 等于决策日的 bar 必须被丢弃（防御性，端点校验也会拒绝）
        {
            "trade_date": "2026-12-25",
            "open_cents": 2000,
            "high_cents": 2000,
            "low_cents": 2000,
            "close_cents": 2000,
            "volume": 1,
        },
    ]
    bars = build_signal_bars(
        historical,
        market_bars,
        decision_date=date(2026, 12, 25),
        anchor_date=date(2026, 12, 24),
        anchor_prev_close_cents=1000,
        lookback_bars=250,
    )
    assert len(bars) == 6
    assert bars[0]["close"] == pytest.approx(10.0)
    assert bars[-1]["trade_date"] == date(2026, 12, 24)
    assert bars[-1]["close"] == pytest.approx(11.5)
    assert all(bar["trade_date"] < date(2026, 12, 25) for bar in bars)
    short = build_signal_bars(
        historical,
        market_bars,
        decision_date=date(2026, 12, 25),
        anchor_date=date(2026, 12, 24),
        anchor_prev_close_cents=1000,
        lookback_bars=3,
    )
    assert [bar["trade_date"] for bar in short] == [
        date(2026, 12, 4),
        date(2026, 12, 5),
        date(2026, 12, 24),
    ]


def test_endpoint_buy_and_sell_signals_with_pit_history(data_dir: Path) -> None:
    client = TestClient(app)
    response = client.post("/internal/market/strategy-decision", json=_decision_body())
    assert response.status_code == 200, response.text
    payload = response.json()
    assert payload["ok"] is True
    assert payload["bars"] == 24  # 23 historical bars + 1 market bar; anchor-day 99.0 ignored
    assert payload["last_bar_date"] == "2026-12-24"
    assert payload["signals"] == [
        {"side": "buy", "reason": "above threshold", "event_id": None}
    ]
    # Holding shares + falling price -> sell signal.
    body = _decision_body(
        params={"threshold": 11.0},
        market_bars=[
            {
                "trade_date": "2026-12-24",
                "open_cents": 950,
                "high_cents": 960,
                "low_cents": 900,
                "close_cents": 900,
                "volume": 50000,
            }
        ],
        account={
            "cash_available_cents": 50_000_000,
            "equity_cents": 100_000_000,
            "position_shares": 1000,
            "avg_cost_cents": 100000,
        },
    )
    response = client.post("/internal/market/strategy-decision", json=body)
    assert response.status_code == 200, response.text
    payload = response.json()
    assert payload["ok"] is True
    assert payload["signals"][0]["side"] == "sell"
    assert payload["signals"][0]["reason"] == "below threshold"


def test_endpoint_rejects_bars_on_or_after_decision_date(data_dir: Path) -> None:
    client = TestClient(app)
    body = _decision_body()
    body["market_bars"] = [
        {
            "trade_date": "2026-12-25",
            "open_cents": 1000,
            "high_cents": 1000,
            "low_cents": 1000,
            "close_cents": 1000,
            "volume": 1,
        }
    ]
    response = client.post("/internal/market/strategy-decision", json=body)
    assert response.status_code == 422
    assert "decision_date" in response.text
    # duplicate dates and anchor after decision date are rejected too.
    dup_bar = {
        "trade_date": "2026-12-24",
        "open_cents": 1000,
        "high_cents": 1000,
        "low_cents": 1000,
        "close_cents": 1000,
        "volume": 1,
    }
    dup = _decision_body(market_bars=[dup_bar, dup_bar])
    assert client.post("/internal/market/strategy-decision", json=dup).status_code == 422
    bad_anchor = _decision_body(anchor_date="2026-12-26")
    assert client.post("/internal/market/strategy-decision", json=bad_anchor).status_code == 422


def test_endpoint_stateful_strategy_receives_full_history_in_order(data_dir: Path) -> None:
    client = TestClient(app)
    body = _decision_body(source=STATEFUL_SOURCE, params={})
    response = client.post("/internal/market/strategy-decision", json=body)
    assert response.status_code == 200, response.text
    payload = response.json()
    assert payload["ok"] is True
    # 24 bars -> on_bar called 24 times, only the last bar's signal returned.
    assert payload["bars"] == 24
    assert len(payload["signals"]) == 1
    assert payload["signals"][0]["reason"] == "call=24 idx=23 len=24"


def test_endpoint_strategy_errors_and_missing_data(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, data_dir: Path
) -> None:
    client = TestClient(app)
    # Static check error.
    response = client.post(
        "/internal/market/strategy-decision",
        json=_decision_body(source="def on_bar(ctx):\n    return [Signal(Side.BUY)]\nimport os\n"),
    )
    assert response.status_code == 200
    payload = response.json()
    assert payload["ok"] is False
    assert payload["error"]["code"] == "STRATEGY_CHECK_FAILED"

    # Params out of range.
    response = client.post(
        "/internal/market/strategy-decision",
        json=_decision_body(params={"threshold": 999.0}),
    )
    payload = response.json()
    assert payload["ok"] is False and payload["error"]["code"] == "PARAMS_INVALID"

    # Runtime exception inside on_bar.
    bad_source = THRESHOLD_SOURCE.replace(
        'return [Signal(Side.BUY, reason="above threshold")]',
        'raise ValueError("boom")',
    )
    response = client.post(
        "/internal/market/strategy-decision",
        json=_decision_body(source=bad_source),
    )
    payload = response.json()
    assert payload["ok"] is False and payload["error"]["code"] == "STRATEGY_REJECTED"
    assert "boom" in payload["error"]["message"]

    # No historical data and no market bars -> NO_DATA.
    empty_dir = tmp_path / "empty"
    empty_dir.mkdir()
    make_backtest_dir(empty_dir, [], events=[])
    monkeypatch.setattr(get_settings(), "data_dir", empty_dir)
    response = client.post(
        "/internal/market/strategy-decision",
        json=_decision_body(market_bars=[]),
    )
    payload = response.json()
    assert payload["ok"] is False and payload["error"]["code"] == "NO_DATA"


def test_endpoint_internal_token(data_dir: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    client = TestClient(app)
    monkeypatch.setenv("MARKET_INTERNAL_TOKEN", "test-internal-token")
    get_settings.cache_clear()
    try:
        body = _decision_body()
        assert client.post("/internal/market/strategy-decision", json=body).status_code == 401
        assert (
            client.post(
                "/internal/market/strategy-decision",
                json=body,
                headers={"X-Internal-Token": "wrong"},
            ).status_code
            == 401
        )
        response = client.post(
            "/internal/market/strategy-decision",
            json=body,
            headers={"X-Internal-Token": "test-internal-token"},
        )
        assert response.status_code == 200 and response.json()["ok"] is True
    finally:
        get_settings.cache_clear()


def test_sandbox_wall_limit_and_envelope(monkeypatch: pytest.MonkeyPatch, data_dir: Path) -> None:
    loop_source = "USES_EVENTS = False\ndef on_bar(ctx):\n    while True:\n        pass\n"
    limits = SandboxLimits(
        wall_seconds=1.0, cpu_seconds=5, memory_mb=1024, output_bytes=100_000, stderr_bytes=10_000
    )
    # Infinite loop is stopped by CPU/Wall limits -> SandboxError with explicit kind.
    with pytest.raises(SandboxError) as exc_info:
        asyncio.run(
            run_user_signals(
                loop_source,
                symbol=SYMBOL,
                bars=[
                    {
                        "trade_date": "2026-12-24",
                        "open": 10.0,
                        "high": 10.0,
                        "low": 10.0,
                        "close": 10.0,
                        "volume": 1.0,
                        "is_suspended": False,
                    }
                ],
                params={},
                account={
                    "cash_available_cents": 1000,
                    "equity_cents": 1000,
                    "position_shares": 0,
                    "avg_cost_cents": 0,
                },
                limits=limits,
            )
        )
    assert exc_info.value.kind in {"cpu", "wall"}

    # decide_strategy maps SandboxError to the error envelope.
    async def fake_signals(*args: object, **kwargs: object) -> dict[str, object]:
        raise SandboxError("wall timeout", kind="wall")

    monkeypatch.setattr(market_signals, "run_user_signals", fake_signals)
    result = asyncio.run(
        decide_strategy(
            symbol=SYMBOL,
            decision_date=date(2026, 12, 25),
            anchor_date=date(2026, 12, 24),
            anchor_prev_close_cents=1000,
            market_bars=[
                {
                    "trade_date": date(2026, 12, 24),
                    "open_cents": 1000,
                    "high_cents": 1000,
                    "low_cents": 1000,
                    "close_cents": 1000,
                    "volume": 1,
                }
            ],
            account={
                "cash_available_cents": 1000,
                "equity_cents": 1000,
                "position_shares": 0,
                "avg_cost_cents": 0,
            },
            source=THRESHOLD_SOURCE,
            params={"threshold": 11.0},
        )
    )
    assert result["ok"] is False
    assert result["error"]["code"] == "SANDBOX_ERROR"
    assert result["error"]["kind"] == "wall"
