"""P6-Sm S2d：共享市场策略运行器的内部信号端点。

`POST /internal/market/strategy-decision` 只供 Go `market-core strategy` 角色在私网 / 回环调用：
`MARKET_INTERNAL_TOKEN` 非空时校验 `X-Internal-Token`，为空时只允许回环（与 RAG 服务同口径）。
请求只包含冻结的策略版本源码、参数、市场模拟日线与账户快照；历史 PIT 日线由本服务按
`anchor_date - 1 天` 截止读取并缩放对齐前收——任何 `>= decision_date` 的 bar 都进不来。
"""

from __future__ import annotations

import hmac
from datetime import date
from typing import Any
from uuid import UUID

from fastapi import APIRouter, Depends, Header, HTTPException, Request
from pydantic import BaseModel, ConfigDict, Field, model_validator

from app.core.config import get_settings
from app.strategy.market_signals import decide_strategy, validate_source_and_params

router = APIRouter(prefix="/internal/market", tags=["internal-market"])


def _authorize_internal(
    request: Request, x_internal_token: str | None = Header(default=None, alias="X-Internal-Token")
) -> None:
    token = get_settings().market_internal_token.get_secret_value()
    if token:
        if not x_internal_token or not hmac.compare_digest(x_internal_token, token):
            raise HTTPException(status_code=401, detail="内部接口鉴权失败")
        return
    host = request.client.host if request.client is not None else ""
    if host not in {"127.0.0.1", "::1", "testclient"}:
        raise HTTPException(status_code=403, detail="未配置 MARKET_INTERNAL_TOKEN：只允许回环访问")


class MarketBar(BaseModel):
    model_config = ConfigDict(extra="forbid")

    trade_date: date
    open_cents: int = Field(gt=0)
    high_cents: int = Field(gt=0)
    low_cents: int = Field(gt=0)
    close_cents: int = Field(gt=0)
    volume: int = Field(ge=0)
    is_suspended: bool = False

    @model_validator(mode="after")
    def _check_ohlc(self) -> MarketBar:
        if self.high_cents < self.low_cents:
            raise ValueError("high_cents must be >= low_cents")
        return self


class AccountSnapshot(BaseModel):
    model_config = ConfigDict(extra="forbid")

    cash_available_cents: int = Field(ge=0)
    equity_cents: int = Field(ge=0)
    position_shares: int = Field(ge=0)
    avg_cost_cents: int = Field(default=0, ge=0)


class StrategyDecisionRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    strategy_id: UUID
    strategy_version: int = Field(gt=0)
    backtest_run_id: UUID
    strategy_name: str = ""
    source: str = Field(min_length=1, max_length=65_536)
    symbol: str = Field(pattern=r"^\d{6}$")
    decision_date: date
    anchor_date: date
    anchor_prev_close_cents: int = Field(gt=0)
    params: dict[str, Any] = Field(default_factory=dict)
    market_bars: list[MarketBar] = Field(default_factory=list, max_length=500)
    account: AccountSnapshot
    lookback_bars: int = Field(default=250, ge=20, le=500)

    @model_validator(mode="after")
    def _check_pit(self) -> StrategyDecisionRequest:
        if self.anchor_date > self.decision_date:
            raise ValueError("anchor_date must be <= decision_date")
        seen: set[date] = set()
        for bar in self.market_bars:
            if bar.trade_date >= self.decision_date:
                raise ValueError("market_bars must be strictly before decision_date")
            if bar.trade_date < self.anchor_date:
                raise ValueError("market_bars trade_date must be >= anchor_date")
            if bar.trade_date in seen:
                raise ValueError("duplicate market_bars trade_date")
            seen.add(bar.trade_date)
        return self


@router.post("/strategy-decision")
async def strategy_decision(
    body: StrategyDecisionRequest,
    _: None = Depends(_authorize_internal),
) -> dict[str, Any]:
    normalized, error = validate_source_and_params(body.source, body.params)
    if error is not None:
        return {"ok": False, "error": error}
    return await decide_strategy(
        symbol=body.symbol,
        decision_date=body.decision_date,
        anchor_date=body.anchor_date,
        anchor_prev_close_cents=body.anchor_prev_close_cents,
        market_bars=[bar.model_dump() for bar in body.market_bars],
        account=body.account.model_dump(),
        source=body.source,
        params=normalized or {},
        strategy_name=body.strategy_name,
        lookback_bars=body.lookback_bars,
    )
