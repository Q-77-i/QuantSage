"""P6-Sm S0 金向量：fixture 新鲜度 + 数值口径校验（纯离线）。

fixture 是 Go / Python 跨语言对拍的唯一数值契约；本测试验证：
1. `tests/fixtures/p6_market_golden.json` 与生成器输出一致（防止手改 / 漂移）；
2. 费用 / 涨跌停用例与现有 `CostModel` / `a_share_rules` 参考实现一致；
3. 订单守卫、状态机、账本、收益、AI 标签 / 统一规则、S0 冻结项与 SPEC v5.3 一致
   （S1b 状态机补齐 4 条合法转移，共 77 条）。
"""

from __future__ import annotations

import json
from decimal import ROUND_HALF_UP, Decimal
from pathlib import Path
from typing import Any

import pytest

from app.backtest.a_share_rules import LOT_SIZE, RejectCode, limit_band, limit_pct, round_to_cent
from app.backtest.costs import CostModel
from app.backtest.types import Side
from scripts.gen_market_golden_vectors import (
    FROZEN_RULES,
    ORDER_TRANSITIONS,
    TERMINAL_STATUSES,
    build_vectors,
    render,
)

FIXTURE = Path(__file__).resolve().parent / "fixtures" / "p6_market_golden.json"
COSTS = CostModel()


@pytest.fixture(scope="module")
def payload() -> dict[str, Any]:
    return json.loads(FIXTURE.read_text(encoding="utf-8"))


def _cases(payload: dict[str, Any], group: str) -> list[dict[str, Any]]:
    return [case for case in payload["cases"] if case["group"] == group]


def _case(payload: dict[str, Any], case_id: str) -> dict[str, Any]:
    matches = [case for case in payload["cases"] if case["id"] == case_id]
    assert len(matches) == 1, case_id
    return matches[0]


def _cents(yuan: float) -> int:
    return int((Decimal(str(round_to_cent(yuan))) * 100).to_integral_value(rounding=ROUND_HALF_UP))


def test_fixture_matches_generator(payload: dict[str, Any]) -> None:
    assert FIXTURE.read_text(encoding="utf-8") == render(build_vectors())
    assert payload == build_vectors()


def test_schema_and_groups(payload: dict[str, Any]) -> None:
    assert payload["schema_version"] == 1
    assert payload["generated_by"].endswith("gen_market_golden_vectors.py")
    ids = [case["id"] for case in payload["cases"]]
    assert len(ids) == len(set(ids)), "金向量 id 必须唯一且稳定"
    groups = {case["group"] for case in payload["cases"]}
    assert groups == {"fee", "limits", "order_guard", "state_machine", "returns", "ledger", "ai", "matching"}
    assert payload["frozen_rules"] == FROZEN_RULES


def test_fee_vectors_match_existing_cost_model(payload: dict[str, Any]) -> None:
    cases = _cases(payload, "fee")
    assert len(cases) >= 5
    for case in cases:
        inputs, expected = case["inputs"], case["expected"]
        side = Side(inputs["side"])
        qty, price_cents = inputs["qty"], inputs["price_cents"]
        commission_yuan, stamp_yuan = COSTS.fees(side, qty, price_cents / 100.0)
        gross = qty * price_cents
        assert expected["gross_cents"] == gross, case["id"]
        assert expected["commission_cents"] == _cents(commission_yuan), case["id"]
        assert expected["stamp_tax_cents"] == _cents(stamp_yuan), case["id"]
        if side is Side.BUY:
            assert expected["reserve_cents"] == gross + expected["commission_cents"] + expected["stamp_tax_cents"]
        else:
            assert expected["net_proceeds_cents"] == gross - expected["commission_cents"] - expected["stamp_tax_cents"]
    # SPEC 中明确写出的示例值
    assert _case(payload, "fee.min_commission_100x1000")["expected"]["commission_cents"] == 500
    assert _case(payload, "fee.rate_boundary_gross_2002000")["expected"]["commission_cents"] == 501
    assert _case(payload, "fee.stamp_tax_round_sell_100x1050")["expected"] == {
        "gross_cents": 105000,
        "commission_cents": 500,
        "stamp_tax_cents": 53,
        "net_proceeds_cents": 104447,
    }
    assert _case(payload, "fee.buy_reserve_example_100x150000")["expected"]["reserve_cents"] == 15_003_750


def test_limit_vectors_match_existing_rules(payload: dict[str, Any]) -> None:
    for case in _cases(payload, "limits"):
        inputs, expected = case["inputs"], case["expected"]
        pct = limit_pct(inputs["symbol"], is_st=inputs["is_st"])
        if pct is None:
            assert expected == {
                "limit_pct": None,
                "limit_up_cents": None,
                "limit_down_cents": None,
                "listed": False,
            }, case["id"]
            continue
        band = limit_band(inputs["prev_close_cents"] / 100.0, pct)
        assert expected["limit_pct"] == pct, case["id"]
        assert expected["limit_up_cents"] == _cents(band.up), case["id"]
        assert expected["limit_down_cents"] == _cents(band.down), case["id"]
        assert expected["listed"] is True, case["id"]
    # 现有实现 ST 主板是 10%（_ST_MAIN_BOARD=0.10），金向量钉住避免按教科书 5% 实现
    st = _case(payload, "limits.st_main_board_10pct")["expected"]
    assert st == {"limit_pct": 0.1, "limit_up_cents": 1100, "limit_down_cents": 900, "listed": True}
    assert _case(payload, "limits.unknown_board")["expected"]["listed"] is False


def test_order_guard_vectors(payload: dict[str, Any]) -> None:
    assert _case(payload, "order_guard.buy_lot_150_rejected")["expected"] == {
        "accepted": False,
        "reject_code": RejectCode.LOT.value,
    }
    assert _case(payload, "order_guard.buy_lot_100_accepted")["expected"] == {
        "accepted": True,
        "reject_code": None,
    }
    assert _case(payload, "order_guard.t1_same_day_sell_rejected")["expected"]["reject_code"] == RejectCode.T1.value
    assert _case(payload, "order_guard.t1_next_day_sell_accepted")["expected"]["accepted"] is True
    market = _case(payload, "order_guard.market_buy_reserve_at_limit_up")["expected"]
    assert market["reserve_cents"] == 110500
    assert market["commission_cents"] == 500
    assert _case(payload, "order_guard.unknown_board_symbol_disabled")["expected"] == {
        "tradable": False,
        "reject_code": "REJECT_SYMBOL_DISABLED",
    }
    assert LOT_SIZE == 100


def test_state_machine_vectors(payload: dict[str, Any]) -> None:
    cases = _cases(payload, "state_machine")
    for case in cases:
        inputs, expected = case["inputs"], case["expected"]
        target = ORDER_TRANSITIONS.get((inputs["from"], inputs["event"]))
        assert expected["to"] == target, case["id"]
        assert expected["valid"] is (target is not None), case["id"]
        if not expected["valid"]:
            assert inputs["from"] in TERMINAL_STATUSES or inputs["event"] not in {
                e for (f, e) in ORDER_TRANSITIONS if f == inputs["from"]
            }
    valid_ids = {case["id"] for case in cases if case["expected"]["valid"]}
    assert len(valid_ids) == len(ORDER_TRANSITIONS)
    # 终态不可再转移
    for status in TERMINAL_STATUSES:
        assert not [key for key in ORDER_TRANSITIONS if key[0] == status], status


def test_return_vectors(payload: dict[str, Any]) -> None:
    for case in _cases(payload, "returns"):
        inputs, expected = case["inputs"], case["expected"]
        if inputs["kind"] == "absolute":
            diff = inputs["equity_cents"] - inputs["initial_capital_cents"]
            ratio = Decimal(diff) / Decimal(inputs["initial_capital_cents"])
            assert expected["pnl_cents"] == diff, case["id"]
            assert Decimal(expected["absolute_return"]) == ratio, case["id"]
            continue
        active, season = inputs["active_days"], inputs["season_days"]
        sufficient = active >= 5 and active * 10 >= season and active > 0
        assert expected["sample_sufficient"] is sufficient, case["id"]
        if active <= 0:
            assert expected["normalized_return"] is None
            continue
        growth = Decimal(1) + Decimal(inputs["cumulative_return"])
        expected_value = growth ** (Decimal(season) / Decimal(active)) - 1
        assert Decimal(expected["normalized_return"]).quantize(Decimal("0.0000000001")) == expected_value.quantize(
            Decimal("0.0000000001"), rounding=ROUND_HALF_UP
        ), case["id"]
    assert _case(payload, "returns.normalized_full_20_of_40")["expected"]["normalized_return"] == "0.2100000000"
    assert _case(payload, "returns.normalized_active_lt_5")["expected"]["sample_sufficient"] is False
    assert _case(payload, "returns.normalized_8_of_80_boundary_ratio")["expected"]["sample_sufficient"] is True
    assert _case(payload, "returns.normalized_5_of_60_ratio_below")["expected"]["sample_sufficient"] is False


def test_ledger_vectors_are_balanced(payload: dict[str, Any]) -> None:
    cases = _cases(payload, "ledger")
    assert len(cases) == 5
    partial = _case(payload, "ledger.partial_fill_40_then_cancel")
    inputs, expected = partial["inputs"], partial["expected"]
    rows = expected["balance_rows"]
    by_asset: dict[str, int] = {}
    for row in rows:
        by_asset[row["asset"]] = by_asset.get(row["asset"], 0) + row["amount"]
    assert all(value == 0 for value in by_asset.values()), by_asset
    assert expected["cash_sum_zero"] is True and expected["share_sum_zero"] is True
    # 核心数值：金额与数量守恒、预留 / 成交 / 释放 / 费用
    assert inputs["buy_order"]["qty"] == 100 and inputs["fill_qty"] == 40
    assert expected["buyer_reserve_initial_cents"] == 10_552_638
    assert expected["buyer_fill_cash_cents"] == 4_201_050
    assert expected["buyer_release_cents"] == 6_351_588
    assert expected["seller_net_proceeds_cents"] == 4_196_850
    assert expected["fee_income_cents"] == 4_200
    assert expected["buyer_reserve_initial_cents"] == (
        expected["buyer_fill_cash_cents"] + expected["buyer_release_cents"]
    )
    assert expected["buyer_fill_cash_cents"] - expected["seller_net_proceeds_cents"] == expected["fee_income_cents"]
    assert expected["buy_order"] == {"filled_qty": 40, "remaining_qty": 0, "status": "CANCELLED"}
    assert expected["sell_order"] == {"filled_qty": 40, "remaining_qty": 0, "status": "CANCELLED"}
    genesis = _case(payload, "ledger.genesis_funding_human")["expected"]["entries"]
    assert sum(entry["delta"] for entry in genesis) == 0
    freeze = _case(payload, "ledger.buy_freeze_100_at_150000")["expected"]
    assert sum(entry["delta"] for entry in freeze["entries"]) == 0
    assert freeze["balances"] == {"available_cents": 84_996_250, "frozen_cents": 15_003_750}
    unlock = _case(payload, "ledger.t1_unlock_40")["expected"]
    assert unlock == {"locked_shares": 0, "available_shares": 40}
    adjustment_case = _case(payload, "ledger.adjustment_applied_plus_1000")
    adjust_inputs, adjustment = adjustment_case["inputs"], adjustment_case["expected"]
    assert adjustment["target_after_available_cents"] == adjust_inputs["target_before_available_cents"] + 1_000
    assert adjustment["contra_after_available_cents"] == adjust_inputs["contra_before_available_cents"] - 1_000
    assert adjustment["before_balance"] == {"available_cents": 95_798_950}
    assert adjustment["after_balance"] == {"available_cents": 95_799_950}
    assert adjustment["sum_zero"] is True and adjustment["approval_required"] is False
    assert adjustment["status"] == "APPLIED"


def test_ai_and_policy_vectors(payload: dict[str, Any]) -> None:
    labels = {
        "ai.label.retail_conservative": "AI 散户·保守型",
        "ai.label.institution_trend": "AI 机构·趋势型",
        "ai.label.fund_steady": "AI 基金·稳健型",
        "ai.label.capital_player_aggressive": "AI 资本玩家·激进型",
        "ai.label.market_maker_steady": "AI 做市商·稳健型 #03",
    }
    for case_id, expected_name in labels.items():
        assert _case(payload, case_id)["expected"] == {"display_name": expected_name, "owner_type": "ai"}
    constraints = _case(payload, "policy.unified_ai_constraints")["expected"]
    assert constraints["same_admission_and_risk_as_human"] is True
    assert constraints["self_trade_forbidden"] is True
    assert constraints["per_order_cap"] is True
    assert constraints["cumulative_position_cap"] is True
    assert constraints["symbol_participation_cap"] is True
    assert constraints["cancel_rate_monitored"] is True
    assert constraints["spoofing_wash_forbidden"] is True
    assert constraints["system_privilege"] is False
    assert constraints["llm_calls"] == 0
    assert _case(payload, "policy.self_trade_prevention")["expected"] == {
        "policy": "cancel_passive",
        "passive_remainder_cancelled": True,
    }


def test_frozen_rules_match_spec_s0(payload: dict[str, Any]) -> None:
    rules = payload["frozen_rules"]
    assert rules["normalized_return"]["min_active_days"] == 5
    assert rules["normalized_return"]["min_active_ratio_numerator"] == 1
    assert rules["normalized_return"]["min_active_ratio_denominator"] == 10
    assert rules["leaderboard"]["default_metric"] == "normalized_return"
    assert rules["strategy_decision_time"] == "pre_open"
    assert rules["season"]["weeks"] == 8
    assert rules["self_trade_policy"] == "cancel_passive"
    assert rules["universe"]["unknown_board_or_missing_prev_close"].endswith("REJECT_SYMBOL_DISABLED")
    assert rules["llm_allowed_for_ai"] is False
