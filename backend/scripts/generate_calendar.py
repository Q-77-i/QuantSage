"""交易日历生成：`exchange_calendars` 的 XSHG 日历 → 冻结为仓库内数据文件。

**只在生成时依赖该库**（dev 依赖），运行期零依赖：ETL 定时任务与回测撮合都读冻结文件
`app/data/trading_calendar.json`。这样换库、换版本都不会在运行期引发口径漂移，
而重生成只需重跑本脚本（来源与版本记进文件头，可追溯）。

上游 `exchange_calendars` 的 XSHG 假期只录到官方已公布休市安排的年份。4.13.4
（2026-11-29，PyPI 最新）仍止于 2026 年；2027 年的 18 个工作日休市日按上交所
2026-12-23 的《关于上海证券交易所2027年部分节假日休市安排的通知》
（上证函〔2026〕4229号）逐日补进 `OFFICIAL_HOLIDAY_SUPPLEMENT`——**不是工作日
近似**，是官方通知里的日期。上游补上 2027 数据后两者取并集自动去重，届时可删。

用法：cd backend && uv run python scripts/generate_calendar.py [--start 2015-01-01] [--end 2027-12-31]

区间取 2015→2027：下界盖住本仓库全部行情（2020 起）并留出对账余量，
上界要覆盖 ETL 未来的运行期（日历是「未来某天是不是交易日」的判据，必须比今天远）。
"""

from __future__ import annotations

import argparse
import json
from datetime import UTC, datetime
from pathlib import Path

import exchange_calendars  # type: ignore[import-untyped]
import pandas as pd
from exchange_calendars.exchange_calendar_xshg import (  # type: ignore[import-untyped]
    XSHGExchangeCalendar,
)

TARGET = Path(__file__).resolve().parents[1] / "app" / "data" / "trading_calendar.json"
CALENDAR = "XSHG"
SOURCE = "https://github.com/gerrymanoim/exchange_calendars"
#: 文件头声明版本，便于日后判断是否需要重生成（交易所临时休市/调休会改日历）
SCHEMA = "quantsage.trading_calendar/v1"

DEFAULT_START = "2015-01-01"
#: 上界取「库的假期记录 + 官方已公布补录」的实际边界：中国假期逐年公布，不预测未来年份。
#: 4.13.4 的 XSHG 假期只记到 2026 年底，2027 由 `OFFICIAL_HOLIDAY_SUPPLEMENT` 补录。
#: ⚠ 下一年度休市安排公布后按同样方式补录并前移；**不要**用工作日近似硬扩。
DEFAULT_END = "2027-12-31"

#: 上交所 2027 年部分节假日休市安排（上证函〔2026〕4229号，2026-12-23 发布）。
#: 只录「落在工作日」的休市日——周末（含调休上班的周末）本就不是交易日。
#: 来源：https://www.sse.com.cn/disclosure/announcement/general/c/c_20261223_10841920.shtml
#: 元旦 1/1；春节 2/5、2/8–2/12；清明 4/5；劳动节 5/3–5/5；端午 6/9；中秋 9/15；
#: 国庆 10/1、10/4–10/7。
OFFICIAL_HOLIDAY_SUPPLEMENT = (
    "2027-01-01",
    "2027-02-05",
    "2027-02-08",
    "2027-02-09",
    "2027-02-10",
    "2027-02-11",
    "2027-02-12",
    "2027-04-05",
    "2027-05-03",
    "2027-05-04",
    "2027-05-05",
    "2027-06-09",
    "2027-09-15",
    "2027-10-01",
    "2027-10-04",
    "2027-10-05",
    "2027-10-06",
    "2027-10-07",
)
SUPPLEMENT_SOURCE = "上证函〔2026〕4229号"
SUPPLEMENT_URL = "https://www.sse.com.cn/disclosure/announcement/general/c/c_20261223_10841920.shtml"


class _XSHGWithSupplement(XSHGExchangeCalendar):
    """库的 XSHG 假期 + 官方公告补录（并集去重）。"""

    @classmethod
    def precomputed_holidays(cls):
        base = XSHGExchangeCalendar.precomputed_holidays()
        extra = pd.to_datetime(list(OFFICIAL_HOLIDAY_SUPPLEMENT))
        return base.union(extra).sort_values()


def build(start: str, end: str) -> dict:
    # 构造时显式给 end=bound_max：库的 GLOBAL_DEFAULT_END 是 2027-12-24，会把 2027 年末
    # 截短一周；日历应覆盖到可得假期数据的最后一天（2027-12-31）。
    bound_max = _XSHGWithSupplement.bound_max()
    cal = _XSHGWithSupplement(end=bound_max) if bound_max is not None else _XSHGWithSupplement()
    # 可得边界就是硬边界：请求超出时**截断并如实记录**，不假装覆盖到请求的那一天
    bound_start, bound_end = cal.first_session.date().isoformat(), cal.last_session.date().isoformat()
    effective_start = max(start, bound_start)
    effective_end = min(end, bound_end)
    if (effective_start, effective_end) != (start, end):
        print(f"⚠ 请求区间 {start} → {end} 超出可用日历边界，实际生成 {effective_start} → {effective_end}")
    sessions = cal.sessions_in_range(effective_start, effective_end)
    return {
        "schema": SCHEMA,
        "calendar": CALENDAR,
        "generator": f"exchange_calendars=={exchange_calendars.__version__}",
        "source": SOURCE,
        "generated_at": datetime.now(UTC).isoformat(),
        "requested_range": {"start": start, "end": end},
        "range": {"start": effective_start, "end": effective_end},
        "count": len(sessions),
        "sessions": [day.date().isoformat() for day in sessions],
        "holiday_supplement": {
            "source": SUPPLEMENT_SOURCE,
            "url": SUPPLEMENT_URL,
        },
        "note": (
            "运行期零依赖：只读本文件。重生成见 scripts/generate_calendar.py。"
            f"上界受官方已公布休市安排限制（{CALENDAR} 库假期记到 2026-12-31，"
            f"2027 按{SUPPLEMENT_SOURCE}补录，当前冻到 {bound_end}），到期必须重生成——"
            "`app/data/calendar.py` 对越界日期显式报错，不静默当作非交易日"
        ),
    }


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--start", default=DEFAULT_START)
    parser.add_argument("--end", default=DEFAULT_END)
    parser.add_argument("--output", type=Path, default=TARGET)
    args = parser.parse_args()

    payload = build(args.start, args.end)
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(payload, ensure_ascii=False, indent=1) + "\n", encoding="utf-8")

    first, last = payload["sessions"][0], payload["sessions"][-1]
    print(f"{CALENDAR} {args.start} → {args.end}：{payload['count']} 个交易日（{first} … {last}）")
    print(f"生成器 {payload['generator']}；落盘 {args.output}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
