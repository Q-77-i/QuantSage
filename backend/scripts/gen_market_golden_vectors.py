"""P6-Sm S0 金向量生成器：把共享市场的数值口径固化为可跨语言对拍的 JSON。

**参考来源**：
- 费用 / 舍入：现有 `app.backtest.costs.CostModel` + `a_share_rules.round_to_cent`；
- 涨跌停：现有 `a_share_rules.limit_pct` / `limit_band`（板别、ST 口径以现有实现为准；
  现有 `_ST_MAIN_BOARD = 0.10`，不是教科书上的 5%）；
- 订单状态机 / 账本 / 收益 / AI 标签：`docs/specs/P6-Sm.md` v5.3 的契约（S0 冻结 + S1b 状态机补齐）。

Go 侧（S1 起）读取同一份 JSON 对拍；新增用例只追加、不改既有 id。
用法：`cd backend && uv run python scripts/gen_market_golden_vectors.py [--check]`
"""

from __future__ import annotations

import argparse
import json
import sys
from decimal import ROUND_HALF_UP, Decimal
from pathlib import Path
from typing import Any

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from app.backtest.a_share_rules import LOT_SIZE, RejectCode, limit_band, limit_pct, round_to_cent  # noqa: E402
from app.backtest.costs import CostModel  # noqa: E402
from app.backtest.types import Side  # noqa: E402

REPO = Path(__file__).resolve().parents[2]
FIXTURE = REPO / "backend" / "tests" / "fixtures" / "p6_market_golden.json"

SCHEMA_VERSION = 1
COSTS = CostModel()

#: S0 冻结的规则（与 docs/specs/P6-Sm.md v5.3 对应；S1b 只补齐状态机转移，未改冻结值）。
FROZEN_RULES: dict[str, Any] = {
    "normalized_return": {
        "formula": "(prod(1 + r_t)) ^ (season_days / active_days) - 1",
        "min_active_days": 5,
        "min_active_ratio_numerator": 1,
        "min_active_ratio_denominator": 10,
        "ratio_is_strict_less_than": True,
        "insufficient_action": "sample_sufficient=false; separate from ranked list",
    },
    "leaderboard": {
        "default_metric": "normalized_return",
        "display_absolute_return": True,
        "display_risk_metrics": True,
        "insufficient_separate": True,
    },
    "strategy_validation": {
        "requires_backtest_run": True,
        "match_strategy_id_and_version": True,
        "report_required_keys": ["metrics", "equity_curve"],
        "task_id_present_requires_status": "done",
        "legacy_without_task_id": "accept_if_report_valid_and_version_matches",
    },
    "strategy_decision_time": "pre_open",
    "season": {
        "weeks": 8,
        "start_rule": "configured trading day after latest historical bar; prev_close required",
    },
    "universe": {
        "symbol_format": "6-digit numeric",
        "limit_pct_must_be_known": True,
        "prev_close_required": True,
        "unknown_board_or_missing_prev_close": "symbol_disabled_reject_REJECT_SYMBOL_DISABLED",
    },
    "self_trade_policy": "cancel_passive",
    "llm_allowed_for_ai": False,
}

IDENTITY_ZH = {
    "retail": "散户",
    "institution": "机构",
    "fund": "基金",
    "capital_player": "资本玩家",
    "market_maker": "做市商",
}
STYLE_ZH = {
    "conservative": "保守型",
    "steady": "稳健型",
    "aggressive": "激进型",
    "trend": "趋势型",
    "contrarian": "逆向型",
    "speculative": "投机型",
}


def _cents(yuan: float) -> int:
    """元（现有模型的 float 输出，经交易所口径舍入到分）→ 整数分。"""
    return int((Decimal(str(round_to_cent(yuan))) * 100).to_integral_value(rounding=ROUND_HALF_UP))


def _fee_parts(side: Side, qty: int, price_cents: int) -> tuple[int, int]:
    """(佣金分, 印花税分)：费率取现有 CostModel，分项各自 ROUND_HALF_UP 到分。"""
    commission, stamp_tax = COSTS.fees(side, qty, price_cents / 100.0)
    return _cents(commission), _cents(stamp_tax)


def _fee_case(case_id: str, side: str, qty: int, price_cents: int) -> dict[str, Any]:
    side_enum = Side(side)
    commission, stamp_tax = _fee_parts(side_enum, qty, price_cents)
    gross = qty * price_cents
    expected: dict[str, Any] = {
        "gross_cents": gross,
        "commission_cents": commission,
        "stamp_tax_cents": stamp_tax,
    }
    if side_enum is Side.BUY:
        expected["reserve_cents"] = gross + commission + stamp_tax
    else:
        expected["net_proceeds_cents"] = gross - commission - stamp_tax
    return {
        "id": case_id,
        "group": "fee",
        "inputs": {"side": side, "qty": qty, "price_cents": price_cents},
        "expected": expected,
    }


def build_fee_cases() -> list[dict[str, Any]]:
    return [
        _fee_case("fee.min_commission_100x1000", "buy", 100, 1000),
        _fee_case("fee.min_commission_1000x1000", "buy", 1000, 1000),
        _fee_case("fee.rate_boundary_gross_2002000", "buy", 100, 20020),
        _fee_case("fee.rate_regular_gross_10000000", "buy", 1000, 10000),
        _fee_case("fee.stamp_tax_round_sell_100x1050", "sell", 100, 1050),
        _fee_case("fee.large_sell_1000x100000", "sell", 1000, 100000),
        _fee_case("fee.buy_reserve_example_100x150000", "buy", 100, 150000),
    ]


def build_limit_cases() -> list[dict[str, Any]]:
    specs = [
        ("limits.main_board_10pct", "600519", 1000, False),
        ("limits.growth_board_20pct", "300750", 1000, False),
        ("limits.star_board_20pct", "688981", 1000, False),
        ("limits.bse_30pct", "920001", 1000, False),
        ("limits.st_main_board_10pct", "600000", 1000, True),
        ("limits.rounding_half_up", "600519", 1005, False),
        ("limits.low_price", "600519", 10, False),
        ("limits.unknown_board", "123456", 1000, False),
    ]
    cases: list[dict[str, Any]] = []
    for case_id, symbol, prev_close_cents, is_st in specs:
        pct = limit_pct(symbol, is_st=is_st)
        if pct is None:
            expected: dict[str, Any] = {
                "limit_pct": None,
                "limit_up_cents": None,
                "limit_down_cents": None,
                "listed": False,
            }
        else:
            band = limit_band(prev_close_cents / 100.0, pct)
            expected = {
                "limit_pct": pct,
                "limit_up_cents": _cents(band.up),
                "limit_down_cents": _cents(band.down),
                "listed": True,
            }
        cases.append(
            {
                "id": case_id,
                "group": "limits",
                "inputs": {"symbol": symbol, "prev_close_cents": prev_close_cents, "is_st": is_st},
                "expected": expected,
            }
        )
    return cases


def build_order_guard_cases() -> list[dict[str, Any]]:
    market_commission, market_stamp = _fee_parts(Side.BUY, 100, 1100)
    market_gross = 100 * 1100
    return [
        {
            "id": "order_guard.buy_lot_150_rejected",
            "group": "order_guard",
            "inputs": {"action": "validate_order", "side": "buy", "qty": 150, "lot_size": LOT_SIZE},
            "expected": {"accepted": False, "reject_code": RejectCode.LOT.value},
        },
        {
            "id": "order_guard.buy_lot_100_accepted",
            "group": "order_guard",
            "inputs": {"action": "validate_order", "side": "buy", "qty": 100, "lot_size": LOT_SIZE},
            "expected": {"accepted": True, "reject_code": None},
        },
        {
            "id": "order_guard.t1_same_day_sell_rejected",
            "group": "order_guard",
            "inputs": {
                "action": "validate_sell",
                "buy_date": "2026-12-24",
                "sell_date": "2026-12-24",
                "sellable_date": "2026-12-25",
            },
            "expected": {"accepted": False, "reject_code": RejectCode.T1.value},
        },
        {
            "id": "order_guard.t1_next_day_sell_accepted",
            "group": "order_guard",
            "inputs": {
                "action": "validate_sell",
                "buy_date": "2026-12-24",
                "sell_date": "2026-12-25",
                "sellable_date": "2026-12-25",
            },
            "expected": {"accepted": True, "reject_code": None},
        },
        {
            "id": "order_guard.market_buy_reserve_at_limit_up",
            "group": "order_guard",
            "inputs": {
                "action": "market_order_reserve",
                "side": "buy",
                "qty": 100,
                "limit_up_cents": 1100,
            },
            "expected": {
                "cap_price_cents": 1100,
                "gross_cents": market_gross,
                "commission_cents": market_commission,
                "stamp_tax_cents": market_stamp,
                "reserve_cents": market_gross + market_commission + market_stamp,
            },
        },
        {
            "id": "order_guard.unknown_board_symbol_disabled",
            "group": "order_guard",
            "inputs": {"action": "validate_symbol", "symbol": "123456"},
            "expected": {"tradable": False, "reject_code": "REJECT_SYMBOL_DISABLED"},
        },
    ]


#: S0 冻结的订单状态转移表（docs/specs/P6-Sm.md §2.4 / §2.3）；(from, event) -> to。
ORDER_TRANSITIONS: dict[tuple[str, str], str] = {
    ("QUEUED", "ACCEPT_OPEN"): "OPEN",
    ("QUEUED", "ACCEPT_PARTIAL"): "PARTIALLY_FILLED",
    ("QUEUED", "ACCEPT_FULL"): "FILLED",
    ("QUEUED", "ACCEPT_IOC_CANCEL"): "CANCELLED",
    ("QUEUED", "ENGINE_REJECT"): "REJECTED",
    ("QUEUED", "CANCEL_REQUEST"): "PENDING_CANCEL",
    ("OPEN", "PARTIAL_FILL"): "PARTIALLY_FILLED",
    ("OPEN", "FULL_FILL"): "FILLED",
    ("OPEN", "CANCEL_REQUEST"): "PENDING_CANCEL",
    ("OPEN", "EXPIRE"): "EXPIRED",
    ("OPEN", "HALT_CANCEL"): "CANCELLED",
    ("OPEN", "ACCEPT_IOC_CANCEL"): "CANCELLED",
    ("OPEN", "SELF_TRADE_CANCEL"): "CANCELLED",
    ("PARTIALLY_FILLED", "PARTIAL_FILL"): "PARTIALLY_FILLED",
    ("PARTIALLY_FILLED", "FULL_FILL"): "FILLED",
    ("PARTIALLY_FILLED", "CANCEL_REQUEST"): "PENDING_CANCEL",
    ("PARTIALLY_FILLED", "EXPIRE"): "EXPIRED",
    ("PARTIALLY_FILLED", "HALT_CANCEL"): "CANCELLED",
    ("PARTIALLY_FILLED", "ACCEPT_IOC_CANCEL"): "CANCELLED",
    ("PARTIALLY_FILLED", "SELF_TRADE_CANCEL"): "CANCELLED",
    ("PENDING_CANCEL", "PARTIAL_FILL"): "PENDING_CANCEL",
    ("PENDING_CANCEL", "FULL_FILL"): "FILLED",
    ("PENDING_CANCEL", "CANCEL_EXECUTE"): "CANCELLED",
    ("PENDING_CANCEL", "EXPIRE"): "EXPIRED",
    ("PENDING_CANCEL", "HALT_CANCEL"): "CANCELLED",
}

TERMINAL_STATUSES = ("FILLED", "CANCELLED", "EXPIRED", "REJECTED")
ALL_STATUSES = ("QUEUED", "OPEN", "PARTIALLY_FILLED", "PENDING_CANCEL", *TERMINAL_STATUSES)
ALL_EVENTS = (
    "ACCEPT_OPEN",
    "ACCEPT_PARTIAL",
    "ACCEPT_FULL",
    "ACCEPT_IOC_CANCEL",
    "ENGINE_REJECT",
    "CANCEL_REQUEST",
    "PARTIAL_FILL",
    "FULL_FILL",
    "CANCEL_EXECUTE",
    "EXPIRE",
    "HALT_CANCEL",
    "SELF_TRADE_CANCEL",
)


def build_state_machine_cases() -> list[dict[str, Any]]:
    cases: list[dict[str, Any]] = []
    for (from_state, event), to_state in ORDER_TRANSITIONS.items():
        cases.append(
            {
                "id": f"state_machine.valid.{from_state}.{event}",
                "group": "state_machine",
                "inputs": {"from": from_state, "event": event},
                "expected": {"to": to_state, "valid": True},
            }
        )
    invalid = [
        ("FILLED", "CANCEL_REQUEST"),
        ("CANCELLED", "FULL_FILL"),
        ("EXPIRED", "CANCEL_REQUEST"),
        ("REJECTED", "ACCEPT_OPEN"),
        ("PARTIALLY_FILLED", "ACCEPT_OPEN"),
        ("PENDING_CANCEL", "ACCEPT_OPEN"),
        ("QUEUED", "CANCEL_EXECUTE"),
        ("OPEN", "ACCEPT_OPEN"),
        ("FILLED", "PARTIAL_FILL"),
        ("CANCELLED", "EXPIRE"),
    ]
    for from_state, event in invalid:
        cases.append(
            {
                "id": f"state_machine.invalid.{from_state}.{event}",
                "group": "state_machine",
                "inputs": {"from": from_state, "event": event},
                "expected": {"to": None, "valid": False},
            }
        )
    return cases


def _dec_str(value: Decimal, places: int) -> str:
    quantum = Decimal(1).scaleb(-places)
    return format(value.quantize(quantum, rounding=ROUND_HALF_UP), "f")


def _normalized(active_days: int, season_days: int, cumulative: str) -> str | None:
    if active_days <= 0:
        return None
    growth = Decimal(1) + Decimal(cumulative)
    exponent = Decimal(season_days) / Decimal(active_days)
    return _dec_str(growth**exponent - 1, 10)


def _sample_sufficient(active_days: int, season_days: int) -> bool:
    if active_days <= 0:
        return False
    return active_days >= 5 and active_days * 10 >= season_days


def build_return_cases() -> list[dict[str, Any]]:
    abs_specs = [
        ("returns.absolute_profit", 100_000_000, 110_000_000, "0.10000000"),
        ("returns.absolute_loss", 100_000_000, 95_000_000, "-0.05000000"),
    ]
    cases: list[dict[str, Any]] = []
    for case_id, initial, equity, expected_return in abs_specs:
        cases.append(
            {
                "id": case_id,
                "group": "returns",
                "inputs": {"kind": "absolute", "initial_capital_cents": initial, "equity_cents": equity},
                "expected": {
                    "pnl_cents": equity - initial,
                    "absolute_return": expected_return,
                },
            }
        )
    norm_specs = [
        ("returns.normalized_full_20_of_40", 20, 40, "0.10"),
        ("returns.normalized_10_of_40", 10, 40, "0.05"),
        ("returns.normalized_5_of_40", 5, 40, "0.10"),
        ("returns.normalized_8_of_80_boundary_ratio", 8, 80, "0.05"),
        ("returns.normalized_5_of_60_ratio_below", 5, 60, "0.05"),
        ("returns.normalized_active_lt_5", 4, 40, "0.10"),
    ]
    for case_id, active, season, cumulative in norm_specs:
        cases.append(
            {
                "id": case_id,
                "group": "returns",
                "inputs": {
                    "kind": "normalized",
                    "active_days": active,
                    "season_days": season,
                    "cumulative_return": cumulative,
                },
                "expected": {
                    "normalized_return": _normalized(active, season, cumulative),
                    "sample_sufficient": _sample_sufficient(active, season),
                },
            }
        )
    cases.append(
        {
            "id": "returns.normalized_active_0",
            "group": "returns",
            "inputs": {"kind": "normalized", "active_days": 0, "season_days": 40, "cumulative_return": "0.00"},
            "expected": {"normalized_return": None, "sample_sufficient": False},
        }
    )
    return cases


def build_ledger_cases() -> list[dict[str, Any]]:
    # 场景数值完整推导见 docs/specs/P6-Sm.md §2.5 / §4.7 与本文件末尾注释：
    # - 初始：买入方 / 卖出方各 100,000,000 分（现金发行户 -200,000,000），
    #   卖出方另有 200 股（证券发行户 -200）；
    # - 卖单 100 股 @105000 分冻结 100 股；买单 100 股 @105500 分冻结 10,552,638 分；
    # - 成交 40 股 @105000 分：买方耗 4,201,050 分、得 40 股 locked；
    #   卖方净得 4,196,850 分、frozen 剩 60 股；费用户 4,200 分；
    # - 双方撤余：买方释放 6,351,588 分；卖方释放 60 股。
    return [
        {
            "id": "ledger.genesis_funding_human",
            "group": "ledger",
            "inputs": {"initial_capital_cents": 100_000_000},
            "expected": {
                "entries": [
                    {"account": "cash_issuer", "asset": "CNY", "bucket": "available", "delta": -100_000_000},
                    {"account": "user", "asset": "CNY", "bucket": "available", "delta": 100_000_000},
                ],
                "sum_by_asset_zero": True,
            },
        },
        {
            "id": "ledger.buy_freeze_100_at_150000",
            "group": "ledger",
            "inputs": {
                "available_cents": 100_000_000,
                "order": {"side": "buy", "qty": 100, "limit_price_cents": 150000},
            },
            "expected": {
                "reserve_cents": 15_003_750,
                "entries": [
                    {
                        "account": "user",
                        "asset": "CNY",
                        "bucket": "available",
                        "delta": -15_003_750,
                    },
                    {"account": "user", "asset": "CNY", "bucket": "frozen", "delta": 15_003_750},
                ],
                "balances": {"available_cents": 84_996_250, "frozen_cents": 15_003_750},
            },
        },
        {
            "id": "ledger.partial_fill_40_then_cancel",
            "group": "ledger",
            "inputs": {
                "buyer_initial_cash_cents": 100_000_000,
                "seller_initial_cash_cents": 100_000_000,
                "seller_initial_shares": 200,
                "symbol": "600519",
                "buy_order": {"qty": 100, "limit_price_cents": 105500},
                "sell_order": {"qty": 100, "limit_price_cents": 105000},
                "fill_qty": 40,
                "fill_price_cents": 105000,
            },
            "expected": {
                "balance_rows": [
                    {"account": "buyer", "asset": "CNY", "bucket": "available", "amount": 95_798_950},
                    {"account": "buyer", "asset": "CNY", "bucket": "frozen", "amount": 0},
                    {"account": "buyer", "asset": "STOCK:600519", "bucket": "locked", "amount": 40},
                    {"account": "seller", "asset": "CNY", "bucket": "available", "amount": 104_196_850},
                    {"account": "seller", "asset": "CNY", "bucket": "frozen", "amount": 0},
                    {"account": "seller", "asset": "STOCK:600519", "bucket": "available", "amount": 160},
                    {"account": "fee_income", "asset": "CNY", "bucket": "available", "amount": 4_200},
                    {"account": "cash_issuer", "asset": "CNY", "bucket": "available", "amount": -200_000_000},
                    {
                        "account": "securities_issuer",
                        "asset": "STOCK:600519",
                        "bucket": "available",
                        "amount": -200,
                    },
                ],
                "buyer_reserve_initial_cents": 10_552_638,
                "buyer_fill_cash_cents": 4_201_050,
                "buyer_release_cents": 6_351_588,
                "seller_net_proceeds_cents": 4_196_850,
                "fee_income_cents": 4_200,
                "buy_order": {"filled_qty": 40, "remaining_qty": 0, "status": "CANCELLED"},
                "sell_order": {"filled_qty": 40, "remaining_qty": 0, "status": "CANCELLED"},
                "cash_sum_zero": True,
                "share_sum_zero": True,
            },
        },
        {
            "id": "ledger.t1_unlock_40",
            "group": "ledger",
            "inputs": {"locked_shares": 40, "sellable_date": "2026-12-25", "unlock_date": "2026-12-25"},
            "expected": {"locked_shares": 0, "available_shares": 40},
        },
        {
            "id": "ledger.adjustment_applied_plus_1000",
            "group": "ledger",
            "inputs": {
                "target_account": "buyer",
                "target_before_available_cents": 95_798_950,
                "delta_cents": 1_000,
                "contra_account": "cash_issuer",
                "contra_before_available_cents": -200_000_000,
            },
            "expected": {
                "target_after_available_cents": 95_799_950,
                "contra_after_available_cents": -200_001_000,
                "before_balance": {"available_cents": 95_798_950},
                "after_balance": {"available_cents": 95_799_950},
                "sum_zero": True,
                "approval_required": False,
                "status": "APPLIED",
            },
        },
    ]


def _display_name(identity: str, style: str, index: int | None = None) -> str:
    name = f"AI {IDENTITY_ZH[identity]}·{STYLE_ZH[style]}"
    return f"{name} #{index:02d}" if index else name


def build_ai_and_policy_cases() -> list[dict[str, Any]]:
    label_specs = [
        ("ai.label.retail_conservative", "retail", "conservative", None, "AI 散户·保守型"),
        ("ai.label.institution_trend", "institution", "trend", None, "AI 机构·趋势型"),
        ("ai.label.fund_steady", "fund", "steady", None, "AI 基金·稳健型"),
        ("ai.label.capital_player_aggressive", "capital_player", "aggressive", None, "AI 资本玩家·激进型"),
        ("ai.label.market_maker_steady", "market_maker", "steady", 3, "AI 做市商·稳健型 #03"),
    ]
    cases: list[dict[str, Any]] = []
    for case_id, identity, style, index, expected_name in label_specs:
        cases.append(
            {
                "id": case_id,
                "group": "ai",
                "inputs": {"identity": identity, "style": style, "index": index},
                "expected": {"display_name": expected_name, "owner_type": "ai"},
            }
        )
    cases.append(
        {
            "id": "policy.unified_ai_constraints",
            "group": "ai",
            "inputs": {"identity": "capital_player", "style": "aggressive"},
            "expected": {
                "same_admission_and_risk_as_human": True,
                "self_trade_forbidden": True,
                "per_order_cap": True,
                "cumulative_position_cap": True,
                "symbol_participation_cap": True,
                "cancel_rate_monitored": True,
                "spoofing_wash_forbidden": True,
                "system_privilege": False,
                "llm_calls": 0,
            },
        }
    )
    cases.append(
        {
            "id": "policy.self_trade_prevention",
            "group": "matching",
            "inputs": {"same_account_crossing_orders": True},
            "expected": {"policy": FROZEN_RULES["self_trade_policy"], "passive_remainder_cancelled": True},
        }
    )
    return cases


def build_vectors() -> dict[str, Any]:
    cases: list[dict[str, Any]] = []
    cases.extend(build_fee_cases())
    cases.extend(build_limit_cases())
    cases.extend(build_order_guard_cases())
    cases.extend(build_state_machine_cases())
    cases.extend(build_return_cases())
    cases.extend(build_ledger_cases())
    cases.extend(build_ai_and_policy_cases())
    cases.sort(key=lambda case: case["id"])
    return {
        "schema_version": SCHEMA_VERSION,
        "generated_by": "backend/scripts/gen_market_golden_vectors.py",
        "source": "P6-Sm SPEC v5.3; existing CostModel / a_share_rules; S0 frozen rules",
        "frozen_rules": FROZEN_RULES,
        "cases": cases,
    }


def render(payload: dict[str, Any]) -> str:
    return json.dumps(payload, ensure_ascii=False, indent=2, sort_keys=True) + "\n"


def main() -> int:
    parser = argparse.ArgumentParser(description="生成 / 校验 P6-Sm S0 金向量")
    parser.add_argument("--check", action="store_true", help="只校验现有 fixture 与生成结果一致")
    args = parser.parse_args()
    payload = build_vectors()
    text = render(payload)
    if args.check:
        existing = FIXTURE.read_text(encoding="utf-8") if FIXTURE.exists() else ""
        if existing != text:
            print(f"fixture 过期：{FIXTURE}；重跑本脚本生成")
            return 1
        print(f"fixture 一致：{len(payload['cases'])} 条用例")
        return 0
    FIXTURE.parent.mkdir(parents=True, exist_ok=True)
    FIXTURE.write_text(text, encoding="utf-8")
    print(f"已生成 {FIXTURE}：{len(payload['cases'])} 条用例")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
